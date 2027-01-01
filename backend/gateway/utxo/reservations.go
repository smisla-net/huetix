package utxo

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrReservationsUnavailable means automatic issuance must remain disabled
// until the independent reservation volume is reconciled with PostgreSQL.
var ErrReservationsUnavailable = errors.New("UTXO reservation witness unavailable")

const reservationFormatFile = "format"
const maxReservationAuditRows = 100_000
const maxReservationAtoms = 8_400_000_000_000_000
const maxBitcoinReservationAtoms = 2_100_000_000_000_000

var (
	reservationScript  = regexp.MustCompile("^0014[0-9a-f]{40}$")
	reservationTrade   = regexp.MustCompile("^[A-Za-z0-9]{18}$")
	reservationProject = regexp.MustCompile("^prj_[0-9a-f]{32}$")
)

func reservationFormat(network string) string {
	switch network {
	case "bitcoin:main", "bitcoin:regtest", "litecoin:main", "litecoin:regtest":
		return "huetix-utxo-reservations-v1\n" + network + "\n"
	default:
		return ""
	}
}

func reservationReceipt(network string, i Invoice) (name, payload string, err error) {
	if i.Network != network || !reservationScript.MatchString(i.Script) ||
		i.Atoms <= 0 || i.Atoms > maxReservationAtoms ||
		strings.HasPrefix(network, "bitcoin:") && i.Atoms > maxBitcoinReservationAtoms ||
		!reservationTrade.MatchString(i.Trade) || !reservationProject.MatchString(i.Project) ||
		i.External == "" || len(i.External) > 128 || !utf8.ValidString(i.External) ||
		strings.ContainsFunc(i.External, unicode.IsControl) {
		return "", "", ErrReservationsUnavailable
	}

	// The filename is determined by the only receiving fields the chain can
	// distinguish. Order identity is committed by the contents, so a replay
	// with another trade or external reference still collides on the filename.
	key := sha256.Sum256([]byte("huetix.utxo.reservation.v1\x00" +
		network + "\x00" + i.Script + "\x00" + strconv.FormatInt(i.Atoms, 10)))
	encoded := hex.EncodeToString(key[:])
	identity := sha256.Sum256([]byte("huetix.utxo.reservation.invoice.v1\x00" +
		encoded + "\x00" + i.Trade + "\x00" + i.Project + "\x00" + i.External))
	return encoded + ".receipt", hex.EncodeToString(identity[:]) + "\n", nil
}
