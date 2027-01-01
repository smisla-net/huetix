// Package tonmemo defines the public payment comment shared by both TON rails.
package tonmemo

import (
	"crypto/rand"
	"math/big"
	"regexp"
	"strconv"
)

// Keep the first digit nonzero so entering the number never loses padding.
// The unique order index, not randomness, prevents reuse.
func New() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(90_000_000))
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(10_000_000+n.Int64(), 10), nil
}

var pattern = regexp.MustCompile(`^[1-9][0-9]{7}$`)

// Valid accepts exactly eight ASCII digits with a nonzero first digit.
func Valid(memo string) bool { return pattern.MatchString(memo) }
