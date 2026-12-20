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

package registryclient

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Bermos/Kitchen/internal/controller"
	"github.com/Bermos/Kitchen/internal/registrytoken"
)

const testService = "registry.example.test"

// verifiedAccess checks a bearer token the way zot does — signature, audience
// — and answers what it grants.
func verifiedAccess(t *testing.T, key *rsa.PrivateKey, header string) []registrytoken.ResourceAccess {
	t.Helper()
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok {
		t.Fatalf("no bearer token: %q", header)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %q", token)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], signature); err != nil {
		t.Fatalf("the token is not signed by the registry's key: %v", err)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims struct {
		Audience string                         `json:"aud"`
		Access   []registrytoken.ResourceAccess `json:"access"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Audience != testService {
		t.Fatalf("audience %q, want %q", claims.Audience, testService)
	}
	return claims.Access
}

func digestOf(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// fakeZot answers the distribution API the way zot does, checking every
// request's token as zot would, and records every write.
type fakeZot struct {
	t            *testing.T
	key          *rsa.PrivateKey
	image, index []byte

	mu     sync.Mutex
	writes []string
}

func (z *fakeZot) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	access := verifiedAccess(z.t, z.key, r.Header.Get("Authorization"))
	if len(access) != 1 {
		z.t.Errorf("%s %s: %d access entries, want 1", r.Method, r.URL.Path, len(access))
	}
	switch {
	case r.URL.Path == "/v2/_catalog":
		// zot answers the catalog only to a token whose access names the
		// empty repository, and scopes it to the repositories named.
		if access[0].Name != "" || !slices.Equal(access[0].Actions, []string{"pull"}) {
			z.t.Errorf("catalog token grants %+v", access)
		}
		if r.URL.Query().Get("last") == "" {
			w.Header().Set("Link", `</v2/_catalog?last=b&n=1000>; rel="next"`)
			_, _ = io.WriteString(w, `{"repositories":["a","b"]}`)
			return
		}
		_, _ = io.WriteString(w, `{"repositories":["c/d"]}`)
	case r.URL.Path == "/v2/c/d/tags/list":
		if access[0].Name != "c/d" || !slices.Contains(access[0].Actions, "delete") {
			z.t.Errorf("repository token grants %+v", access)
		}
		_, _ = io.WriteString(w, `{"name":"c/d","tags":null}`)
	case r.URL.Path == "/v2/gone/tags/list":
		http.Error(w, `{"errors":[{"code":"NAME_UNKNOWN"}]}`, http.StatusNotFound)
	case r.URL.Path == "/v2/a/manifests/v1" && r.Method == http.MethodGet:
		if !strings.Contains(r.Header.Get("Accept"), "application/vnd.oci.image.index.v1+json") {
			z.t.Errorf("Accept %q names no index type", r.Header.Get("Accept"))
		}
		w.Header().Set("Content-Type", "application/vnd.oci.image.index.v1+json")
		_, _ = w.Write(z.index)
	case r.URL.Path == "/v2/a/manifests/"+digestOf(z.image) && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		_, _ = w.Write(z.image)
	case r.URL.Path == "/v2/a/manifests/sha256:"+strings.Repeat("0", 64):
		// A registry serving the wrong bytes for a digest.
		_, _ = w.Write(z.image)
	case r.Method == http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		z.mu.Lock()
		z.writes = append(z.writes, "PUT "+r.URL.Path+" "+r.Header.Get("Content-Type")+" "+digestOf(body))
		z.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	case r.Method == http.MethodDelete:
		z.mu.Lock()
		z.writes = append(z.writes, "DELETE "+r.URL.Path)
		z.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/already-gone") {
			http.Error(w, "", http.StatusNotFound)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/forbidden") {
			http.Error(w, "denied", http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	default:
		http.Error(w, "", http.StatusNotFound)
	}
}

func TestClient(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	image := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}`)
	index := []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"digest":"` +
		digestOf(image) + `"}]}`)

	zot := &fakeZot{t: t, key: key, image: image, index: index}
	server := httptest.NewServer(zot)
	defer server.Close()

	api := New(controller.RegistryEndpoint{Host: testService, URL: server.URL}, key, server.Client())
	ctx := context.Background()

	repositories, err := api.Catalog(ctx)
	if err != nil || !slices.Equal(repositories, []string{"a", "b", "c/d"}) {
		t.Errorf("catalog = %v, %v; want both pages", repositories, err)
	}
	if tags, err := api.Tags(ctx, "c/d"); err != nil || len(tags) != 0 {
		t.Errorf("tags = %v, %v", tags, err)
	}
	if tags, err := api.Tags(ctx, "gone"); err != nil || len(tags) != 0 {
		t.Errorf("a repository that is gone has no tags: %v, %v", tags, err)
	}

	manifest, err := api.Manifest(ctx, "a", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Digest != digestOf(index) || !slices.Equal(manifest.Children, []string{digestOf(image)}) {
		t.Errorf("index read as %+v", manifest)
	}
	child, err := api.Manifest(ctx, "a", digestOf(image))
	if err != nil || len(child.Children) != 0 {
		t.Errorf("image read as %+v, %v", child, err)
	}
	if _, err := api.Manifest(ctx, "a", "nope"); !errors.Is(err, controller.ErrRegistryNotFound) {
		t.Errorf("a missing manifest is %v, want ErrRegistryNotFound", err)
	}
	if _, err := api.Manifest(ctx, "a", "sha256:"+strings.Repeat("0", 64)); err == nil ||
		errors.Is(err, controller.ErrRegistryNotFound) {
		t.Errorf("bytes that do not hash to the digest asked for were accepted: %v", err)
	}

	// Tagging puts back exactly the bytes that were read, under their type.
	if err := api.Tag(ctx, "a", "kitchen-keep-x", manifest); err != nil {
		t.Fatal(err)
	}
	if err := api.Untag(ctx, "a", "old"); err != nil {
		t.Errorf("untag: %v", err)
	}
	if err := api.Untag(ctx, "a", "already-gone"); err != nil {
		t.Errorf("a tag already gone is not an error: %v", err)
	}
	if err := api.Untag(ctx, "a", "forbidden"); err == nil {
		t.Error("a refused delete was not reported")
	}
	want := []string{
		"PUT /v2/a/manifests/kitchen-keep-x application/vnd.oci.image.index.v1+json " + digestOf(index),
		"DELETE /v2/a/manifests/old",
		"DELETE /v2/a/manifests/already-gone",
		"DELETE /v2/a/manifests/forbidden",
	}
	if !slices.Equal(zot.writes, want) {
		t.Errorf("writes = %v\nwant %v", zot.writes, want)
	}
}

func TestNextPage(t *testing.T) {
	for in, want := range map[string]string{
		"": "",
		`</v2/_catalog?last=b&n=100>; rel="next"`:                 "/v2/_catalog?last=b&n=100",
		`<http://zot:5000/v2/a/tags/list?last=x&n=1>; rel="next"`: "/v2/a/tags/list?last=x&n=1",
		`</v2/_catalog?last=b>; rel="prev"`:                       "",
		`garbage`:                                                 "",
	} {
		if got := nextPage(in); got != want {
			t.Errorf("nextPage(%q) = %q, want %q", in, got, want)
		}
	}
}
