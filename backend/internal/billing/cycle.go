package billing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/apubd24/racetalk/backend/internal/catalogue"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/events"
)

// PeriodEnd adds one billing cycle.
func PeriodEnd(start time.Time, cycle string) time.Time {
	if cycle == "yearly" {
		return start.AddDate(1, 0, 0)
	}
	return start.AddDate(0, 1, 0)
}

// PriceFor returns the subscription fee for one period.
func PriceFor(p *catalogue.Package, cycle string, seats int) int64 {
	price := p.PriceMonthlyMinor
	if cycle == "yearly" && p.PriceYearlyMinor > 0 {
		price = p.PriceYearlyMinor
	} else if cycle == "yearly" {
		price = p.PriceMonthlyMinor * 12
	}
	if p.PerSeat {
		price *= int64(max(seats, 1))
	}
	return price
}

// VAT returns VAT on an amount at pct percent, rounded half up.
func VAT(amount int64, pct int) int64 { return (amount*int64(pct) + 50) / 100 }

// GrantPeriodMinutes gives the package's included voice/AI minutes (and the fair-use bucket for unlimited plans).
func GrantPeriodMinutes(ctx context.Context, q db.Querier, tenantID, subID string, p *catalogue.Package, seats int, start, end time.Time) error {
	key := fmt.Sprintf("sub:%s:%s", subID, start.UTC().Format("20060102"))
	mult := 1
	if p.PerSeat {
		mult = max(seats, 1)
	}
	if err := GrantMinutes(ctx, q, tenantID, "voice", "bd_all", "package:"+p.Code, p.IncludedVoiceMinutes*mult, end, key+":voice"); err != nil {
		return err
	}
	if err := GrantMinutes(ctx, q, tenantID, "ai", "bd_all", "package:"+p.Code, p.IncludedAIMinutes*mult, end, key+":ai"); err != nil {
		return err
	}
	if p.BillingMode == "unlimited" && p.FairUseMinutes != nil {
		scope, _ := p.Entitlements["unlimited_scope"].(string)
		if scope == "" {
			scope = "bd_all"
		}
		if err := GrantMinutes(ctx, q, tenantID, "voice", scope, "fair_use", *p.FairUseMinutes, end, key+":fairuse"); err != nil {
			return err
		}
	}
	return nil
}

// StartSubscription creates the tenant's wallet credit limit, subscription and period minutes.
// paidUpfront: the first period was paid by gateway (signup) so no wallet debit is made for it.
func StartSubscription(ctx context.Context, tx pgx.Tx, tenantID string, p *catalogue.Package, cycle string, seats int, trial bool, signupID string) (string, error) {
	now := time.Now()
	end := PeriodEnd(now, cycle)
	status := "active"
	var trialEnds *time.Time
	if trial {
		status = "trialing"
		t := now.AddDate(0, 0, max(p.TrialDays, 1))
		trialEnds, end = &t, t
	}
	if err := EnsureWallet(ctx, tx, tenantID, p.Currency, p.CreditLimitMinor); err != nil {
		return "", err
	}
	var subID string
	err := tx.QueryRow(ctx, `SELECT id FROM subscriptions WHERE tenant_id=$1 AND status IN ('trialing','active','past_due')`, tenantID).Scan(&subID)
	if err == nil {
		return subID, nil // idempotent
	}
	if !db.IsNoRows(err) {
		return "", err
	}
	if err := tx.QueryRow(ctx, `INSERT INTO subscriptions(tenant_id,package_version_id,billing_cycle,seats,status,trial_ends_at,current_period_start,current_period_end)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING id`, tenantID, p.VersionID, cycle, seats, status, trialEnds, now, end).Scan(&subID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE package_versions SET frozen=true WHERE id=$1`, p.VersionID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE tenants SET billing_mode=$2 WHERE id=$1`, tenantID, p.BillingMode); err != nil {
		return "", err
	}
	if trial && p.TrialCreditMinor > 0 {
		if _, _, err := Post(ctx, tx, Entry{TenantID: tenantID, AmountMinor: p.TrialCreditMinor, Kind: "trial_credit",
			Description: "Free trial call credit", IdempotencyKey: "trial_credit:" + tenantID}); err != nil {
			return "", err
		}
	}
	if err := GrantPeriodMinutes(ctx, tx, tenantID, subID, p, seats, now, end); err != nil {
		return "", err
	}
	return subID, nil
}

// InvoiceLine is one invoice row.
type InvoiceLine struct {
	Description string `json:"description"`
	Quantity    int    `json:"quantity"`
	UnitMinor   int64  `json:"unit_minor"`
}

// CreateInvoice writes an invoice with VAT on top of the lines. Returns id and number.
func CreateInvoice(ctx context.Context, q db.Querier, tenantID, kind, status string, lines []InvoiceLine, vatPct int, periodStart, periodEnd *time.Time, due *time.Time) (string, string, int64, error) {
	var sub int64
	for _, l := range lines {
		sub += l.UnitMinor * int64(max(l.Quantity, 1))
	}
	vat := VAT(sub, vatPct)
	var seq int64
	if err := q.QueryRow(ctx, `SELECT nextval('invoice_number_seq')`).Scan(&seq); err != nil {
		return "", "", 0, err
	}
	number := fmt.Sprintf("RT-%d-%06d", time.Now().Year(), seq)
	var paidAt *time.Time
	if status == "paid" {
		n := time.Now()
		paidAt = &n
	}
	var id string
	if err := q.QueryRow(ctx, `INSERT INTO invoices(tenant_id,number,kind,period_start,period_end,status,subtotal_minor,vat_minor,total_minor,due_at,paid_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING id`,
		tenantID, number, kind, periodStart, periodEnd, status, sub, vat, sub+vat, due, paidAt).Scan(&id); err != nil {
		return "", "", 0, err
	}
	for _, l := range lines {
		qty := max(l.Quantity, 1)
		if _, err := q.Exec(ctx, `INSERT INTO invoice_lines(invoice_id,description,quantity,unit_minor,amount_minor) VALUES ($1,$2,$3,$4,$5)`,
			id, l.Description, qty, l.UnitMinor, l.UnitMinor*int64(qty)); err != nil {
			return "", "", 0, err
		}
	}
	return id, number, sub + vat, nil
}

// RenewDue advances every subscription whose period has ended. Safe to run repeatedly (cron every few minutes).
func RenewDue(ctx context.Context, pool *pgxpool.Pool, vatPct int, now time.Time) (int, error) {
	rows, err := pool.Query(ctx, `SELECT id FROM subscriptions WHERE status IN ('trialing','active','past_due') AND current_period_end <= $1`, now)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		if err := db.InTx(ctx, pool, func(tx pgx.Tx) error { return renewOne(ctx, tx, id, vatPct, now) }); err != nil {
			slog.Error("renewal failed", "subscription", id, "err", err)
			continue
		}
		n++
	}
	return n, nil
}

func renewOne(ctx context.Context, tx pgx.Tx, subID string, vatPct int, now time.Time) error {
	var tenantID, pvID, cycle, status string
	var seats int
	var start, end time.Time
	var cancel bool
	if err := tx.QueryRow(ctx, `SELECT tenant_id, package_version_id, billing_cycle, seats, status, current_period_start, current_period_end, cancel_at_period_end
		FROM subscriptions WHERE id=$1 FOR UPDATE`, subID).Scan(&tenantID, &pvID, &cycle, &seats, &status, &start, &end, &cancel); err != nil {
		return err
	}
	if end.After(now) {
		return nil
	}
	p, err := catalogue.ByVersionID(ctx, tx, pvID)
	if err != nil {
		return err
	}
	if status == "trialing" || cancel {
		// Trial ended without upgrade (upgrade replaces the subscription), or customer cancelled.
		if _, err := tx.Exec(ctx, `UPDATE subscriptions SET status='expired' WHERE id=$1`, subID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE tenants SET status='suspended', updated_at=now() WHERE id=$1 AND status<>'archived'`, tenantID); err != nil {
			return err
		}
		return events.Emit(ctx, tx, &tenantID, "subscription.expired", map[string]any{"subscription_id": subID, "trial": status == "trialing"})
	}
	fee := PriceFor(p, cycle, seats)
	newEnd := PeriodEnd(end, cycle)
	periodKey := end.UTC().Format("20060102")
	vat := VAT(fee, vatPct)
	lines := []InvoiceLine{{Description: fmt.Sprintf("%s (%s)", p.Name, cycle), Quantity: 1, UnitMinor: fee}}

	switch p.BillingMode {
	case "postpaid":
		// Fee goes on the account; usage already debited as it happened. Invoice what is owed.
		if fee > 0 {
			if _, _, err := Post(ctx, tx, Entry{TenantID: tenantID, AmountMinor: -(fee + vat), Kind: "subscription",
				Description: p.Name + " renewal incl. VAT", RefType: "subscription", RefID: subID,
				IdempotencyKey: "renew:" + subID + ":" + periodKey, AllowOverdraft: true}); err != nil {
				return err
			}
		}
		var usage int64
		tx.QueryRow(ctx, `SELECT COALESCE(-sum(amount_minor),0) FROM ledger_entries WHERE tenant_id=$1 AND kind='usage' AND created_at >= $2 AND created_at < $3`,
			tenantID, start, end).Scan(&usage)
		if usage > 0 {
			lines = append(lines, InvoiceLine{Description: "Call usage " + start.Format("02 Jan") + " - " + end.Format("02 Jan 2006"), Quantity: 1, UnitMinor: usage})
		}
		due := now.AddDate(0, 0, 10)
		ps, pe := start, end
		if _, _, _, err := CreateInvoice(ctx, tx, tenantID, "postpaid_usage", "open", lines, vatPct, &ps, &pe, &due); err != nil {
			return err
		}
	default: // prepaid and unlimited: fee is taken in advance from the wallet
		if fee > 0 {
			_, _, err := Post(ctx, tx, Entry{TenantID: tenantID, AmountMinor: -(fee + vat), Kind: "subscription",
				Description: p.Name + " renewal incl. VAT", RefType: "subscription", RefID: subID,
				IdempotencyKey: "renew:" + subID + ":" + periodKey})
			if errors.Is(err, ErrInsufficientFunds) {
				// Grace: past_due for 3 days, then suspend. Period does not advance until paid.
				if status != "past_due" {
					if _, err := tx.Exec(ctx, `UPDATE subscriptions SET status='past_due' WHERE id=$1`, subID); err != nil {
						return err
					}
					return events.Emit(ctx, tx, &tenantID, "subscription.past_due", map[string]any{"subscription_id": subID, "amount_minor": fee + vat})
				}
				if now.Sub(end) > 72*time.Hour {
					if _, err := tx.Exec(ctx, `UPDATE tenants SET status='suspended', updated_at=now() WHERE id=$1 AND status='active'`, tenantID); err != nil {
						return err
					}
					return events.Emit(ctx, tx, &tenantID, "tenant.suspended", map[string]any{"reason": "renewal_unpaid"})
				}
				return nil
			}
			if err != nil {
				return err
			}
			ps, pe := end, newEnd
			if _, _, _, err := CreateInvoice(ctx, tx, tenantID, "subscription", "paid", lines, vatPct, &ps, &pe, nil); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE subscriptions SET status='active', current_period_start=$2, current_period_end=$3 WHERE id=$1`, subID, end, newEnd); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE tenants SET status='active' WHERE id=$1 AND status='suspended'`, tenantID); err != nil {
		return err
	}
	if err := GrantPeriodMinutes(ctx, tx, tenantID, subID, p, seats, end, newEnd); err != nil {
		return err
	}
	return events.Emit(ctx, tx, &tenantID, "subscription.renewed", map[string]any{"subscription_id": subID, "period_end": newEnd})
}

// SuspendOverdue suspends postpaid tenants with invoices overdue by more than graceDays.
func SuspendOverdue(ctx context.Context, pool *pgxpool.Pool, graceDays int) (int64, error) {
	if _, err := pool.Exec(ctx, `UPDATE invoices SET status='overdue' WHERE status='open' AND due_at < now()`); err != nil {
		return 0, err
	}
	tag, err := pool.Exec(ctx, `UPDATE tenants SET status='suspended', updated_at=now() WHERE status='active' AND id IN
		(SELECT tenant_id FROM invoices WHERE status='overdue' AND due_at < now() - make_interval(days => $1))`, graceDays)
	return tag.RowsAffected(), err
}

// BuyBundleFromWallet debits the wallet and grants the minute bucket.
func BuyBundleFromWallet(ctx context.Context, tx pgx.Tx, tenantID string, b *catalogue.Bundle, vatPct int, key string) error {
	vat := VAT(b.PriceMinor, vatPct)
	if _, _, err := Post(ctx, tx, Entry{TenantID: tenantID, AmountMinor: -(b.PriceMinor + vat), Kind: "bundle",
		Description: b.Name + " incl. VAT", RefType: "bundle", RefID: b.Code, IdempotencyKey: "bundle:" + key}); err != nil {
		return err
	}
	if err := GrantMinutes(ctx, tx, tenantID, b.Kind, b.Scope, "bundle:"+b.Code, b.Minutes, time.Now().AddDate(0, 0, b.ValidityDays), "bundle:"+key); err != nil {
		return err
	}
	_, _, _, err := CreateInvoice(ctx, tx, tenantID, "bundle", "paid", []InvoiceLine{{Description: b.Name, Quantity: 1, UnitMinor: b.PriceMinor}}, vatPct, nil, nil, nil)
	return err
}

// SettleOpenInvoices marks open/overdue postpaid invoices paid, oldest first, when the wallet is no longer negative.
func SettleOpenInvoices(ctx context.Context, tx pgx.Tx, tenantID string) error {
	var bal int64
	if err := tx.QueryRow(ctx, `SELECT balance_minor FROM wallets WHERE tenant_id=$1`, tenantID).Scan(&bal); err != nil {
		return err
	}
	if bal < 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE invoices SET status='paid', paid_at=now() WHERE tenant_id=$1 AND kind='postpaid_usage' AND status IN ('open','overdue')`, tenantID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE tenants SET status='active' WHERE id=$1 AND status='suspended'
		AND EXISTS (SELECT 1 FROM subscriptions WHERE tenant_id=$1 AND status IN ('active','past_due'))`, tenantID)
	return err
}
