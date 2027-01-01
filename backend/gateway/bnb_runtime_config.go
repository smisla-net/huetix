package gateway

import (
	"errors"
	"strings"

	"github.com/smisla-net/huetix/backend/gateway/bnbstore"
	"github.com/smisla-net/huetix/backend/gateway/database"
)

// BNBRuntimeConfig selects the explicitly different native BNB PostgreSQL
// shape. Keep Schema after migration even when new issuance is paused.
type BNBRuntimeConfig struct {
	ReserveRPS                     string
	CatchupRPS                     string
	Schema, Issuance, BuyerPreview bool
	SourceFile, PilotFile          string
	ReserveSourceFile              string
	ParallelCatchup                bool
}

func ParseBNBRuntime(usdcSchema bool, schema, issuance, sourceFile, pilotFile string) (BNBRuntimeConfig, error) {
	valid := func(v string) bool { return v == "" || v == "0" || v == "1" }
	if !valid(schema) || !valid(issuance) || (schema == "1" && !usdcSchema) ||
		(schema != "1" && (issuance == "1" || sourceFile != "" || pilotFile != "")) ||
		strings.TrimSpace(sourceFile) != sourceFile || strings.TrimSpace(pilotFile) != pilotFile {
		return BNBRuntimeConfig{}, errors.New("invalid simple M0 BSC native profile")
	}
	return BNBRuntimeConfig{Schema: schema == "1", Issuance: issuance == "1", SourceFile: sourceFile, PilotFile: pilotFile}, nil
}

// RuntimeMigrations keeps the frozen seven-step base and optional two USDC
// steps intact. The BNB gross-only profile is a separate append-only shape.
func RuntimeMigrations(usdc, bnb bool) []database.Step {
	if bnb && !usdc {
		return nil
	}
	m := USDCRuntimeMigrations(usdc)
	if !bnb {
		return m
	}
	return append(m, bnbstore.Migration(), bnbstore.SettlementMigration(), bnbstore.IssuanceMigration())
}
