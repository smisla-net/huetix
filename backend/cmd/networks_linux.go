package cmd

import (
	"os"
	"syscall"
)

const configuredNetworksSupported = true

func configuredNetworkOwner(info os.FileInfo, uid uint32) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uid
}
