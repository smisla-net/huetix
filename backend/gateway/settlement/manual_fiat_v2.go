package settlement

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math"
	"strconv"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
)

const (
	manualFiatPaidV3Profile = "huetix-paid-v3"
	manualFiatPaidV3KeyRef  = "project-callback-manual-fiat-v3"
)

type manualFiatV2DrainStore struct{ pgStore }
type manualFiatV2DrainTx struct{ pgTx }

func (s manualFiatV2DrainStore) InTx(ctx context.Context, fn func(Tx) error) error {
	return inBSCSettlementTx(ctx, s.db, func(tx *sql.Tx) error {
		return fn(manualFiatV2DrainTx{pgTx{tx}})
	})
}

func (t manualFiatV2DrainTx) LockOrders(ctx context.Context, e Event) (string, []Order, error) {
	return t.lockOrders(ctx, e, func(ctx context.Context, tx *sql.Tx, owner string, e Event) ([]Order, error) {
		return readFixedFiatProfileLockedOrders(ctx, tx, owner, e, true)
	})
}

// NewManualFiatReadDrainV2Worker selects the common manual saved-term reader
// on the ordinary BSC transaction and effect writer. The caller must
// first verify the complete supported catalog and use the release's
// compiled Step checksum. No migration, EXECUTE grant, provider change,
// fresh quote or write admission is implied by selecting this worker.
func NewManualFiatReadDrainV2Worker(parent context.Context, db *sql.DB, legacy Materialize, stepSHA [sha256.Size]byte) (*Worker, error) {
	if stepSHA == ([sha256.Size]byte{}) {
		return nil, ErrInvalid
	}
	w, err := NewFixedFiatReadDrainWorker(parent, db, legacy)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	const check = `SELECT (
 current_user=session_user AND EXISTS (
   SELECT FROM huetix_m0.schema_migrations c
   WHERE c.name='fixed-fiat-manual-common-v2' AND c.checksum=$1 AND c.runtime_role=current_user
     AND c.version>21 AND c.version=(SELECT pg_catalog.max(version) FROM huetix_m0.schema_migrations)
 ) AND EXISTS (
   SELECT FROM huetix_m0.schema_migrations c WHERE c.version=21 AND c.name='fixed-fiat-manual-rub-issuer-v1'
     AND c.checksum='ec5a47752050fb8c36d712b565b1e105fa2ea0c7c0065b4aebb24c5384a7e031' AND c.runtime_role=current_user
 ) AND EXISTS (
   SELECT FROM pg_catalog.pg_constraint c WHERE c.conrelid='huetix_m0.orders'::pg_catalog.regclass
    AND c.conname='m0_fixed_fiat_read_drain_order_callback' AND c.contype='f'
    AND c.confrelid='huetix_m0.fixed_fiat_callback_versions'::pg_catalog.regclass
    AND c.convalidated AND c.conenforced AND NOT c.condeferrable
 )
) IS TRUE`
	var accepted bool
	if err := db.QueryRowContext(ctx, check, hex.EncodeToString(stepSHA[:])).Scan(&accepted); err != nil || !accepted {
		return nil, ErrInvalid
	}
	w.manualFiatV2Drain = true
	return w, nil
}

func qualifyManualFiatV2(owner string, row fixedFiatV2LockedRow) (Order, error) {
	var zero Order
	o := row.Order
	version, err := strconv.ParseInt(row.FixedCallbackVersion, 10, 64)
	if err != nil || version <= 0 || strconv.FormatInt(version, 10) != row.FixedCallbackVersion ||
		row.FixedCallbackVersion != o.Callback.KeyVersion || owner != o.ProjectID ||
		row.BindingProject != o.ProjectID || row.BindingVersion != row.FixedCallbackVersion || row.BindingProfile != manualFiatPaidV3Profile ||
		row.Method != "usdt.bep20" || row.AmountPolicy != fiatorder.ManualAmountAlgorithmV2 ||
		row.LegacyUSDPrice || row.LegacyUSDRate || o.PriceUSD != "" || o.Policy != 0 || o.booking != nil || o.Callback.KeyRef != "" ||
		!fixedFiatV2ProjectID.MatchString(o.ProjectID) || !fixedFiatV2ExternalID(o.ExternalID) ||
		o.ChainID != ChainID || o.Contract != USDT || o.FirstHeight == 0 || o.FirstHeight > math.MaxInt64 ||
		o.Callback.Destination == "" || !sameSavedUnits(o.FinalUSDT, o.RawAmount) {
		return zero, ErrInvalid
	}
	switch o.State {
	case Waiting, Expired, Cancelled, Paid:
	default:
		return zero, ErrInvalid
	}
	v, err := fiatorder.DecodeManualTermsV2(row.SavedTerms)
	if err != nil ||
		v.Schema != fiatorder.ManualTermsSchemaV2 || v.Rule.ProjectID != o.ProjectID ||
		v.Rule.ProjectRevision != row.SourceRevision || !row.SourceObservedAt.Equal(v.Rule.StartsAt) ||
		v.Pair.Method != row.Method || v.Pair.ChainID != o.ChainID || v.Pair.TokenContract != o.Contract ||
		v.Allocation.PayableRaw != o.RawAmount || !exactFixedFiatStoredDecimal(o.FinalUSDT, v.Allocation.PayableAsset) ||
		!exactFixedFiatStoredDecimal(row.BaseUSDT, v.Allocation.BaseAsset) ||
		!exactFixedFiatStoredDecimal(row.AdjustmentUSDT, v.Allocation.Adjustment) ||
		!o.CreatedAt.Equal(v.IssuedAt.Truncate(time.Second)) || !o.ExpiresAt.Equal(o.CreatedAt.Add(1200*time.Second)) {
		return zero, ErrInvalid
	}
	// Reuse the stock matching policy, observation identity and StagePaid.
	// Only the qualified saved facts and distinct signed envelope change.
	o.Policy = Cent
	o.Callback.KeyRef = manualFiatPaidV3KeyRef
	o.booking = sealManualFiatPaidV3(o, v)
	return o, nil
}

func sealManualFiatPaidV3(expected Order, v fiatorder.ManualTermsV2) *sealedBSCBooking {
	return &sealedBSCBooking{materialize: func(_ context.Context, e Event, o Order, secret []byte) ([]byte, error) {
		id, err := e.Key.ID()
		if err != nil || !validEvent(e) || len(secret) == 0 || o.PriceUSD != "" ||
			o.ProjectID != expected.ProjectID || o.TradeID != expected.TradeID || o.ExternalID != expected.ExternalID ||
			o.Callback != expected.Callback || o.Callback.KeyRef != manualFiatPaidV3KeyRef ||
			e.Recipient != expected.Recipient || e.Contract != v.Pair.TokenContract ||
			e.Key.ChainID != v.Pair.ChainID || e.RawAmount != v.Allocation.PayableRaw {
			return nil, ErrInvalid
		}
		// Existing field names and precise string amounts, with an explicit
		// new v3 domain. Already frozen v1/v2 bytes are never touched.
		payload, err := json.Marshal(fixedFiatPaidV2Body{
			EventID: id, Project: o.ProjectID, Trade: o.TradeID, External: o.ExternalID,
			Fiat: string(v.Original.Currency), Original: v.Original.Decimal, Minor: v.Original.Minor, FiatScale: v.Original.Scale,
			Method: v.Pair.Method, ChainID: v.Pair.ChainID, Contract: v.Pair.TokenContract, Asset: "USDT", AssetScale: v.Pair.Decimals,
			Recipient: expected.Recipient, Actual: v.Allocation.PayableAsset, Raw: v.Allocation.PayableRaw,
			Tx: e.Key.TxHash, Ordinal: e.Key.Ordinal, KeyVersion: o.Callback.KeyVersion,
		})
		if err != nil {
			return nil, ErrInvalid
		}
		mac := hmac.New(sha256.New, secret)
		_, _ = mac.Write([]byte(manualFiatPaidV3Profile))
		_, _ = mac.Write([]byte{0x0a})
		_, _ = mac.Write(payload)
		return json.Marshal(fixedFiatPaidV2Envelope{
			Profile: manualFiatPaidV3Profile, Payload: base64.RawURLEncoding.EncodeToString(payload), Signature: hex.EncodeToString(mac.Sum(nil)),
		})
	}}
}
