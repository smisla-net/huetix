//go:build linux

package gateway

import (
	"context"
	"os"

	"golang.org/x/sys/unix"
)

func runBSCCatchUpOperator(ctx context.Context, directory string, arm catchUpArmFunc) {
	if !catchUpDirectoryOK(directory) || arm == nil || ctx.Err() != nil {
		return
	}
	// Descriptor-relative operations on an owned 0700 directory. Reject
	// symlinks in ancestors as well as the leaf. Unsupported kernels fail closed.
	root, err := unix.Openat2(unix.AT_FDCWD, directory, &unix.OpenHow{
		Flags:   unix.O_DIRECTORY | unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	})
	if err != nil {
		return
	}
	defer unix.Close(root)
	var dir unix.Stat_t
	uid := uint32(os.Geteuid())
	if unix.Fstat(root, &dir) != nil || !catchUpPrivateDirectory(dir, uid) {
		return
	}
	var used unix.Stat_t
	if unix.Fstatat(root, catchUpUsedName, &used, unix.AT_SYMLINK_NOFOLLOW) != unix.ENOENT {
		return
	}
	trigger, ok := catchUpStatFIFO(root, catchUpArmName, uid)
	if !ok {
		return
	}
	output, ok := catchUpStatFIFO(root, catchUpReportName, uid)
	if !ok {
		return
	}
	// RDWR prevents a never-armed FIFO from spinning through EOF while
	// waiting for a short-lived operator writer. No bytes are sent on it.
	triggerFD, ok := catchUpOpenFIFO(root, catchUpArmName, unix.O_RDWR, trigger)
	if !ok {
		return
	}
	wait, stop := context.WithTimeout(ctx, catchUpOperatorDuration)
	triggered := catchUpWaitTrigger(wait, triggerFD)
	stop()
	_ = unix.Close(triggerFD)
	if !triggered || ctx.Err() != nil {
		return
	}
	// Open only if an operator has a reader. A missing/moved/full sink must
	// never block startup, scanner progress, or shutdown.
	outFD, ok := catchUpOpenFIFO(root, catchUpReportName, unix.O_WRONLY, output)
	if !ok {
		return
	}
	defer unix.Close(outFD)
	// Reserve the one attempt across restarts without replacing existing
	// files, inside the already pinned private directory. No secrets written.
	permit, err := unix.Openat(root, catchUpUsedName,
		unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return
	}
	_ = unix.Close(permit)
	if ctx.Err() != nil {
		return
	}
	report, ok := arm()
	if !ok || report == nil {
		return
	}
	select {
	case <-ctx.Done():
	case result, open := <-report:
		if open && ctx.Err() == nil {
			if wire := catchUpWire(result); len(wire) != 0 {
				// One nonblocking write, never retry or log a broken reader.
				_, _ = unix.Write(outFD, wire)
			}
		}
	}
}

func catchUpPrivateDirectory(st unix.Stat_t, uid uint32) bool {
	return st.Mode&unix.S_IFMT == unix.S_IFDIR && st.Mode&07777 == 0700 && st.Uid == uid
}

func catchUpFIFO(st unix.Stat_t, uid uint32) bool {
	return st.Mode&unix.S_IFMT == unix.S_IFIFO && st.Mode&07777 == 0600 && st.Uid == uid && st.Nlink == 1
}

func catchUpStatFIFO(root int, name string, uid uint32) (unix.Stat_t, bool) {
	var st unix.Stat_t
	err := unix.Fstatat(root, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	return st, err == nil && catchUpFIFO(st, uid)
}

func catchUpOpenFIFO(root int, name string, access int, original unix.Stat_t) (int, bool) {
	fd, err := unix.Openat(root, name, access|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, false
	}
	var after unix.Stat_t
	if unix.Fstat(fd, &after) != nil || !catchUpFIFO(after, original.Uid) ||
		after.Dev != original.Dev || after.Ino != original.Ino {
		_ = unix.Close(fd)
		return -1, false
	}
	return fd, true
}

func catchUpWaitTrigger(ctx context.Context, fd int) bool {
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for ctx.Err() == nil {
		fds[0].Revents = 0
		_, err := unix.Poll(fds, 250)
		if err == unix.EINTR {
			continue
		}
		if err != nil || fds[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			return false
		}
		if fds[0].Revents&unix.POLLIN == 0 {
			continue
		}
		var b [2]byte
		n, err := unix.Read(fd, b[:])
		if err == unix.EAGAIN || err == unix.EINTR {
			continue
		}
		return err == nil && n == 1 && b[0] == '1'
	}
	return false
}
