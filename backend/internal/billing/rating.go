package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/db"
)

// Plan is the billing view of a tenant: mode, rate plan and entitlements from its live subscription.
type Plan struct {
	TenantID       string
	TenantStatus   string
	BillingMode    string
	RatePlan       string
	PackageCode    string
	SubStatus      string
	Entitlements   map[string]any
	Limits         map[string]int
	FairUseMinutes *int
}

func PlanOf(ctx context.Context, q db.Querier, tenantID string) (*Plan, error) {
	p := &Plan{TenantID: tenantID}
	var ent, lim []byte
	err := q.QueryRow(ctx, `SELECT t.status, t.billing_mode, v.rate_plan_code, pk.code, s.status, v.entitlements, v.limits, v.fair_use_minutes
		FROM tenants t
		JOIN subscriptions s ON s.tenant_id=t.id AND s.status IN ('trialing','active','past_due')
		JOIN package_versions v ON v.id=s.package_version_id
		JOIN packages pk ON pk.id=v.package_id
		WHERE t.id=$1`, tenantID).Scan(&p.TenantStatus, &p.BillingMode, &p.RatePlan, &p.PackageCode, &p.SubStatus, &ent, &lim, &p.FairUseMinutes)
	if err != nil {
		return nil, err
	}
	json.Unmarshal(ent, &p.Entitlements)
	json.Unmarshal(lim, &p.Limits)
	// effective limits include add-on overrides stored in entitlements table
	rows, err := q.Query(ctx, `SELECT key, value FROM entitlements WHERE tenant_id=$1`, tenantID)
	if err == nil {
		for rows.Next() {
			var k string
			var v []byte
			if rows.Scan(&k, &v) == nil {
				if strings.HasPrefix(k, "limit.") {
					var n int
					json.Unmarshal(v, &n)
					p.Limits[strings.TrimPrefix(k, "limit.")] = n
				} else {
					var x any
					json.Unmarshal(v, &x)
					p.Entitlements[k] = x
				}
			}
		}
		rows.Close()
	}
	return p, nil
}

func (p *Plan) Bool(key string) bool {
	v, _ := p.Entitlements[key].(bool)
	return v
}

func (p *Plan) Limit(key string) int {
	if p.Limits == nil {
		return 0
	}
	return p.Limits[key]
}

// Rate is a matched tariff row.
type Rate struct {
	Prefix      string
	Scope       string
	PerMinMinor int64
	ConnectFee  int64
	MinSeconds  int
	Increment   int
}

// NormalizeBD turns local BD formats into E.164 without '+': 017..., 01..., 09..., +880... -> 880...
func NormalizeBD(n string) string {
	n = strings.TrimSpace(strings.TrimPrefix(n, "+"))
	n = strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, n)
	switch {
	case strings.HasPrefix(n, "880"):
		return n
	case strings.HasPrefix(n, "00"):
		return n[2:]
	case strings.HasPrefix(n, "0"):
		return "88" + n
	}
	return n
}

// LookupRate finds the longest matching prefix in the plan.
func LookupRate(ctx context.Context, q db.Querier, plan, number string) (*Rate, error) {
	var r Rate
	err := q.QueryRow(ctx, `SELECT r.prefix, r.scope, r.rate_per_min_minor, r.connect_fee_minor, r.min_seconds, r.increment_seconds
		FROM rates r JOIN rate_plans p ON p.id=r.rate_plan_id
		WHERE p.code=$1 AND $2 LIKE r.prefix || '%' ORDER BY length(r.prefix) DESC LIMIT 1`, plan, number).
		Scan(&r.Prefix, &r.Scope, &r.PerMinMinor, &r.ConnectFee, &r.MinSeconds, &r.Increment)
	if err != nil {
		if db.IsNoRows(err) {
			return nil, fmt.Errorf("no rate for %s in plan %s", number, plan)
		}
		return nil, err
	}
	return &r, nil
}

// BillableSeconds applies minimum and increment rounding.
func BillableSeconds(billsec, minSec, inc int) int64 {
	if billsec <= 0 {
		return 0
	}
	s := max(billsec, minSec)
	if inc > 1 {
		s = ((s + inc - 1) / inc) * inc
	}
	return int64(s)
}

// CostMinor = ceil(per_min * seconds / 60).
func CostMinor(perMin int64, seconds int64) int64 {
	return (perMin*seconds + 59) / 60
}

// AIOverageMinor is charged per AI minute beyond the AI buckets (illustrative, set per package via entitlement ai_overage_minor).
const AIOverageMinor = 1500

type CDR struct {
	CallID       string     `json:"call_id"`
	TenantID     string     `json:"tenant_id"`
	Module       string     `json:"module"`
	Direction    string     `json:"direction"`
	Src          string     `json:"src"`
	Dst          string     `json:"dst"`
	StartedAt    time.Time  `json:"started_at"`
	AnsweredAt   *time.Time `json:"answered_at,omitempty"`
	EndedAt      time.Time  `json:"ended_at"`
	Billsec      int        `json:"billsec"`
	AISeconds    int        `json:"ai_seconds"`
	Disposition  string     `json:"disposition"`
	RecordingKey string     `json:"recording_key,omitempty"`
}

type RatingResult struct {
	CallID        string `json:"call_id"`
	CostMinor     int64  `json:"cost_minor"`
	BundleSeconds int64  `json:"bundle_seconds"`
	AICostMinor   int64  `json:"ai_cost_minor"`
	Prefix        string `json:"rate_prefix"`
	Duplicate     bool   `json:"duplicate"`
}

// RateCDR stores and rates a finished call exactly once (by call_id). Unanswered calls cost 0.
// Order of payment: unlimited fair-use bucket (unlimited plans, in scope) -> included/bundle minutes -> wallet.
func RateCDR(ctx context.Context, tx pgx.Tx, c CDR) (*RatingResult, error) {
	res := &RatingResult{CallID: c.CallID}
	tag, err := tx.Exec(ctx, `INSERT INTO cdrs(tenant_id,call_id,module,direction,src,dst,started_at,answered_at,ended_at,billsec,disposition,ai_seconds,recording_key)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,NULLIF($13,'')) ON CONFLICT (call_id) DO NOTHING`,
		c.TenantID, c.CallID, c.Module, c.Direction, c.Src, c.Dst, c.StartedAt, c.AnsweredAt, c.EndedAt, c.Billsec, c.Disposition, c.AISeconds, c.RecordingKey)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		res.Duplicate = true
		err := tx.QueryRow(ctx, `SELECT cost_minor, bundle_seconds, COALESCE(rate_prefix,'') FROM cdrs WHERE call_id=$1`, c.CallID).
			Scan(&res.CostMinor, &res.BundleSeconds, &res.Prefix)
		return res, err
	}
	plan, err := PlanOf(ctx, tx, c.TenantID)
	if err != nil {
		return nil, fmt.Errorf("plan: %w", err)
	}

	// Voice leg: only outbound answered calls to the PSTN are charged. Internal and inbound are free.
	if c.Direction == "outbound" && c.Billsec > 0 {
		dst := NormalizeBD(c.Dst)
		rate, err := LookupRate(ctx, tx, plan.RatePlan, dst)
		if err != nil {
			return nil, err
		}
		res.Prefix = rate.Prefix
		secs := BillableSeconds(c.Billsec, rate.MinSeconds, rate.Increment)
		left := secs
		if plan.BillingMode == "unlimited" {
			us, _ := plan.Entitlements["unlimited_scope"].(string)
			if us != "" && scopeCovers(us, rate.Scope) {
				took, err := consumeSeconds(ctx, tx, c.TenantID, "voice", rate.Scope, left, "fair_use")
				if err != nil {
					return nil, err
				}
				left -= took
				res.BundleSeconds += took
			}
		}
		took, err := consumeSeconds(ctx, tx, c.TenantID, "voice", rate.Scope, left, "package:", "bundle:", "trial")
		if err != nil {
			return nil, err
		}
		left -= took
		res.BundleSeconds += took
		if left > 0 {
			res.CostMinor = CostMinor(rate.PerMinMinor, left) + rate.ConnectFee
		}
	}
	// AI leg: AI minutes are billed per started minute from AI buckets, then overage.
	if c.AISeconds > 0 {
		aiSecs := BillableSeconds(c.AISeconds, 0, 60)
		took, err := consumeSeconds(ctx, tx, c.TenantID, "ai", "bd_all", aiSecs)
		if err != nil {
			return nil, err
		}
		if rem := aiSecs - took; rem > 0 {
			over := int64(AIOverageMinor)
			if v, ok := plan.Entitlements["ai_overage_minor"].(float64); ok {
				over = int64(v)
			}
			res.AICostMinor = CostMinor(over, rem)
		}
	}
	total := res.CostMinor + res.AICostMinor
	if total > 0 {
		if _, _, err := Post(ctx, tx, Entry{
			TenantID: c.TenantID, AmountMinor: -total, Kind: "usage",
			Description: fmt.Sprintf("%s call to %s (%ds)", c.Module, c.Dst, c.Billsec),
			RefType:     "cdr", RefID: c.CallID, IdempotencyKey: "cdr:" + c.CallID, AllowOverdraft: true,
		}); err != nil {
			return nil, err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE cdrs SET cost_minor=$2, bundle_seconds=$3, rate_prefix=NULLIF($4,''), rated_at=now() WHERE call_id=$1`,
		c.CallID, total, res.BundleSeconds, res.Prefix)
	res.CostMinor = total
	return res, err
}

// Authorization is the pre-call answer given to the media layer (ARI app / Kamailio).
type Authorization struct {
	Allowed    bool   `json:"allowed"`
	Reason     string `json:"reason,omitempty"`
	MaxSeconds int64  `json:"max_seconds"`
	Scope      string `json:"scope,omitempty"`
}

// Authorize decides whether a tenant may place an outbound call to dst and for how long.
func Authorize(ctx context.Context, q db.Querier, tenantID, dst string) (*Authorization, error) {
	plan, err := PlanOf(ctx, q, tenantID)
	if err != nil {
		return &Authorization{Allowed: false, Reason: "no_active_subscription"}, nil
	}
	if plan.TenantStatus == "suspended" || plan.TenantStatus == "archived" {
		return &Authorization{Reason: "tenant_" + plan.TenantStatus}, nil
	}
	n := NormalizeBD(dst)
	rate, err := LookupRate(ctx, q, plan.RatePlan, n)
	if err != nil {
		return &Authorization{Reason: "no_route"}, nil
	}
	if plan.Bool("bd_calls_only") && !strings.HasPrefix(n, "880") {
		return &Authorization{Reason: "international_blocked"}, nil
	}
	var bal, reserved, credit int64
	if err := q.QueryRow(ctx, `SELECT balance_minor, reserved_minor, credit_limit_minor FROM wallets WHERE tenant_id=$1`, tenantID).
		Scan(&bal, &reserved, &credit); err != nil {
		return nil, err
	}
	var bucketSecs int64
	q.QueryRow(ctx, `SELECT COALESCE(sum(seconds_total-seconds_used),0) FROM minute_balances
		WHERE tenant_id=$1 AND kind='voice' AND now() BETWEEN starts_at AND expires_at
		AND (scope='all' OR scope=$2 OR (scope='bd_all' AND $2 IN ('bd_all','bd_mobile','onnet')))`, tenantID, rate.Scope).Scan(&bucketSecs)
	spendable := bal - reserved + credit
	var walletSecs int64
	if rate.PerMinMinor > 0 && spendable > 0 {
		walletSecs = spendable * 60 / rate.PerMinMinor
	}
	maxSecs := bucketSecs + walletSecs
	const hardCap = 4 * 3600
	if maxSecs > hardCap {
		maxSecs = hardCap
	}
	if maxSecs < 10 {
		return &Authorization{Reason: "insufficient_balance", Scope: rate.Scope}, nil
	}
	return &Authorization{Allowed: true, MaxSeconds: maxSecs, Scope: rate.Scope}, nil
}
