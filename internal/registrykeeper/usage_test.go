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
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestRepositoriesAreMeasuredOnDiskLargestFirst(t *testing.T) {
	root := t.TempDir()
	file := func(path string, size int) {
		t.Helper()
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	repository := func(name string) {
		file(filepath.Join(name, ociLayout), 30)
		file(filepath.Join(name, "index.json"), 70)
	}

	repository("shop")
	file("shop/blobs/sha256/aaaa", 1000)
	// An upload that never finished takes room too.
	file("shop/.uploads/0b1c", 500)
	// A repository nested in another is its own.
	repository("shop/worker")
	file("shop/worker/blobs/sha256/bbbb", 3000)
	repository("blog")
	file("blog/blobs/sha256/cccc", 200)
	// The root's own files — the reserve, the dedupe cache — are nobody's,
	// and neither is a directory that is not a repository.
	file(ReserveFile, 1<<20)
	file("cache.db", 4096)
	file("lost+found/x", 999)

	got, count, err := measure(root, 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []RepositoryUsage{{Repository: "shop/worker", Bytes: 3100}, {Repository: "shop", Bytes: 1600}}
	if !reflect.DeepEqual(got, want) || count != 3 {
		t.Fatalf("got %+v of %d, want %+v of 3", got, count, want)
	}
}

func TestALayerLinkedTwiceIntoOneRepositoryCountsOnce(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("inodes are read on Linux only")
	}
	root := t.TempDir()
	for _, dir := range []string{"shop/blobs/sha256", "blog/blobs/sha256"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"shop", "blog"} {
		if err := os.WriteFile(filepath.Join(root, name, ociLayout), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	layer := filepath.Join(root, "shop/blobs/sha256/aaaa")
	if err := os.WriteFile(layer, make([]byte, 1000), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, link := range []string{"shop/blobs/sha256/bbbb", "blog/blobs/sha256/aaaa"} {
		if err := os.Link(layer, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	got, _, err := measure(root, 10)
	if err != nil {
		t.Fatal(err)
	}
	// Deduplicated within shop, and shared with blog — which counts it too,
	// because removing blog alone would not free it.
	want := []RepositoryUsage{{Repository: "blog", Bytes: 1000}, {Repository: "shop", Bytes: 1000}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
