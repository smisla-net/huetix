// Command huetix-password hashes the first owner's Docker secret.
// Both input and output are private pipes/files. Never log either value.
package main

import (
	"bytes"
	"io"
	"os"

	"golang.org/x/crypto/bcrypt"
)

func main() {
	p, err := io.ReadAll(io.LimitReader(os.Stdin, 73))
	if err != nil || len(p) < 16 || len(p) > 72 || bytes.ContainsAny(p, "\x00\r\n") {
		os.Exit(1)
	}
	hash, err := bcrypt.GenerateFromPassword(p, 12)
	if err != nil {
		os.Exit(1)
	}
	if _, err := os.Stdout.Write(hash); err != nil {
		os.Exit(1)
	}
}
