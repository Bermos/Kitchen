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

package registrykeeper

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// ociLayout is the file that makes a directory a repository, in zot's local
// storage as in any OCI image layout.
const ociLayout = "oci-layout"

// measure walks the registry's storage and answers how many bytes each
// repository's directory holds, largest first and at most limit of them, and
// how many repositories there are in all.
//
// It reads the disk rather than the registry's API on purpose. What fills a
// volume is not only what is tagged: manifests that lost their tag and wait
// for the collector, and uploads that never finished, take room too — and
// when the collector is failing they are exactly what is taking it. A walk
// sees all of it; a sum over the manifests the registry serves sees none.
//
// A repository nested in another (`shop` and `shop/worker`) is counted apart
// from it, a file hard-linked into one repository twice is counted once, and
// a file at the root — the reserve, zot's dedupe cache — belongs to none.
// Files that vanish during the walk are the collector at work, not an error.
func measure(root string, limit int) ([]RepositoryUsage, int, error) {
	repositories := map[string]bool{}
	sizes := map[string]int64{}
	seen := map[string]map[uint64]bool{}

	owner := func(dir string) string {
		for ; dir != "." && dir != "/" && dir != ""; dir = filepath.Dir(dir) {
			if repositories[dir] {
				return dir
			}
		}
		return ""
	}

	// A directory is visited before anything in it, so a repository is known
	// by the time its files are reached.
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return err
			}
			if entry != nil && entry.IsDir() && !errors.Is(err, fs.ErrNotExist) {
				return fs.SkipDir
			}
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil || rel == "." {
			return nil //nolint:nilerr // the root itself, or a path outside it
		}
		if entry.IsDir() {
			if _, statErr := os.Stat(filepath.Join(path, ociLayout)); statErr == nil {
				repositories[rel] = true
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		repository := owner(filepath.Dir(rel))
		if repository == "" {
			return nil
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return nil //nolint:nilerr // removed since it was listed
		}
		if ino, ok := inode(info); ok {
			if seen[repository] == nil {
				seen[repository] = map[uint64]bool{}
			}
			if seen[repository][ino] {
				return nil
			}
			seen[repository][ino] = true
		}
		sizes[repository] += info.Size()
		return nil
	})
	if err != nil {
		return nil, 0, err
	}

	usage := make([]RepositoryUsage, 0, len(sizes))
	for repository, size := range sizes {
		usage = append(usage, RepositoryUsage{Repository: filepath.ToSlash(repository), Bytes: size})
	}
	sort.Slice(usage, func(i, j int) bool {
		if usage[i].Bytes != usage[j].Bytes {
			return usage[i].Bytes > usage[j].Bytes
		}
		return usage[i].Repository < usage[j].Repository
	})
	count := len(usage)
	if len(usage) > limit {
		usage = usage[:limit]
	}
	return usage, count, nil
}
