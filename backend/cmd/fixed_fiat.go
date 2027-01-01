package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/smisla-net/huetix/backend/gateway"
	"github.com/smisla-net/huetix/backend/gateway/database"
	"github.com/smisla-net/huetix/backend/gateway/fiatamount"
	"github.com/smisla-net/huetix/backend/gateway/orderstore"
)

const gatewayFixedFiatOffEnv = "HUETIX_M0_FIXED_FIAT_OFF_SCHEMA"

type gatewayProfile struct {
	steps        []database.Step
	fixedFiatOff bool
}

func gatewayProfileFromEnv(old gatewayEthereumSchema, bscUSDC, bnb bool) (gatewayProfile, error) {
	return resolveGatewayProfile(old, bscUSDC, bnb, os.Getenv(gatewayFixedFiatOffEnv))
}

// Both start and migrate use this exact profile. The new branch is install
// only: there is no configuration for fiat issuance, reads, or workers here.
func resolveGatewayProfile(old gatewayEthereumSchema, bscUSDC, bnb bool, fixedFiatOff string) (gatewayProfile, error) {
	steps := old.migrations(bscUSDC, bnb)
	switch fixedFiatOff {
	case "", "0":
		return gatewayProfile{steps: steps}, nil
	case "1":
		if !old.usdcPreviewDebt || len(steps) != 18 || steps[17] != gateway.USDCPreviewDebtMigration() {
			return gatewayProfile{}, errors.New("fixed fiat OFF requires the full stock USDC preview-debt migration profile")
		}
		return gatewayProfile{steps: append(steps, gateway.FixedFiatOffMigration()), fixedFiatOff: true}, nil
	default:
		return gatewayProfile{}, errors.New("invalid fixed fiat OFF schema selection")
	}
}

func (p gatewayProfile) checkRuntime(ctx context.Context, db *sql.DB) error {
	if err := database.CheckRuntime(ctx, db, p.steps); err != nil {
		return err
	}
	if p.fixedFiatOff {
		return gateway.CheckFixedFiatOffStorage(ctx, db)
	}
	return nil
}

const (
	gatewayReadDrainProfileSelection    = "read-drain"
	gatewayManualRUBProfileSelection    = "manual-rub"
	gatewayManualCommonProfileSelection = "manual-common"
	gatewayManualCommonIssuanceEnv      = "HUETIX_M0_FIXED_FIAT_MANUAL_COMMON_ISSUANCE"
	gatewayManualCommonOwnerPolicyEnv   = "HUETIX_M0_FIXED_FIAT_MANUAL_COMMON_OWNER_POLICY_READ"
	gatewayProjectInvoiceHookEnv        = "HUETIX_M0_PROJECT_INVOICE_CREATED_HOOK"

	gatewayFixedFiatRuntimeProfileEnv = "HUETIX_M0_FIXED_FIAT_RUNTIME_PROFILE"
	gatewayManualRUBIssuanceEnv       = "HUETIX_M0_FIXED_FIAT_MANUAL_ISSUANCE"
	gatewayManualRUBPolicyFileEnv     = "HUETIX_M0_FIXED_FIAT_MANUAL_POLICY_FILE"
	maxGatewayManualRUBPolicyBytes    = 4096
	// Measured on isolated PG18.6 databases with numeric TON comments.
	// Only these compiled pins qualify the corresponding catalog.
	gatewayReadDrainCatalogSHA = "90c5c459129d76a236a10b134b5447da99810f10f0a9c948c5ec2cae56f45af9"
	gatewayManualRUBCatalogSHA = "f98c35c8ff5606770dc857cf025b84c771a30c961eee8967f2dd3b5f7c0469ef"
)

var (
	errGatewayFixedFiatStartSelection = errors.New("fixed fiat runtime requires an explicit exact compatible installed schema profile")
	errGatewayFixedFiatPrimary        = errors.New("selected fixed fiat runtime requires a writable PostgreSQL primary")
	errGatewayManualRUBPolicy         = errors.New("optional MANUAL RUB issuance unavailable")
)

// A serving profile pins the catalog independently of migration selection.
type gatewayStartProfile struct {
	legacy gatewayProfile
	steps  []database.Step
	pin    gateway.FixedFiatRuntimePin
}

func gatewayStartProfileFromEnv(old gatewayEthereumSchema, bscUSDC, bnb bool, selected string) (gatewayStartProfile, error) {
	profile, err := resolveGatewayStartProfile(old, bscUSDC, bnb, os.Getenv(gatewayFixedFiatOffEnv), selected)
	if err != nil {
		return profile, err
	}
	switch os.Getenv("HUETIX_M0_UTXO") {
	case "", "0":
	case "1":
		if profile.pin.Profile != gateway.FixedFiatRuntimeManualCommon {
			return gatewayStartProfile{}, errGatewayFixedFiatStartSelection
		}
		profile.pin.RequireUTXOHook = true
	default:
		return gatewayStartProfile{}, errGatewayFixedFiatStartSelection
	}
	switch os.Getenv(gatewayProjectInvoiceHookEnv) {
	case "", "0":
		return profile, nil
	case "1":
		if profile.pin.Profile == gateway.FixedFiatRuntimeManualCommon &&
			len(profile.steps) == int(gateway.FixedFiatRuntimeManualCommon) &&
			hex.EncodeToString(profile.pin.CatalogSHA256[:]) == gateway.FixedFiatManualCommonCatalogSHA256 {
			profile.pin.RequireProjectInvoiceCreatedHook = true
			return profile, nil
		}
	}
	return gatewayStartProfile{}, errGatewayFixedFiatStartSelection
}

func resolveGatewayStartProfile(old gatewayEthereumSchema, bscUSDC, bnb bool, hardOff, requested string) (gatewayStartProfile, error) {
	if requested == "" {
		legacy, err := resolveGatewayProfile(old, bscUSDC, bnb, hardOff)
		return gatewayStartProfile{legacy: legacy}, err
	}
	var profile gateway.FixedFiatRuntimeProfile
	var knownCatalog string
	switch requested {
	case gatewayReadDrainProfileSelection:
		profile, knownCatalog = gateway.FixedFiatRuntimeReadDrain, gatewayReadDrainCatalogSHA
	case gatewayManualRUBProfileSelection:
		profile, knownCatalog = gateway.FixedFiatRuntimeManual, gatewayManualRUBCatalogSHA
	case gatewayManualCommonProfileSelection:
		profile, knownCatalog = gateway.FixedFiatRuntimeManualCommon, gateway.FixedFiatManualCommonCatalogSHA256
	default:
		return gatewayStartProfile{}, errGatewayFixedFiatStartSelection
	}
	if hardOff != "" && hardOff != "0" {
		return gatewayStartProfile{}, errGatewayFixedFiatStartSelection
	}
	// The same pure selection gate as the hard-OFF tail verifies the full
	// stock predecessor. This does not run, register or expose migration.
	base, err := resolveGatewayProfile(old, bscUSDC, bnb, "1")
	if err != nil {
		return gatewayStartProfile{}, errGatewayFixedFiatStartSelection
	}
	steps := append(base.steps, gateway.FixedFiatReadDrainMigration())
	if profile == gateway.FixedFiatRuntimeManual || profile == gateway.FixedFiatRuntimeManualCommon {
		steps = append(steps, gateway.FixedFiatManualIssueMigration())
	}
	if profile == gateway.FixedFiatRuntimeManualCommon {
		steps = append(steps, gateway.FixedFiatManualCommonMigration())
	}
	out := gatewayStartProfile{steps: steps, pin: gateway.FixedFiatRuntimePin{Profile: profile}}
	if n, err := hex.Decode(out.pin.CatalogSHA256[:], []byte(knownCatalog)); err != nil || n != len(out.pin.CatalogSHA256) {
		return gatewayStartProfile{}, errGatewayFixedFiatStartSelection
	}
	return out, nil
}

func (p gatewayStartProfile) selectedFixedFiat() bool { return p.pin.Profile != 0 }

// Only recognize exact prefixes of the stock chain. A different migration
// history of equal length must never imply upgrade compatibility.
func (p gatewayStartProfile) releaseSchema() uint32 {
	steps := p.legacy.steps
	if p.selectedFixedFiat() {
		steps = p.steps
		if len(steps) != int(p.pin.Profile) {
			return 0
		}
	}
	full := gatewayEthereumSchema{tron: true, tokens: true, usdc: true, native: true, delegated: true, usdcPreviewDebt: true}
	stock, err := resolveGatewayStartProfile(full, true, true, "", gatewayManualCommonProfileSelection)
	if err != nil || len(steps) < 7 || len(steps) > len(stock.steps) || !slices.Equal(steps, stock.steps[:len(steps)]) {
		return 0
	}
	return uint32(len(steps))
}

func (p gatewayStartProfile) checkRuntime(ctx context.Context, db *sql.DB) (*gateway.FixedFiatRuntimeHTTPAdmission, error) {
	if !p.selectedFixedFiat() {
		return nil, p.legacy.checkRuntime(ctx, db)
	}
	return gateway.AdmitFixedFiatRuntimeHTTP(ctx, db, p.steps, p.pin)
}

type gatewayManualRUBPolicyDisk struct {
	Schema             string  `json:"schema"`
	ProjectID          string  `json:"project_id"`
	ActorID            string  `json:"actor_id"`
	Revision           string  `json:"revision"`
	Installation       string  `json:"installation_revision"`
	AmountRevision     string  `json:"amount_revision"`
	FiatPerUSDT        string  `json:"fiat_per_usdt"`
	RecordedAt         string  `json:"recorded_at"`
	StartsAt           string  `json:"starts_at"`
	EndsAt             string  `json:"ends_at"`
	CallbackVersion    int64   `json:"callback_version"`
	MinFiatMinor       string  `json:"min_fiat_minor"`
	MaxFiatMinor       string  `json:"max_fiat_minor"`
	MinFiatPerUSDT     string  `json:"min_fiat_per_usdt"`
	MaxFiatPerUSDT     string  `json:"max_fiat_per_usdt"`
	MaxAdjustmentCents *uint16 `json:"max_adjustment_cents"`
}

func parseGatewayManualRUBPolicy(raw []byte) (orderstore.ManualRUBPolicy, time.Time, time.Time, error) {
	if len(raw) == 0 || len(raw) > maxGatewayManualRUBPolicyBytes || !utf8.Valid(raw) || !uniqueDelegatedConfigJSON(raw) {
		return orderstore.ManualRUBPolicy{}, time.Time{}, time.Time{}, errGatewayManualRUBPolicy
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var v gatewayManualRUBPolicyDisk
	if err := d.Decode(&v); err != nil || v.Schema != "huetix-manual-rub-operator-policy-v1" || v.MaxAdjustmentCents == nil {
		return orderstore.ManualRUBPolicy{}, time.Time{}, time.Time{}, errGatewayManualRUBPolicy
	}
	parseClock := func(s string) (time.Time, bool) {
		t, err := time.Parse(time.RFC3339Nano, s)
		return t.UTC(), err == nil && t.UTC().Format(time.RFC3339Nano) == s
	}
	recorded, recOK := parseClock(v.RecordedAt)
	starts, startOK := parseClock(v.StartsAt)
	ends, endOK := parseClock(v.EndsAt)
	if !recOK || !startOK || !endOK {
		return orderstore.ManualRUBPolicy{}, time.Time{}, time.Time{}, errGatewayManualRUBPolicy
	}
	policy, err := orderstore.NewManualRUBPolicy(orderstore.ManualRUBPolicyConfig{
		ProjectID: v.ProjectID, ActorID: v.ActorID, Revision: v.Revision, InstallationRevision: v.Installation,
		AmountRevision: v.AmountRevision, FiatPerUSDT: v.FiatPerUSDT, RecordedAt: recorded, StartsAt: starts, EndsAt: ends,
		CallbackVersion: v.CallbackVersion, Amounts: fiatamount.Policy{
			MinFiatMinor: v.MinFiatMinor, MaxFiatMinor: v.MaxFiatMinor,
			MinFiatPerAsset: v.MinFiatPerUSDT, MaxFiatPerAsset: v.MaxFiatPerUSDT, MaxAdjustmentCents: *v.MaxAdjustmentCents,
		},
	})
	if err != nil {
		return orderstore.ManualRUBPolicy{}, time.Time{}, time.Time{}, errGatewayManualRUBPolicy
	}
	return policy, starts, ends, nil
}

// The operator opt-in and typed SQL grant are both necessary. Policy is
// startup-only snapshot input, never an alternative to the writer's same-
// transaction protected head, recipient, callback, cursor and clock checks.
// Refusal is local to the optional POST; the owner and historical drain stay.
func selectGatewayManualRUBPolicy(state gateway.FixedFiatRuntimeState, issue, path string,
	read func(string, int64) ([]byte, error), now func() (time.Time, error)) (*orderstore.ManualRUBPolicy, error) {
	if issue == "" || issue == "0" {
		return nil, nil
	}
	if issue != "1" || state.Profile != gateway.FixedFiatRuntimeManual || !state.WriterCapability ||
		path == "" || read == nil || now == nil {
		return nil, errGatewayManualRUBPolicy
	}
	raw, err := read(path, maxGatewayManualRUBPolicyBytes)
	if err != nil {
		return nil, errGatewayManualRUBPolicy
	}
	defer clear(raw)
	policy, starts, ends, err := parseGatewayManualRUBPolicy(raw)
	if err != nil {
		return nil, errGatewayManualRUBPolicy
	}
	clock, err := now()
	if err != nil || clock.Before(starts) || !clock.Before(ends) {
		return nil, errGatewayManualRUBPolicy
	}
	return &policy, nil
}

func gatewayManualRUBPolicyFromEnv(ctx context.Context, db *sql.DB, state gateway.FixedFiatRuntimeState) (*orderstore.ManualRUBPolicy, error) {
	return selectGatewayManualRUBPolicy(state, os.Getenv(gatewayManualRUBIssuanceEnv),
		os.Getenv(gatewayManualRUBPolicyFileEnv), readPrivatePeerFile,
		func() (time.Time, error) {
			bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			var at time.Time
			err := db.QueryRowContext(bounded, "SELECT pg_catalog.clock_timestamp()").Scan(&at)
			return at.UTC(), err
		})
}

// gatewayStartupRefusal is checked before the listener exists. Never
// retain a driver error or configuration here. The optional parent is one
// of the already redacted internal errors, not the raw PostgreSQL cause.
type gatewayStartupRefusal struct {
	phase string
	safe  error
}

func (e gatewayStartupRefusal) Error() string { return "Huetix startup refused: " + e.phase }
func (e gatewayStartupRefusal) Unwrap() error { return e.safe }

// The ordinary stock opener is untouched. These selected drains can write,
// so a successful Ping or a catalog match on a standby is not admission.
// pgx runs ValidateConnect after authentication on *each* physical
// connection, including all fallbacks and new pool connections. A refused
// connection never joins the serving pool. Do not override a stricter
// operator target policy, and check our hard gate before its optional
// prefer-standby fallback result can be considered by pgx.
func openGatewayServingDatabase(ctx context.Context, dsn, selected string, workspace bool) (*sql.DB, error) {
	switch selected {
	case "":
		db, kind, err := database.OpenWithInitialProbeStatus(ctx, dsn)
		if err != nil {
			return nil, gatewayStartupRefusal{phase: "database_probe_" + kind, safe: err}
		}
		return db, nil
	case gatewayReadDrainProfileSelection, gatewayManualRUBProfileSelection, gatewayManualCommonProfileSelection:
		return openGatewayFixedFiatPrimary(ctx, dsn, workspace)
	default:
		return nil, gatewayStartupRefusal{phase: "profile_invalid", safe: errGatewayFixedFiatStartSelection}
	}
}

const gatewayFixedFiatPrimarySQL = `SELECT NOT pg_catalog.pg_is_in_recovery()
 AND pg_catalog.current_setting('default_transaction_read_only')='off'
 AND pg_catalog.current_setting('transaction_read_only')='off'
 AND pg_catalog.current_setting('session_replication_role')='origin'
 AND pg_catalog.current_database()::pg_catalog.text=$1::pg_catalog.text
 AND session_user::pg_catalog.text=$2::pg_catalog.text
 AND current_user=session_user`

func checkGatewayFixedFiatPrimaryResult(res *pgconn.Result) error {
	if res == nil || res.Err != nil || len(res.Rows) != 1 || len(res.Rows[0]) != 1 || string(res.Rows[0][0]) != "t" {
		return errGatewayFixedFiatPrimary
	}
	return nil
}

func gateGatewayFixedFiatTarget(enforce, configured pgconn.ValidateConnectFunc) pgconn.ValidateConnectFunc {
	return func(ctx context.Context, conn *pgconn.PgConn) error {
		if err := enforce(ctx, conn); err != nil {
			return errGatewayFixedFiatPrimary
		}
		if configured != nil {
			return configured(ctx, conn)
		}
		return nil
	}
}

func openGatewayFixedFiatPrimary(ctx context.Context, dsn string, workspace bool) (*sql.DB, error) {
	configRefused := gatewayStartupRefusal{phase: "database_probe_configuration", safe: errGatewayFixedFiatPrimary}
	if strings.TrimSpace(dsn) == "" {
		return nil, configRefused
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || cfg.Database == "" || cfg.User == "" {
		return nil, configRefused
	}
	databaseName, roleName := cfg.Database, cfg.User
	if installSelected() {
		cfg.ValidateConnect = gateGatewayFixedFiatTarget(installTarget(roleName, os.Getenv(installOID), workspace), cfg.ValidateConnect)
	}
	cfg.ValidateConnect = gateGatewayFixedFiatTarget(func(parent context.Context, conn *pgconn.PgConn) error {
		if conn == nil || conn.TxStatus() != 'I' {
			return errGatewayFixedFiatPrimary
		}
		// This status check is outside any explicit read-only transaction,
		// including the separate catalog attestation. It never tries a write.
		query, cancel := context.WithTimeout(parent, 3*time.Second)
		defer cancel()
		res := conn.ExecParams(query, gatewayFixedFiatPrimarySQL,
			[][]byte{[]byte(databaseName), []byte(roleName)}, nil, nil, nil).Read()
		if conn.TxStatus() != 'I' {
			return errGatewayFixedFiatPrimary
		}
		return checkGatewayFixedFiatPrimaryResult(res)
	}, cfg.ValidateConnect)
	// Same bounded pool geometry as ordinary database.Open.
	cfg.ConnectTimeout = 5 * time.Second
	db := stdlib.OpenDB(*cfg)
	db.SetMaxOpenConns(12)
	db.SetMaxIdleConns(4)
	db.SetConnMaxIdleTime(5 * time.Minute)
	probe, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	if err := db.PingContext(probe); err != nil {
		_ = db.Close()
		kind := database.ProbeErrorKind(err)
		if errors.Is(err, errGatewayFixedFiatPrimary) {
			// The physical connection gate did not establish a writable
			// primary. It says neither which target was refused nor why.
			kind = "primary_unverified"
		}
		return nil, gatewayStartupRefusal{phase: "database_probe_" + kind, safe: errGatewayFixedFiatPrimary}
	}
	return db, nil
}
