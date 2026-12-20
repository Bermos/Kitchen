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

package registrytoken

import (
	"crypto/rsa"
	"time"
)

// Mint signs a token for the operator's own use, without the HTTP exchange.
//
// The token service exists for clients that hold a password: a build pod, a
// node's container runtime, somebody's `docker login`. The operator holds the
// signing key itself, so asking its own endpoint for a token would be a round
// trip through the Gateway to reach the process it started from — and would
// make the registry pruner depend on the public route being healthy, which is
// exactly the moment it is most likely needed.
//
// What it signs is what it is given: callers name the access they need and
// nothing is widened. service is the registry's `service` (its published
// host), which zot checks the token's audience against.
func Mint(key *rsa.PrivateKey, service, subject string, access []ResourceAccess, ttl time.Duration) (string, error) {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return sign(key, service, Grant{Subject: subject}, access, time.Now(), ttl)
}

// CatalogAccess is the access entry zot asks for before it lists every
// repository: the legacy `repository::pull`, a repository grant with an empty
// name. The token service never grants it — nothing a password reaches lists
// the catalog — so only Mint can produce it.
//
// It must travel in a token of its own. zot treats a token naming any real
// repository as scoped to those repositories, and lists only them.
func CatalogAccess() ResourceAccess {
	return ResourceAccess{Type: "repository", Name: "", Actions: []string{ActionPull}}
}

// RepositoryAccess is full access to one repository: reading it, tagging an
// image so the registry keeps it, and removing a tag.
func RepositoryAccess(repository string) ResourceAccess {
	return ResourceAccess{
		Type:    "repository",
		Name:    repository,
		Actions: []string{ActionPull, ActionPush, ActionDelete},
	}
}
