package telegramruntimeconfig

import (
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// Pin the opened leaf before stat/read. No FIFO blocking, symlink following or
// path-bearing system exceptions. The configured parent directories are trusted;
// this is intentionally a protected file loader, not a chroot.
func readPrivate(path string, limit int) ([]byte, fileID, bool) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, fileID{}, false
	}
	var before unix.Stat_t
	if unix.Fstat(fd, &before) != nil || !private(before, limit) {
		_ = unix.Close(fd)
		return nil, fileID{}, false
	}
	f := os.NewFile(uintptr(fd), "project-telegram-secret")
	defer f.Close()
	raw := make([]byte, limit+1)
	n, err := io.ReadFull(f, raw)
	var after unix.Stat_t
	if (err != io.EOF && err != io.ErrUnexpectedEOF) ||
		unix.Fstat(fd, &after) != nil || !private(after, limit) ||
		before.Dev != after.Dev || before.Ino != after.Ino || before.Mode != after.Mode ||
		before.Size != after.Size || before.Mtim != after.Mtim || before.Ctim != after.Ctim ||
		int64(n) != before.Size || n > limit {
		clear(raw)
		return nil, fileID{}, false
	}
	return raw[:n], fileID{uint64(before.Dev), uint64(before.Ino)}, true
}

func private(st unix.Stat_t, limit int) bool {
	mode := st.Mode & 07777
	return st.Mode&unix.S_IFMT == unix.S_IFREG && (mode == 0400 || mode == 0600) &&
		st.Uid == uint32(os.Geteuid()) && st.Nlink == 1 &&
		st.Size > 0 && st.Size <= int64(limit)
}
