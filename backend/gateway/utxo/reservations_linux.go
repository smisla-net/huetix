//go:build linux

package utxo

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

type reservationFileID struct {
	device uint64
	inode  uint64
}

func reservationID(stat unix.Stat_t) reservationFileID {
	return reservationFileID{device: uint64(stat.Dev), inode: uint64(stat.Ino)}
}

// Reservations binds issuance to a separate, private, operator-provisioned
// local volume. Keep it outside PostgreSQL snapshots, and preserve all its
// receipts across upgrades, restarts and restore. If the volume and database
// are rolled back together, neither can prove that older invoices are absent.
type Reservations struct {
	directory string
	network   string
	format    string
	dirID     reservationFileID
	formatID  reservationFileID

	mu   sync.Mutex
	hold bool
}

// OpenReservations verifies both directions: every SQL invoice on the
// selected network needs its exact receipt, and every receipt needs a matching
// invoice. Call before issuance is enabled and with other issuers quiesced.
// A crash between the file sync and SQL COMMIT requires reconciliation.
func OpenReservations(parent context.Context, db *sql.DB, directory, network string) (*Reservations, error) {
	if parent == nil || db == nil {
		return nil, ErrReservationsUnavailable
	}
	format := reservationFormat(network)
	if format == "" {
		return nil, ErrReservationsUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 25*time.Second)
	defer cancel()

	dir, dirID, err := openReservationDirectory(directory)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	formatID, err := readReservationFile(dir, reservationFormatFile, format, 0600)
	if err != nil {
		return nil, err
	}

	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, ErrReservationsUnavailable
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT script,atoms,trade_id,project_id,external_order_id
 FROM huetix_utxo.invoices WHERE network=$1 LIMIT $2`, network, maxReservationAuditRows+1)
	if err != nil {
		return nil, ErrReservationsUnavailable
	}
	defer rows.Close()

	count := 0
	for rows.Next() {
		i := Invoice{Network: network}
		count++
		if count > maxReservationAuditRows || ctx.Err() != nil ||
			rows.Scan(&i.Script, &i.Atoms, &i.Trade, &i.Project, &i.External) != nil {
			return nil, ErrReservationsUnavailable
		}
		name, payload, err := reservationReceipt(network, i)
		if err != nil {
			return nil, err
		}
		if _, err = readReservationFile(dir, name, payload, 0400); err != nil {
			return nil, err
		}
	}
	if rows.Err() != nil || auditReservationEntries(ctx, dir, count) != nil || tx.Commit() != nil {
		return nil, ErrReservationsUnavailable
	}

	return &Reservations{directory: directory, network: network, format: format, dirID: dirID, formatID: formatID}, nil
}

// Reserve creates and syncs the receipt before the surrounding SQL transaction
// commits. Call only for new invoices, after verifying authorization and all
// other fallible SQL work. An existing path is never overwritten or reused.
func (s *Reservations) Reserve(ctx context.Context, invoice Invoice) error {
	if s == nil || ctx == nil || ctx.Err() != nil {
		return ErrReservationsUnavailable
	}
	name, payload, err := reservationReceipt(s.network, invoice)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hold || ctx.Err() != nil {
		return ErrReservationsUnavailable
	}
	if err := s.writeReceipt(ctx, name, payload); err != nil {
		s.hold = true
		return err
	}
	return nil
}

func (s *Reservations) writeReceipt(ctx context.Context, name, payload string) error {
	dir, dirID, err := openReservationDirectory(s.directory)
	if err != nil {
		return err
	}
	defer dir.Close()
	if dirID != s.dirID {
		return ErrReservationsUnavailable
	}
	formatID, err := readReservationFile(dir, reservationFormatFile, s.format, 0600)
	if err != nil || formatID != s.formatID || ctx.Err() != nil {
		return ErrReservationsUnavailable
	}

	const flags = unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Openat(int(dir.Fd()), name, flags, 0400)
	if err != nil {
		return ErrReservationsUnavailable
	}
	f := os.NewFile(uintptr(fd), name)
	// Leave incomplete entries in place. Removing one on any error can reopen
	// a combination already recorded by a concurrent or uncertain operation.
	n, writeErr := f.WriteString(payload)
	modeErr := f.Chmod(0400)
	syncErr := f.Sync()
	closeErr := f.Close()
	if n != len(payload) || writeErr != nil || modeErr != nil || syncErr != nil || closeErr != nil ||
		dir.Sync() != nil || ctx.Err() != nil {
		return ErrReservationsUnavailable
	}
	return nil
}

func openReservationDirectory(path string) (*os.File, reservationFileID, error) {
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	var zero reservationFileID
	if path == "/" || !filepath.IsAbs(path) || filepath.Clean(path) != path || len(path) >= 4096 {
		return nil, zero, ErrReservationsUnavailable
	}
	fd, err := unix.Open("/", flags, 0)
	if err != nil {
		return nil, zero, ErrReservationsUnavailable
	}
	uid := uint32(os.Geteuid())
	parts := strings.Split(path[1:], "/")
	for _, part := range parts {
		var parent unix.Stat_t
		if unix.Fstat(fd, &parent) != nil || !safeReservationAncestor(parent, uid) {
			unix.Close(fd)
			return nil, zero, ErrReservationsUnavailable
		}
		next, err := unix.Openat(fd, part, flags, 0)
		unix.Close(fd)
		if err != nil {
			return nil, zero, ErrReservationsUnavailable
		}
		fd = next
	}
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Uid != uid || st.Mode&07777 != 0700 {
		unix.Close(fd)
		return nil, zero, ErrReservationsUnavailable
	}
	return os.NewFile(uintptr(fd), path), reservationID(st), nil
}

func safeReservationAncestor(st unix.Stat_t, uid uint32) bool {
	// A root-owned sticky parent such as /tmp protects a root- or service-owned
	// child against replacement. Each subsequent component is opened without
	// symlink traversal and validated before descending.
	return (st.Uid == 0 || st.Uid == uid) &&
		(st.Mode&0022 == 0 || st.Uid == 0 && st.Mode&unix.S_ISVTX != 0)
}

func readReservationFile(dir *os.File, name, expected string, mode uint32) (reservationFileID, error) {
	const flags = unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	var zero reservationFileID
	fd, err := unix.Openat(int(dir.Fd()), name, flags, 0)
	if err != nil {
		return zero, ErrReservationsUnavailable
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG ||
		st.Mode&07777 != mode || st.Nlink != 1 || st.Uid != uint32(os.Geteuid()) || st.Size != int64(len(expected)) {
		return zero, ErrReservationsUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(f, int64(len(expected))+1))
	if err != nil || string(raw) != expected {
		return zero, ErrReservationsUnavailable
	}
	return reservationID(st), nil
}

func auditReservationEntries(ctx context.Context, dir *os.File, expected int) error {
	// Each invoice's unique file was already checked by exact name and digest.
	// Counting the remaining directory entries detects extra or partial files
	// without building an index or permitting unbounded directory allocations.
	var count int
	seenFormat := false
	for {
		names, err := dir.Readdirnames(128)
		if ctx.Err() != nil {
			return ErrReservationsUnavailable
		}
		for _, name := range names {
			if name == reservationFormatFile {
				seenFormat = true
				continue
			}
			count++
			if count > expected {
				return ErrReservationsUnavailable
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return ErrReservationsUnavailable
		}
	}
	if !seenFormat || count != expected {
		return ErrReservationsUnavailable
	}
	return nil
}
