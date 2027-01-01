package telegramruntimeconfig

// CommandKey reads a separate private installation key for the interactive
// bot. It must not be a token or the key used for the project notifier.
func CommandKey(path string) ([]byte, error) {
	if !secretPath(path) {
		return nil, ErrConfig
	}
	b, _, ok := readPrivate(path, vaultKeyBytes)
	if !ok || len(b) != vaultKeyBytes || looksLikeTelegramCredential(b) {
		clear(b)
		return nil, ErrConfig
	}
	return b, nil
}
