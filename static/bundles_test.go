package static

import (
	"embed"
	"errors"
	"io/fs"
	"testing"
)

func TestEmbeddedBundlesAreIsolated(t *testing.T) {
	for _, tc := range []struct {
		name, entry, other, sentinel string
		root                         embed.FS
		assets                       func() (fs.FS, error)
	}{
		{"owner", "owner-cookie.html", "buyer-checkout.html", "simple_owner", ownerBundle, OwnerAssets},
		{"buyer", "buyer-checkout.html", "owner-cookie.html", "simple_buyer", buyerBundle, BuyerAssets},
	} {
		t.Run(tc.name, func(t *testing.T) {
			directory := "simple-" + tc.name
			entries, err := fs.ReadDir(tc.root, "secure")
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if entry.Name() != directory && entry.Name() != tc.sentinel {
					t.Errorf("unexpected input captured by embed: %q", entry.Name())
				}
			}
			view, err := tc.assets()
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{tc.other, tc.sentinel, "secure", "../" + tc.other} {
				if _, err := fs.ReadFile(view, name); err == nil {
					t.Errorf("unexpected file accessible: %q", name)
				}
			}
			data, err := fs.ReadFile(view, tc.entry)
			if errors.Is(err, fs.ErrNotExist) {
				// A plain Go checkout can omit the compiled UI on either side.
				if _, err := fs.ReadDir(view, "."); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("missing bundle should not expose a directory: %v", err)
				}
				return
			}
			if err != nil || len(data) == 0 {
				t.Fatalf("compiled entry unavailable: %v", err)
			}
		})
	}
}
