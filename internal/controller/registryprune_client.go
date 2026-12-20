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

package controller

import (
	"context"
	"errors"
	"fmt"
)

// The registry pruner's view of the registry: five operations of the
// distribution API and nothing else. The implementation is
// internal/registryclient, which needs the token signer — and the signer's
// package already imports this one, so the client is handed in rather than
// built here.

// RegistryManifest is one manifest as the registry serves it.
type RegistryManifest struct {
	// Digest is the manifest's own digest, `sha256:<hex>`.
	Digest string
	// MediaType is what the registry served it as, and what it is put back
	// as when it is tagged to be kept.
	MediaType string
	// Raw is the manifest's bytes, exactly as served: tagging it again must
	// produce the same digest.
	Raw []byte
	// Children are the manifests an index lists. Empty for an image.
	Children []string
}

// RegistryAPI is what the pruner asks of the registry. It is an interface for
// the reason CacheProbe is one: the pruner's decisions are tested against a
// registry that is a map.
type RegistryAPI interface {
	// Catalog lists every repository.
	Catalog(ctx context.Context) ([]string, error)
	// Tags lists one repository's tags. A repository that does not exist has
	// none.
	Tags(ctx context.Context, repository string) ([]string, error)
	// Manifest reads a manifest by tag or by digest. One that is not there is
	// ErrRegistryNotFound.
	Manifest(ctx context.Context, repository, reference string) (*RegistryManifest, error)
	// Tag puts a manifest the registry already holds under one more tag.
	Tag(ctx context.Context, repository, tag string, manifest *RegistryManifest) error
	// Untag removes one tag. The manifest stays readable by digest until the
	// registry's own collector finds nothing tags it; a tag already gone is
	// not an error.
	Untag(ctx context.Context, repository, tag string) error
}

// RegistryEndpoint is where the bundled registry is, for the pass.
type RegistryEndpoint struct {
	// Host is the registry's published host: its token `service`, which a
	// token's audience must name.
	Host string
	// URL is its Service inside the platform namespace. The pass does not go
	// through the Gateway, so a registry whose public route is broken can
	// still be pruned.
	URL string
}

// RegistryAPIFactory reaches the bundled registry.
type RegistryAPIFactory func(ctx context.Context, endpoint RegistryEndpoint) (RegistryAPI, error)

// ErrRegistryNotFound is the registry's 404 for a manifest.
var ErrRegistryNotFound = errors.New("not found in the registry")

// endpoint is the registry's address as the pass reaches it.
func (r platformRegistry) endpoint() RegistryEndpoint {
	return RegistryEndpoint{
		Host: r.Host,
		URL:  fmt.Sprintf("http://%s.%s.svc:%d", r.Service, PlatformNamespace, r.Port),
	}
}
