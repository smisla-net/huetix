package merchant

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
)

var (
	manualCallbackProject = regexp.MustCompile("^prj_[0-9a-f]{32}$")
	manualCallbackKeyVer  = regexp.MustCompile("^[1-9][0-9]{0,18}$")
	manualCallbackSig     = regexp.MustCompile("^[0-9a-f]{64}$")
	manualCallbackPayload = regexp.MustCompile("^[A-Za-z0-9_-]+$")
	manualCallbackTx      = regexp.MustCompile("^0x[0-9a-f]{64}$")
	errManualCallback     = errors.New("invalid paid-v3 delivery or trusted invoice")
)

// ManualPaidV3Binding comes from the locally selected project's endpoint
// configuration and saved v2 Create/Read record, never unverified callback fields.
type ManualPaidV3Binding struct {
	ProjectID  string
	KeyVersion string
	SigningKey []byte
	Saved      ManualFiatOrder
}

// Format is intentionally redacted, including in %#v.
func (ManualPaidV3Binding) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, "merchant.ManualPaidV3Binding(configured)")
}

// ManualPaidV3Event is verified evidence, not a recorded merchant credit or an
// acknowledgement. See VerifyManualPaidV3 before returning HTTP 2xx.
type ManualPaidV3Event struct {
	ProjectID         string
	TradeID           string
	ExternalOrderID   string
	EventID           string
	TxHash            string
	ReceiptLogOrdinal uint32
	Original          ExactFiatAmount
	WireSHA256        string // SHA-256 of the exact received envelope bytes
}

// VerifyManualPaidV3 authenticates only the dedicated v3 HMAC domain and the
// exact stored invoice. It does not mutate state or verify a legacy signature.
// Commit merchant credit or a fulfillment outbox atomically before ACK; an
// exact retry may be ACKed after verification of the existing durable record.
func VerifyManualPaidV3(body []byte, binding ManualPaidV3Binding) (ManualPaidV3Event, error) {
	saved := binding.Saved
	if len(body) == 0 || len(body) > 16*1024 || len(binding.SigningKey) == 0 ||
		!manualCallbackProject.MatchString(binding.ProjectID) || !manualCallbackKeyVer.MatchString(binding.KeyVersion) ||
		!validRef(saved.ExternalOrderID) || !wireTradeID.MatchString(saved.TradeID) ||
		saved.CallbackProfile != ManualPaidV3Profile || saved.TradeType != manualFiatMethod ||
		saved.ChainID != manualFiatChainID || saved.TokenContract != manualFiatContract || !manualAddressOK(saved.Recipient) {
		return ManualPaidV3Event{}, errManualCallback
	}
	original, originalOK := manualFiatPrice(saved.Original.Currency, saved.Original.Decimal)
	asset, assetOK := manualAssetPrice(saved.Amount.Decimal, saved.Amount.Raw)
	if !originalOK || !assetOK || original != saved.Original || asset != saved.Amount {
		return ManualPaidV3Event{}, errManualCallback
	}

	envelope := strictPacket(body)
	profile, _ := envelope["profile"].(string)
	encoded, _ := envelope["payload"].(string)
	signature, _ := envelope["signature"].(string)
	if len(envelope) != 3 || profile != ManualPaidV3Profile ||
		!manualCallbackPayload.MatchString(encoded) || !manualCallbackSig.MatchString(signature) {
		return ManualPaidV3Event{}, errManualCallback
	}
	payload, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || base64.RawURLEncoding.EncodeToString(payload) != encoded {
		return ManualPaidV3Event{}, errManualCallback
	}
	wireSign, err := hex.DecodeString(signature)
	if err != nil {
		return ManualPaidV3Event{}, errManualCallback
	}
	mac := hmac.New(sha256.New, binding.SigningKey)
	_, _ = mac.Write([]byte(ManualPaidV3Profile + "\n"))
	_, _ = mac.Write(payload)
	if !hmac.Equal(mac.Sum(nil), wireSign) {
		return ManualPaidV3Event{}, errManualCallback
	}

	data := strictPacket(payload)
	fields := map[string]string{
		"project_id": binding.ProjectID, "trade_id": saved.TradeID, "external_order_id": saved.ExternalOrderID,
		"fiat": original.Currency, "original_amount": original.Decimal, "original_minor": original.MinorUnits,
		"trade_type": manualFiatMethod, "token_contract": manualFiatContract, "asset": manualFiatAsset,
		"recipient": saved.Recipient, "actual_amount": asset.Decimal, "actual_amount_raw": asset.Raw, "key_version": binding.KeyVersion,
	}
	if len(data) != len(fields)+6 || !manualWireInt(data["original_scale"], original.Scale) ||
		!manualWireInt(data["chain_id"], manualFiatChainID) || !manualWireInt(data["asset_decimals"], manualFiatDecimals) {
		return ManualPaidV3Event{}, errManualCallback
	}
	for name, expected := range fields {
		if got, ok := data[name].(string); !ok || got != expected {
			return ManualPaidV3Event{}, errManualCallback
		}
	}
	tx, _ := data["tx_hash"].(string)
	rawOrder, _ := data["receipt_log_ordinal"].(json.Number)
	if !manualCallbackTx.MatchString(tx) || tx == "0x"+strings.Repeat("0", 64) ||
		!wireRaw.MatchString(rawOrder.String()) {
		return ManualPaidV3Event{}, errManualCallback
	}
	ordinal, err := strconv.ParseUint(rawOrder.String(), 10, 32)
	if err != nil {
		return ManualPaidV3Event{}, errManualCallback
	}
	eventID, _ := data["event_id"].(string)
	if eventID != manualEventID(tx, uint32(ordinal)) {
		return ManualPaidV3Event{}, errManualCallback
	}
	fingerprint := sha256.Sum256(body)
	return ManualPaidV3Event{
		ProjectID: binding.ProjectID, TradeID: saved.TradeID, ExternalOrderID: saved.ExternalOrderID,
		EventID: eventID, TxHash: tx, ReceiptLogOrdinal: uint32(ordinal), Original: original,
		WireSHA256: hex.EncodeToString(fingerprint[:]),
	}, nil
}

// The caller validated the lowercase 32-byte transaction hash and uint32 ordinal.
func manualEventID(tx string, ordinal uint32) string {
	rawTx, _ := hex.DecodeString(tx[2:])
	raw := binary.BigEndian.AppendUint64([]byte("huetix.project-paid.bsc.v1\x00"), manualFiatChainID)
	raw = append(raw, rawTx...)
	raw = binary.BigEndian.AppendUint32(raw, ordinal)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
