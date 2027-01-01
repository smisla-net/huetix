//go:build linux

package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

func pinnedPeerSocket(path string, port uint16) bool {
	physical, err := filepath.EvalSymlinks(path)
	info, e := os.Lstat(path)
	if err != nil || e != nil || physical != path || !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return false
	}
	sock, e := os.Lstat(filepath.Join(path, fmt.Sprintf(".s.PGSQL.%d", port)))
	return e == nil && sock.Mode()&os.ModeSocket != 0
}
func privatePeerPathOwner(i os.FileInfo) bool {
	s, ok := i.Sys().(*syscall.Stat_t)
	return ok && s.Uid == uint32(os.Geteuid()) && s.Uid != 0
}

func openPrivatePeerRoot(path string) (*os.Root, string, error) {
	return openPrivatePeerRootMode(path, 0700)
}

func openPrivatePeerRootMode(path string, mode os.FileMode) (*os.Root, string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, "", errLocalPeerConfig
	}
	parent := filepath.Dir(path)
	physical, err := filepath.EvalSymlinks(parent)
	info, statErr := os.Lstat(parent)
	if err != nil || physical != parent || statErr != nil || !info.IsDir() || info.Mode().Perm() != mode || !privatePeerPathOwner(info) {
		return nil, "", errLocalPeerConfig
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return nil, "", errLocalPeerConfig
	}
	inside, err := root.Stat(".")
	if err != nil || !os.SameFile(info, inside) {
		_ = root.Close()
		return nil, "", errLocalPeerConfig
	}
	return root, filepath.Base(path), nil
}

func readPrivatePeerFile(path string, limit int64) ([]byte, error) {
	root, name, err := openPrivatePeerRoot(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	before, err := root.Lstat(name)
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm() != 0600 || !privatePeerPathOwner(before) || before.Size() < 1 || before.Size() > limit {
		return nil, errLocalPeerConfig
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errLocalPeerConfig
	}
	defer f.Close()
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) || after.Mode().Perm() != 0600 || !privatePeerPathOwner(after) {
		return nil, errLocalPeerConfig
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(raw) == 0 || int64(len(raw)) > limit {
		return nil, errLocalPeerConfig
	}
	return raw, nil
}
