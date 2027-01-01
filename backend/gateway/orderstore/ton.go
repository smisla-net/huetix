package orderstore

import (
	"context"
	"database/sql"
	"errors"
	"math/big"
	"net/url"
	"strings"
	"time"

	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
	"github.com/smisla-net/huetix/backend/gateway/tonmemo"
	"github.com/shopspring/decimal"
)

const (
	TONNativeMethod    = "ton.gram"
	TONUSDTMethod      = "usdt.ton"
	TONUSDTDecimals    = 6
	TONUSDTMaster      = "EQCxE6mUtQJKFnGfaROTKOt1lZbDiiX1kCixRv7Nw2Id_sDs"
	TONMethodContract  = "ton-memo-v1"
	TONCallbackProfile = "epusdt-ton-memo-v1"
	TONMatchingPolicy  = "ton-invoice-memo-v1"
	TONAmountPolicy    = "ton-invoice-exact-v1"
	TONNetwork         = "ton-mainnet"
	TONGlobalID        = -239
	TONNativeDecimals  = 9
	maxTONRaw          = "1329227995784915872903807060280344575"
)

type TONInvoice struct {
	OwnerRaw, Friendly, Memo, RateUSDPerAsset, PayableAmount, PaymentURI string
	StartLT                                                              string
	StartHash                                                            []byte
	Method, JettonWalletRaw, JettonMasterRaw                             string
}

type TONQuote struct {
	RateUSDPerAsset, SourceVersion string
	ObservedAt                     time.Time
}

func (t TONInvoice) Rail() string {
	if t.Method == TONUSDTMethod {
		return TONUSDTMethod
	}
	return TONNativeMethod
}
func (t TONInvoice) Decimals() int {
	if t.Rail() == TONUSDTMethod {
		return TONUSDTDecimals
	}
	return TONNativeDecimals
}

// CalculateTONNativeQuote implements exact round-up to nanoGRAM without any
// finite decimal-division precision or BSC amount reservation.
func CalculateTONNativeQuote(usd, rate string) (raw, display string, err error) {
	return calculateTONQuote(usd, rate, TONNativeDecimals, 1000000000)
}
func CalculateTONUSDTQuote(usd, rate string) (raw, display string, err error) {
	return calculateTONQuote(usd, rate, TONUSDTDecimals, 1000000)
}

func calculateTONQuote(usd, rate string, decimals int, unitScale int64) (raw, display string, err error) {
	if !plainDecimal(usd, 2, 40) || !plainDecimal(rate, 0, 64) {
		return "", "", ErrInvalid
	}
	price, ok1 := new(big.Rat).SetString(usd)
	unit, ok2 := new(big.Rat).SetString(rate)
	if !ok1 || !ok2 || price.Sign() <= 0 || unit.Sign() <= 0 {
		return "", "", ErrInvalid
	}
	ratio := new(big.Rat).Quo(price, unit)
	n := new(big.Int).Mul(ratio.Num(), big.NewInt(unitScale))
	q, remainder := new(big.Int), new(big.Int)
	q.QuoRem(n, ratio.Denom(), remainder)
	if remainder.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	raw = q.String()
	if len(raw) > len(maxTONRaw) || len(raw) == len(maxTONRaw) && raw > maxTONRaw {
		return "", "", ErrInvalid
	}
	return raw, decimal.NewFromBigInt(q, -int32(decimals)).String(), nil
}

func lookupTON(ctx context.Context, q queryer, byTrade bool, first, external string) (Order, error) {
	const fields = `SELECT trade_id,project_id,external_order_id,trunc(payable_raw)::text,price_usd::text,
	    amount_policy,quote_source_version,CASE WHEN status='waiting' AND expires_at<=clock_timestamp() THEN 'expired' ELSE status END,payment_url,callback_version,created_at,expires_at,quote_observed_at,
	    ton_owner_raw,ton_friendly,ton_memo,ton_rate_usd_per_asset::text,ton_payable_amount::text,ton_payment_uri,
	    trunc(ton_start_lt)::text,ton_start_hash,method,coalesce(ton_jetton_wallet_raw,''),coalesce(ton_jetton_master_raw,'')
	    FROM huetix_m0.orders WHERE method IN ('ton.gram','usdt.ton') AND `
	filter, args := "project_id=$1 AND external_order_id=$2", []any{first, external}
	if byTrade {
		filter, args = "trade_id=$1", []any{first}
	}
	var o Order
	var ton TONInvoice
	err := q.QueryRowContext(ctx, fields+filter, args...).Scan(&o.TradeID, &o.ProjectID, &o.ExternalOrderID, &o.PayableRaw, &o.PriceUSD,
		&o.AmountPolicy, &o.QuoteSourceVersion, &o.Status, &o.PaymentURL, &o.CallbackVersion, &o.CreatedAt, &o.ExpiresAt, &o.QuoteObservedAt,
		&ton.OwnerRaw, &ton.Friendly, &ton.Memo, &ton.RateUSDPerAsset, &ton.PayableAmount, &ton.PaymentURI, &ton.StartLT, &ton.StartHash, &ton.Method, &ton.JettonWalletRaw, &ton.JettonMasterRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return Order{}, ErrMissing
	}
	if err != nil || !tonmemo.Valid(ton.Memo) {
		return Order{}, ErrUnavailable
	}
	o.TON = &ton
	o.CreatedAt, o.ExpiresAt, o.QuoteObservedAt = o.CreatedAt.UTC(), o.ExpiresAt.UTC(), o.QuoteObservedAt.UTC()
	return o, nil
}

func (s *Store) lookup(ctx context.Context, q queryer, byTrade bool, first, external string) (Order, error) {
	o, err := lookup(ctx, q, byTrade, first, external)
	if errors.Is(err, ErrMissing) && s.TONCatalog {
		return lookupTON(ctx, q, byTrade, first, external)
	}
	return o, err
}

func (s *Store) CreateTONAuthorized(ctx context.Context, projectID string, intent Intent,
	authorize func(context.Context, *sql.Tx, string) error) (Order, bool, error) {
	return s.createTONAuthorized(ctx, projectID, intent, TONNativeMethod, authorize)
}
func (s *Store) CreateTONUSDTAuthorized(ctx context.Context, projectID string, intent Intent,
	authorize func(context.Context, *sql.Tx, string) error) (Order, bool, error) {
	return s.createTONAuthorized(ctx, projectID, intent, TONUSDTMethod, authorize)
}
func (s *Store) createTONAuthorized(ctx context.Context, projectID string, intent Intent, method string,
	authorize func(context.Context, *sql.Tx, string) error) (Order, bool, error) {
	price, err := normalizePrice(intent.PriceUSD)
	if err != nil || projectID == "" || !validExternalID(intent.ExternalOrderID) || authorize == nil {
		return Order{}, false, ErrInvalid
	}
	if s == nil || s.DB == nil || !s.TONCatalog {
		return Order{}, false, ErrPaymentNotReady
	}
	replay, err := s.findTONIntent(ctx, projectID, intent.ExternalOrderID, price, method, authorize)
	if !errors.Is(err, ErrMissing) {
		return replay, false, err
	}
	quoteFor := s.TONQuote
	if method == TONUSDTMethod {
		quoteFor = s.TONUSDTQuote
	}
	if quoteFor == nil || s.TONReady == nil {
		return Order{}, false, ErrPaymentNotReady
	}
	origin, err := checkoutOrigin(s.CheckoutOrigin)
	if err != nil {
		return Order{}, false, err
	}
	var expectedOwner, expectedRecipient string
	if err := s.DB.QueryRowContext(ctx, `SELECT p.current_ton_owner_raw,w.account_raw FROM huetix_m0.projects p
	      JOIN huetix_m0.ton_watch w ON coalesce(w.native_owner_raw,w.jetton_owner_raw)=p.current_ton_owner_raw
	        AND w.method=$2 AND w.network='ton-mainnet'
	      JOIN huetix_m0.callback_versions c ON c.project_id=p.id AND c.version=p.callback_version
	      WHERE p.id=$1 AND NOT w.incident AND w.receive_ready AND w.source_state='ready' AND w.checked_at >=clock_timestamp()-interval '60 seconds'
	      AND c.ton_profile='epusdt-ton-memo-v1'
	      AND NOT EXISTS(SELECT 1 FROM huetix_m0.ton_backfill b WHERE b.network=w.network AND b.account_raw=w.account_raw)`, projectID, method).Scan(&expectedOwner, &expectedRecipient); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Order{}, false, ErrPaymentNotReady
		}
		return Order{}, false, ErrUnavailable
	}
	if !s.TONReady(expectedRecipient) {
		return Order{}, false, ErrPaymentNotReady
	}
	quote, err := quoteFor(ctx)
	if err != nil || quote.SourceVersion == "" || len(quote.SourceVersion) > 128 || strings.TrimSpace(quote.SourceVersion) != quote.SourceVersion || quote.ObservedAt.IsZero() {
		return Order{}, false, ErrPaymentNotReady
	}
	calculate := CalculateTONNativeQuote
	if method == TONUSDTMethod {
		calculate = CalculateTONUSDTQuote
	}
	raw, display, err := calculate(price.StringFixed(2), quote.RateUSDPerAsset)
	if err != nil {
		return Order{}, false, ErrPaymentNotReady
	}
	return s.allocateTON(ctx, projectID, intent.ExternalOrderID, price, quote, method, origin, expectedOwner, expectedRecipient, raw, display, authorize)
}

const tonProjectLock = `SELECT current_ton_owner_raw,callback_version FROM huetix_m0.projects WHERE id=$1 FOR UPDATE`

func (s *Store) findTONIntent(ctx context.Context, project, external string, price decimal.Decimal, method string,
	authorize func(context.Context, *sql.Tx, string) error) (Order, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Order{}, ErrUnavailable
	}
	defer tx.Rollback()
	var owner sql.NullString
	var version sql.NullInt64
	lockErr := tx.QueryRowContext(ctx, tonProjectLock, project).Scan(&owner, &version)
	if lockErr != nil && !errors.Is(lockErr, sql.ErrNoRows) {
		return Order{}, ErrUnavailable
	}
	if err := authorize(ctx, tx, project); err != nil {
		return Order{}, err
	}
	if lockErr != nil {
		return Order{}, ErrPaymentNotReady
	}
	return matchLockedTONIntent(ctx, tx, project, external, price, method)
}

// Match the entire reference namespace after locking and authorizing its project.
// A positive identity must never turn into a missing order, even if its stored
// payment data cannot be read. Ordinary rows need no optional fiat columns.
func matchLockedTONIntent(ctx context.Context, tx *sql.Tx, project, external string, price decimal.Decimal, method string) (Order, error) {
	var trade, rail, policy string
	var hasUSD, bscUSDT bool
	err := tx.QueryRowContext(ctx, lockedRailUSDIdentitySQL, project, external).
		Scan(&trade, &rail, &policy, &hasUSD, &bscUSDT)
	if errors.Is(err, sql.ErrNoRows) {
		return Order{}, ErrMissing
	}
	if err != nil || !canonicalRailTradeID(trade) {
		return Order{}, ErrUnavailable
	}
	if policy == fixedFiatBSCOrderPolicy {
		if hasUSD || rail != "usdt.bep20" || !bscUSDT {
			return Order{}, ErrUnavailable
		}
		return Order{}, conflictLockedTONFixedFiat(ctx, tx, project, external, trade)
	}
	if !hasUSD || (rail == "usdt.bep20") != bscUSDT || !admittedRailUSDPolicy(rail, policy) {
		return Order{}, ErrUnavailable
	}
	if rail != method {
		return Order{}, ErrIntentConflict
	}
	prior, err := lookupTON(ctx, tx, false, project, external)
	if err != nil || prior.TradeID != trade || prior.ProjectID != project || prior.ExternalOrderID != external ||
		prior.TON == nil || prior.TON.Method != method || prior.AmountPolicy != TONAmountPolicy {
		return Order{}, ErrUnavailable
	}
	return sameTypedIntent(prior, price, method, nil)
}

// The typed projection is a conflict discriminator, not a buyer response or
// an authorization decision. Consult it only for the already verified BSC
// identity; never read the optional schema for a legacy TON or USD invoice.
func conflictLockedTONFixedFiat(ctx context.Context, tx *sql.Tx, project, ref, trade string) error {
	row := fiatorder.CheckoutRowV2{TradeID: trade, Method: "usdt.bep20"}
	var raw string
	var link, revision string
	var observed time.Time
	err := tx.QueryRowContext(ctx, `SELECT o.fixed_fiat_terms_v1::text,
	  o.recipient,trunc(o.payable_raw)::text,o.created_at,o.expires_at,o.status,
	  o.payment_url,o.quote_source_version,o.quote_observed_at
	FROM huetix_m0.orders o
	WHERE (o.project_id,o.external_order_id,o.trade_id)=($1,$2,$3)
	  AND (o.method,o.chain_id,o.token_contract)=('usdt.bep20',56,$4)
	  AND o.amount_policy='bsc-usdt-fiat-cent-half-up-v1'
	  AND o.price_usd IS NULL AND o.rate_usd_per_usdt IS NULL
	  AND pg_catalog.octet_length(o.fixed_fiat_terms_v1::text)<=$5
	  AND pg_catalog.octet_length(o.payment_url)<=2048 AND pg_catalog.octet_length(o.quote_source_version)<=128
	  AND EXISTS(SELECT FROM huetix_m0.fixed_fiat_callback_versions v
	    WHERE (v.project_id,v.version)=(o.project_id,o.fixed_fiat_callback_version)
	      AND v.version=o.callback_version AND v.profile='huetix-paid-v2')`,
		project, ref, trade, TokenContract, fiatorder.SavedTermsV1MaxBytes).
		Scan(&raw, &row.Recipient, &row.PayableRaw, &row.CreatedAt, &row.ExpiresAt, &row.Status, &link, &revision, &observed)
	if err != nil || !validTONPriorFixedCheckout(link, trade) {
		return ErrUnavailable
	}
	terms, err := fiatorder.ReadSavedJSONV1(raw)
	if err != nil {
		return ErrUnavailable
	}
	evidence := terms.DTO().Evidence
	if evidence.Mode != fiatorder.Manual || evidence.SourceRevision != revision || !evidence.EffectiveAt.Equal(observed) {
		return ErrUnavailable
	}
	if _, err := fiatorder.ProjectCheckoutV2(row, terms); err != nil {
		return ErrUnavailable
	}
	return ErrIntentConflict
}

func validTONPriorFixedCheckout(link, trade string) bool {
	value, err := url.Parse(link)
	if err != nil || value.User != nil || value.Scheme != "https" || value.Host == "" {
		return false
	}
	origin, err := checkoutOrigin("https://" + value.Host)
	return err == nil && link == origin+"/pay/checkout/"+trade
}

func (s *Store) allocateTON(ctx context.Context, project, external string, price decimal.Decimal, quote TONQuote, method, origin, expectedOwner, expectedRecipient, raw, display string,
	authorize func(context.Context, *sql.Tx, string) error) (Order, bool, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Order{}, false, ErrUnavailable
	}
	defer tx.Rollback()
	var rawOwner sql.NullString
	var version sql.NullInt64
	err = tx.QueryRowContext(ctx, tonProjectLock, project).Scan(&rawOwner, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return Order{}, false, ErrPaymentNotReady
	}
	if err != nil {
		return Order{}, false, ErrUnavailable
	}
	if err = authorize(ctx, tx, project); err != nil {
		return Order{}, false, err
	}
	prior, err := matchLockedTONIntent(ctx, tx, project, external, price, method)
	if !errors.Is(err, ErrMissing) {
		return prior, false, err
	}
	if !rawOwner.Valid || rawOwner.String != expectedOwner || !version.Valid {
		return Order{}, false, ErrPaymentNotReady
	}

	var t TONInvoice
	var current time.Time
	t.OwnerRaw, t.Method, t.PayableAmount, t.RateUSDPerAsset = expectedOwner, method, display, quote.RateUSDPerAsset
	err = tx.QueryRowContext(ctx, `SELECT r.friendly,trunc(w.last_lt)::text,w.last_hash,date_trunc('second',clock_timestamp()),
	       coalesce(j.wallet_raw,''),coalesce(j.master_raw,'')
	    FROM huetix_m0.ton_owners r JOIN huetix_m0.ton_watch w ON coalesce(w.native_owner_raw,w.jetton_owner_raw)=r.owner_raw
	    LEFT JOIN huetix_m0.ton_usdt_bindings j ON (j.network,j.owner_raw,j.wallet_raw)=(w.network,w.jetton_owner_raw,w.account_raw)
	    JOIN huetix_m0.callback_versions c ON c.project_id=r.project_id AND c.version=$3
	    WHERE r.owner_raw=$1 AND r.project_id=$2 AND c.ton_profile='epusdt-ton-memo-v1' AND w.network='ton-mainnet'
	      AND w.method=$4 AND w.account_raw=$5
	      AND NOT w.incident AND w.receive_ready AND w.source_state='ready' AND w.checked_at>=clock_timestamp()-interval '60 seconds' FOR SHARE OF w`,
		expectedOwner, project, version.Int64, method, expectedRecipient).Scan(&t.Friendly, &t.StartLT, &t.StartHash, &current, &t.JettonWalletRaw, &t.JettonMasterRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return Order{}, false, ErrPaymentNotReady
	}
	if err != nil {
		return Order{}, false, ErrUnavailable
	}
	var sweeping bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM huetix_m0.ton_backfill WHERE network='ton-mainnet' AND account_raw=$1)`, expectedRecipient).Scan(&sweeping)
	if err != nil {
		return Order{}, false, ErrUnavailable
	}
	if s.CheckTON != nil {
		current, err := s.CheckTON(ctx, tx, method, expectedRecipient)
		if err != nil {
			return Order{}, false, ErrUnavailable
		}
		if !current {
			return Order{}, false, ErrPaymentNotReady
		}
	}
	if sweeping || !s.TONReady(expectedRecipient) || method == TONUSDTMethod && (t.JettonWalletRaw != expectedRecipient || t.JettonMasterRaw == "") {
		return Order{}, false, ErrPaymentNotReady
	}
	current = current.UTC()
	if age := current.Sub(quote.ObservedAt); age > 5*time.Minute || age < -time.Minute {
		return Order{}, false, ErrPaymentNotReady
	}

	o := Order{ProjectID: project, ExternalOrderID: external, PayableRaw: raw, PriceUSD: price.StringFixed(2), AmountPolicy: TONAmountPolicy,
		QuoteSourceVersion: quote.SourceVersion, QuoteObservedAt: quote.ObservedAt.UTC().Truncate(time.Microsecond), CallbackVersion: version.Int64,
		CreatedAt: current, ExpiresAt: current.Add(invoiceTTL), Status: "waiting", TON: &t}
	// A collision is resolved inside this transaction by ON CONFLICT below.
	// Expired, cancelled and paid orders keep their codes forever.
	for attempt := 0; attempt < 16; attempt++ {
		t.Memo, err = tonmemo.New()
		if err != nil {
			return Order{}, false, ErrUnavailable
		}
		t.PaymentURI = "ton://transfer/" + t.Friendly + "?"
		if method == TONUSDTMethod {
			t.PaymentURI += "jetton=" + TONUSDTMaster + "&"
		}
		t.PaymentURI += "amount=" + raw + "&text=" + t.Memo
		o.TradeID = randomTradeID()
		o.PaymentURL = origin + "/pay/checkout/" + o.TradeID
		var id string
		err := tx.QueryRowContext(ctx, `INSERT INTO huetix_m0.orders (trade_id,project_id,external_order_id,payable_raw,price_usd,
		    amount_policy,quote_source_version,quote_observed_at,payment_url,callback_version,created_at,expires_at,status,method,
		    ton_owner_raw,ton_friendly,ton_memo,ton_rate_usd_per_asset,ton_payable_amount,ton_payment_contract,ton_payment_uri,ton_start_lt,ton_start_hash,ton_jetton_wallet_raw,ton_jetton_master_raw)
		    VALUES ($1,$2,$3,$4::text::numeric,$5::text::numeric,$6,$7,$8,$9,$10,$11,$12,'waiting',$21,
		    $13,$14,$15,$16::text::numeric,$17::text::numeric,'ton-memo-v1',$18,$19::text::numeric,$20,nullif($22,''),nullif($23,''))
		    ON CONFLICT (ton_memo) DO NOTHING RETURNING trade_id`, o.TradeID, project, external, raw, o.PriceUSD, o.AmountPolicy, o.QuoteSourceVersion,
			o.QuoteObservedAt, o.PaymentURL, o.CallbackVersion, o.CreatedAt, o.ExpiresAt, t.OwnerRaw, t.Friendly, t.Memo, t.RateUSDPerAsset, t.PayableAmount,
			t.PaymentURI, t.StartLT, t.StartHash, method, t.JettonWalletRaw, t.JettonMasterRaw).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return Order{}, false, ErrUnavailable
		}
		if err = tx.Commit(); err != nil {
			return Order{}, false, ErrCommitUnknown
		}
		return o, true, nil
	}
	return Order{}, false, ErrUnavailable
}
