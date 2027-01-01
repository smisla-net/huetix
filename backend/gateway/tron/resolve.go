package tron

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"strconv"
	"strings"
)

func ignored(reason string) (Resolution, error) { return Resolution{Reason: reason}, nil }

// Resolve verifies one candidate for this watch; scanning another recipient in
// the same transaction uses its own watch/job. Absolute log positions survive.
func (c *Client) Resolve(ctx context.Context, method, recipient, txID string, head Header) (Resolution, error) {
	a, e := ParseAddress(recipient)
	if e != nil {
		return Resolution{}, e
	}
	if (method != USDT && method != TRX) || !validID(txID) || head.Number <= 0 || head.TimeMS <= 0 || !validID(head.ID) || head.ID[:16] != fmt.Sprintf("%016x", head.Number) {
		return Resolution{}, invalid("invalid receipt query")
	}
	if e := c.mainnet(ctx, genesisMaxAge); e != nil {
		return Resolution{}, e
	}
	tx, e := c.transaction(ctx, "/walletsolidity/gettransactionbyid", txID)
	if e != nil {
		return Resolution{}, e
	}
	if len(tx) == 0 {
		return Resolution{}, ErrPending
	}
	if e := validBody(tx, txID); e != nil {
		return Resolution{}, e
	}
	info, e := c.transaction(ctx, "/walletsolidity/gettransactioninfobyid", txID)
	if e != nil {
		return Resolution{}, e
	}
	if len(info) == 0 {
		return Resolution{}, ErrPending
	}
	if asString(info["id"]) != txID {
		return Resolution{}, conflict("receipt ID mismatch")
	}
	n, ok := integer(info["blockNumber"])
	t, tok := integer(info["blockTimeStamp"])
	if !ok || !tok || n <= 0 || t <= 0 {
		return Resolution{}, invalid("missing receipt height or time")
	}
	if n > head.Number {
		return Resolution{}, ErrPending
	}
	if t > head.TimeMS {
		return Resolution{}, conflict("receipt timestamp after head")
	}
	h, e := c.historical(ctx, n)
	if e != nil {
		return Resolution{}, e
	}
	if h.TimeMS != t || n == head.Number && h != head {
		return Resolution{}, conflict("receipt/header mismatch")
	}
	return verifyExecution(method, txID, a, tx, info, h)
}

func validBody(tx map[string]any, txID string) error {
	if asString(tx["txID"]) != txID {
		return conflict("body ID mismatch")
	}
	raw, ok := asObj(tx["raw_data"])
	if !ok {
		return invalid("missing transaction body")
	}
	contracts, ok := raw["contract"].([]any)
	if !ok || len(contracts) == 0 {
		return invalid("missing transaction contracts")
	}
	if v, exists := tx["raw_data_hex"]; exists {
		s := asString(v)
		b, e := hex.DecodeString(s)
		if e != nil || len(b) == 0 {
			return invalid("invalid transaction serialization")
		}
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) != txID {
			return conflict("transaction serialization ID mismatch")
		}
	}
	return nil
}

func verifyExecution(method, txID string, a Address, tx, info map[string]any, h Header) (Resolution, error) {
	if s, exists := info["result"]; exists {
		switch s {
		case "FAILED":
			return ignored("failed_execution")
		case "SUCESS":
		default:
			return Resolution{}, invalid("unknown receipt result")
		}
	}
	if method == TRX {
		return resolveNative(txID, a, tx, info, h)
	}
	receipt, ok := asObj(info["receipt"])
	if !ok {
		return Resolution{}, invalid("missing TVM receipt")
	}
	tvm := asString(receipt["result"])
	if tvm != "SUCCESS" {
		if knownFailure(tvm) {
			return ignored("failed_tvm_execution")
		}
		return Resolution{}, invalid("missing or unknown TVM result")
	}
	if v, ok := tx["ret"]; ok {
		ret, ok := v.([]any)
		if !ok || len(ret) == 0 {
			return Resolution{}, invalid("malformed transaction execution")
		}
		for _, v := range ret {
			r, ok := asObj(v)
			if !ok || asString(r["contractRet"]) != "SUCCESS" {
				return Resolution{}, conflict("body/receipt execution mismatch")
			}
		}
	}
	return receivingLogs(txID, a, info, h)
}
func knownFailure(s string) bool {
	switch s {
	case "REVERT", "BAD_JUMP_DESTINATION", "OUT_OF_MEMORY", "PRECOMPILED_CONTRACT", "STACK_TOO_SMALL", "STACK_TOO_LARGE", "ILLEGAL_OPERATION", "STACK_OVERFLOW", "OUT_OF_ENERGY", "OUT_OF_TIME", "TRANSFER_FAILED", "INVALID_CODE", "JVM_STACK_OVER_FLOW":
		return true
	}
	return false
}
func wordAddress(v any) (string, bool) {
	s := asString(v)
	if !validHex(s, 32) || s[:24] != "000000000000000000000000" {
		return "", false
	}
	return "41" + strings.ToLower(s[24:]), true
}
func receivingLogs(id string, a Address, info map[string]any, h Header) (Resolution, error) {
	v, exists := info["log"]
	if !exists {
		return ignored("no_receiving_log")
	}
	logs, ok := v.([]any)
	if !ok {
		return Resolution{}, invalid("invalid receipt log array")
	}
	res := Resolution{}
	for i, v := range logs {
		l, ok := asObj(v)
		if !ok || !validHex(asString(l["address"]), 20) {
			return Resolution{}, invalid("invalid log emitter")
		}
		if !strings.EqualFold(asString(l["address"]), usdtEmitter) {
			continue
		}
		// Non-Transfer USDT events may have any valid ABI shape, including no topics.
		tv, exists := l["topics"]
		if !exists {
			continue
		}
		topics, ok := tv.([]any)
		if !ok {
			return Resolution{}, invalid("invalid log topics")
		}
		if len(topics) == 0 {
			continue
		}
		if !validHex(asString(topics[0]), 32) {
			return Resolution{}, invalid("invalid event topic")
		}
		if !strings.EqualFold(asString(topics[0]), transferTopic) {
			continue
		}
		if len(topics) != 3 {
			return Resolution{}, invalid("wrong Transfer topic count")
		}
		from, ok := wordAddress(topics[1])
		to, tok := wordAddress(topics[2])
		s := asString(l["data"])
		if !ok || !tok || !validHex(s, 32) {
			return Resolution{}, invalid("malformed Transfer ABI")
		}
		n, _ := new(big.Int).SetString(s, 16)
		if n.Sign() == 0 || from == to || to != a.Hex {
			continue
		}
		res.Events = append(res.Events, Event{Network: Network, Method: USDT, TxID: id, Kind: "trc20_log", BlockID: h.ID, From: from, To: to, AmountRaw: n.String(), Index: i, BlockNumber: h.Number, TimeMS: h.TimeMS})
	}
	if len(res.Events) == 0 {
		return ignored("no_receiving_log")
	}
	return res, nil
}
func resolveNative(id string, a Address, tx, info map[string]any, h Header) (Resolution, error) {
	raw, _ := asObj(tx["raw_data"])
	contracts, _ := raw["contract"].([]any)
	if len(contracts) != 1 {
		return ignored("unsupported_native_contracts")
	}
	c, ok := asObj(contracts[0])
	if !ok || asString(c["type"]) == "" {
		return Resolution{}, invalid("malformed native contract")
	}
	if c["type"] != "TransferContract" {
		return ignored("unsupported_native_contract")
	}
	p, ok := asObj(c["parameter"])
	if !ok || p["type_url"] != "type.googleapis.com/protocol.TransferContract" {
		return Resolution{}, invalid("conflicting native contract type")
	}
	val, ok := asObj(p["value"])
	if !ok {
		return Resolution{}, invalid("missing native parameters")
	}
	from, e := ParseAddress(asString(val["owner_address"]))
	if e != nil {
		return Resolution{}, invalid("invalid native sender")
	}
	to, e := ParseAddress(asString(val["to_address"]))
	if e != nil {
		return Resolution{}, invalid("invalid native recipient")
	}
	n, ok := integer(val["amount"])
	if !ok || n <= 0 {
		return Resolution{}, invalid("invalid native amount")
	}
	ret, ok := tx["ret"].([]any)
	if !ok || len(ret) != 1 {
		return Resolution{}, invalid("missing native execution")
	}
	r, _ := asObj(ret[0])
	result := asString(r["contractRet"])
	if result != "SUCCESS" {
		if knownFailure(result) {
			return ignored("failed_native_execution")
		}
		return Resolution{}, invalid("unknown native execution")
	}
	if v, exists := info["receipt"]; exists {
		receipt, ok := asObj(v)
		if !ok {
			return Resolution{}, invalid("invalid native resource receipt")
		}
		if _, exists := receipt["result"]; exists {
			return Resolution{}, invalid("unexpected TVM execution for native transfer")
		}
	}
	if _, exists := info["log"]; exists {
		return Resolution{}, invalid("unexpected logs for native transfer")
	}
	for _, k := range []string{"internal_transactions", "internalTransactions", "contract_address", "resMessage"} {
		if _, exists := info[k]; exists {
			return Resolution{}, invalid("unexpected execution evidence for native transfer")
		}
	}
	if v, exists := info["contractResult"]; exists {
		// java-tron may render an empty return buffer even on a plain
		// transfer. Actual return data is not a direct TransferContract.
		xs, ok := v.([]any)
		if !ok || len(xs) > 1 || len(xs) == 1 && xs[0] != "" {
			return Resolution{}, invalid("unexpected native contract return data")
		}
	}
	if from == to || to != a {
		return ignored("not_receiving_native")
	}
	return Resolution{Events: []Event{{Network: Network, Method: TRX, TxID: id, Kind: "native_transfer", BlockID: h.ID, From: from.Hex, To: to.Hex, AmountRaw: strconv.FormatInt(n, 10), Index: 0, BlockNumber: h.Number, TimeMS: h.TimeMS}}}, nil
}
