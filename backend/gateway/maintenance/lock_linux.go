//go:build linux

package maintenance

import (
	"golang.org/x/sys/unix"
	"os"
	"syscall"
)

func (s Store) Lock(run func() error) error {
	dir, e := os.Open(s.Dir)
	if e != nil {
		return e
	}
	defer dir.Close()
	if e = unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); e != nil {
		return e
	}
	defer unix.Flock(int(dir.Fd()), unix.LOCK_UN)
	return run()
}
func openRegular(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
}

func trustedResult(fi os.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == 0 && st.Nlink == 1 && fi.Mode().Perm() == 0644
}
