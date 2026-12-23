// Package provisioning runs the signup -> tenant saga: 13 idempotent steps, each in its own
// transaction, recorded in provisioning_steps, retried up to 3 times, then compensated.
// It creates the starter kit from the versioned template (2 extensions, 2 agents, a Sales queue,
// the Welcome IVR on the customer's number, a draft demo campaign and the AI Receptionist).
package provisioning

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/ai"
	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/billing"
	"github.com/apubd24/racetalk/backend/internal/catalogue"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/events"
	"github.com/apubd24/racetalk/backend/internal/flow"
	"github.com/apubd24/racetalk/backend/internal/pbx"
	"github.com/apubd24/racetalk/backend/internal/signup"
	"github.com/apubd24/racetalk/backend/internal/voiceblast"
)

// Kit is the starter-kit template (deploy/seed/starter-kits/*.yaml).
type Kit struct {
	Version    int `json:"version"`
	Extensions []struct {
		Number string `json:"number"`
		Name   string `json:"name"`
	} `json:"extensions"`
	Agents []struct {
		Name      string `json:"name"`
		Extension string `json:"extension"`
	} `json:"agents"`
	Queues []struct {
		Name     string   `json:"name"`
		Members  []string `json:"members"`
		Strategy string   `json:"strategy"`
	} `json:"queues"`
	TimeRule struct {
		Name     string   `json:"name"`
		Days     []string `json:"days"`
		Open     string   `json:"open"`
		Close    string   `json:"close"`
		Holidays string   `json:"holidays"`
	} `json:"time_rule"`
	IVR struct {
		Name       string            `json:"name"`
		Greeting   map[string]string `json:"greeting"`
		Options    map[string]string `json:"options"`
		NoInput    string            `json:"no_input"`
		AfterHours string            `json:"after_hours"`
	} `json:"ivr"`
	Campaign struct {
		Name       string            `json:"name"`
		Type       string            `json:"type"`
		Message    map[string]string `json:"message"`
		MaxRetries int               `json:"max_retries"`
		CPS        int               `json:"cps"`
	} `json:"campaign"`
	AIAgent struct {
		Name         string            `json:"name"`
		Template     string            `json:"template"`
		Languages    []string          `json:"languages"`
		Tools        []string          `json:"tools"`
		HandoffQueue string            `json:"handoff_queue"`
		Greeting     map[string]string `json:"greeting"`
	} `json:"ai_agent"`
	Onboarding []struct {
		Code  string `json:"code"`
		Title string `json:"title"`
	} `json:"onboarding"`
}

type Provisioner struct {
	D           *app.Deps
	kick        chan struct{}
	FailAtStep  int // test hook: force a failure at this step
	MaxAttempts int
}

func New(d *app.Deps) *Provisioner {
	return &Provisioner{D: d, kick: make(chan struct{}, 1), MaxAttempts: 3}
}

func (p *Provisioner) Kick() {
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

// Run processes ready signups whenever kicked, and every 5 seconds as a safety net.
func (p *Provisioner) Run(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		p.RunPending(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-p.kick:
		}
	}
}

func (p *Provisioner) RunPending(ctx context.Context) {
	rows, err := p.D.DB.Query(ctx, `SELECT id FROM signup_requests WHERE status IN ('paid','trial','provisioning') ORDER BY updated_at LIMIT 20`)
	if err != nil {
		slog.Error("provisioner query", "err", err)
		return
	}
	ids, _ := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, id := range ids {
		if err := p.Provision(ctx, id); err != nil {
			slog.Warn("provisioning incomplete", "signup", id, "err", err)
		}
	}
}

// state is rebuilt from the signup row and earlier step results on every run (so a restart resumes).
type state struct {
	SignupID, Status, Slug, Company, Contact, Email, Mobile, Lang, Cycle, PVID string
	Seats                                                                      int
	DIDID                                                                      *string
	Profile                                                                    map[string]any
	TenantID                                                                   string
	Pkg                                                                        *catalogue.Package
	Kit                                                                        *Kit
	Results                                                                    map[int]map[string]any
	pwHash                                                                     string
	trial                                                                      bool
	tranID                                                                     string
	paidMinor                                                                  int64
}

func (s *state) r(step int, key string) string {
	if m := s.Results[step]; m != nil {
		if v, ok := m[key].(string); ok {
			return v
		}
	}
	return ""
}

func (s *state) sub(text string) string { return strings.ReplaceAll(text, "{company}", s.Company) }

type stepFn func(ctx context.Context, tx pgx.Tx, s *state) (map[string]any, error)

type step struct {
	n    int
	name string
	fn   stepFn
}

func (p *Provisioner) steps() []step {
	return []step{
		{1, "Create tenant", p.stepTenant},
		{2, "Create admin user", p.stepAdmin},
		{3, "Wallet, subscription and minutes", p.stepBilling},
		{4, "Assign phone number", p.stepDID},
		{5, "Create extensions 101 and 102", p.stepExtensions},
		{6, "Create Agent 1 and Agent 2", p.stepAgents},
		{7, "Create Sales queue", p.stepQueue},
		{8, "Create Welcome IVR and route the number", p.stepIVR},
		{9, "Create demo VoiceBlast campaign (draft)", p.stepCampaign},
		{10, "Create AI Receptionist", p.stepAI},
		{11, "Caller ID, branding and onboarding checklist", p.stepOnboarding},
		{12, "Send welcome SMS and email", p.stepWelcome},
		{13, "Publish tenant.provisioned", p.stepDone},
	}
}

func (p *Provisioner) load(ctx context.Context, id string) (*state, error) {
	s := &state{SignupID: id, Results: map[int]map[string]any{}}
	var profile []byte
	var tenantID *string
	if err := p.D.DB.QueryRow(ctx, `SELECT status,slug,company_name,contact_name,email,mobile,language,billing_cycle,package_version_id,seats,did_id,
		business_profile,tenant_id,password_hash FROM signup_requests WHERE id=$1`, id).Scan(&s.Status, &s.Slug, &s.Company, &s.Contact, &s.Email, &s.Mobile,
		&s.Lang, &s.Cycle, &s.PVID, &s.Seats, &s.DIDID, &profile, &tenantID, &s.pwHash); err != nil {
		return nil, err
	}
	json.Unmarshal(profile, &s.Profile)
	if tenantID != nil {
		s.TenantID = *tenantID
	}
	pkg, err := catalogue.ByVersionID(ctx, p.D.DB, s.PVID)
	if err != nil {
		return nil, err
	}
	s.Pkg = pkg
	s.trial = pkg.IsTrial
	p.D.DB.QueryRow(ctx, `SELECT tran_id, amount_minor FROM payments WHERE signup_id=$1 AND status='succeeded' ORDER BY created_at DESC LIMIT 1`, id).Scan(&s.tranID, &s.paidMinor)
	var body []byte
	if err := p.D.DB.QueryRow(ctx, `SELECT body FROM starter_kit_templates WHERE package_code IN ($1,'default') AND is_current
		ORDER BY (package_code=$1) DESC LIMIT 1`, pkg.Code).Scan(&body); err != nil {
		return nil, fmt.Errorf("starter kit template: %w", err)
	}
	s.Kit = &Kit{}
	if err := json.Unmarshal(body, s.Kit); err != nil {
		return nil, err
	}
	rows, err := p.D.DB.Query(ctx, `SELECT step, result FROM provisioning_steps WHERE signup_id=$1 AND status='done'`, id)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var n int
		var res []byte
		rows.Scan(&n, &res)
		m := map[string]any{}
		json.Unmarshal(res, &m)
		s.Results[n] = m
	}
	rows.Close()
	return s, nil
}

// Provision runs (or resumes) the saga for one signup.
func (p *Provisioner) Provision(ctx context.Context, signupID string) error {
	// claim: only one runner at a time per signup
	conn, err := p.D.DB.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var locked bool
	conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, "prov:"+signupID).Scan(&locked)
	if !locked {
		return nil
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtext($1))`, "prov:"+signupID)

	s, err := p.load(ctx, signupID)
	if err != nil {
		return err
	}
	if s.Status != "paid" && s.Status != "trial" && s.Status != "provisioning" {
		return nil
	}
	p.D.DB.Exec(ctx, `UPDATE signup_requests SET status='provisioning', updated_at=now() WHERE id=$1`, signupID)
	for _, st := range p.steps() {
		p.D.DB.Exec(ctx, `INSERT INTO provisioning_steps(signup_id,step,name) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, signupID, st.n, st.name)
	}
	for _, st := range p.steps() {
		if _, done := s.Results[st.n]; done {
			continue
		}
		var res map[string]any
		err := db.InTx(ctx, p.D.DB, func(tx pgx.Tx) error {
			if p.FailAtStep == st.n {
				return fmt.Errorf("forced failure at step %d (test)", st.n)
			}
			var err error
			res, err = st.fn(ctx, tx, s)
			if err != nil {
				return err
			}
			if res == nil {
				res = map[string]any{}
			}
			j, _ := json.Marshal(res)
			_, err = tx.Exec(ctx, `UPDATE provisioning_steps SET status='done', attempts=attempts+1, result=$3, last_error=NULL, updated_at=now()
				WHERE signup_id=$1 AND step=$2`, signupID, st.n, j)
			return err
		})
		if err != nil {
			var attempts int
			p.D.DB.QueryRow(ctx, `UPDATE provisioning_steps SET status='failed', attempts=attempts+1, last_error=$3, updated_at=now()
				WHERE signup_id=$1 AND step=$2 RETURNING attempts`, signupID, st.n, err.Error()).Scan(&attempts)
			slog.Warn("provisioning step failed", "signup", signupID, "step", st.n, "attempt", attempts, "err", err)
			if attempts >= p.MaxAttempts {
				p.compensate(ctx, s, st.n, err)
			}
			return err
		}
		s.Results[st.n] = res
		if st.n == 1 {
			s.TenantID, _ = res["tenant_id"].(string)
		}
	}
	return nil
}

// compensate archives the half-built tenant, releases the number and flags the signup for Super Admin (refund if paid).
func (p *Provisioner) compensate(ctx context.Context, s *state, failedStep int, cause error) {
	err := db.InTx(ctx, p.D.DB, func(tx pgx.Tx) error {
		if s.TenantID != "" {
			tx.Exec(ctx, `UPDATE tenants SET status='archived', updated_at=now() WHERE id=$1`, s.TenantID)
			tx.Exec(ctx, `UPDATE users SET status='disabled' WHERE tenant_id=$1`, s.TenantID)
			tx.Exec(ctx, `UPDATE subscriptions SET status='cancelled' WHERE tenant_id=$1 AND status IN ('trialing','active','past_due')`, s.TenantID)
			tx.Exec(ctx, `DELETE FROM ps_endpoints WHERE set_var=$1`, "RT_TENANT="+s.TenantID)
			tx.Exec(ctx, `DELETE FROM inbound_routes WHERE tenant_id=$1`, s.TenantID)
		}
		tx.Exec(ctx, `UPDATE dids SET status='available', tenant_id=NULL, held_by_signup=NULL, hold_expires_at=NULL WHERE id=$1`, s.DIDID)
		tx.Exec(ctx, `UPDATE provisioning_steps SET status='compensated' WHERE signup_id=$1 AND status='done'`, s.SignupID)
		tx.Exec(ctx, `UPDATE signup_requests SET status='provisioning_failed', failure_reason=$2, updated_at=now() WHERE id=$1`,
			s.SignupID, fmt.Sprintf("step %d: %v", failedStep, cause))
		return events.Emit(ctx, tx, nil, "signup.provisioning_failed", map[string]any{
			"signup_id": s.SignupID, "step": failedStep, "error": cause.Error(), "refund_due_minor": s.paidMinor, "tran_id": s.tranID})
	})
	if err != nil {
		slog.Error("compensation failed", "signup", s.SignupID, "err", err)
	}
	p.D.Notify.Email(ctx, s.Email, "We could not finish setting up your raceTalk account",
		"Sorry, something went wrong while creating your account. Our team has been alerted and will contact you. Any payment will be refunded in full.\n")
}

// ---------------------------------------------------------------- steps

func (p *Provisioner) stepTenant(ctx context.Context, tx pgx.Tx, s *state) (map[string]any, error) {
	status := "active"
	if s.trial {
		status = "restricted" // trials: verified numbers only, BD calls only, until upgraded
	}
	var id string
	// website self-signups belong to the default web KAM (Digital Marketing) until sales reassigns them
	err := tx.QueryRow(ctx, `INSERT INTO tenants(slug,name,status,language,business_profile,acquisition_channel,kam_id)
		VALUES ($1,$2,$3,$4,$5,'website',(SELECT id FROM kams WHERE is_default_web AND active))
		ON CONFLICT (slug) DO NOTHING RETURNING id`, s.Slug, s.Company, status, s.Lang, s.Profile).Scan(&id)
	if db.IsNoRows(err) {
		return nil, fmt.Errorf("tenant slug %s already exists", s.Slug)
	}
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE signup_requests SET tenant_id=$2 WHERE id=$1`, s.SignupID, id); err != nil {
		return nil, err
	}
	s.TenantID = id
	return map[string]any{"tenant_id": id, "status": status}, nil
}

func (p *Provisioner) stepAdmin(ctx context.Context, tx pgx.Tx, s *state) (map[string]any, error) {
	// The owner chose a password at signup, so the admin can sign in immediately.
	var id string
	err := tx.QueryRow(ctx, `INSERT INTO users(tenant_id,username,email,mobile,name,role,password_hash,status)
		VALUES ($1,$2,$3,$4,$5,'tenant_admin',$6,'active') RETURNING id`,
		s.TenantID, s.Slug+"_admin", s.Email, s.Mobile, s.Contact, s.pwHash).Scan(&id)
	if err != nil {
		return nil, err
	}
	return map[string]any{"user_id": id, "username": s.Slug + "_admin"}, nil
}

func (p *Provisioner) stepBilling(ctx context.Context, tx pgx.Tx, s *state) (map[string]any, error) {
	subID, err := billing.StartSubscription(ctx, tx, s.TenantID, s.Pkg, s.Cycle, s.Seats, s.trial, s.SignupID)
	if err != nil {
		return nil, err
	}
	if !s.trial && s.paidMinor > 0 {
		// Record the payment, then the signup charges it covered; balance ends at any opening credit.
		if _, _, err := billing.Post(ctx, tx, billing.Entry{TenantID: s.TenantID, AmountMinor: s.paidMinor, Kind: "payment",
			Description: "Signup payment " + s.tranID, RefType: "payment", RefID: s.tranID, IdempotencyKey: "payment:" + s.tranID}); err != nil {
			return nil, err
		}
		qt, err := signup.QuoteFor(ctx, tx, s.Pkg, s.Cycle, s.Seats, s.DIDID, p.D.Cfg.VATPercent)
		if err != nil {
			return nil, err
		}
		var charge int64
		var lines []billing.InvoiceLine
		for _, l := range qt.Lines {
			if l.Description == "Opening wallet credit" {
				continue // stays in the wallet
			}
			lines = append(lines, l)
			charge += l.UnitMinor
		}
		if charge > 0 {
			vat := billing.VAT(charge, p.D.Cfg.VATPercent)
			if _, _, err := billing.Post(ctx, tx, billing.Entry{TenantID: s.TenantID, AmountMinor: -(charge + vat), Kind: "subscription",
				Description: s.Pkg.Name + " first period incl. VAT", RefType: "subscription", RefID: subID,
				IdempotencyKey: "signup_charge:" + s.SignupID, AllowOverdraft: true}); err != nil {
				return nil, err
			}
			if _, _, _, err := billing.CreateInvoice(ctx, tx, s.TenantID, "signup", "paid", lines, p.D.Cfg.VATPercent, nil, nil, nil); err != nil {
				return nil, err
			}
		}
	}
	return map[string]any{"subscription_id": subID}, nil
}

func (p *Provisioner) stepDID(ctx context.Context, tx pgx.Tx, s *state) (map[string]any, error) {
	if s.DIDID == nil {
		return map[string]any{"did_id": ""}, nil
	}
	var number string
	var kyc bool
	err := tx.QueryRow(ctx, `UPDATE dids SET status=CASE WHEN kyc_required THEN 'reserved' ELSE 'assigned' END, tenant_id=$2,
		held_by_signup=NULL, hold_expires_at=NULL WHERE id=$1 AND (held_by_signup=$3 OR tenant_id=$2) RETURNING number, kyc_required`,
		*s.DIDID, s.TenantID, s.SignupID).Scan(&number, &kyc)
	if err != nil {
		return nil, fmt.Errorf("number no longer held for this signup")
	}
	if _, err := tx.Exec(ctx, `INSERT INTO caller_ids(tenant_id,number,verified,is_default) VALUES ($1,$2,true,true) ON CONFLICT DO NOTHING`, s.TenantID, number); err != nil {
		return nil, err
	}
	return map[string]any{"did_id": *s.DIDID, "number": number, "kyc_required": kyc}, nil
}

func (p *Provisioner) stepExtensions(ctx context.Context, tx pgx.Tx, s *state) (map[string]any, error) {
	out := map[string]any{}
	for _, e := range s.Kit.Extensions {
		ext, _, err := pbx.CreateExtension(ctx, tx, p.D.Sealer, s.TenantID, s.Slug, e.Number, e.Name)
		if err != nil {
			return nil, fmt.Errorf("extension %s: %w", e.Number, err)
		}
		out["ext_"+e.Number] = ext.ID
	}
	return out, nil
}

func (p *Provisioner) stepAgents(ctx context.Context, tx pgx.Tx, s *state) (map[string]any, error) {
	out := map[string]any{}
	for _, a := range s.Kit.Agents {
		extID := s.r(5, "ext_"+a.Extension)
		var ext *string
		if extID != "" {
			ext = &extID
		}
		// Agent users are created on invite (owner sets their email); agents exist now so the queue works.
		id, err := pbx.CreateAgent(ctx, tx, s.TenantID, a.Name, ext, nil)
		if err != nil {
			return nil, err
		}
		out["agent_"+a.Name] = id
	}
	return out, nil
}

func (p *Provisioner) stepQueue(ctx context.Context, tx pgx.Tx, s *state) (map[string]any, error) {
	out := map[string]any{}
	for _, q := range s.Kit.Queues {
		var ids []string
		for _, m := range q.Members {
			if id := s.r(6, "agent_"+m); id != "" {
				ids = append(ids, id)
			}
		}
		id, err := pbx.CreateQueue(ctx, tx, s.TenantID, q.Name, q.Strategy, ids)
		if err != nil {
			return nil, err
		}
		out["queue_"+q.Name] = id
	}
	return out, nil
}

func (p *Provisioner) stepIVR(ctx context.Context, tx pgx.Tx, s *state) (map[string]any, error) {
	k := s.Kit
	tr := k.TimeRule
	ruleID, err := pbx.CreateTimeRule(ctx, tx, s.TenantID, tr.Name, map[string]any{"days": tr.Days, "open": tr.Open, "close": tr.Close, "holidays": tr.Holidays})
	if err != nil {
		return nil, err
	}
	prompt := map[string]string{}
	for l, t := range k.IVR.Greeting {
		prompt[l] = s.sub(t)
	}
	def := &flow.Definition{Start: "hours", Nodes: map[string]*flow.Node{
		"hours": {Type: "time_check", TimeRule: &flow.TimeSpec{Days: tr.Days, Open: tr.Open, Close: tr.Close, Holidays: tr.Holidays},
			Open: "node:menu", Closed: k.IVR.AfterHours},
		"menu": {Type: "menu", Prompt: prompt, Options: k.IVR.Options, NoInput: k.IVR.NoInput, MaxTries: 2, Timeout: 6},
	}}
	if err := def.Validate(); err != nil {
		return nil, fmt.Errorf("kit IVR invalid: %w", err)
	}
	flowID, err := pbx.CreateFlow(ctx, tx, s.TenantID, "ivr", k.IVR.Name, def, true, &ruleID)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"flow_id": flowID, "time_rule_id": ruleID}
	if didID := s.r(4, "did_id"); didID != "" {
		if err := pbx.SetInboundRoute(ctx, tx, s.TenantID, didID, "flow", flowID); err != nil {
			return nil, err
		}
		out["routed_did"] = didID
	}
	return out, nil
}

func (p *Provisioner) stepCampaign(ctx context.Context, tx pgx.Tx, s *state) (map[string]any, error) {
	c := s.Kit.Campaign
	listID, err := voiceblast.CreateList(ctx, tx, s.TenantID, "Demo list (your verified mobile)")
	if err != nil {
		return nil, err
	}
	if _, err := voiceblast.AddContacts(ctx, tx, s.TenantID, listID, []voiceblast.Contact{{Phone: s.Mobile, Name: s.Contact, Verified: true}}); err != nil {
		return nil, err
	}
	msg := map[string]any{"tts": map[string]string{"bn": s.sub(c.Message["bn"]), "en": s.sub(c.Message["en"])}}
	var cid *string
	if n := s.r(4, "number"); n != "" {
		cid = &n
	}
	id, err := voiceblast.CreateCampaign(ctx, tx, s.TenantID, voiceblast.NewCampaign{Name: c.Name, Type: c.Type, ListID: &listID,
		Message: msg, CallerID: cid, MaxRetries: c.MaxRetries, CPS: c.CPS, MaxConc: 1})
	if err != nil {
		return nil, err
	}
	return map[string]any{"campaign_id": id, "list_id": listID, "status": "draft"}, nil
}

func (p *Provisioner) stepAI(ctx context.Context, tx pgx.Tx, s *state) (map[string]any, error) {
	a := s.Kit.AIAgent
	plan, err := billing.PlanOf(ctx, tx, s.TenantID)
	if err != nil {
		return nil, err
	}
	enabled := plan.Bool("ai")
	var hq *string
	if q := s.r(7, "queue_"+a.HandoffQueue); q != "" {
		hq = &q
	}
	persona := map[string]any{"company": s.Company, "role": "receptionist", "tone": "warm and brief"}
	for l, g := range a.Greeting {
		persona["greeting_"+l] = s.sub(g)
	}
	id, err := ai.CreateAgent(ctx, tx, s.TenantID, ai.NewAgent{Name: a.Name, Template: a.Template, Persona: persona, Languages: a.Languages,
		Tools: a.Tools, HandoffQueue: hq, Enabled: enabled, StarterDraft: !enabled,
		SystemPrompt: "Greet callers for " + s.Company + ", answer simple questions from the company information, take messages, and transfer to the Sales team when asked."})
	if err != nil {
		return nil, err
	}
	// seed knowledge from the signup business profile
	var facts []string
	for _, k := range []string{"description", "industry", "address", "website"} {
		if v, ok := s.Profile[k].(string); ok && v != "" {
			facts = append(facts, k+": "+v)
		}
	}
	tr := s.Kit.TimeRule
	facts = append(facts, fmt.Sprintf("office hours: %s, %s to %s (Bangladesh time)", strings.Join(tr.Days, ", "), tr.Open, tr.Close))
	if _, err := ai.AddKnowledge(ctx, tx, s.TenantID, &id, "About "+s.Company, "signup", strings.Join(facts, ". ")); err != nil {
		return nil, err
	}
	return map[string]any{"ai_agent_id": id, "enabled": enabled}, nil
}

func (p *Provisioner) stepOnboarding(ctx context.Context, tx pgx.Tx, s *state) (map[string]any, error) {
	for i, o := range s.Kit.Onboarding {
		if _, err := tx.Exec(ctx, `INSERT INTO onboarding_tasks(tenant_id,code,title,sort) VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`,
			s.TenantID, o.Code, o.Title, i); err != nil {
			return nil, err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE tenants SET branding='{"theme":"default"}' WHERE id=$1`, s.TenantID)
	return map[string]any{"tasks": len(s.Kit.Onboarding)}, err
}

func (p *Provisioner) stepWelcome(ctx context.Context, tx pgx.Tx, s *state) (map[string]any, error) {
	portal := p.D.Cfg.PublicBaseURL + "/portal/"
	number := s.r(4, "number")
	// No SIP credentials are ever sent by SMS or email; they are shown only in the portal / app QR.
	sms := fmt.Sprintf("Welcome to raceTalk! Your account %s is ready. Number: %s. Sign in: %s (user %s_admin)", s.Slug, number, portal, s.Slug)
	if s.Lang == "bn" {
		sms = fmt.Sprintf("raceTalk-এ স্বাগতম! আপনার অ্যাকাউন্ট %s প্রস্তুত। নম্বর: %s। লগইন: %s (ইউজার %s_admin)", s.Slug, number, portal, s.Slug)
	}
	body := fmt.Sprintf(`Hello %s,

Your raceTalk account for %s is ready.

Sign in: %s
Username: %s_admin (or your email) with the password you chose.

Your starter kit:
- Phone number %s, answered by the "Welcome" IVR
- Extensions 101 and 102 with Agent 1 and Agent 2 in the "Sales" queue
- A demo VoiceBlast campaign (draft, calls only your verified mobile)
- An AI Receptionist

Next: install the raceTalk app and scan the QR code in the portal to make your first call.
`, s.Contact, s.Company, portal, s.Slug, number)
	if err := p.D.Notify.SMS(ctx, s.Mobile, sms); err != nil {
		return nil, err
	}
	if err := p.D.Notify.Email(ctx, s.Email, "Your raceTalk account is ready", body); err != nil {
		return nil, err
	}
	return map[string]any{"sent": true}, nil
}

func (p *Provisioner) stepDone(ctx context.Context, tx pgx.Tx, s *state) (map[string]any, error) {
	if _, err := tx.Exec(ctx, `UPDATE signup_requests SET status='active', updated_at=now() WHERE id=$1`, s.SignupID); err != nil {
		return nil, err
	}
	return map[string]any{}, events.Emit(ctx, tx, &s.TenantID, "tenant.provisioned", map[string]any{
		"tenant_id": s.TenantID, "slug": s.Slug, "package": s.Pkg.Code, "signup_id": s.SignupID, "trial": s.trial})
}
