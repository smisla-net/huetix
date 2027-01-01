package tonmemo

import (
	"regexp"
	"strings"
	"testing"
)

func TestNewAndSavedMemo(t *testing.T) {
	short := regexp.MustCompile(`^[1-9][0-9]{7}$`)
	for range 64 {
		m, err := New()
		if err != nil || !short.MatchString(m) || !Valid(m) {
			t.Fatalf("unexpected new comment %q: %v", m, err)
		}
	}
	legacy := "HX-" + strings.Repeat("ab", 16)
	for _, m := range []string{"10000000", "99999999"} {
		if !Valid(m) {
			t.Errorf("rejected %q", m)
		}
	}
	for _, m := range []string{"", "01234567", "1234567", "123456789", "1234567a", " 12345678", "12345678\n", "１２３４５６７８", legacy, legacy + " ", strings.ToUpper(legacy)} {
		if Valid(m) {
			t.Errorf("accepted %q", m)
		}
	}
}
