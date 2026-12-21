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

// Command registry-fill-check drives hack/check-registry-recovers-from-a-full-volume.sh:
// it pushes images at the chart's registry until it is told to stop or the
// registry refuses, removes their tags, and fills whatever room is left on a
// volume to the last byte. It mints its own tokens with the chart's signing
// key, as the operator's prune pass does.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"syscall"
	"time"

	"github.com/Bermos/Kitchen/internal/controller"
	"github.com/Bermos/Kitchen/internal/registryclient"
	"github.com/Bermos/Kitchen/internal/registrytoken"
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: registry-fill-check push|untag|pad [flags]")
	}
	command, args := os.Args[1], os.Args[2:]
	flags := flag.NewFlagSet(command, flag.ExitOnError)
	base := flags.String("registry", "", "the registry's base URL")
	service := flags.String("service", "", "the token service name zot expects as the audience")
	keyPath := flags.String("key", "", "the chart's token signing key, PEM")
	repository := flags.String("repository", "fill/images", "the repository to push to")
	images := flags.Int("images", 1, "how many images to push")
	layer := flags.Int("layer", 1<<20, "each image's one layer, in bytes")
	prefix := flags.String("tag", "fill", "tags are <tag>-<n>")
	path := flags.String("path", "", "pad: the file to write until the volume is full")
	untilRefused := flags.Bool("until-refused", false, "push: keep pushing until the registry refuses one, "+
		"and count that as done rather than as a failure")
	_ = flags.Parse(args)

	var err error
	switch command {
	case "push":
		var pushed int
		pushed, err = push(*base, *service, *keyPath, *repository, *prefix, *images, *layer)
		fmt.Printf("pushed %d images to %s\n", pushed, *repository)
		if err != nil && *untilRefused && pushed > 0 {
			fmt.Printf("the registry refused the next one, as it should on a full volume: %v\n", err)
			err = nil
		}
	case "untag":
		err = untag(*base, *service, *keyPath, *repository)
	case "pad":
		err = pad(*path)
	default:
		err = fmt.Errorf("unknown command %q", command)
	}
	if err != nil {
		fmt.Printf("::error::%v\n", err)
		os.Exit(1)
	}
}

func token(service, keyPath, repository string) (string, error) {
	pem, err := os.ReadFile(keyPath)
	if err != nil {
		return "", err
	}
	key, err := registrytoken.ParseKey(pem)
	if err != nil {
		return "", err
	}
	return registrytoken.Mint(key, service, "registry-fill-check",
		[]registrytoken.ResourceAccess{registrytoken.RepositoryAccess(repository)}, time.Hour)
}

// push pushes images of one random layer each, and stops at the first the
// registry refuses.
func push(base, service, keyPath, repository, prefix string, images, layerSize int) (int, error) {
	bearer, err := token(service, keyPath, repository)
	if err != nil {
		return 0, err
	}
	for i := 0; i < images; i++ {
		layer := make([]byte, layerSize)
		_, _ = rand.Read(layer) // random, so nothing deduplicates it away
		config := []byte(fmt.Sprintf(
			`{"architecture":"amd64","os":"linux","rootfs":{"type":"layers","diff_ids":["%s"]}}`, digest(layer)))
		for _, blob := range [][]byte{layer, config} {
			if err := uploadBlob(base, bearer, repository, blob); err != nil {
				return i, fmt.Errorf("image %d: %w", i, err)
			}
		}
		manifest, _ := json.Marshal(map[string]any{
			"schemaVersion": 2,
			"mediaType":     "application/vnd.oci.image.manifest.v1+json",
			"config":        descriptor("application/vnd.oci.image.config.v1+json", config),
			"layers":        []any{descriptor("application/vnd.oci.image.layer.v1.tar", layer)},
		})
		target := fmt.Sprintf("%s/v2/%s/manifests/%s-%d", base, repository, prefix, i)
		const manifestType = "application/vnd.oci.image.manifest.v1+json"
		_, err := do(http.MethodPut, target, bearer, manifestType, manifest, http.StatusCreated)
		if err != nil {
			return i, fmt.Errorf("image %d's manifest: %w", i, err)
		}
	}
	return images, nil
}

func uploadBlob(base, bearer, repository string, blob []byte) error {
	start := fmt.Sprintf("%s/v2/%s/blobs/uploads/", base, repository)
	response, err := do(http.MethodPost, start, bearer, "", nil, http.StatusAccepted)
	if err != nil {
		return err
	}
	location, err := url.Parse(response.Header.Get("Location"))
	if err != nil {
		return err
	}
	baseURL, _ := url.Parse(base)
	target := baseURL.ResolveReference(location)
	query := target.Query()
	query.Set("digest", digest(blob))
	target.RawQuery = query.Encode()
	_, err = do(http.MethodPut, target.String(), bearer, "application/octet-stream", blob, http.StatusCreated)
	return err
}

func do(method, target, bearer, contentType string, body []byte, want int) (*http.Response, error) {
	request, err := http.NewRequest(method, target, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close() //nolint:errcheck
	text, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	if response.StatusCode != want {
		return nil, fmt.Errorf("%s %s answered %s: %s", method, target, response.Status, text)
	}
	return response, nil
}

func descriptor(mediaType string, blob []byte) map[string]any {
	return map[string]any{"mediaType": mediaType, "digest": digest(blob), "size": len(blob)}
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// untag removes every tag in the repository, which is what the operator's
// prune pass does to an image nothing needs.
func untag(base, service, keyPath, repository string) error {
	pem, err := os.ReadFile(keyPath)
	if err != nil {
		return err
	}
	key, err := registrytoken.ParseKey(pem)
	if err != nil {
		return err
	}
	api := registryclient.New(controller.RegistryEndpoint{Host: service, URL: base}, key, nil)
	ctx := context.Background()
	tags, err := api.Tags(ctx, repository)
	if err != nil {
		return err
	}
	for _, tag := range tags {
		if err := api.Untag(ctx, repository, tag); err != nil {
			return err
		}
	}
	fmt.Printf("removed %d tags from %s\n", len(tags), repository)
	return nil
}

// pad writes path until the filesystem has no room left, which is the state
// the issue is about: zero bytes free, not merely few.
func pad(path string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer file.Close() //nolint:errcheck
	block := make([]byte, 64<<10)
	written := 0
	for size := len(block); size > 0; {
		n, err := file.Write(block[:size])
		written += n
		if errors.Is(err, syscall.ENOSPC) {
			size /= 2 // the last few blocks, down to the last byte
			continue
		}
		if err != nil {
			return err
		}
	}
	fmt.Printf("wrote %d bytes to %s; the volume is full\n", written, path)
	return nil
}
