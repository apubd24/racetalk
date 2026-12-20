-- raceTalk core schema: tenancy, identity, commerce, billing.
-- Money is stored as bigint minor units (poisha for BDT). Migrations are additive only.

CREATE EXTENSION IF NOT EXISTS pgcrypto;
CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- ---------------------------------------------------------------- tenancy
CREATE TABLE tenants (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    slug            text NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$'),
    name            text NOT NULL,
    status          text NOT NULL DEFAULT 'restricted'
                    CHECK (status IN ('restricted','active','suspended','archived')),
    billing_mode    text NOT NULL DEFAULT 'prepaid'
                    CHECK (billing_mode IN ('prepaid','postpaid','unlimited')),
    timezone        text NOT NULL DEFAULT 'Asia/Dhaka',
    language        text NOT NULL DEFAULT 'bn' CHECK (language IN ('bn','en')),
    business_profile jsonb NOT NULL DEFAULT '{}',
    branding        jsonb NOT NULL DEFAULT '{}',
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE users (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id     uuid REFERENCES tenants(id),           -- NULL = platform (super admin) user
    username      text NOT NULL UNIQUE,
    email         text,
    mobile        text,
    name          text NOT NULL,
    role          text NOT NULL CHECK (role IN ('super_admin','platform_support','reseller',
                       'tenant_admin','supervisor','agent','pbx_user','billing','developer')),
    password_hash text,
    status        text NOT NULL DEFAULT 'active' CHECK (status IN ('invited','active','disabled')),
    mfa_secret_enc bytea,
    set_password_token_hash text,
    set_password_expires_at timestamptz,
    last_login_at timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX users_tenant_idx ON users(tenant_id);
CREATE UNIQUE INDEX users_email_uq ON users(lower(email)) WHERE email IS NOT NULL AND status <> 'disabled';

CREATE TABLE audit_log (
    id         bigserial PRIMARY KEY,
    tenant_id  uuid,
    actor_id   uuid,
    action     text NOT NULL,
    target     text,
    detail     jsonb NOT NULL DEFAULT '{}',
    ip         inet,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_tenant_idx ON audit_log(tenant_id, created_at DESC);

-- ---------------------------------------------------------------- catalogue
CREATE TABLE packages (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    code        text NOT NULL UNIQUE,
    name        text NOT NULL,
    tagline     text NOT NULL DEFAULT '',
    audience    text NOT NULL DEFAULT '',
    category    text NOT NULL CHECK (category IN ('trial','pbx','callcenter','voiceblast','ai','suite','enterprise')),
    is_public   boolean NOT NULL DEFAULT true,
    is_trial    boolean NOT NULL DEFAULT false,
    contact_sales boolean NOT NULL DEFAULT false,
    popular     boolean NOT NULL DEFAULT false,
    sort        int NOT NULL DEFAULT 100,
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- A package version is frozen once a tenant subscribes to it; price changes create a new version.
CREATE TABLE package_versions (
    id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    package_id          uuid NOT NULL REFERENCES packages(id),
    version             int NOT NULL,
    billing_mode        text NOT NULL CHECK (billing_mode IN ('prepaid','postpaid','unlimited')),
    currency            text NOT NULL DEFAULT 'BDT',
    price_monthly_minor bigint NOT NULL DEFAULT 0,
    price_yearly_minor  bigint NOT NULL DEFAULT 0,
    per_seat            boolean NOT NULL DEFAULT false,   -- price is per agent seat
    setup_fee_minor     bigint NOT NULL DEFAULT 0,
    trial_days          int NOT NULL DEFAULT 0,
    trial_credit_minor  bigint NOT NULL DEFAULT 0,
    included_voice_minutes int NOT NULL DEFAULT 0,       -- per billing period
    included_ai_minutes    int NOT NULL DEFAULT 0,
    fair_use_minutes    int,                               -- for unlimited plans
    limits              jsonb NOT NULL DEFAULT '{}',       -- extensions, agents, dids, ivrs, concurrent_calls, ...
    features            jsonb NOT NULL DEFAULT '[]',       -- marketing bullet list
    entitlements        jsonb NOT NULL DEFAULT '{}',       -- feature flags: recording_days, crm, ai, dialer, ...
    rate_plan_code      text NOT NULL DEFAULT 'standard',
    is_current          boolean NOT NULL DEFAULT true,
    frozen              boolean NOT NULL DEFAULT false,
    credit_limit_minor  bigint NOT NULL DEFAULT 0,        -- postpaid default credit limit
    fingerprint         text NOT NULL DEFAULT '',
    created_at          timestamptz NOT NULL DEFAULT now(),
    UNIQUE (package_id, version)
);
CREATE UNIQUE INDEX package_versions_current_uq ON package_versions(package_id) WHERE is_current;

CREATE TABLE addons (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    code        text NOT NULL UNIQUE,
    name        text NOT NULL,
    unit        text NOT NULL,                  -- extension, agent_seat, did, ai_minutes, storage_gb, ...
    quantity    int NOT NULL DEFAULT 1,
    price_minor bigint NOT NULL,
    recurring   boolean NOT NULL DEFAULT true,
    currency    text NOT NULL DEFAULT 'BDT',
    active      boolean NOT NULL DEFAULT true
);

-- Voice / AI minute packages ("minute bundles").
CREATE TABLE minute_bundles (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    code          text NOT NULL UNIQUE,
    name          text NOT NULL,
    kind          text NOT NULL CHECK (kind IN ('voice','ai')),
    minutes       int NOT NULL CHECK (minutes > 0),
    scope         text NOT NULL DEFAULT 'bd_all',  -- destination scope: bd_all, bd_mobile, onnet, intl
    validity_days int NOT NULL DEFAULT 30,
    price_minor   bigint NOT NULL,
    currency      text NOT NULL DEFAULT 'BDT',
    active        boolean NOT NULL DEFAULT true,
    sort          int NOT NULL DEFAULT 100
);

CREATE TABLE rate_plans (
    id    uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    code  text NOT NULL UNIQUE,
    name  text NOT NULL,
    currency text NOT NULL DEFAULT 'BDT'
);
CREATE TABLE rates (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    rate_plan_id       uuid NOT NULL REFERENCES rate_plans(id),
    prefix             text NOT NULL,
    description        text NOT NULL DEFAULT '',
    scope              text NOT NULL DEFAULT 'bd_all',
    rate_per_min_minor bigint NOT NULL,          -- poisha per minute
    connect_fee_minor  bigint NOT NULL DEFAULT 0,
    min_seconds        int NOT NULL DEFAULT 0,
    increment_seconds  int NOT NULL DEFAULT 60,
    UNIQUE (rate_plan_id, prefix)
);

CREATE TABLE starter_kit_templates (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    package_code text NOT NULL,
    version      int NOT NULL,
    body         jsonb NOT NULL,
    is_current   boolean NOT NULL DEFAULT true,
    created_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (package_code, version)
);

-- ---------------------------------------------------------------- numbers
CREATE TABLE dids (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    number          text NOT NULL UNIQUE,
    region          text NOT NULL DEFAULT 'Dhaka',
    kind            text NOT NULL DEFAULT 'standard' CHECK (kind IN ('standard','premium','tollfree','mobile')),
    status          text NOT NULL DEFAULT 'available'
                    CHECK (status IN ('available','held','reserved','assigned','quarantine','disabled')),
    tenant_id       uuid REFERENCES tenants(id),
    held_by_signup  uuid,
    hold_expires_at timestamptz,
    quarantine_until timestamptz,
    monthly_price_minor bigint NOT NULL DEFAULT 0,
    kyc_required    boolean NOT NULL DEFAULT false,
    carrier         text NOT NULL DEFAULT 'default',
    created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX dids_status_idx ON dids(status);
CREATE INDEX dids_number_trgm ON dids USING gin (number gin_trgm_ops);

-- ---------------------------------------------------------------- signup
CREATE TABLE signup_requests (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    status             text NOT NULL DEFAULT 'pending_otp' CHECK (status IN (
                        'pending_otp','otp_verified','email_verified','number_held','payment_pending',
                        'paid','trial','kyc_pending','provisioning','provisioned','provisioning_failed',
                        'active','expired','rejected')),
    package_version_id uuid NOT NULL REFERENCES package_versions(id),
    billing_cycle      text NOT NULL DEFAULT 'monthly' CHECK (billing_cycle IN ('monthly','yearly')),
    seats              int NOT NULL DEFAULT 1,
    company_name       text NOT NULL,
    slug               text NOT NULL,
    contact_name       text NOT NULL,
    email              text NOT NULL,
    mobile             text NOT NULL,
    password_hash      text NOT NULL,
    language           text NOT NULL DEFAULT 'bn',
    business_profile   jsonb NOT NULL DEFAULT '{}',
    access_token_hash  text NOT NULL,                 -- bearer for the signup wizard (X-Signup-Token)
    otp_hash           text,
    otp_expires_at     timestamptz,
    otp_attempts       int NOT NULL DEFAULT 0,
    otp_sends          int NOT NULL DEFAULT 0,
    mobile_verified_at timestamptz,
    email_token_hash   text,
    email_verified_at  timestamptz,
    did_id             uuid REFERENCES dids(id),
    hold_expires_at    timestamptz,
    coupon_code        text,
    risk_score         int NOT NULL DEFAULT 0,
    signup_ip          inet,
    tenant_id          uuid REFERENCES tenants(id),
    failure_reason     text,
    created_at         timestamptz NOT NULL DEFAULT now(),
    updated_at         timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX signup_status_idx ON signup_requests(status, created_at);
CREATE UNIQUE INDEX signup_slug_open_uq ON signup_requests(slug)
    WHERE status NOT IN ('expired','rejected','provisioning_failed');

CREATE TABLE provisioning_steps (
    signup_id  uuid NOT NULL REFERENCES signup_requests(id),
    step       int NOT NULL,
    name       text NOT NULL,
    status     text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','done','failed','compensated')),
    attempts   int NOT NULL DEFAULT 0,
    last_error text,
    result     jsonb NOT NULL DEFAULT '{}',
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (signup_id, step)
);

-- ---------------------------------------------------------------- subscriptions, wallet, ledger
CREATE TABLE subscriptions (
    id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id          uuid NOT NULL REFERENCES tenants(id),
    package_version_id uuid NOT NULL REFERENCES package_versions(id),
    billing_cycle      text NOT NULL CHECK (billing_cycle IN ('monthly','yearly')),
    seats              int NOT NULL DEFAULT 1,
    status             text NOT NULL CHECK (status IN ('trialing','active','past_due','cancelled','expired')),
    trial_ends_at      timestamptz,
    current_period_start timestamptz NOT NULL,
    current_period_end   timestamptz NOT NULL,
    cancel_at_period_end boolean NOT NULL DEFAULT false,
    created_at         timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX subscriptions_live_uq ON subscriptions(tenant_id) WHERE status IN ('trialing','active','past_due');

CREATE TABLE subscription_addons (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    subscription_id uuid NOT NULL REFERENCES subscriptions(id),
    addon_id        uuid NOT NULL REFERENCES addons(id),
    quantity        int NOT NULL DEFAULT 1,
    created_at      timestamptz NOT NULL DEFAULT now()
);

-- Effective limits/flags for a tenant = package version + add-ons + overrides.
CREATE TABLE entitlements (
    tenant_id uuid NOT NULL REFERENCES tenants(id),
    key       text NOT NULL,
    value     jsonb NOT NULL,
    source    text NOT NULL DEFAULT 'package',
    PRIMARY KEY (tenant_id, key)
);

CREATE TABLE wallets (
    tenant_id          uuid PRIMARY KEY REFERENCES tenants(id),
    currency           text NOT NULL DEFAULT 'BDT',
    balance_minor      bigint NOT NULL DEFAULT 0,
    reserved_minor     bigint NOT NULL DEFAULT 0,
    credit_limit_minor bigint NOT NULL DEFAULT 0,   -- postpaid: how far negative the balance may go
    low_balance_minor  bigint NOT NULL DEFAULT 10000,
    auto_recharge      jsonb,
    updated_at         timestamptz NOT NULL DEFAULT now()
);

-- Immutable ledger. Every money movement is one row; balance_after is the wallet balance after it.
CREATE TABLE ledger_entries (
    id              bigserial PRIMARY KEY,
    tenant_id       uuid NOT NULL REFERENCES tenants(id),
    amount_minor    bigint NOT NULL,           -- + credit, - debit
    kind            text NOT NULL CHECK (kind IN ('payment','trial_credit','subscription','addon','bundle',
                         'usage','refund','adjustment','invoice_settle','did_rental','reversal')),
    description     text NOT NULL DEFAULT '',
    ref_type        text,
    ref_id          text,
    idempotency_key text NOT NULL UNIQUE,
    balance_after   bigint NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ledger_tenant_idx ON ledger_entries(tenant_id, id DESC);
CREATE RULE ledger_no_update AS ON UPDATE TO ledger_entries DO INSTEAD NOTHING;
CREATE RULE ledger_no_delete AS ON DELETE TO ledger_entries DO INSTEAD NOTHING;

-- Minute buckets: included minutes from the package each period, and bought bundles.
CREATE TABLE minute_balances (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    uuid NOT NULL REFERENCES tenants(id),
    kind         text NOT NULL CHECK (kind IN ('voice','ai')),
    scope        text NOT NULL DEFAULT 'bd_all',
    source       text NOT NULL,                      -- package:<code> | bundle:<code> | fair_use
    seconds_total bigint NOT NULL,
    seconds_used  bigint NOT NULL DEFAULT 0,
    starts_at    timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    idempotency_key text NOT NULL UNIQUE,
    CHECK (seconds_used <= seconds_total)
);
CREATE INDEX minute_balances_tenant_idx ON minute_balances(tenant_id, kind, expires_at);

CREATE TABLE cdrs (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id        uuid NOT NULL REFERENCES tenants(id),
    call_id          text NOT NULL UNIQUE,
    module           text NOT NULL DEFAULT 'pbx' CHECK (module IN ('pbx','callcenter','voiceblast','ai')),
    direction        text NOT NULL CHECK (direction IN ('inbound','outbound','internal')),
    src              text NOT NULL,
    dst              text NOT NULL,
    started_at       timestamptz NOT NULL,
    answered_at      timestamptz,
    ended_at         timestamptz NOT NULL,
    billsec          int NOT NULL DEFAULT 0,
    disposition      text NOT NULL,
    rate_prefix      text,
    cost_minor       bigint NOT NULL DEFAULT 0,
    bundle_seconds   int NOT NULL DEFAULT 0,
    ai_seconds       int NOT NULL DEFAULT 0,
    recording_key    text,
    rated_at         timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX cdrs_tenant_idx ON cdrs(tenant_id, started_at DESC);

CREATE TABLE invoices (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id      uuid NOT NULL REFERENCES tenants(id),
    number         text NOT NULL UNIQUE,
    kind           text NOT NULL CHECK (kind IN ('subscription','postpaid_usage','topup','addon','bundle','signup')),
    period_start   date,
    period_end     date,
    status         text NOT NULL DEFAULT 'open' CHECK (status IN ('draft','open','paid','void','overdue')),
    currency       text NOT NULL DEFAULT 'BDT',
    subtotal_minor bigint NOT NULL,
    vat_minor      bigint NOT NULL,
    total_minor    bigint NOT NULL,
    due_at         timestamptz,
    paid_at        timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE invoice_lines (
    id           bigserial PRIMARY KEY,
    invoice_id   uuid NOT NULL REFERENCES invoices(id),
    description  text NOT NULL,
    quantity     numeric NOT NULL DEFAULT 1,
    unit_minor   bigint NOT NULL,
    amount_minor bigint NOT NULL
);
CREATE SEQUENCE invoice_number_seq;

CREATE TABLE coupons (
    code          text PRIMARY KEY,
    percent_off   int CHECK (percent_off BETWEEN 1 AND 100),
    amount_off_minor bigint,
    max_redemptions int,
    redeemed      int NOT NULL DEFAULT 0,
    expires_at    timestamptz
);

-- ---------------------------------------------------------------- payments
CREATE TABLE payments (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tran_id         text NOT NULL UNIQUE,                 -- our idempotency key sent to the gateway
    gateway         text NOT NULL,
    purpose         text NOT NULL CHECK (purpose IN ('signup','topup','invoice','addon','bundle','upgrade')),
    tenant_id       uuid REFERENCES tenants(id),
    signup_id       uuid REFERENCES signup_requests(id),
    ref_id          text,
    amount_minor    bigint NOT NULL CHECK (amount_minor > 0),
    currency        text NOT NULL DEFAULT 'BDT',
    status          text NOT NULL DEFAULT 'initiated'
                    CHECK (status IN ('initiated','pending','succeeded','failed','cancelled','refunded')),
    gateway_txn_id  text UNIQUE,
    gateway_session text,
    redirect_url    text,
    validated_at    timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE payment_events (
    id          bigserial PRIMARY KEY,
    payment_id  uuid REFERENCES payments(id),
    gateway     text NOT NULL,
    kind        text NOT NULL,                  -- ipn, return, query, refund
    raw         jsonb NOT NULL,
    verified    boolean NOT NULL DEFAULT false,
    note        text,
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- ---------------------------------------------------------------- events
CREATE TABLE outbox_events (
    id           bigserial PRIMARY KEY,
    event_id     uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE,
    tenant_id    uuid,
    type         text NOT NULL,
    payload      jsonb NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    published_at timestamptz
);
CREATE INDEX outbox_unpublished_idx ON outbox_events(id) WHERE published_at IS NULL;

CREATE TABLE notifications_log (
    id         bigserial PRIMARY KEY,
    channel    text NOT NULL CHECK (channel IN ('sms','email','push','voice')),
    recipient  text NOT NULL,
    template   text NOT NULL,
    status     text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
