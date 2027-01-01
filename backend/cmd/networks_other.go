//go:build !linux

package cmd

import "os"

const configuredNetworksSupported = false

func configuredNetworkOwner(os.FileInfo, uint32) bool { return false }
