// Package static provides the frontend bundles used by the gateway.
package static

import (
	"embed"
	"io/fs"
)

// Each pattern matches a generated bundle directory and its source-only
// sentinel. A checkout without UI builds still compiles because the sentinel
// matches. Only the generated directory is exposed to the caller.
//
//go:embed `secure/simple[\-_]owner`
var ownerBundle embed.FS

//go:embed `secure/simple[\-_]buyer`
var buyerBundle embed.FS

// OwnerAssets provides the cabinet filesystem. The owner mount checks that the
// compiled entry and assets are present before serving them.
func OwnerAssets() (fs.FS, error) {
	return fs.Sub(ownerBundle, "secure/simple-owner")
}

// BuyerAssets provides the checkout filesystem. The checkout loader verifies
// the bundle and decides whether the chosen profile allows a fallback.
func BuyerAssets() (fs.FS, error) {
	return fs.Sub(buyerBundle, "secure/simple-buyer")
}
