package settlement

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/smisla-net/huetix/backend/gateway/fiatorder"
)

const (
	fixedFiatPaidV2Profile = "huetix-paid-v2"
	fixedFiatPaidV2KeyRef  = "project-callback-fixed-fiat-v2"
)

var fixedFiatV2ProjectID = regexp.MustCompile("^prj_[a-f0-9]{32}$")

// fixedFiatV2LockedRow is the complete typed shape expected from a future
// admitted projector holding the ordinary BSC order lock. It does not query,
// grant, or acquire authority: the caller must get the independently joined
// binding fields and this order from that same transaction and owner scope.
type fixedFiatV2LockedRow struct {
	Order                                                                Order
	Method, AmountPolicy, SavedTerms                                     string
	LegacyUSDPrice, LegacyUSDRate                                        bool
	FixedCallbackVersion, BindingProject, BindingVersion, BindingProfile string
	BaseUSDT, AdjustmentUSDT, SourceRevision                             string
	SourceObservedAt                                                     time.Time
}

// qualifyFixedFiatV2 is a pure typed-only branch. An invalid typed candidate
// remains an error (not a legacy projection or a missing receipt candidate).
// A future caller must retain every locked candidate for the stock matcher.
func qualifyFixedFiatV2(owner string, row fixedFiatV2LockedRow) (Order, error) {
	var zero Order
	o := row.Order
	version, err := strconv.ParseInt(row.FixedCallbackVersion, 10, 64)
	if err != nil || version <= 0 || strconv.FormatInt(version, 10) != row.FixedCallbackVersion ||
		row.FixedCallbackVersion != o.Callback.KeyVersion ||
		owner != o.ProjectID || row.BindingProject != o.ProjectID || row.BindingVersion != row.FixedCallbackVersion || row.BindingProfile != fixedFiatPaidV2Profile ||
		row.Method != "usdt.bep20" || row.AmountPolicy != fiatorder.AmountAlgorithmV1 ||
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
	saved, err := fiatorder.ReadSavedJSONV1(row.SavedTerms)
	if err != nil {
		return zero, ErrInvalid
	}
	dto := saved.DTO()
	if dto.Evidence.Mode != fiatorder.Manual || row.SourceRevision != dto.Evidence.SourceRevision ||
		!row.SourceObservedAt.Equal(dto.Evidence.EffectiveAt) ||
		!exactFixedFiatStoredDecimal(row.BaseUSDT, dto.Allocation.BaseAsset) ||
		!exactFixedFiatStoredDecimal(row.AdjustmentUSDT, dto.Allocation.Adjustment) {
		return zero, ErrInvalid
	}
	public, err := fiatorder.ProjectCheckoutV2(fiatorder.CheckoutRowV2{
		TradeID: o.TradeID, Method: row.Method, Recipient: o.Recipient, PayableRaw: o.RawAmount,
		Status: strings.ToLower(string(o.State)), CreatedAt: o.CreatedAt, ExpiresAt: o.ExpiresAt,
	}, saved)
	if err != nil {
		return zero, ErrInvalid
	}
	o.Policy, o.Callback.KeyRef = Cent, fixedFiatPaidV2KeyRef
	o.booking = sealFixedFiatPaidV2Booking(o, public)
	return o, nil
}

func fixedFiatV2ExternalID(s string) bool {
	return s != "" && len(s) <= 128 && strings.TrimSpace(s) == s && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// Compare exact decimal units without using a float or re-running a quote.
// PostgreSQL numeric may preserve insignificant zero padding.
func exactFixedFiatStoredDecimal(raw, saved string) bool {
	normalize := func(s string) (string, bool) {
		if len(s) == 0 || len(s) > 80 {
			return "", false
		}
		whole, part, point := strings.Cut(s, ".")
		if whole == "" || (len(whole) > 1 && whole[0] == '0') || (point && part == "") {
			return "", false
		}
		for _, segment := range []string{whole, part} {
			for i := range segment {
				if segment[i] < '0' || segment[i] > '9' {
					return "", false
				}
			}
		}
		return whole + "." + strings.TrimRight(part, "0"), true
	}
	a, aok := normalize(raw)
	b, bok := normalize(saved)
	return aok && bok && a == b
}

type fixedFiatPaidV2Body struct {
	EventID    string `json:"event_id"`
	Project    string `json:"project_id"`
	Trade      string `json:"trade_id"`
	External   string `json:"external_order_id"`
	Fiat       string `json:"fiat"`
	Original   string `json:"original_amount"`
	Minor      string `json:"original_minor"`
	FiatScale  uint8  `json:"original_scale"`
	Method     string `json:"trade_type"`
	ChainID    uint64 `json:"chain_id"`
	Contract   string `json:"token_contract"`
	Asset      string `json:"asset"`
	AssetScale int    `json:"asset_decimals"`
	Recipient  string `json:"recipient"`
	Actual     string `json:"actual_amount"`
	Raw        string `json:"actual_amount_raw"`
	Tx         string `json:"tx_hash"`
	Ordinal    uint64 `json:"receipt_log_ordinal"`
	KeyVersion string `json:"key_version"`
}

type fixedFiatPaidV2Envelope struct {
	Profile   string `json:"profile"`
	Payload   string `json:"payload"`
	Signature string `json:"signature"`
}

func sealFixedFiatPaidV2Booking(expected Order, v fiatorder.CheckoutV2) *sealedBSCBooking {
	return &sealedBSCBooking{materialize: func(_ context.Context, e Event, o Order, secret []byte) ([]byte, error) {
		id, err := e.Key.ID()
		if err != nil || !validEvent(e) || len(secret) == 0 || o.PriceUSD != "" ||
			o.ProjectID != expected.ProjectID || o.TradeID != expected.TradeID || o.ExternalID != expected.ExternalID ||
			o.Callback != expected.Callback || o.Callback.KeyRef != fixedFiatPaidV2KeyRef ||
			e.Recipient != v.Recipient || e.Contract != v.TokenContract || e.Key.ChainID != v.ChainID ||
			e.RawAmount != v.PayableRaw || v.Fiat != "RUB" || v.TradeID != o.TradeID {
			return nil, ErrInvalid
		}
		payload, err := json.Marshal(fixedFiatPaidV2Body{
			EventID: id, Project: o.ProjectID, Trade: o.TradeID, External: o.ExternalID,
			Fiat: string(v.Fiat), Original: v.Money, Minor: v.Minor, FiatScale: v.Scale,
			Method: v.Method, ChainID: v.ChainID, Contract: v.TokenContract, Asset: v.Asset, AssetScale: v.AssetDecimals,
			Recipient: v.Recipient, Actual: v.ActualAmount, Raw: v.PayableRaw, Tx: e.Key.TxHash,
			Ordinal: e.Key.Ordinal, KeyVersion: o.Callback.KeyVersion,
		})
		if err != nil {
			return nil, ErrInvalid
		}
		mac := hmac.New(sha256.New, secret)
		_, _ = mac.Write([]byte(fixedFiatPaidV2Profile))
		// Literal ASCII LF 0x0a, not the two characters backslash+n.
		_, _ = mac.Write([]byte{0x0A})
		_, _ = mac.Write(payload)
		return json.Marshal(fixedFiatPaidV2Envelope{
			Profile: fixedFiatPaidV2Profile, Payload: base64.RawURLEncoding.EncodeToString(payload),
			Signature: hex.EncodeToString(mac.Sum(nil)),
		})
	}}
}
