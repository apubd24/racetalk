// Package catalogue owns packages, versions, add-ons, minute bundles, rate plans and the number inventory.
// The public website and signup read prices only from here.
package catalogue

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/httpx"
)

// ---------------------------------------------------------------- seed file model

type seedFile struct {
	Currency   string        `yaml:"currency"`
	Packages   []seedPackage `yaml:"packages"`
	Addons     []struct {
		Code     string  `yaml:"code"`
		Name     string  `yaml:"name"`
		Unit     string  `yaml:"unit"`
		Quantity int     `yaml:"quantity"`
		Price    float64 `yaml:"price"`
	} `yaml:"addons"`
	Bundles []struct {
		Code     string  `yaml:"code"`
		Name     string  `yaml:"name"`
		Kind     string  `yaml:"kind"`
		Minutes  int     `yaml:"minutes"`
		Scope    string  `yaml:"scope"`
		Validity int     `yaml:"validity_days"`
		Price    float64 `yaml:"price"`
	} `yaml:"minute_bundles"`
	RatePlans []struct {
		Code  string `yaml:"code"`
		Name  string `yaml:"name"`
		Rates []struct {
			Prefix      string  `yaml:"prefix"`
			Description string  `yaml:"description"`
			Scope       string  `yaml:"scope"`
			Rate        float64 `yaml:"rate"`
			Increment   int     `yaml:"increment"`
			MinSeconds  int     `yaml:"min_seconds"`
		} `yaml:"rates"`
	} `yaml:"rate_plans"`
	SampleDIDs *struct {
		Prefix       string  `yaml:"prefix"`
		Count        int     `yaml:"count"`
		PremiumEvery int     `yaml:"premium_every"`
		MonthlyPrice float64 `yaml:"monthly_price"`
		PremiumPrice float64 `yaml:"premium_price"`
	} `yaml:"sample_dids"`
}

type seedPackage struct {
	Code                 string         `yaml:"code" json:"-"`
	Name                 string         `yaml:"name" json:"-"`
	Tagline              string         `yaml:"tagline" json:"-"`
	Audience             string         `yaml:"audience" json:"-"`
	Category             string         `yaml:"category" json:"-"`
	IsTrial              bool           `yaml:"is_trial" json:"-"`
	ContactSales         bool           `yaml:"contact_sales" json:"-"`
	Popular              bool           `yaml:"popular" json:"-"`
	Sort                 int            `yaml:"sort" json:"-"`
	BillingMode          string         `yaml:"billing_mode" json:"billing_mode"`
	PerSeat              bool           `yaml:"per_seat" json:"per_seat"`
	PriceMonthly         float64        `yaml:"price_monthly" json:"price_monthly"`
	PriceYearly          float64        `yaml:"price_yearly" json:"price_yearly"`
	SetupFee             float64        `yaml:"setup_fee" json:"setup_fee"`
	TrialDays            int            `yaml:"trial_days" json:"trial_days"`
	TrialCredit          float64        `yaml:"trial_credit" json:"trial_credit"`
	IncludedVoiceMinutes int            `yaml:"included_voice_minutes" json:"included_voice_minutes"`
	IncludedAIMinutes    int            `yaml:"included_ai_minutes" json:"included_ai_minutes"`
	FairUseMinutes       *int           `yaml:"fair_use_minutes" json:"fair_use_minutes"`
	CreditLimit          float64        `yaml:"credit_limit" json:"credit_limit"`
	RatePlan             string         `yaml:"rate_plan" json:"rate_plan"`
	Limits               map[string]int `yaml:"limits" json:"limits"`
	Entitlements         map[string]any `yaml:"entitlements" json:"entitlements"`
	Features             []string       `yaml:"features" json:"features"`
}

func minor(taka float64) int64 { return int64(math.Round(taka * 100)) }

// Seed loads catalogue.yaml and starter kits idempotently. A changed package creates a new version.
func Seed(ctx context.Context, d *app.Deps) error {
	raw, err := os.ReadFile(filepath.Join(d.Cfg.SeedDir, "catalogue.yaml"))
	if err != nil {
		return err
	}
	var sf seedFile
	if err := yaml.Unmarshal(raw, &sf); err != nil {
		return fmt.Errorf("catalogue.yaml: %w", err)
	}
	return db.InTx(ctx, d.DB, func(tx pgx.Tx) error {
		for _, rp := range sf.RatePlans {
			var id string
			if err := tx.QueryRow(ctx, `INSERT INTO rate_plans(code,name) VALUES ($1,$2)
				ON CONFLICT (code) DO UPDATE SET name=EXCLUDED.name RETURNING id`, rp.Code, rp.Name).Scan(&id); err != nil {
				return err
			}
			for _, r := range rp.Rates {
				inc := r.Increment
				if inc == 0 {
					inc = 60
				}
				if _, err := tx.Exec(ctx, `INSERT INTO rates(rate_plan_id,prefix,description,scope,rate_per_min_minor,increment_seconds,min_seconds)
					VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT (rate_plan_id,prefix) DO UPDATE SET description=EXCLUDED.description,
					scope=EXCLUDED.scope, rate_per_min_minor=EXCLUDED.rate_per_min_minor, increment_seconds=EXCLUDED.increment_seconds,
					min_seconds=EXCLUDED.min_seconds`, id, r.Prefix, r.Description, r.Scope, minor(r.Rate), inc, r.MinSeconds); err != nil {
					return err
				}
			}
		}
		for _, p := range sf.Packages {
			if err := seedPackageTx(ctx, tx, p); err != nil {
				return fmt.Errorf("package %s: %w", p.Code, err)
			}
		}
		for _, a := range sf.Addons {
			q := a.Quantity
			if q == 0 {
				q = 1
			}
			if _, err := tx.Exec(ctx, `INSERT INTO addons(code,name,unit,quantity,price_minor) VALUES ($1,$2,$3,$4,$5)
				ON CONFLICT (code) DO UPDATE SET name=EXCLUDED.name, unit=EXCLUDED.unit, quantity=EXCLUDED.quantity, price_minor=EXCLUDED.price_minor`,
				a.Code, a.Name, a.Unit, q, minor(a.Price)); err != nil {
				return err
			}
		}
		for i, b := range sf.Bundles {
			scope := b.Scope
			if scope == "" {
				scope = "bd_all"
			}
			if _, err := tx.Exec(ctx, `INSERT INTO minute_bundles(code,name,kind,minutes,scope,validity_days,price_minor,sort)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT (code) DO UPDATE SET name=EXCLUDED.name, kind=EXCLUDED.kind,
				minutes=EXCLUDED.minutes, scope=EXCLUDED.scope, validity_days=EXCLUDED.validity_days, price_minor=EXCLUDED.price_minor, sort=EXCLUDED.sort`,
				b.Code, b.Name, b.Kind, b.Minutes, scope, b.Validity, minor(b.Price), i*10); err != nil {
				return err
			}
		}
		if s := sf.SampleDIDs; s != nil && d.Cfg.Env != "production" {
			for i := 1; i <= s.Count; i++ {
				num := fmt.Sprintf("%s%04d", s.Prefix, i*37%10000)
				kind, price := "standard", minor(s.MonthlyPrice)
				if s.PremiumEvery > 0 && i%s.PremiumEvery == 0 {
					num = fmt.Sprintf("%s%04d", s.Prefix, (i/s.PremiumEvery)*1111%10000)
					kind, price = "premium", minor(s.PremiumPrice)
				}
				if _, err := tx.Exec(ctx, `INSERT INTO dids(number,kind,monthly_price_minor) VALUES ($1,$2,$3) ON CONFLICT (number) DO NOTHING`,
					num, kind, price); err != nil {
					return err
				}
			}
		}
		return seedStarterKits(ctx, tx, d.Cfg.SeedDir)
	})
}

func seedPackageTx(ctx context.Context, tx pgx.Tx, p seedPackage) error {
	if p.RatePlan == "" {
		p.RatePlan = "standard"
	}
	if p.Limits == nil {
		p.Limits = map[string]int{}
	}
	if p.Entitlements == nil {
		p.Entitlements = map[string]any{}
	}
	fpRaw, _ := json.Marshal(p)
	sum := sha256.Sum256(fpRaw)
	fp := hex.EncodeToString(sum[:])

	var pkgID string
	if err := tx.QueryRow(ctx, `INSERT INTO packages(code,name,tagline,audience,category,is_trial,contact_sales,popular,sort)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT (code) DO UPDATE SET name=EXCLUDED.name, tagline=EXCLUDED.tagline,
		audience=EXCLUDED.audience, category=EXCLUDED.category, is_trial=EXCLUDED.is_trial, contact_sales=EXCLUDED.contact_sales,
		popular=EXCLUDED.popular, sort=EXCLUDED.sort RETURNING id`,
		p.Code, p.Name, p.Tagline, p.Audience, p.Category, p.IsTrial, p.ContactSales, p.Popular, p.Sort).Scan(&pkgID); err != nil {
		return err
	}
	var curFP string
	var curVer int
	err := tx.QueryRow(ctx, `SELECT fingerprint, version FROM package_versions WHERE package_id=$1 AND is_current`, pkgID).Scan(&curFP, &curVer)
	if err == nil && curFP == fp {
		return nil
	}
	if err != nil && !db.IsNoRows(err) {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE package_versions SET is_current=false WHERE package_id=$1 AND is_current`, pkgID); err != nil {
		return err
	}
	limits, _ := json.Marshal(p.Limits)
	ents, _ := json.Marshal(p.Entitlements)
	feats, _ := json.Marshal(p.Features)
	_, err = tx.Exec(ctx, `INSERT INTO package_versions(package_id,version,billing_mode,price_monthly_minor,price_yearly_minor,per_seat,
		setup_fee_minor,trial_days,trial_credit_minor,included_voice_minutes,included_ai_minutes,fair_use_minutes,limits,features,
		entitlements,rate_plan_code,credit_limit_minor,fingerprint,is_current)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,true)`,
		pkgID, curVer+1, p.BillingMode, minor(p.PriceMonthly), minor(p.PriceYearly), p.PerSeat, minor(p.SetupFee), p.TrialDays,
		minor(p.TrialCredit), p.IncludedVoiceMinutes, p.IncludedAIMinutes, p.FairUseMinutes, limits, feats, ents, p.RatePlan,
		minor(p.CreditLimit), fp)
	return err
}

func seedStarterKits(ctx context.Context, tx pgx.Tx, dir string) error {
	files, _ := filepath.Glob(filepath.Join(dir, "starter-kits", "*.yaml"))
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		var body map[string]any
		if err := yaml.Unmarshal(raw, &body); err != nil {
			return fmt.Errorf("%s: %w", f, err)
		}
		ver, _ := body["version"].(int)
		code := strings.TrimSuffix(filepath.Base(f), ".yaml")
		j, _ := json.Marshal(body)
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM starter_kit_templates WHERE package_code=$1 AND version=$2)`, code, ver).Scan(&exists); err != nil {
			return err
		}
		if exists {
			if _, err := tx.Exec(ctx, `UPDATE starter_kit_templates SET body=$3 WHERE package_code=$1 AND version=$2`, code, ver, j); err != nil {
				return err
			}
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE starter_kit_templates SET is_current=false WHERE package_code=$1`, code); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO starter_kit_templates(package_code,version,body) VALUES ($1,$2,$3)`, code, ver, j); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------- read model

type Package struct {
	Code                 string          `json:"code"`
	Name                 string          `json:"name"`
	Tagline              string          `json:"tagline"`
	Audience             string          `json:"audience"`
	Category             string          `json:"category"`
	IsTrial              bool            `json:"is_trial"`
	ContactSales         bool            `json:"contact_sales"`
	Popular              bool            `json:"popular"`
	VersionID            string          `json:"version_id"`
	Version              int             `json:"version"`
	BillingMode          string          `json:"billing_mode"`
	Currency             string          `json:"currency"`
	PriceMonthlyMinor    int64           `json:"price_monthly_minor"`
	PriceYearlyMinor     int64           `json:"price_yearly_minor"`
	PerSeat              bool            `json:"per_seat"`
	SetupFeeMinor        int64           `json:"setup_fee_minor"`
	TrialDays            int             `json:"trial_days"`
	TrialCreditMinor     int64           `json:"trial_credit_minor"`
	IncludedVoiceMinutes int             `json:"included_voice_minutes"`
	IncludedAIMinutes    int             `json:"included_ai_minutes"`
	FairUseMinutes       *int            `json:"fair_use_minutes,omitempty"`
	CreditLimitMinor     int64           `json:"credit_limit_minor"`
	RatePlan             string          `json:"rate_plan"`
	Limits               map[string]int  `json:"limits"`
	Entitlements         map[string]any  `json:"entitlements"`
	Features             []string        `json:"features"`
}

const pkgSelect = `SELECT p.code,p.name,p.tagline,p.audience,p.category,p.is_trial,p.contact_sales,p.popular,
	v.id,v.version,v.billing_mode,v.currency,v.price_monthly_minor,v.price_yearly_minor,v.per_seat,v.setup_fee_minor,
	v.trial_days,v.trial_credit_minor,v.included_voice_minutes,v.included_ai_minutes,v.fair_use_minutes,v.credit_limit_minor,
	v.rate_plan_code,v.limits,v.entitlements,v.features
	FROM packages p JOIN package_versions v ON v.package_id=p.id`

func scanPackage(row pgx.Row) (*Package, error) {
	var p Package
	var lim, ent, feat []byte
	if err := row.Scan(&p.Code, &p.Name, &p.Tagline, &p.Audience, &p.Category, &p.IsTrial, &p.ContactSales, &p.Popular,
		&p.VersionID, &p.Version, &p.BillingMode, &p.Currency, &p.PriceMonthlyMinor, &p.PriceYearlyMinor, &p.PerSeat,
		&p.SetupFeeMinor, &p.TrialDays, &p.TrialCreditMinor, &p.IncludedVoiceMinutes, &p.IncludedAIMinutes, &p.FairUseMinutes,
		&p.CreditLimitMinor, &p.RatePlan, &lim, &ent, &feat); err != nil {
		return nil, err
	}
	json.Unmarshal(lim, &p.Limits)
	json.Unmarshal(ent, &p.Entitlements)
	json.Unmarshal(feat, &p.Features)
	return &p, nil
}

func ListPublic(ctx context.Context, q db.Querier) ([]Package, error) {
	rows, err := q.Query(ctx, pkgSelect+` WHERE v.is_current AND p.is_public ORDER BY p.sort`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Package
	for rows.Next() {
		p, err := scanPackage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func CurrentByCode(ctx context.Context, q db.Querier, code string) (*Package, error) {
	return scanPackage(q.QueryRow(ctx, pkgSelect+` WHERE v.is_current AND p.code=$1`, code))
}

func ByVersionID(ctx context.Context, q db.Querier, id string) (*Package, error) {
	return scanPackage(q.QueryRow(ctx, pkgSelect+` WHERE v.id=$1`, id))
}

type Addon struct {
	Code       string `json:"code"`
	Name       string `json:"name"`
	Unit       string `json:"unit"`
	Quantity   int    `json:"quantity"`
	PriceMinor int64  `json:"price_minor"`
	Recurring  bool   `json:"recurring"`
}

type Bundle struct {
	Code         string `json:"code"`
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Minutes      int    `json:"minutes"`
	Scope        string `json:"scope"`
	ValidityDays int    `json:"validity_days"`
	PriceMinor   int64  `json:"price_minor"`
}

func Bundles(ctx context.Context, q db.Querier) ([]Bundle, error) {
	rows, err := q.Query(ctx, `SELECT code,name,kind,minutes,scope,validity_days,price_minor FROM minute_bundles WHERE active ORDER BY sort`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Bundle, error) {
		var b Bundle
		err := r.Scan(&b.Code, &b.Name, &b.Kind, &b.Minutes, &b.Scope, &b.ValidityDays, &b.PriceMinor)
		return b, err
	})
}

func BundleByCode(ctx context.Context, q db.Querier, code string) (*Bundle, error) {
	var b Bundle
	err := q.QueryRow(ctx, `SELECT code,name,kind,minutes,scope,validity_days,price_minor FROM minute_bundles WHERE active AND code=$1`, code).
		Scan(&b.Code, &b.Name, &b.Kind, &b.Minutes, &b.Scope, &b.ValidityDays, &b.PriceMinor)
	return &b, err
}

func Addons(ctx context.Context, q db.Querier) ([]Addon, error) {
	rows, err := q.Query(ctx, `SELECT code,name,unit,quantity,price_minor,recurring FROM addons WHERE active ORDER BY price_minor`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Addon, error) {
		var a Addon
		err := r.Scan(&a.Code, &a.Name, &a.Unit, &a.Quantity, &a.PriceMinor, &a.Recurring)
		return a, err
	})
}

// ---------------------------------------------------------------- HTTP

type Handler struct{ D *app.Deps }

func (h *Handler) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /public/v1/catalogue", httpx.H(h.catalogue))
	mux.HandleFunc("GET /public/v1/numbers/search", httpx.H(h.searchNumbers))
	mux.HandleFunc("GET /public/v1/rates", httpx.H(h.rates))
}

func (h *Handler) catalogue(w http.ResponseWriter, r *http.Request) error {
	pk, err := ListPublic(r.Context(), h.D.DB)
	if err != nil {
		return err
	}
	ad, err := Addons(r.Context(), h.D.DB)
	if err != nil {
		return err
	}
	bu, err := Bundles(r.Context(), h.D.DB)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "public, max-age=60")
	httpx.JSON(w, 200, map[string]any{
		"currency": "BDT", "vat_percent": h.D.Cfg.VATPercent,
		"packages": pk, "addons": ad, "minute_bundles": bu,
	})
	return nil
}

type Number struct {
	ID                string `json:"id"`
	Number            string `json:"number"`
	Region            string `json:"region"`
	Kind              string `json:"kind"`
	MonthlyPriceMinor int64  `json:"monthly_price_minor"`
}

func (h *Handler) searchNumbers(w http.ResponseWriter, r *http.Request) error {
	pattern := strings.TrimSpace(r.URL.Query().Get("pattern"))
	if len(pattern) > 12 || strings.Trim(pattern, "0123456789") != "" {
		return httpx.BadRequest("pattern must be up to 12 digits")
	}
	kind := r.URL.Query().Get("kind")
	rows, err := h.D.DB.Query(r.Context(), `SELECT id,number,region,kind,monthly_price_minor FROM dids
		WHERE (status='available' OR (status='held' AND hold_expires_at < now()))
		  AND ($1='' OR number LIKE '%'||$1||'%') AND ($2='' OR kind=$2)
		ORDER BY kind DESC, number LIMIT 20`, pattern, kind)
	if err != nil {
		return err
	}
	nums, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Number, error) {
		var n Number
		err := r.Scan(&n.ID, &n.Number, &n.Region, &n.Kind, &n.MonthlyPriceMinor)
		return n, err
	})
	if err != nil {
		return err
	}
	if nums == nil {
		nums = []Number{}
	}
	httpx.JSON(w, 200, map[string]any{"numbers": nums})
	return nil
}

func (h *Handler) rates(w http.ResponseWriter, r *http.Request) error {
	plan := r.URL.Query().Get("plan")
	if plan == "" {
		plan = "standard"
	}
	rows, err := h.D.DB.Query(r.Context(), `SELECT r.prefix,r.description,r.scope,r.rate_per_min_minor,r.increment_seconds
		FROM rates r JOIN rate_plans p ON p.id=r.rate_plan_id WHERE p.code=$1 ORDER BY r.prefix`, plan)
	if err != nil {
		return err
	}
	type rate struct {
		Prefix      string `json:"prefix"`
		Description string `json:"description"`
		Scope       string `json:"scope"`
		PerMinMinor int64  `json:"per_min_minor"`
		Increment   int    `json:"increment_seconds"`
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (rate, error) {
		var x rate
		err := r.Scan(&x.Prefix, &x.Description, &x.Scope, &x.PerMinMinor, &x.Increment)
		return x, err
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"plan": plan, "rates": out})
	return nil
}
