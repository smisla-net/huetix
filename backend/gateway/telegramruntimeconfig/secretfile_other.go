//go:build !linux

package telegramruntimeconfig

// Platforms without the Linux file checks can build Huetix with Telegram OFF.
// Enabling this credential loader on such platforms fails closed.
func readPrivate(_ string, _ int) ([]byte, fileID, bool) { return nil, fileID{}, false }
