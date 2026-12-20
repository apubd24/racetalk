// Package billing implements wallets, the immutable ledger, minute buckets, call rating for
// prepaid / postpaid / unlimited plans, subscription renewals and invoices.
package billing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/db"
)

var ErrInsufficientFunds = errors.New("insufficient balance")

// EnsureWallet creates the tenant wallet if missing.
func EnsureWallet(ctx context.Context, q db.Querier, tenantID, currency string, creditLimit int64) error {
	_, err := q.Exec(ctx, `INSERT INTO wallets(tenant_id,currency,credit_limit_minor) VALUES ($1,$2,$3)
		ON CONFLICT (tenant_id) DO NOTHING`, tenantID, currency, creditLimit)
	return err
}

type Entry struct {
	TenantID       string
	AmountMinor    int64 // + credit, - debit
	Kind           string
	Description    string
	RefType, RefID string
	IdempotencyKey string
	// AllowOverdraft lets a debit go below the credit limit (used for usage that already happened).
	AllowOverdraft bool
}

// Post writes one ledger entry and moves the wallet balance, exactly once per idempotency key.
// It returns the balance after the entry and whether this call created it.
func Post(ctx context.Context, tx pgx.Tx, e Entry) (int64, bool, error) {
	if e.IdempotencyKey == "" {
		return 0, false, errors.New("idempotency key required")
	}
	var bal, credit int64
	if err := tx.QueryRow(ctx, `SELECT balance_minor, credit_limit_minor FROM wallets WHERE tenant_id=$1 FOR UPDATE`, e.TenantID).
		Scan(&bal, &credit); err != nil {
		return 0, false, fmt.Errorf("wallet: %w", err)
	}
	var existing int64
	err := tx.QueryRow(ctx, `SELECT balance_after FROM ledger_entries WHERE idempotency_key=$1`, e.IdempotencyKey).Scan(&existing)
	if err == nil {
		return existing, false, nil
	}
	if !db.IsNoRows(err) {
		return 0, false, err
	}
	nb := bal + e.AmountMinor
	if e.AmountMinor < 0 && !e.AllowOverdraft && nb < -credit {
		return bal, false, ErrInsufficientFunds
	}
	if _, err := tx.Exec(ctx, `INSERT INTO ledger_entries(tenant_id,amount_minor,kind,description,ref_type,ref_id,idempotency_key,balance_after)
		VALUES ($1,$2,$3,$4,NULLIF($5,''),NULLIF($6,''),$7,$8)`,
		e.TenantID, e.AmountMinor, e.Kind, e.Description, e.RefType, e.RefID, e.IdempotencyKey, nb); err != nil {
		return 0, false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE wallets SET balance_minor=$2, updated_at=now() WHERE tenant_id=$1`, e.TenantID, nb); err != nil {
		return 0, false, err
	}
	return nb, true, nil
}

// GrantMinutes adds a minute bucket once per idempotency key.
func GrantMinutes(ctx context.Context, q db.Querier, tenantID, kind, scope, source string, minutes int, expires time.Time, key string) error {
	if minutes <= 0 {
		return nil
	}
	_, err := q.Exec(ctx, `INSERT INTO minute_balances(tenant_id,kind,scope,source,seconds_total,expires_at,idempotency_key)
		VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (idempotency_key) DO NOTHING`,
		tenantID, kind, scope, source, int64(minutes)*60, expires, key)
	return err
}

// scopeCovers says whether a bucket scope can pay for a call in callScope.
func scopeCovers(bucket, call string) bool {
	switch bucket {
	case "all":
		return true
	case "bd_all":
		return call == "bd_all" || call == "bd_mobile" || call == "onnet"
	default:
		return bucket == call
	}
}

// consumeSeconds takes up to want seconds from live buckets (soonest expiry first) and returns how many it took.
func consumeSeconds(ctx context.Context, tx pgx.Tx, tenantID, kind, callScope string, want int64, sources ...string) (int64, error) {
	if want <= 0 {
		return 0, nil
	}
	rows, err := tx.Query(ctx, `SELECT id, scope, source, seconds_total-seconds_used FROM minute_balances
		WHERE tenant_id=$1 AND kind=$2 AND now() BETWEEN starts_at AND expires_at AND seconds_used < seconds_total
		ORDER BY expires_at, id FOR UPDATE`, tenantID, kind)
	if err != nil {
		return 0, err
	}
	type bucket struct {
		id, scope, source string
		left              int64
	}
	var bs []bucket
	for rows.Next() {
		var b bucket
		if err := rows.Scan(&b.id, &b.scope, &b.source, &b.left); err != nil {
			rows.Close()
			return 0, err
		}
		bs = append(bs, b)
	}
	rows.Close()
	var took int64
	for _, b := range bs {
		if took >= want {
			break
		}
		if !scopeCovers(b.scope, callScope) {
			continue
		}
		if len(sources) > 0 && !hasPrefixAny(b.source, sources) {
			continue
		}
		n := min(b.left, want-took)
		if _, err := tx.Exec(ctx, `UPDATE minute_balances SET seconds_used=seconds_used+$2 WHERE id=$1`, b.id, n); err != nil {
			return took, err
		}
		took += n
	}
	return took, nil
}

func hasPrefixAny(s string, ps []string) bool {
	for _, p := range ps {
		if len(s) >= len(p) && s[:len(p)] == p {
			return true
		}
	}
	return false
}

type MinuteSummary struct {
	Kind        string    `json:"kind"`
	Scope       string    `json:"scope"`
	Source      string    `json:"source"`
	SecondsLeft int64     `json:"seconds_left"`
	Total       int64     `json:"seconds_total"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func Minutes(ctx context.Context, q db.Querier, tenantID string) ([]MinuteSummary, error) {
	rows, err := q.Query(ctx, `SELECT kind,scope,source,seconds_total-seconds_used,seconds_total,expires_at FROM minute_balances
		WHERE tenant_id=$1 AND expires_at > now() ORDER BY kind, expires_at`, tenantID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (MinuteSummary, error) {
		var m MinuteSummary
		err := r.Scan(&m.Kind, &m.Scope, &m.Source, &m.SecondsLeft, &m.Total, &m.ExpiresAt)
		return m, err
	})
	if out == nil {
		out = []MinuteSummary{}
	}
	return out, err
}
