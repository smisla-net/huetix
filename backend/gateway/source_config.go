package gateway

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/scanner"
)

const maxRPCFileSize = 8192

// RPCConfig carries server-side source credentials. The values are never
// projected into runtime status (including accidental fmt diagnostic output).
type RPCConfig struct {
	primary, reserve                           string
	primaryInvalid, reserveInvalid             bool
	primaryHistoryMaxAge, reserveHistoryMaxAge time.Duration
}

func (RPCConfig) String() string   { return "<BSC RPC configuration>" }
func (RPCConfig) GoString() string { return "<BSC RPC configuration>" }

// ReadRPCConfig preserves the legacy primary env-or-file contract. A reserve
// is only accepted from its own mounted file and never replaces a missing or
// misconfigured primary. A bad optional reserve must not disable a good primary.
func ReadRPCConfig(primaryURL, primaryFile, reserveFile string) (RPCConfig, error) {
	return ReadRPCConfigWithHistory(primaryURL, primaryFile, reserveFile, "", "")
}

// ReadPrimaryHTTPSRPCFile is the single-source installation profile. Validate
// with the real scanner parser, without its HTTP loopback exception or any I/O
// to the provider. Never return a rejected endpoint to the worker.
func ReadPrimaryHTTPSRPCFile(path string) (RPCConfig, error) {
	refused := errors.New("BSC HTTPS source configuration refused")
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != 0400 {
		return RPCConfig{primaryInvalid: true}, refused
	}
	cfg, err := ReadRPCConfig("", path, "")
	if err != nil || !strings.HasPrefix(cfg.primary, "https://") {
		return RPCConfig{primaryInvalid: true}, refused
	}
	client, err := scanner.NewHTTP(cfg.primary, 1000)
	if err != nil {
		return RPCConfig{primaryInvalid: true}, refused
	}
	client.Close()
	return cfg, nil
}

// ReadRPCConfigWithHistory parses the optional operator-known USDT history
// depth of each lane. Refuse a malformed bound rather than using that
// endpoint unbounded. Errors never echo a value or endpoint.
func ReadRPCConfigWithHistory(primaryURL, primaryFile, reserveFile, primaryAge, reserveAge string) (RPCConfig, error) {
	var cfg RPCConfig
	var primaryErr, reserveErr error
	switch {
	case primaryURL != "" && primaryFile != "":
		primaryErr = errors.New("configure only one BSC RPC URL source")
	case primaryFile == "":
		cfg.primary = strings.TrimSpace(primaryURL)
	default:
		cfg.primary, primaryErr = readRPCConfigFile(primaryFile)
		if primaryErr != nil {
			primaryErr = fmt.Errorf("primary BSC RPC: %w", primaryErr)
		}
	}
	if primaryErr == nil {
		cfg.primaryHistoryMaxAge, primaryErr = readRPCHistoryAge(primaryAge, cfg.primary != "")
		if primaryErr != nil {
			cfg.primary = ""
			primaryErr = fmt.Errorf("primary BSC RPC: %w", primaryErr)
		}
	}
	cfg.primaryInvalid = primaryErr != nil
	if reserveFile != "" {
		switch {
		case cfg.primary == "":
			reserveErr = errors.New("a reserve BSC RPC requires a primary configuration")
		default:
			cfg.reserve, reserveErr = readRPCConfigFile(reserveFile)
			if reserveErr != nil {
				reserveErr = fmt.Errorf("reserve BSC RPC: %w", reserveErr)
			} else if sameConfiguredRPC(cfg.primary, cfg.reserve) {
				cfg.reserve = ""
				reserveErr = errors.New("primary and reserve BSC RPC endpoints are identical")
			}
		}
	}
	if reserveErr == nil {
		cfg.reserveHistoryMaxAge, reserveErr = readRPCHistoryAge(reserveAge, cfg.reserve != "")
		if reserveErr != nil {
			cfg.reserve = ""
			reserveErr = fmt.Errorf("reserve BSC RPC: %w", reserveErr)
		}
	}
	cfg.reserveInvalid = reserveErr != nil
	return cfg, errors.Join(primaryErr, reserveErr)
}

func readRPCHistoryAge(value string, configured bool) (time.Duration, error) {
	if value == "" {
		return 0, nil
	}
	if !configured {
		return 0, errors.New("history age requires its own configured endpoint")
	}
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 || d%time.Second != 0 {
		return 0, errors.New("history age must be a positive whole-second duration")
	}
	return d, nil
}

// Reject textual aliases for the same connection (for example implicit HTTPS
// port vs :443). Distinct keys or hostnames do not prove independence; it is an
// operator deployment requirement, not something the parser can infer.
func sameConfiguredRPC(a, b string) bool {
	if a == b {
		return true
	}
	canonical := func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return ""
		}
		port := u.Port()
		if port == "" {
			port = "443"
			if u.Scheme == "http" {
				port = "80"
			}
		}
		path := u.EscapedPath()
		if path == "" {
			path = "/"
		}
		return strings.Join([]string{u.Scheme, strings.TrimSuffix(strings.ToLower(u.Hostname()), "."), port, path, u.Query().Encode()}, "\x00")
	}
	x := canonical(a)
	return x != "" && x == canonical(b)
}

// Do not propagate filesystem errors: even a path can identify a mounted
// secret. The regular-file precheck avoids waiting on pipes/devices.
func readRPCConfigFile(path string) (string, error) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		return "", errors.New("RPC configuration file is unavailable")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", errors.New("RPC configuration file is unavailable")
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return "", errors.New("RPC configuration file is unavailable")
	}
	value, err := io.ReadAll(io.LimitReader(f, maxRPCFileSize+1))
	endpoint := strings.TrimSpace(string(value))
	if err != nil || len(value) > maxRPCFileSize || endpoint == "" {
		return "", errors.New("RPC configuration file is invalid")
	}
	return endpoint, nil
}
