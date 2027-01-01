package owner

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/smisla-net/huetix/backend/gateway/delivery"
)

// The vector comes from sdk/examples/typescript-manual-callback/fixture.mjs.
// Keep known answers in the test binary only.
//
//go:embed testdata/sdk_demo_v3.json
var sdkDemoV3 []byte

var errSDKDemo = errors.New("SDK demo fixture signature mismatch")

func TestSDKCallbackVectors(t *testing.T) {
	for _, path := range []string{sdkV1Path, sdkV2Path} {
		if _, err := sdkCallbackVector(path); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

func sdkCallbackVector(path string) (string, error) {
	var raw []byte
	switch path {
	case sdkV1Path:
		sample := delivery.Snapshot{
			ProjectID: "site-A", TradeID: "t-A", OrderID: "demo-42",
			Destination: "https://merchant-a.example/paid", KeyRef: "merchant", KeyVersion: "v1",
			USD: "12.30", USDT: "12.31", Recipient: "0x" + strings.Repeat("11", 20),
		}
		message, err := delivery.Freeze(sample, "0x"+strings.Repeat("ab", 32), delivery.SigningKey{
			ProjectID: "site-A", Ref: "merchant", Version: "v1", Secret: []byte("test-A-v1"),
		})
		if err != nil {
			return "", err
		}
		var fields struct {
			Signature string `json:"signature"`
		}
		if json.Unmarshal(message.Body, &fields) != nil ||
			!hmac.Equal([]byte(fields.Signature), []byte("1ad8b57ded361dd2e04a7d0294a62d08")) {
			return "", errSDKDemo
		}
		raw = message.Body
	case sdkV2Path:
		var fields struct {
			Profile   string `json:"profile"`
			Payload   string `json:"payload"`
			Signature string `json:"signature"`
		}
		raw = bytes.TrimSpace(sdkDemoV3)
		if json.Unmarshal(raw, &fields) != nil || fields.Profile != "huetix-paid-v3" {
			return "", errSDKDemo
		}
		payload, err := base64.RawURLEncoding.Strict().DecodeString(fields.Payload)
		signature, sigErr := hex.DecodeString(fields.Signature)
		if err != nil || sigErr != nil {
			return "", errSDKDemo
		}
		mac := hmac.New(sha256.New, []byte("independent-synthetic-signature-test-key"))
		mac.Write([]byte("huetix-paid-v3\n"))
		mac.Write(payload)
		if !hmac.Equal(signature, mac.Sum(nil)) {
			return "", errSDKDemo
		}
	default:
		return "", errSDKDemo
	}
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:]), nil
}

func TestSDKOrderFingerprint(t *testing.T) {
	var order sdkMerchantResponse
	order.Data.Trade = "Aa0123456789123456"
	order.Data.ExternalRef = "first"
	order.Data.Money = "17.35"
	order.Data.Fiat = "USD"
	order.Data.Method = "usdt.bep20"
	order.Data.CallbackProfile = "huetix-paid-v3"
	order.Data.Rate = "1"
	digest := func(project, path string, result sdkMerchantResponse) string {
		t.Helper()
		sum, err := sdkOrderFingerprint(project, path, result)
		if err != nil || len(sum) != 64 {
			t.Fatal("missing order fingerprint", err)
		}
		return sum
	}
	original := digest("shop", sdkV2Path, order)
	if original != digest("shop", sdkV2Path, order) || original == digest("other", sdkV2Path, order) || original == digest("shop", sdkV1Path, order) {
		t.Fatal("unstable or unscoped fingerprint")
	}
	v1 := digest("shop", sdkV1Path, order)
	order.Data.ExpiredAt++
	if v1 == digest("shop", sdkV1Path, order) {
		t.Fatal("changed expiry reused a fingerprint")
	}
	order.Data.ExpiredAt--
	for _, field := range []*string{
		&order.Data.Trade, &order.Data.ExternalRef, &order.Data.Money, &order.Data.Fiat,
		&order.Data.Method, &order.Data.CallbackProfile, &order.Data.Rate, &order.Data.RateUnit,
		&order.Data.Contract, &order.Data.Address, &order.Data.Amount, &order.Data.Recipient,
		&order.Data.ActualAmount, &order.Data.ActualRaw, &order.Data.ExpiredAtUTC,
	} {
		old := *field
		*field += "1"
		if original == digest("shop", sdkV2Path, order) {
			t.Fatal("changed order terms reused a fingerprint")
		}
		*field = old
	}
}
