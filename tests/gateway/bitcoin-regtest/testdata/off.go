//go:build ignore

package main

import (
	"time"

	"github.com/smisla-net/huetix/backend/gateway/orderhttp"
)

func selectReader(*orderhttp.Config, time.Time, *string) string { return "off" }
