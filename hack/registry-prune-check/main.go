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

// Command registry-prune-check drives the registry prune pass's client
// against a running zot, for hack/check-registry-accepts-docker-manifests.sh.
//
// The pass's decisions are unit-tested against a registry that is a map; what
// only a real zot can answer is whether the five requests it makes are
// accepted with the tokens it mints itself, on the configuration the chart
// renders: the catalog token's empty repository name, a manifest PUT under a
// new tag (`push`), and a DELETE by tag (`delete`) that removes the tag and
// leaves the manifest readable by digest. A pass whose writes zot refuses
// protects nothing, so this is checked rather than assumed.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"

	"github.com/Bermos/Kitchen/internal/controller"
	"github.com/Bermos/Kitchen/internal/registryclient"
	"github.com/Bermos/Kitchen/internal/registrytoken"
)

func main() {
	base := flag.String("registry", "", "the registry's base URL")
	service := flag.String("service", "", "the token service name zot expects as the audience")
	keyPath := flag.String("key", "", "the chart's token signing key, PEM")
	repository := flag.String("repository", "alpha/worker", "a repository holding the tag below")
	tag := flag.String("tag", "seed", "a tag to protect and unprotect")
	flag.Parse()

	pem, err := os.ReadFile(*keyPath)
	if err != nil {
		log.Fatal(err)
	}
	key, err := registrytoken.ParseKey(pem)
	if err != nil {
		log.Fatal(err)
	}
	api := registryclient.New(controller.RegistryEndpoint{Host: *service, URL: *base}, key, nil)
	ctx := context.Background()
	fail := func(format string, args ...any) {
		fmt.Printf("::error::"+format+"\n", args...)
		os.Exit(1)
	}

	repositories, err := api.Catalog(ctx)
	if err != nil || !slices.Contains(repositories, *repository) {
		fail("the prune pass's catalog token lists %v (%v), not %s", repositories, err, *repository)
	}
	manifest, err := api.Manifest(ctx, *repository, *tag)
	if err != nil {
		fail("the prune pass cannot read %s:%s: %v", *repository, *tag, err)
	}
	keep := "kitchen-keep-" + strings.TrimPrefix(manifest.Digest, "sha256:")
	if err := api.Tag(ctx, *repository, keep, manifest); err != nil {
		fail("zot refused the prune pass's protection tag: %v", err)
	}
	if again, err := api.Manifest(ctx, *repository, keep); err != nil || again.Digest != manifest.Digest {
		fail("the protection tag does not name the protected digest: %v", err)
	}
	if err := api.Untag(ctx, *repository, *tag); err != nil {
		fail("zot refused the prune pass's tag removal: %v", err)
	}
	tags, err := api.Tags(ctx, *repository)
	if err != nil || slices.Contains(tags, *tag) || !slices.Contains(tags, keep) {
		fail("after removing %s the tags are %v (%v)", *tag, tags, err)
	}
	if _, err := api.Manifest(ctx, *repository, manifest.Digest); err != nil {
		fail("removing a tag removed the manifest it named: %v", err)
	}
	if err := api.Untag(ctx, *repository, keep); err != nil {
		fail("zot refused removing the protection tag: %v", err)
	}
	fmt.Println("the prune pass's own tokens list, read, protect and untag on the chart's registry")
}
