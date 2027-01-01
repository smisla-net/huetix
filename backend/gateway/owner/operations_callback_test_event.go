package owner

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/smisla-net/huetix/backend/gateway/delivery"
	merchant "github.com/smisla-net/huetix/sdk/go"
)

type sdkTestEvent struct {
	Profile               string `json:"profile"`
	SignatureVerified     bool   `json:"signature_verified"`
	ExactReplay           bool   `json:"exact_replay"`
	SimulatedFulfillments int    `json:"simulated_fulfillments"`
	Fingerprint           string `json:"fingerprint"`
}

var errSDKTestEvent = errors.New("isolated SDK callback verification failed")

// verifySDKTestEvent exercises the public merchant SDK with an ephemeral key
// and a separate synthetic invoice. No real project credentials, callback
// destination, order or database participates in this receiver.
func verifySDKTestEvent(path string) (sdkTestEvent, error) {
	var entropy [32]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return sdkTestEvent{}, err
	}
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return sdkTestEvent{}, err
	}
	secret := []byte(hex.EncodeToString(key[:]))
	project := "prj_" + hex.EncodeToString(entropy[:16])
	trade := hex.EncodeToString(entropy[16:25])
	tx := "0x" + hex.EncodeToString(entropy[:])
	recipient := "0x" + strings.Repeat("11", 20)
	const external = "isolated-sdk-test"
	const contract = "0x55d398326f99059ff775485246999027b3197955"

	var wire []byte
	var profile string
	var verify func([]byte) (string, error)
	switch path {
	case sdkV1Path:
		profile = "v1"
		message, err := delivery.Freeze(delivery.Snapshot{
			ProjectID: project, TradeID: trade, OrderID: external, Destination: "https://sdk-sandbox.example/paid",
			KeyRef: "sdk-sandbox", KeyVersion: "1", USD: "12.30", USDT: "12.31", Recipient: recipient,
		}, tx, delivery.SigningKey{ProjectID: project, Ref: "sdk-sandbox", Version: "1", Secret: secret})
		if err != nil {
			return sdkTestEvent{}, err
		}
		wire = message.Body
		chain := int64(56)
		token := contract
		binding := merchant.PaidV1Binding{ProjectID: project, KeyVersion: 1, SigningKey: secret, Saved: merchant.Order{
			TradeID: trade, ExternalOrderID: external, TradeType: "usdt.bep20", Money: "12.30", Amount: "12.31", Fiat: "USD", Crypto: "USDT",
			Address: recipient, ChainID: &chain, TokenContract: &token,
		}}
		verify = func(body []byte) (string, error) {
			req := &http.Request{Method: http.MethodPost, Header: http.Header{"Content-Type": []string{"application/json"}}, ContentLength: int64(len(body)), Body: io.NopCloser(bytes.NewReader(body))}
			d, err := merchant.ReadPaidV1(req)
			if err != nil {
				return "", err
			}
			event, err := d.Verify(binding)
			return event.WireSHA256, err
		}
	case sdkV2Path:
		profile = "huetix-paid-v3"
		binding := merchant.ManualPaidV3Binding{ProjectID: project, KeyVersion: "1", SigningKey: secret, Saved: merchant.ManualFiatOrder{
			TradeID: trade, ExternalOrderID: external, TradeType: "usdt.bep20", ChainID: 56, TokenContract: contract, Recipient: recipient,
			Original:        merchant.ExactFiatAmount{Currency: "JPY", Decimal: "320", MinorUnits: "320", Scale: 0},
			Amount:          merchant.ExactAssetAmount{Asset: "USDT", Decimal: "0.11", Raw: "110000000000000000", Decimals: 18},
			CallbackProfile: profile,
		}}
		// Encode the documented paid-v3 format independently of the receiver.
		// This makes the SDK verifier exercise its real wire contract.
		eventKey := binary.BigEndian.AppendUint64([]byte("huetix.project-paid.bsc.v1\x00"), 56)
		eventKey = append(eventKey, entropy[:]...)
		eventKey = binary.BigEndian.AppendUint32(eventKey, 1)
		eventID := sha256.Sum256(eventKey)
		payload, err := json.Marshal(map[string]any{
			"event_id": hex.EncodeToString(eventID[:]), "project_id": project, "trade_id": trade, "external_order_id": external,
			"fiat": "JPY", "original_amount": "320", "original_minor": "320", "original_scale": 0, "trade_type": "usdt.bep20",
			"chain_id": 56, "token_contract": contract, "asset": "USDT", "asset_decimals": 18, "recipient": recipient,
			"actual_amount": "0.11", "actual_amount_raw": "110000000000000000", "tx_hash": tx, "receipt_log_ordinal": 1, "key_version": "1",
		})
		if err != nil {
			return sdkTestEvent{}, err
		}
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte(profile + "\n"))
		mac.Write(payload)
		wire, err = json.Marshal(map[string]string{"profile": profile, "payload": base64.RawURLEncoding.EncodeToString(payload), "signature": hex.EncodeToString(mac.Sum(nil))})
		if err != nil {
			return sdkTestEvent{}, err
		}
		verify = func(body []byte) (string, error) {
			event, err := merchant.VerifyManualPaidV3(body, binding)
			return event.WireSHA256, err
		}
	default:
		return sdkTestEvent{}, errSDKTestEvent
	}
	return exerciseSDKTestReceiver(profile, wire, verify)
}

// The local receiver records one verified wire fingerprint and acknowledges
// only an exact replay. A changed packet cannot create a second fulfillment.
func exerciseSDKTestReceiver(profile string, wire []byte, verify func([]byte) (string, error)) (sdkTestEvent, error) {
	digest := sha256.Sum256(wire)
	expected := hex.EncodeToString(digest[:])
	var recorded string
	count := 0
	receive := func(body []byte) (bool, error) {
		fingerprint, err := verify(body)
		if err != nil {
			return false, err
		}
		if fingerprint != expected {
			return false, errSDKTestEvent
		}
		if recorded != "" {
			return fingerprint == recorded, nil
		}
		recorded = fingerprint
		count++
		return false, nil
	}
	if replay, err := receive(wire); err != nil || replay {
		return sdkTestEvent{}, errSDKTestEvent
	}
	if replay, err := receive(wire); err != nil || !replay || count != 1 {
		return sdkTestEvent{}, errSDKTestEvent
	}
	tampered := bytes.Clone(wire)
	// Replace one character of the actual signature, keeping the envelope valid.
	pos := bytes.Index(tampered, []byte(`"signature":"`)) + len(`"signature":"`)
	if pos < len(`"signature":"`) || pos >= len(tampered) {
		return sdkTestEvent{}, errSDKTestEvent
	}
	if tampered[pos] == '0' {
		tampered[pos] = '1'
	} else {
		tampered[pos] = '0'
	}
	if _, err := receive(tampered); err == nil || count != 1 {
		return sdkTestEvent{}, errSDKTestEvent
	}
	return sdkTestEvent{Profile: profile, SignatureVerified: true, ExactReplay: true, SimulatedFulfillments: count, Fingerprint: recorded}, nil
}
