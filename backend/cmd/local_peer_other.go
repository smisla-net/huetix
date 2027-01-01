//go:build !linux

package cmd

func pinnedPeerSocket(string, uint16) bool { return false }

func readPrivatePeerFile(string, int64) ([]byte, error) { return nil, errLocalPeerConfig }
