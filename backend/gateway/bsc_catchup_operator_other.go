//go:build !linux

package gateway

import "context"

// This operator capture requires Linux descriptor protections.
func runBSCCatchUpOperator(context.Context, string, catchUpArmFunc) {}
