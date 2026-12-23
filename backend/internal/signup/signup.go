// Package signup runs customer self-registration: form -> mobile OTP -> email verify -> number hold
// -> checkout (payment or trial). A verified payment hands the signup to the provisioning saga.
package signup

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/apubd24/racetalk/backend/internal/app"
	"github.com/apubd24/racetalk/backend/internal/billing"
	"github.com/apubd24/racetalk/backend/internal/captcha"
	"github.com/apubd24/racetalk/backend/internal/catalogue"
	"github.com/apubd24/racetalk/backend/internal/db"
	"github.com/apubd24/racetalk/backend/internal/events"
	"github.com/apubd24/racetalk/backend/internal/httpx"
	"github.com/apubd24/racetalk/backend/internal/payments"
	"github.com/apubd24/racetalk/backend/internal/security"
)

type Handler struct {
	D        *app.Deps
	Payments *payments.Service
	Captcha  *captcha.Service // nil = no robot check
	Kick     func()           // wakes the provisioner
}

var (
	bdMobileRe = regexp.MustCompile(`^(?:\+?88)?(01[3-9][0-9]{8})$`)
	emailRe    = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
	slugBadRe  = regexp.MustCompile(`[^a-z0-9]+`)
	disposable = map[string]bool{"mailinator.com": true, "10minutemail.com": true, "guerrillamail.com": true, "tempmail.com": true, "yopmail.com": true, "trashmail.com": true}
	reserved   = map[string]bool{"www": true, "app": true, "api": true, "sip": true, "ws": true, "turn": true, "status": true, "docs": true, "admin": true, "mail": true, "racetalk": true}
)

// NormalizeMobile returns 8801XXXXXXXXX or "".
func NormalizeMobile(m string) string {
	m = strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(m))
	if g := bdMobileRe.FindStringSubmatch(m); g != nil {
		return "88" + g[1]
	}
	return ""
}

func Slugify(s string) string {
	s = strings.Trim(slugBadRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > 30 {
		s = strings.Trim(s[:30], "-")
	}
	return s
}

func (h *Handler) Routes(mux *http.ServeMux) {
	create := httpx.NewRateLimiter(5, time.Hour)
	otp := httpx.NewRateLimiter(10, time.Hour)
	mux.Handle("POST /public/v1/signup", create.Wrap("signup", httpx.H(h.create)))
	mux.Handle("POST /public/v1/signup/{id}/otp/send", otp.Wrap("otp", httpx.H(h.sendOTP)))
	mux.HandleFunc("POST /public/v1/signup/{id}/otp/verify", httpx.H(h.verifyOTP))
	mux.HandleFunc("POST /public/v1/signup/email/verify", httpx.H(h.verifyEmail))
	mux.HandleFunc("POST /public/v1/signup/{id}/email/resend", httpx.H(h.resendEmail))
	mux.HandleFunc("POST /public/v1/signup/{id}/number-hold", httpx.H(h.hold))
	mux.HandleFunc("POST /public/v1/signup/{id}/checkout", httpx.H(h.checkout))
	mux.HandleFunc("GET /public/v1/signup/{id}/status", httpx.H(h.status))
	mux.HandleFunc("GET /public/v1/slug-available", httpx.H(h.slugAvailable))
}

type row struct {
	ID, Status, Slug, Company, Contact, Email, Mobile, Language, Cycle string
	PVID                                                               string
	Seats, OTPAttempts, OTPSends, Risk                                 int
	OTPHash                                                            *string
	OTPExp, HoldExp                                                    *time.Time
	DIDID, TenantID, Failure                                           *string
}

func (h *Handler) load(ctx context.Context, q db.Querier, r *http.Request, forUpdate bool) (*row, error) {
	tok := r.Header.Get("X-Signup-Token")
	if tok == "" {
		return nil, httpx.ErrUnauthorized
	}
	sql := `SELECT id,status,slug,company_name,contact_name,email,mobile,language,billing_cycle,package_version_id,seats,otp_attempts,otp_sends,
		risk_score,otp_hash,otp_expires_at,hold_expires_at,did_id,tenant_id,failure_reason FROM signup_requests WHERE id=$1 AND access_token_hash=$2`
	if forUpdate {
		sql += " FOR UPDATE"
	}
	var s row
	err := q.QueryRow(ctx, sql, r.PathValue("id"), security.SHA256Hex(tok)).Scan(&s.ID, &s.Status, &s.Slug, &s.Company, &s.Contact, &s.Email, &s.Mobile,
		&s.Language, &s.Cycle, &s.PVID, &s.Seats, &s.OTPAttempts, &s.OTPSends, &s.Risk, &s.OTPHash, &s.OTPExp, &s.HoldExp, &s.DIDID, &s.TenantID, &s.Failure)
	if err != nil {
		return nil, httpx.ErrNotFound
	}
	return &s, nil
}

func (h *Handler) slugTaken(ctx context.Context, q db.Querier, slug string) bool {
	if reserved[slug] {
		return true
	}
	var taken bool
	q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenants WHERE slug=$1) OR EXISTS(SELECT 1 FROM signup_requests WHERE slug=$1
		AND status NOT IN ('expired','rejected','provisioning_failed'))`, slug).Scan(&taken)
	return taken
}

func (h *Handler) slugAvailable(w http.ResponseWriter, r *http.Request) error {
	s := Slugify(r.URL.Query().Get("slug"))
	httpx.JSON(w, 200, map[string]any{"slug": s, "available": len(s) >= 3 && !h.slugTaken(r.Context(), h.D.DB, s)})
	return nil
}

type createIn struct {
	PackageCode     string         `json:"package_code"`
	BillingCycle    string         `json:"billing_cycle"`
	Seats           int            `json:"seats"`
	CompanyName     string         `json:"company_name"`
	Slug            string         `json:"slug"`
	ContactName     string         `json:"contact_name"`
	Email           string         `json:"email"`
	Mobile          string         `json:"mobile"`
	Password        string         `json:"password"`
	Language        string         `json:"language"`
	BusinessProfile map[string]any `json:"business_profile"`
	AcceptTerms     bool           `json:"accept_terms"`
	CaptchaToken    string         `json:"captcha_token"`
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) error {
	if !h.D.Cfg.SignupOpen {
		return httpx.Err(403, "signup_closed", "online signup is not open yet; please contact sales")
	}
	var in createIn
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	in.CompanyName, in.ContactName = strings.TrimSpace(in.CompanyName), strings.TrimSpace(in.ContactName)
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	mobile := NormalizeMobile(in.Mobile)
	switch {
	case !in.AcceptTerms:
		return httpx.Unprocessable("terms", "please accept the terms")
	case len(in.CompanyName) < 2 || len(in.CompanyName) > 100:
		return httpx.Unprocessable("company_name", "company name is required")
	case len(in.ContactName) < 2:
		return httpx.Unprocessable("contact_name", "your name is required")
	case !emailRe.MatchString(in.Email):
		return httpx.Unprocessable("email", "a valid email is required")
	case mobile == "":
		return httpx.Unprocessable("mobile", "a valid Bangladesh mobile number is required (01XXXXXXXXX)")
	case len(in.Password) < 10:
		return httpx.Unprocessable("password", "password must be at least 10 characters")
	}
	if in.BillingCycle == "" {
		in.BillingCycle = "monthly"
	}
	if in.BillingCycle != "monthly" && in.BillingCycle != "yearly" {
		return httpx.Unprocessable("billing_cycle", "monthly or yearly")
	}
	if in.Language != "en" {
		in.Language = "bn"
	}
	if h.Captcha != nil {
		if err := h.Captcha.Verify(r.Context(), in.CaptchaToken, httpx.ClientIP(r)); err != nil {
			return httpx.Unprocessable("captcha", err.Error())
		}
	}
	pkg, err := catalogue.CurrentByCode(r.Context(), h.D.DB, in.PackageCode)
	if err != nil {
		return httpx.Unprocessable("package_code", "unknown package")
	}
	if pkg.ContactSales {
		return httpx.Unprocessable("contact_sales", "this package is sold by our sales team; please contact sales")
	}
	in.Seats = max(in.Seats, 1)
	if !pkg.PerSeat {
		in.Seats = 1
	}
	slug := Slugify(in.Slug)
	if slug == "" {
		slug = Slugify(in.CompanyName)
	}
	if len(slug) < 3 {
		slug = slug + "-" + strings.ToLower(security.RandomDigits(3))
	}
	base := slug
	for i := 2; h.slugTaken(r.Context(), h.D.DB, slug); i++ {
		if in.Slug != "" {
			return httpx.Unprocessable("slug", "this account name is taken")
		}
		slug = fmt.Sprintf("%s-%d", base, i)
	}
	hash, err := security.HashPassword(in.Password)
	if err != nil {
		return err
	}
	// risk score: disposable email, many signups from the same IP, many signups with the same mobile
	ip := httpx.ClientIP(r)
	risk := 0
	if parts := strings.Split(in.Email, "@"); disposable[parts[len(parts)-1]] {
		risk += 50
	}
	var sameIP, sameMobile int
	h.D.DB.QueryRow(r.Context(), `SELECT count(*) FROM signup_requests WHERE signup_ip=$1::inet AND created_at > now()-interval '1 day'`, ip).Scan(&sameIP)
	h.D.DB.QueryRow(r.Context(), `SELECT count(*) FROM signup_requests WHERE mobile=$1 AND created_at > now()-interval '30 days'`, mobile).Scan(&sameMobile)
	if sameIP >= 3 {
		risk += 30
	}
	if sameMobile >= 2 {
		risk += 30
	}
	if pkg.IsTrial {
		var hadTrial bool
		h.D.DB.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM signup_requests s JOIN package_versions v ON v.id=s.package_version_id
			JOIN packages p ON p.id=v.package_id WHERE p.is_trial AND (s.mobile=$1 OR lower(s.email)=$2) AND s.status IN ('trial','provisioning','provisioned','active'))`,
			mobile, in.Email).Scan(&hadTrial)
		if hadTrial {
			return httpx.Unprocessable("trial_used", "a free trial was already used with this mobile or email; please choose a paid package")
		}
	}
	tok := security.RandomToken(24)
	profile := in.BusinessProfile
	if profile == nil {
		profile = map[string]any{}
	}
	var id string
	err = h.D.DB.QueryRow(r.Context(), `INSERT INTO signup_requests(package_version_id,billing_cycle,seats,company_name,slug,contact_name,email,mobile,
		password_hash,language,business_profile,risk_score,signup_ip,access_token_hash) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13::inet,$14) RETURNING id`,
		pkg.VersionID, in.BillingCycle, in.Seats, in.CompanyName, slug, in.ContactName, in.Email, mobile, hash, in.Language, profile, risk, ip, security.SHA256Hex(tok)).Scan(&id)
	if db.IsUniqueViolation(err) {
		return httpx.Unprocessable("slug", "this account name was just taken; try another")
	}
	if err != nil {
		return err
	}
	if err := h.issueOTP(r.Context(), id, mobile, in.Language); err != nil {
		return err
	}
	events.Emit(r.Context(), h.D.DB, nil, "signup.created", map[string]any{"signup_id": id, "package": pkg.Code, "risk": risk})
	httpx.JSON(w, 201, map[string]any{"id": id, "token": tok, "status": "pending_otp", "slug": slug, "mobile_masked": mask(mobile)})
	return nil
}

func mask(m string) string {
	if len(m) < 6 {
		return m
	}
	return "+" + m[:5] + strings.Repeat("•", len(m)-8) + m[len(m)-3:]
}

func (h *Handler) issueOTP(ctx context.Context, id, mobile, lang string) error {
	code := security.RandomDigits(6)
	tag, err := h.D.DB.Exec(ctx, `UPDATE signup_requests SET otp_hash=$2, otp_expires_at=$3, otp_attempts=0, otp_sends=otp_sends+1, updated_at=now()
		WHERE id=$1 AND otp_sends < 5`, id, security.SHA256Hex(id+code), time.Now().Add(h.D.Cfg.OTPTTL))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return httpx.Err(429, "otp_limit", "too many codes sent; please contact support")
	}
	msg := fmt.Sprintf("Your raceTalk verification code is %s. It expires in 5 minutes. Never share it.", code)
	if lang == "bn" {
		msg = fmt.Sprintf("আপনার raceTalk ভেরিফিকেশন কোড %s। ৫ মিনিটে মেয়াদ শেষ হবে। কাউকে জানাবেন না।", code)
	}
	h.D.DB.Exec(ctx, `INSERT INTO notifications_log(channel,recipient,template,status) VALUES ('sms',$1,'signup_otp','sent')`, mask(mobile))
	return h.D.Notify.SMS(ctx, mobile, msg)
}

func (h *Handler) sendOTP(w http.ResponseWriter, r *http.Request) error {
	s, err := h.load(r.Context(), h.D.DB, r, false)
	if err != nil {
		return err
	}
	if s.Status != "pending_otp" {
		return httpx.Conflict("mobile already verified")
	}
	if err := h.issueOTP(r.Context(), s.ID, s.Mobile, s.Language); err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"sent": true})
	return nil
}

func (h *Handler) verifyOTP(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Code string `json:"code"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	var emailTok, email, lang string
	err := db.InTx(r.Context(), h.D.DB, func(tx pgx.Tx) error {
		s, err := h.load(r.Context(), tx, r, true)
		if err != nil {
			return err
		}
		if s.Status != "pending_otp" {
			return httpx.Conflict("mobile already verified")
		}
		if s.OTPAttempts >= 5 {
			return httpx.Err(429, "otp_locked", "too many wrong codes; request a new code")
		}
		if s.OTPHash == nil || s.OTPExp == nil || time.Now().After(*s.OTPExp) {
			return httpx.Unprocessable("otp_expired", "code expired; request a new one")
		}
		if !security.ConstantTimeEqual(*s.OTPHash, security.SHA256Hex(s.ID+strings.TrimSpace(in.Code))) {
			tx.Exec(r.Context(), `UPDATE signup_requests SET otp_attempts=otp_attempts+1 WHERE id=$1`, s.ID)
			return nil // committed below with the attempt counted
		}
		emailTok, email, lang = security.RandomToken(24), s.Email, s.Language
		_, err = tx.Exec(r.Context(), `UPDATE signup_requests SET status='otp_verified', mobile_verified_at=now(), otp_hash=NULL, email_token_hash=$2, updated_at=now() WHERE id=$1`,
			s.ID, security.SHA256Hex(emailTok))
		return err
	})
	if err != nil {
		return err
	}
	if emailTok == "" {
		return httpx.Unprocessable("otp_wrong", "wrong code")
	}
	h.sendVerifyEmail(r.Context(), email, emailTok, lang)
	httpx.JSON(w, 200, map[string]any{"status": "otp_verified"})
	return nil
}

func (h *Handler) sendVerifyEmail(ctx context.Context, email, tok, lang string) {
	link := h.D.Cfg.PublicBaseURL + "/signup/verify-email.html?token=" + tok
	body := "Welcome to raceTalk!\n\nConfirm your email to continue your signup:\n" + link + "\n\nIf you did not sign up, ignore this email.\n"
	if lang == "bn" {
		body = "raceTalk-এ স্বাগতম!\n\nসাইনআপ চালিয়ে যেতে আপনার ইমেইল নিশ্চিত করুন:\n" + link + "\n"
	}
	h.D.Notify.Email(ctx, email, "Confirm your email for raceTalk", body)
}

func (h *Handler) resendEmail(w http.ResponseWriter, r *http.Request) error {
	s, err := h.load(r.Context(), h.D.DB, r, false)
	if err != nil {
		return err
	}
	if s.Status != "otp_verified" {
		return httpx.Conflict("email cannot be resent at this step")
	}
	tok := security.RandomToken(24)
	h.D.DB.Exec(r.Context(), `UPDATE signup_requests SET email_token_hash=$2 WHERE id=$1`, s.ID, security.SHA256Hex(tok))
	h.sendVerifyEmail(r.Context(), s.Email, tok, s.Language)
	httpx.JSON(w, 200, map[string]any{"sent": true})
	return nil
}

func (h *Handler) verifyEmail(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Token string `json:"token"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	var id string
	err := h.D.DB.QueryRow(r.Context(), `UPDATE signup_requests SET email_verified_at=now(),
		status=CASE WHEN status='otp_verified' THEN 'email_verified' ELSE status END, updated_at=now()
		WHERE email_token_hash=$1 AND status NOT IN ('expired','rejected') RETURNING id`, security.SHA256Hex(in.Token)).Scan(&id)
	if err != nil {
		return httpx.Err(410, "token_invalid", "this link is invalid or expired")
	}
	httpx.JSON(w, 200, map[string]any{"verified": true, "signup_id": id})
	return nil
}

func (h *Handler) hold(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		DIDID string `json:"did_id"`
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	var exp time.Time
	var number string
	err := db.InTx(r.Context(), h.D.DB, func(tx pgx.Tx) error {
		s, err := h.load(r.Context(), tx, r, true)
		if err != nil {
			return err
		}
		if s.Status != "email_verified" && s.Status != "number_held" {
			return httpx.Conflict("verify your mobile and email first")
		}
		exp = time.Now().Add(h.D.Cfg.NumberHoldTTL)
		err = tx.QueryRow(r.Context(), `UPDATE dids SET status='held', held_by_signup=$2, hold_expires_at=$3
			WHERE id=$1 AND tenant_id IS NULL AND (status='available' OR (status='held' AND (hold_expires_at < now() OR held_by_signup=$2)))
			RETURNING number`, in.DIDID, s.ID, exp).Scan(&number)
		if err != nil {
			return httpx.Conflict("this number was just taken; please pick another")
		}
		if _, err := tx.Exec(r.Context(), `UPDATE dids SET status='available', held_by_signup=NULL, hold_expires_at=NULL
			WHERE held_by_signup=$1 AND id<>$2 AND status='held'`, s.ID, in.DIDID); err != nil {
			return err
		}
		_, err = tx.Exec(r.Context(), `UPDATE signup_requests SET did_id=$2, hold_expires_at=$3, status='number_held', updated_at=now() WHERE id=$1`, s.ID, in.DIDID, exp)
		return err
	})
	if err != nil {
		return err
	}
	httpx.JSON(w, 200, map[string]any{"status": "number_held", "number": number, "hold_expires_at": exp})
	return nil
}

// Quote is what the customer pays at signup.
type Quote struct {
	Lines    []billing.InvoiceLine `json:"lines"`
	Subtotal int64                 `json:"subtotal_minor"`
	VAT      int64                 `json:"vat_minor"`
	Total    int64                 `json:"total_minor"`
	Trial    bool                  `json:"trial"`
}

func QuoteFor(ctx context.Context, q db.Querier, pkg *catalogue.Package, cycle string, seats int, didID *string, vatPct int) (*Quote, error) {
	qt := &Quote{Trial: pkg.IsTrial}
	if pkg.IsTrial {
		return qt, nil
	}
	fee := billing.PriceFor(pkg, cycle, seats)
	if fee > 0 {
		label := fmt.Sprintf("%s (%s)", pkg.Name, cycle)
		if pkg.PerSeat {
			label = fmt.Sprintf("%s (%s, %d seats)", pkg.Name, cycle, seats)
		}
		qt.Lines = append(qt.Lines, billing.InvoiceLine{Description: label, Quantity: 1, UnitMinor: fee})
	}
	if pkg.SetupFeeMinor > 0 {
		qt.Lines = append(qt.Lines, billing.InvoiceLine{Description: "One-time setup", Quantity: 1, UnitMinor: pkg.SetupFeeMinor})
	}
	if didID != nil {
		var kind, number string
		var price int64
		if err := q.QueryRow(ctx, `SELECT kind, number, monthly_price_minor FROM dids WHERE id=$1`, *didID).Scan(&kind, &number, &price); err == nil && kind == "premium" {
			qt.Lines = append(qt.Lines, billing.InvoiceLine{Description: "Premium number " + number + " (first month)", Quantity: 1, UnitMinor: price})
		}
	}
	if len(qt.Lines) == 0 {
		// Pay-as-you-go package: the first payment is a wallet top-up (minimum ৳500, illustrative).
		qt.Lines = append(qt.Lines, billing.InvoiceLine{Description: "Opening wallet credit", Quantity: 1, UnitMinor: 50000})
	}
	for _, l := range qt.Lines {
		qt.Subtotal += l.UnitMinor * int64(max(l.Quantity, 1))
	}
	qt.VAT = billing.VAT(qt.Subtotal, vatPct)
	qt.Total = qt.Subtotal + qt.VAT
	return qt, nil
}

func (h *Handler) checkout(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Gateway string `json:"gateway"`
		DryRun  bool   `json:"dry_run"` // quote only
	}
	if err := httpx.Decode(r, &in); err != nil {
		return err
	}
	s, err := h.load(r.Context(), h.D.DB, r, false)
	if err != nil {
		return err
	}
	if s.Status != "number_held" && s.Status != "payment_pending" {
		return httpx.Conflict("choose a number first")
	}
	if s.HoldExp == nil || time.Now().After(*s.HoldExp) {
		h.D.DB.Exec(r.Context(), `UPDATE signup_requests SET status='email_verified' WHERE id=$1`, s.ID)
		return httpx.Err(409, "hold_expired", "your number hold expired; please pick the number again")
	}
	pkg, err := catalogue.ByVersionID(r.Context(), h.D.DB, s.PVID)
	if err != nil {
		return err
	}
	qt, err := QuoteFor(r.Context(), h.D.DB, pkg, s.Cycle, s.Seats, s.DIDID, h.D.Cfg.VATPercent)
	if err != nil {
		return err
	}
	if in.DryRun {
		httpx.JSON(w, 200, map[string]any{"quote": qt, "methods": h.Payments.Available()})
		return nil
	}
	// keep the number while the customer pays
	h.D.DB.Exec(r.Context(), `UPDATE dids SET hold_expires_at=now()+interval '30 minutes' WHERE id=$1 AND held_by_signup=$2`, s.DIDID, s.ID)
	h.D.DB.Exec(r.Context(), `UPDATE signup_requests SET hold_expires_at=now()+interval '30 minutes' WHERE id=$1`, s.ID)

	if qt.Trial {
		if s.Risk >= 50 {
			h.D.DB.Exec(r.Context(), `UPDATE signup_requests SET status='kyc_pending', updated_at=now() WHERE id=$1`, s.ID)
			events.Emit(r.Context(), h.D.DB, nil, "signup.review_needed", map[string]any{"signup_id": s.ID, "risk": s.Risk})
			httpx.JSON(w, 202, map[string]any{"status": "kyc_pending", "message": "Our team will review your trial request shortly."})
			return nil
		}
		if _, err := h.D.DB.Exec(r.Context(), `UPDATE signup_requests SET status='trial', updated_at=now() WHERE id=$1 AND status='number_held'`, s.ID); err != nil {
			return err
		}
		if h.Kick != nil {
			h.Kick()
		}
		httpx.JSON(w, 200, map[string]any{"status": "trial"})
		return nil
	}
	p, err := h.Payments.Checkout(r.Context(), payments.CheckoutRequest{
		Purpose: "signup", Gateway: in.Gateway, SignupID: &s.ID, AmountMinor: qt.Total,
		Customer: payments.Customer{Name: s.Contact, Email: s.Email, Mobile: s.Mobile}, ReturnPath: "/signup/?step=status&id=" + s.ID,
	})
	if err != nil {
		return err
	}
	h.D.DB.Exec(r.Context(), `UPDATE signup_requests SET status='payment_pending', updated_at=now() WHERE id=$1`, s.ID)
	httpx.JSON(w, 200, map[string]any{"status": "payment_pending", "redirect_url": p.RedirectURL, "tran_id": p.TranID, "quote": qt})
	return nil
}

// OnPaid is the payments success handler for purpose "signup".
func OnPaid(ctx context.Context, tx pgx.Tx, p *payments.Payment) error {
	if p.SignupID == nil {
		return fmt.Errorf("signup payment without signup id")
	}
	_, err := tx.Exec(ctx, `UPDATE signup_requests SET status='paid', updated_at=now() WHERE id=$1 AND status IN ('payment_pending','number_held')`, *p.SignupID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE dids SET hold_expires_at=now()+interval '1 day' WHERE held_by_signup=$1 AND status='held'`, *p.SignupID)
	return err
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) error {
	s, err := h.load(r.Context(), h.D.DB, r, false)
	if err != nil {
		return err
	}
	rows, err := h.D.DB.Query(r.Context(), `SELECT step,name,status FROM provisioning_steps WHERE signup_id=$1 ORDER BY step`, s.ID)
	if err != nil {
		return err
	}
	type st struct {
		Step   int    `json:"step"`
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	steps, _ := pgx.CollectRows(rows, func(r pgx.CollectableRow) (st, error) {
		var x st
		err := r.Scan(&x.Step, &x.Name, &x.Status)
		return x, err
	})
	var number *string
	if s.DIDID != nil {
		var n string
		if h.D.DB.QueryRow(r.Context(), `SELECT number FROM dids WHERE id=$1`, *s.DIDID).Scan(&n) == nil {
			number = &n
		}
	}
	out := map[string]any{"id": s.ID, "status": s.Status, "slug": s.Slug, "steps": steps, "number": number, "email": s.Email,
		"mobile_masked": mask(s.Mobile), "failure_reason": s.Failure}
	if s.Status == "active" {
		out["login_url"] = h.D.Cfg.PublicBaseURL + "/portal/"
		out["username"] = s.Slug + "_admin"
	}
	httpx.JSON(w, 200, out)
	return nil
}

// ExpireStale marks abandoned signups expired and frees their numbers (run periodically).
func ExpireStale(ctx context.Context, q db.Querier) error {
	if _, err := q.Exec(ctx, `UPDATE dids SET status='available', held_by_signup=NULL, hold_expires_at=NULL WHERE status='held' AND hold_expires_at < now()`); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `UPDATE signup_requests SET status='expired', updated_at=now()
		WHERE status IN ('pending_otp','otp_verified','email_verified','number_held','payment_pending') AND updated_at < now()-interval '24 hours'`)
	return err
}
