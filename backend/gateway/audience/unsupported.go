//go:build !linux

package audience

func lockReader(string) (func(), error) { return nil, errRefused }
