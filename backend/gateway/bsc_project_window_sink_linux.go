package gateway

import (
	"io"

	"golang.org/x/sys/unix"
)

type bscProjectWindowSink int

// OpenBSCProjectWindowSink uses a separate nonblocking description of the
// existing stderr pipe. It never changes the legacy logger's descriptor.
func OpenBSCProjectWindowSink(window *BSCProjectWindow) io.WriteCloser {
	if window == nil {
		return nil
	}
	fd, err := unix.Open("/proc/self/fd/2", unix.O_WRONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	var info unix.Stat_t
	if unix.Fstat(fd, &info) != nil || info.Mode&unix.S_IFMT != unix.S_IFIFO {
		_ = unix.Close(fd)
		return nil
	}
	return bscProjectWindowSink(fd)
}

func (s bscProjectWindowSink) Write(p []byte) (int, error) {
	// One write below PIPE_BUF avoids fragments; EAGAIN drops the window.
	if len(p) > 4096 {
		return 0, unix.EINVAL
	}
	return unix.Write(int(s), p)
}

func (s bscProjectWindowSink) Close() error { return unix.Close(int(s)) }
