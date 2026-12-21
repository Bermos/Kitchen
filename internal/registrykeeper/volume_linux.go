//go:build linux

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
	"math/rand/v2"
	"os"
	"syscall"
)

// usage is statfs: the blocks available to an unprivileged writer, which is
// what zot is, rather than the blocks free, which counts the ones a filesystem
// keeps back for root.
func usage(dir string) (int64, int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, 0, err
	}
	blockSize := int64(stat.Bsize) //nolint:unconvert // int32 on some architectures
	return int64(stat.Bavail) * blockSize, int64(stat.Blocks) * blockSize, nil
}

// allocate sets the reserve's blocks aside. fallocate does it without writing
// anything, on every filesystem a volume is normally formatted with; where it
// is not supported the file is written instead — with bytes that do not
// compress, because a filesystem that compresses would store a gigabyte of
// zeros in a few blocks and the reserve would hold nothing back.
func allocate(file *os.File, size int64) error {
	err := syscall.Fallocate(int(file.Fd()), 0, 0, size)
	if err == nil || !(errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.ENOSYS)) {
		return err
	}
	block := make([]byte, 1<<20)
	source := rand.NewChaCha8([32]byte{'k', 'i', 't', 'c', 'h', 'e', 'n'})
	_, _ = source.Read(block)
	for written := int64(0); written < size; {
		chunk := block
		if remaining := size - written; remaining < int64(len(chunk)) {
			chunk = chunk[:remaining]
		}
		n, err := file.Write(chunk)
		written += int64(n)
		if err != nil {
			return err
		}
	}
	return nil
}

// inode identifies a file across its hard links, so that a layer zot has
// deduplicated into one repository twice is counted once there.
func inode(info fs.FileInfo) (uint64, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return stat.Ino, true
}
