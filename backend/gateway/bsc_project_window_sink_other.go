//go:build !linux

package gateway

import "io"

// The observer is unavailable without an independently nonblocking log sink.
func OpenBSCProjectWindowSink(*BSCProjectWindow) io.WriteCloser { return nil }
