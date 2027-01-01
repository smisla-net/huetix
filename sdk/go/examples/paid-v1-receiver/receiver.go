// Package paidv1receiver shows how a merchant keeps a paid-status read
// independent from its stock USD/USDT/BSC v1 webhook. It has no listener,
// persistence engine, credentials, or route for any other callback profile.
package paidv1receiver

import (
	"context"
	"errors"
	"net/http"

	"github.com/smisla-net/huetix/sdk/go"
	savedintent "github.com/smisla-net/huetix/sdk/go/examples/saved-intent"
)

var errUnconfirmed = errors.New("saved shop order could not be confirmed")

// Store is the merchant's own database/key-store adapter, not Huetix state.
// LoadIssued must return only a previously committed exact issuance binding
// from this project, with independently pinned frozen signing-key generation.
// Never create one from a GET or callback. FrozenV1Key returns only that
// project's exact version, never the current/default key or another project.
// CommitPaid rechecks that same saved issuance in the write transaction;
// persist one effect and exact receipt together, then read both back after
// COMMIT. On unknown COMMIT or an ambiguous readback, return an error.
type Store interface {
	LoadIssued(ctx context.Context, projectID, tradeID string) (savedintent.Binding, error)
	FrozenV1Key(ctx context.Context, projectID string, version int32) ([]byte, error)
	CommitPaid(context.Context, merchant.PaidV1Credit) (merchant.PaidV1CommitReceipt, error)
}

type Receiver struct {
	project string
	store   Store
	handler http.Handler
}

// New binds the server-configured project to one direct HTTPS authority
// and path. Use a non-nil receiver as the Handler of your TLS http.Server
// with bounded timeouts, never a buyer checkout or a forwarded HTTP route.
func New(project, authority, path string, store Store) (*Receiver, error) {
	if store == nil {
		return nil, errUnconfirmed
	}
	r := &Receiver{project: project, store: store}
	h, err := merchant.NewPaidV1Handler(merchant.PaidV1HandlerConfig{
		ProjectID: project, HTTPSAuthority: authority, Path: path,
		LookupSaved: r.lookup, CommitPaid: store.CommitPaid,
	})
	if err != nil {
		return nil, err
	}
	r.handler = h
	return r, nil
}

func (r *Receiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.handler.ServeHTTP(w, req)
}

func (r *Receiver) loaded(ctx context.Context, tradeID string) (savedintent.Binding, error) {
	if r == nil || r.store == nil || ctx == nil || ctx.Err() != nil || tradeID == "" {
		return savedintent.Binding{}, errUnconfirmed
	}
	s, err := r.store.LoadIssued(ctx, r.project, tradeID)
	if err != nil || ctx.Err() != nil || s.ProjectID != r.project || s.TradeID != tradeID || s.SigningKeyVersion <= 0 {
		return savedintent.Binding{}, errUnconfirmed
	}
	return s, nil
}

// ReadPaid is optional operator reconciliation. It performs ConfirmProject
// with one configured bearer followed by one read of the persisted reference,
// and compares the returned terms to the earlier frozen binding. An error is
// unknown, not unpaid. Paid does not prove callback delivery or merchant
// credit, and this read is not required on the callback path.
func (r *Receiver) ReadPaid(ctx context.Context, configuredReadBearer, savedTradeID string) (bool, error) {
	s, err := r.loaded(ctx, savedTradeID)
	if err != nil {
		return false, err
	}
	seen, err := savedintent.ReadSaved(ctx, configuredReadBearer, s.Intent, &s)
	if err != nil || !seen.Bound {
		return false, errUnconfirmed
	}
	return seen.Status == merchant.Paid, nil
}

func (r *Receiver) lookup(ctx context.Context, project, tradeID string) (merchant.PaidV1Binding, error) {
	if project != r.project {
		return merchant.PaidV1Binding{}, errUnconfirmed
	}
	s, err := r.loaded(ctx, tradeID)
	if err != nil {
		return merchant.PaidV1Binding{}, err
	}
	key, err := r.store.FrozenV1Key(ctx, r.project, s.SigningKeyVersion)
	if err != nil || ctx.Err() != nil || len(key) == 0 || len(key) > 4096 {
		return merchant.PaidV1Binding{}, errUnconfirmed
	}
	// These method/asset fields are the static saved-intent example profile;
	// retain the actual saved invoice terms, never terms from this delivery.
	chain, decimals := int64(56), int64(18)
	contract := savedintent.Token
	return merchant.PaidV1Binding{ProjectID: r.project, KeyVersion: int64(s.SigningKeyVersion),
		SigningKey: append([]byte(nil), key...), Saved: merchant.Order{
			TradeID: s.TradeID, ExternalOrderID: s.ExternalOrderID, Address: s.Recipient,
			TradeType: savedintent.Method, Fiat: "USD", Crypto: "USDT",
			Money: s.IssuedUSD, Amount: s.PayableUSDT, AmountRaw: &s.PayableAtomic,
			ExpiredAt: s.ExpiresAt, ChainID: &chain, Decimals: &decimals, TokenContract: &contract,
		}}, nil
}
