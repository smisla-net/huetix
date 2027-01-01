package cmd

import (
	"encoding/hex"
	"strconv"

	"github.com/smisla-net/huetix/backend/gateway/tonworker"
)

func gatewayTONRetryPins(get func(string) string) (tonworker.SharedRetryProvision, error) {
	p := tonworker.SharedRetryProvision{
		Database: get("HUETIX_M0_TON_RETRY_DATABASE"), RuntimeRole: get("HUETIX_M0_DATABASE_ROLE"),
	}
	oid := get("HUETIX_M0_TON_RETRY_DATABASE_OID")
	n, err := strconv.ParseUint(oid, 10, 32)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != oid || p.Database == "" || p.RuntimeRole == "" {
		return tonworker.SharedRetryProvision{}, tonworker.ErrSharedRetryProvision
	}
	p.DatabaseOID = uint32(n)
	for _, field := range []struct {
		env  string
		dest *[16]byte
	}{{"HUETIX_M0_TON_RETRY_BUDGET", &p.Budget}, {"HUETIX_M0_TON_RETRY_ANCHOR", &p.Anchor}} {
		v := get(field.env)
		if len(v) != hex.EncodedLen(len(*field.dest)) {
			return tonworker.SharedRetryProvision{}, tonworker.ErrSharedRetryProvision
		}
		if _, err := hex.Decode(field.dest[:], []byte(v)); err != nil || hex.EncodeToString(field.dest[:]) != v {
			return tonworker.SharedRetryProvision{}, tonworker.ErrSharedRetryProvision
		}
	}
	if p.Budget == ([16]byte{}) || p.Anchor == ([16]byte{}) || p.Budget == p.Anchor {
		return tonworker.SharedRetryProvision{}, tonworker.ErrSharedRetryProvision
	}
	return p, nil
}
