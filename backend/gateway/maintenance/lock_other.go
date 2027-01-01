//go:build !linux

package maintenance

import "os"

func (Store) Lock(func() error) error      { return ErrConflict }
func openRegular(string) (*os.File, error) { return nil, ErrConflict }

func trustedResult(os.FileInfo) bool { return false }
