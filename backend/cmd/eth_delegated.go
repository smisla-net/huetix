package cmd

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/big"
	"os"
	"strings"

	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/ethnative"
	"github.com/smisla-net/huetix/backend/gateway/ethsource"
)

const (
	usdcPreviewDebtSchemaEnv = "HUETIX_M0_USDC_PREVIEW_DEBT_SCHEMA"
	ethDelegatedSchemaEnv    = "HUETIX_M0_ETH_DELEGATED_SCHEMA"
	ethDelegatedIssueEnv     = "HUETIX_M0_ETH_DELEGATED_ISSUANCE"
	ethDelegatedTraceEnv     = "HUETIX_M0_ETH_DELEGATED_TRACE_SOURCE_FILE"
	ethDelegatedRoutesEnv    = "HUETIX_M0_ETH_DELEGATED_ROUTES_FILE"
	maxDelegatedFileBytes    = 8 << 10
)

type gatewayEthereumSchema struct {
	tron, tokens, usdc, native, delegated, usdcPreviewDebt bool
}

func gatewayEthereumSchemaFromEnv() gatewayEthereumSchema {
	return gatewayEthereumSchema{
		tron: os.Getenv("HUETIX_M0_TRON_SCHEMA") == "1", tokens: os.Getenv("HUETIX_M0_ETH_SCHEMA") == "1",
		usdc: os.Getenv("HUETIX_M0_ETH_USDC_SCHEMA") == "1", native: os.Getenv("HUETIX_M0_ETH_NATIVE_SCHEMA") == "1",
		delegated:       os.Getenv(ethDelegatedSchemaEnv) == "1",
		usdcPreviewDebt: os.Getenv(usdcPreviewDebtSchemaEnv) == "1",
	}
}

func (s gatewayEthereumSchema) migrations(bscUSDC, bnb bool) []database.Step {
	steps := gateway.EthereumDelegatedRuntimeMigrations(bscUSDC, bnb, s.tron, s.tokens, s.usdc, s.native, s.delegated)
	if !s.usdcPreviewDebt {
		return steps
	}
	// Never install the same DDL at different history positions. Schema 17
	// selects storage only; delegated ETH and USDC preview remain separately OFF.
	if !bscUSDC || !s.delegated || len(steps) != 17 {
		return nil
	}
	return append(steps, gateway.USDCPreviewDebtMigration())
}

type delegatedConfigure func(string, *ethnative.DelegatedProofControl, map[string]string) error

// Schema and proof/discovery workers are distinct from new issuance consent.
// Keep the protected trace source configured when turning issuance OFF so
// historical delegated jobs can still finish. A source failure must not stop
// other rails or the settlement of proofs already persisted in PostgreSQL.
func configureGatewayDelegated(schema bool, getenv func(string) string, configure delegatedConfigure, warn func(string)) {
	if !schema {
		return
	}
	traceFile := getenv(ethDelegatedTraceEnv)
	if traceFile == "" {
		warn("optional delegated Ethereum proof source unset; queued proofs cannot advance")
	} else if st, err := os.Stat(traceFile); err != nil || !privateDelegatedFile(st) {
		traceFile = ""
		warn("optional delegated Ethereum proof source configuration refused; queued proofs cannot advance")
	}

	if issue := getenv(ethDelegatedIssueEnv); issue == "1" {
		if traceFile != "" {
			control, routes, err := readDelegatedRoutes(getenv(ethDelegatedRoutesEnv))
			if err == nil && configure(traceFile, control, routes) == nil {
				return
			}
		}
		warn("delegated Ethereum new issuance disabled: protected admission configuration unavailable")
	} else if issue != "" && issue != "0" {
		warn("delegated Ethereum new issuance disabled: invalid issuance setting")
	}

	// This is never a fallback for admitting new invoices. It retries
	// configuration with no active routes strictly to resume obligations.
	if configure(traceFile, nil, nil) == nil {
		return
	}
	if traceFile != "" {
		warn("optional delegated Ethereum proof source unavailable; queued proofs cannot advance")
		if configure("", nil, nil) == nil {
			return
		}
	}
	warn("optional delegated Ethereum recovery configuration unavailable")
}

type delegatedRoutesDisk struct {
	Control struct {
		AnchorHeight int64  `json:"anchor_height"`
		AnchorHash   string `json:"anchor_hash"`
		AnchorTime   int64  `json:"anchor_time"`
		TxID         string `json:"tx_id"`
		Recipient    string `json:"recipient"`
		PinnedCode   string `json:"pinned_code"`
		RawWei       string `json:"raw_wei"`
	} `json:"control"`
	Routes []struct {
		ProjectID    string `json:"project_id"`
		EnrollmentID string `json:"enrollment_id"`
	} `json:"routes"`
}

var errDelegatedRoutes = errors.New("protected delegated Ethereum admission configuration refused")

func privateDelegatedFile(fi os.FileInfo) bool {
	return fi != nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0077 == 0
}

func readDelegatedRoutes(path string) (*ethnative.DelegatedProofControl, map[string]string, error) {
	if st, err := os.Stat(path); err != nil || !privateDelegatedFile(st) {
		return nil, nil, errDelegatedRoutes
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, errDelegatedRoutes
	}
	defer file.Close()
	if st, err := file.Stat(); err != nil || !privateDelegatedFile(st) {
		return nil, nil, errDelegatedRoutes
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxDelegatedFileBytes+1))
	if err != nil || len(raw) > maxDelegatedFileBytes || !uniqueDelegatedConfigJSON(raw) {
		return nil, nil, errDelegatedRoutes
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var v delegatedRoutesDisk
	if dec.Decode(&v) != nil || len(v.Routes) == 0 || len(v.Routes) > 8 {
		return nil, nil, errDelegatedRoutes
	}
	c := v.Control
	if c.AnchorHeight <= 0 || c.AnchorHeight == math.MaxInt64 || c.AnchorTime <= 0 ||
		!delegatedConfigHex(c.AnchorHash, "0x", 32) || !delegatedConfigHex(c.TxID, "0x", 32) ||
		!delegatedConfigHex(c.Recipient, "0x", 20) || !delegatedConfigHex(c.PinnedCode, "0xef0100", 20) ||
		len(c.RawWei) < 1 || len(c.RawWei) > 78 {
		return nil, nil, errDelegatedRoutes
	}
	rawWei, valid := new(big.Int).SetString(c.RawWei, 10)
	if !valid || rawWei.Sign() <= 0 || rawWei.BitLen() > 256 || rawWei.String() != c.RawWei {
		return nil, nil, errDelegatedRoutes
	}

	routes := make(map[string]string, len(v.Routes))
	enrollments := make(map[string]bool, len(v.Routes))
	for _, r := range v.Routes {
		if !delegatedConfigHex(r.ProjectID, "prj_", 16) || !delegatedEnrollmentID(r.EnrollmentID) ||
			routes[r.ProjectID] != "" || enrollments[r.EnrollmentID] {
			return nil, nil, errDelegatedRoutes
		}
		routes[r.ProjectID] = r.EnrollmentID
		enrollments[r.EnrollmentID] = true
	}
	out := &ethnative.DelegatedProofControl{
		Anchor: ethsource.Header{Height: c.AnchorHeight, Hash: c.AnchorHash, Time: c.AnchorTime},
		TxID:   c.TxID, Recipient: c.Recipient, PinnedCode: c.PinnedCode, RawWei: c.RawWei,
	}
	return out, routes, nil
}

func delegatedConfigHex(s, prefix string, bytesLen int) bool {
	n := len(prefix)
	if len(s) != n+2*bytesLen || !strings.HasPrefix(s, prefix) || s != strings.ToLower(s) ||
		s[n:] == strings.Repeat("0", bytesLen*2) {
		return false
	}
	_, err := hex.DecodeString(s[n:])
	return err == nil
}

func delegatedEnrollmentID(s string) bool {
	if len(s) == 0 || len(s) > 96 {
		return false
	}
	for _, b := range s {
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-' || b == '_') {
			return false
		}
	}
	return true
}

// encoding/json's struct decode otherwise accepts duplicate or case-folded
// keys. This bounded operator input must have a single unambiguous meaning.
func uniqueDelegatedConfigJSON(raw []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var walk func(int) bool
	walk = func(depth int) bool {
		if depth > 6 {
			return false
		}
		v, err := dec.Token()
		if err != nil {
			return false
		}
		switch v {
		case json.Delim('{'):
			seen := map[string]bool{}
			for dec.More() {
				key, err := dec.Token()
				name, ok := key.(string)
				if err != nil || !ok || len(name) == 0 || len(name) > 64 || seen[name] {
					return false
				}
				for _, c := range name {
					if !(c >= 'a' && c <= 'z' || c == '_') {
						return false
					}
				}
				seen[name] = true
				if !walk(depth + 1) {
					return false
				}
			}
			end, err := dec.Token()
			return err == nil && end == json.Delim('}')
		case json.Delim('['):
			for dec.More() {
				if !walk(depth + 1) {
					return false
				}
			}
			end, err := dec.Token()
			return err == nil && end == json.Delim(']')
		default:
			_, isDelimiter := v.(json.Delim)
			return !isDelimiter
		}
	}
	if !walk(0) {
		return false
	}
	_, err := dec.Token()
	return err == io.EOF
}
