package settlement

import (
	"context"
	"database/sql"
	"time"
)

// This constructor is only for the explicitly selected read/drain profile.
// It is not an issuer, a scanner, an online schema fixer or a fallback.
// The startup owner still has to check the complete selected migration
// profile before choosing it; here we verify the needed scoped DB capability.
func NewFixedFiatReadDrainWorker(parent context.Context, db *sql.DB, legacy Materialize) (*Worker, error) {
	if parent == nil || db == nil || legacy == nil {
		return nil, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	const admission = `SELECT (
 current_user=session_user
 AND EXISTS (SELECT FROM huetix_m0.schema_migrations WHERE version=20 AND name='fixed-fiat-read-drain-v1'
    AND checksum='1559663262dc44b742e1edf9251ed7494213b40f97f01c45d3faae39a3715315' AND runtime_role=current_user)
 AND pg_catalog.has_table_privilege('huetix_m0.orders','SELECT')
 AND pg_catalog.has_column_privilege('huetix_m0.orders','status','UPDATE')
 AND NOT pg_catalog.has_column_privilege('huetix_m0.orders','status','UPDATE WITH GRANT OPTION')
 AND NOT pg_catalog.has_table_privilege('huetix_m0.orders','INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN')
 AND (SELECT pg_catalog.count(*)=2 AND pg_catalog.bool_and(NOT a.attnotnull AND
      NOT pg_catalog.has_column_privilege(a.attrelid,a.attnum,'INSERT,UPDATE,REFERENCES'))
    FROM pg_catalog.pg_attribute a WHERE a.attrelid='huetix_m0.orders'::pg_catalog.regclass
      AND a.attnum>0 AND NOT a.attisdropped AND a.attname IN ('fixed_fiat_terms_v1','fixed_fiat_callback_version'))
 AND pg_catalog.has_table_privilege('huetix_m0.fixed_fiat_callback_versions','SELECT')
 AND NOT pg_catalog.has_table_privilege('huetix_m0.fixed_fiat_callback_versions',
    'INSERT,UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES,MAINTAIN,SELECT WITH GRANT OPTION')
 AND NOT pg_catalog.has_any_column_privilege('huetix_m0.fixed_fiat_callback_versions','INSERT,UPDATE,REFERENCES')
) IS TRUE`
	var accepted bool
	if err := db.QueryRowContext(ctx, admission).Scan(&accepted); err != nil || !accepted {
		return nil, ErrInvalid
	}
	return &Worker{db: db, sign: legacy, fixedFiatReadDrain: true}, nil
}

// The profile changes only the projection of existing locked BSC candidates.
// Inbox identity, reconciliation, effects, signer and queue remain ordinary.
type fixedFiatReadDrainStore struct{ pgStore }
type fixedFiatReadDrainTx struct{ pgTx }

func (s fixedFiatReadDrainStore) InTx(ctx context.Context, fn func(Tx) error) error {
	return inBSCSettlementTx(ctx, s.db, func(tx *sql.Tx) error {
		return fn(fixedFiatReadDrainTx{pgTx{tx}})
	})
}

func (t fixedFiatReadDrainTx) LockOrders(ctx context.Context, e Event) (string, []Order, error) {
	return t.lockOrders(ctx, e, readFixedFiatReadDrainLockedOrders)
}

const fixedFiatReadDrainLockedOrders = `SELECT o.project_id,o.trade_id,o.external_order_id,o.chain_id,o.token_contract,o.recipient,
 trunc(o.payable_raw)::text,o.price_usd::text,o.rate_usd_per_usdt::text,o.payable_usdt::text,o.amount_policy,o.start_height,
 o.created_at,o.expires_at,o.status,coalesce(c.destination,''),o.callback_version::text,o.method,
 o.fixed_fiat_terms_v1::text,o.fixed_fiat_callback_version::text,o.base_usdt::text,o.adjustment_usdt::text,
 o.quote_source_version,o.quote_observed_at,b.project_id,b.version::text,b.profile` + bscLockedOrdersSource + `
 LEFT JOIN huetix_m0.fixed_fiat_callback_versions b
   ON b.project_id=o.project_id AND b.version=o.fixed_fiat_callback_version` + bscLockedOrdersPredicate

func readFixedFiatReadDrainLockedOrders(ctx context.Context, tx *sql.Tx, owner string, e Event) ([]Order, error) {
	return readFixedFiatProfileLockedOrders(ctx, tx, owner, e, false)
}

func readFixedFiatProfileLockedOrders(ctx context.Context, tx *sql.Tx, owner string, e Event, common bool) ([]Order, error) {
	sec := time.Unix(int64(e.BlockTime), 0).UTC()
	rows, err := tx.QueryContext(ctx, fixedFiatReadDrainLockedOrders,
		owner, e.Key.ChainID, e.Contract, e.Recipient, e.RawAmount, e.BlockHeight, sec.Add(time.Second), sec)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var orders []Order
	for rows.Next() {
		var o Order
		var price, rate, terms, version, base, adjustment, bindingProject, bindingVersion, bindingProfile sql.NullString
		var policy, status, method, revision string
		var observed time.Time
		if err := rows.Scan(&o.ProjectID, &o.TradeID, &o.ExternalID, &o.ChainID, &o.Contract,
			&o.Recipient, &o.RawAmount, &price, &rate, &o.FinalUSDT, &policy, &o.FirstHeight,
			&o.CreatedAt, &o.ExpiresAt, &status, &o.Callback.Destination, &o.Callback.KeyVersion, &method,
			&terms, &version, &base, &adjustment, &revision, &observed, &bindingProject,
			&bindingVersion, &bindingProfile); err != nil {
			return nil, err
		}
		switch status {
		case "waiting":
			o.State = Waiting
		case "paid":
			o.State = Paid
		case "expired":
			o.State = Expired
		case "cancelled":
			o.State = Cancelled
		default:
			return nil, ErrInvalid
		}

		if !terms.Valid && !version.Valid {
			if !price.Valid || bindingProject.Valid || bindingVersion.Valid || bindingProfile.Valid {
				return nil, ErrInvalid
			}
			switch policy {
			case CentPolicy:
				o.Policy = Cent
			case LegacyPolicy:
				o.Policy = LegacyWholeSecond
			default:
				return nil, ErrInvalid
			}
			o.PriceUSD = price.String
			o.Callback.KeyRef = "project-callback"
		} else {
			if !terms.Valid || !version.Valid || !base.Valid || !adjustment.Valid ||
				!bindingProject.Valid || !bindingVersion.Valid || !bindingProfile.Valid {
				return nil, ErrInvalid
			}
			locked := fixedFiatV2LockedRow{
				Order: o, Method: method, AmountPolicy: policy, SavedTerms: terms.String,
				LegacyUSDPrice: price.Valid, LegacyUSDRate: rate.Valid,
				FixedCallbackVersion: version.String, BindingProject: bindingProject.String,
				BindingVersion: bindingVersion.String, BindingProfile: bindingProfile.String,
				BaseUSDT: base.String, AdjustmentUSDT: adjustment.String, SourceRevision: revision,
				SourceObservedAt: observed,
			}
			// The same locked stock candidate is always considered. An
			// unknown/misbound profile is a hard error, never legacy.
			if common && locked.BindingProfile == manualFiatPaidV3Profile {
				o, err = qualifyManualFiatV2(owner, locked)
			} else {
				o, err = qualifyFixedFiatV2(owner, locked)
			}
			if err != nil {
				return nil, err
			}
		}
		orders = append(orders, o)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return orders, nil
}
