//go:build !linux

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
)

// The keeper runs in a Linux container and nowhere else; these exist so the
// package builds on a developer's machine.

var errUnsupported = errors.New("the registry keeper runs on Linux only")

func usage(string) (int64, int64, error) { return 0, 0, errUnsupported }

func allocate(*os.File, int64) error { return errUnsupported }

func inode(fs.FileInfo) (uint64, bool) { return 0, false }
