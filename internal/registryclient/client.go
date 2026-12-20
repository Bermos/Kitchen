/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package registryclient is the operator's client for the registry it runs:
// the five distribution API operations the registry prune pass needs, against
// zot's Service address, with tokens the operator signs itself.
//
// It is written against net/http rather than a registry library on purpose.
// Every request it makes is one a person can read here, and none of it goes
// through the Gateway or a library's token exchange: the operator holds the
// key the registry trusts and mints exactly the access each request needs.
package registryclient

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Bermos/Kitchen/internal/controller"
	"github.com/Bermos/Kitchen/internal/registrytoken"
)

// The manifest types the client reads. zot serves Docker schema 2 because the
// chart turns on `docker2s2`, and both build strategies push it.
const (
	mediaTypeOCIIndex       = "application/vnd.oci.image.index.v1+json"
	mediaTypeOCIManifest    = "application/vnd.oci.image.manifest.v1+json"
	mediaTypeDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
	mediaTypeDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"

	// tokenSubject is the `sub` of every token the client mints, so a request
	// in the registry's log says what made it.
	tokenSubject = "kitchen-registry-prune"

	requestTimeout = 30 * time.Second
	tokenTTL       = 5 * time.Minute
)

// KeySource is where the signing key comes from: the registry's Secret, read
// through registrytoken.ClusterAccounts.
type KeySource interface {
	SigningKey(ctx context.Context) (*rsa.PrivateKey, error)
}

// Factory is the RegistryAPIFactory the operator runs with.
func Factory(keys KeySource) controller.RegistryAPIFactory {
	return func(ctx context.Context, endpoint controller.RegistryEndpoint) (controller.RegistryAPI, error) {
		key, err := keys.SigningKey(ctx)
		if err != nil {
			return nil, fmt.Errorf("the registry's token signing key could not be read: %w", err)
		}
		return New(endpoint, key, nil), nil
	}
}

// New is a client for one registry. A nil httpClient is one with the client's
// own timeout.
func New(endpoint controller.RegistryEndpoint, key *rsa.PrivateKey, httpClient *http.Client) controller.RegistryAPI {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: requestTimeout}
	}
	return &zotAPI{base: strings.TrimSuffix(endpoint.URL, "/"), service: endpoint.Host, key: key, http: httpClient}
}

var manifestAccept = strings.Join([]string{
	mediaTypeOCIIndex, mediaTypeOCIManifest, mediaTypeDockerList, mediaTypeDockerManifest,
}, ", ")

// zotAPI is RegistryAPI over HTTP.
type zotAPI struct {
	base    string
	service string
	key     *rsa.PrivateKey
	http    *http.Client

	mu     sync.Mutex
	tokens map[string]mintedToken
}

type mintedToken struct {
	value   string
	expires time.Time
}

// token is a bearer token for one repository, or for the catalog when the
// repository is empty. Tokens are reused until close to their expiry: a pass
// makes several requests per repository and signing each is wasted work.
func (z *zotAPI) token(repository string) (string, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if cached, ok := z.tokens[repository]; ok && time.Until(cached.expires) > time.Minute {
		return cached.value, nil
	}
	access := registrytoken.CatalogAccess()
	if repository != "" {
		access = registrytoken.RepositoryAccess(repository)
	}
	ttl := tokenTTL
	value, err := registrytoken.Mint(z.key, z.service, tokenSubject,
		[]registrytoken.ResourceAccess{access}, ttl)
	if err != nil {
		return "", err
	}
	if z.tokens == nil {
		z.tokens = map[string]mintedToken{}
	}
	z.tokens[repository] = mintedToken{value: value, expires: time.Now().Add(ttl)}
	return value, nil
}

func (z *zotAPI) do(
	ctx context.Context, method, repository, path string, header http.Header, body []byte,
) (*http.Response, error) {
	token, err := z.token(repository)
	if err != nil {
		return nil, err
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, z.base+path, reader)
	if err != nil {
		return nil, err
	}
	for name, values := range header {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	request.Header.Set("Authorization", "Bearer "+token)
	return z.http.Do(request)
}

// statusError turns a response the pruner did not expect into an error that
// says what the registry answered.
func statusError(response *http.Response, what string) error {
	detail, _ := io.ReadAll(io.LimitReader(response.Body, 512))
	return fmt.Errorf("%s: the registry answered %s: %s", what, response.Status, strings.TrimSpace(string(detail)))
}

// list follows the distribution API's pagination: a `Link` header naming the
// next page, until there is none.
func (z *zotAPI) list(ctx context.Context, repository, path, field string) ([]string, error) {
	var out []string
	for path != "" {
		response, err := z.do(ctx, http.MethodGet, repository, path, nil, nil)
		if err != nil {
			return nil, err
		}
		if response.StatusCode == http.StatusNotFound {
			_ = response.Body.Close()
			return out, nil
		}
		if response.StatusCode != http.StatusOK {
			err := statusError(response, "listing "+path)
			_ = response.Body.Close()
			return nil, err
		}
		var page map[string]json.RawMessage
		err = json.NewDecoder(response.Body).Decode(&page)
		_ = response.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("listing %s: %w", path, err)
		}
		var items []string
		if raw, ok := page[field]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &items); err != nil {
				return nil, fmt.Errorf("listing %s: %w", path, err)
			}
		}
		out = append(out, items...)
		path = nextPage(response.Header.Get("Link"))
	}
	return out, nil
}

// nextPage reads `<url>; rel="next"` into the path and query to ask for.
func nextPage(link string) string {
	if link == "" {
		return ""
	}
	start, end := strings.Index(link, "<"), strings.Index(link, ">")
	if start < 0 || end <= start || !strings.Contains(link[end:], `rel="next"`) {
		return ""
	}
	next, err := url.Parse(link[start+1 : end])
	if err != nil {
		return ""
	}
	return next.RequestURI()
}

func (z *zotAPI) Catalog(ctx context.Context) ([]string, error) {
	return z.list(ctx, "", "/v2/_catalog?n=1000", "repositories")
}

func (z *zotAPI) Tags(ctx context.Context, repository string) ([]string, error) {
	return z.list(ctx, repository, "/v2/"+repository+"/tags/list?n=1000", "tags")
}

func (z *zotAPI) Manifest(ctx context.Context, repository, reference string) (*controller.RegistryManifest, error) {
	response, err := z.do(ctx, http.MethodGet, repository, "/v2/"+repository+"/manifests/"+reference,
		http.Header{"Accept": {manifestAccept}}, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusNotFound {
		return nil, controller.ErrRegistryNotFound
	}
	if response.StatusCode != http.StatusOK {
		return nil, statusError(response, "reading "+repository+":"+reference)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	return parseRegistryManifest(raw, response.Header.Get("Content-Type"), reference)
}

// parseRegistryManifest reads what the pruner needs out of a manifest's bytes.
//
// The digest is computed rather than taken from the registry's header: it is
// what a tag is judged by, and the bytes are what it is a digest of. A
// manifest read by digest that does not hash to that digest is refused — a
// pass must not judge a repository on content it cannot vouch for.
func parseRegistryManifest(raw []byte, contentType, reference string) (*controller.RegistryManifest, error) {
	sum := sha256.Sum256(raw)
	digest := "sha256:" + hex.EncodeToString(sum[:])
	if strings.HasPrefix(reference, "sha256:") && reference != digest {
		return nil, fmt.Errorf("the manifest served for %s hashes to %s", reference, digest)
	}
	var body struct {
		MediaType string `json:"mediaType"`
		Manifests []struct {
			Digest string `json:"digest"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("the manifest for %s is not JSON: %w", reference, err)
	}
	mediaType, _, _ := strings.Cut(contentType, ";")
	mediaType = strings.TrimSpace(mediaType)
	if mediaType == "" || mediaType == "application/json" {
		mediaType = body.MediaType
	}
	manifest := &controller.RegistryManifest{Digest: digest, MediaType: mediaType, Raw: raw}
	if mediaType == mediaTypeOCIIndex || mediaType == mediaTypeDockerList {
		for _, child := range body.Manifests {
			manifest.Children = append(manifest.Children, child.Digest)
		}
	}
	return manifest, nil
}

func (z *zotAPI) Tag(ctx context.Context, repository, tag string, manifest *controller.RegistryManifest) error {
	response, err := z.do(ctx, http.MethodPut, repository, "/v2/"+repository+"/manifests/"+tag,
		http.Header{"Content-Type": {manifest.MediaType}}, manifest.Raw)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusCreated && response.StatusCode != http.StatusOK {
		return statusError(response, "tagging "+repository+":"+tag)
	}
	return nil
}

func (z *zotAPI) Untag(ctx context.Context, repository, tag string) error {
	response, err := z.do(ctx, http.MethodDelete, repository, "/v2/"+repository+"/manifests/"+tag, nil, nil)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	switch response.StatusCode {
	case http.StatusAccepted, http.StatusOK, http.StatusNotFound:
		return nil
	default:
		return statusError(response, "removing "+repository+":"+tag)
	}
}
