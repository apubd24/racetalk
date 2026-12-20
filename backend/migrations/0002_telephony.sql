-- Telephony objects (PBX, call center, VoiceBlast, AI) and Asterisk PJSIP realtime tables.

CREATE TABLE extensions (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    uuid NOT NULL REFERENCES tenants(id),
    number       text NOT NULL CHECK (number ~ '^[0-9]{2,6}$'),
    name         text NOT NULL,
    sip_username text NOT NULL UNIQUE,             -- <slug>_<number>, also the PJSIP endpoint id
    secret_enc   bytea NOT NULL,                    -- AES-GCM, never returned except via QR/portal reveal
    webrtc       boolean NOT NULL DEFAULT true,
    voicemail    boolean NOT NULL DEFAULT true,
    voicemail_pin_enc bytea,
    forward_to   text,
    dnd          boolean NOT NULL DEFAULT false,
    recording    boolean NOT NULL DEFAULT false,
    status       text NOT NULL DEFAULT 'active' CHECK (status IN ('active','disabled')),
    created_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, number)
);

CREATE TABLE agents (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    uuid NOT NULL REFERENCES tenants(id),
    user_id      uuid REFERENCES users(id),
    name         text NOT NULL,
    extension_id uuid REFERENCES extensions(id),
    skills       jsonb NOT NULL DEFAULT '{}',
    state        text NOT NULL DEFAULT 'logged_out' CHECK (state IN ('logged_out','available','on_call','wrap_up','break')),
    created_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name)
);

CREATE TABLE queues (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    uuid NOT NULL REFERENCES tenants(id),
    name         text NOT NULL,
    strategy     text NOT NULL DEFAULT 'round_robin' CHECK (strategy IN ('round_robin','ring_all','least_recent','fewest_calls','skills')),
    max_wait_seconds int NOT NULL DEFAULT 300,
    wrap_up_seconds  int NOT NULL DEFAULT 10,
    music_on_hold    text NOT NULL DEFAULT 'default',
    callback_enabled boolean NOT NULL DEFAULT true,     -- virtual hold
    created_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name)
);
CREATE TABLE queue_members (
    queue_id  uuid NOT NULL REFERENCES queues(id) ON DELETE CASCADE,
    agent_id  uuid NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    penalty   int NOT NULL DEFAULT 0,
    PRIMARY KEY (queue_id, agent_id)
);

CREATE TABLE ring_groups (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid NOT NULL REFERENCES tenants(id),
    name       text NOT NULL,
    number     text,
    strategy   text NOT NULL DEFAULT 'ring_all',
    members    jsonb NOT NULL DEFAULT '[]',
    UNIQUE (tenant_id, name)
);

CREATE TABLE time_rules (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid NOT NULL REFERENCES tenants(id),
    name       text NOT NULL,
    timezone   text NOT NULL DEFAULT 'Asia/Dhaka',
    spec       jsonb NOT NULL,                         -- {"days":["sun",...],"open":"09:00","close":"18:00","holidays":"bd"}
    UNIQUE (tenant_id, name)
);

-- One flow runtime for IVR, campaign scripts and AI hand-offs. Definition is a node graph (React Flow).
CREATE TABLE flows (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    uuid NOT NULL REFERENCES tenants(id),
    kind         text NOT NULL CHECK (kind IN ('ivr','campaign','ai_handoff')),
    name         text NOT NULL,
    definition   jsonb NOT NULL,
    version      int NOT NULL DEFAULT 1,
    published    boolean NOT NULL DEFAULT false,
    time_rule_id uuid REFERENCES time_rules(id),
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, kind, name)
);

CREATE TABLE inbound_routes (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid NOT NULL REFERENCES tenants(id),
    did_id      uuid NOT NULL UNIQUE REFERENCES dids(id),
    target_type text NOT NULL CHECK (target_type IN ('flow','extension','queue','ring_group','ai_agent','voicemail')),
    target_id   uuid NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE caller_ids (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid NOT NULL REFERENCES tenants(id),
    number     text NOT NULL,
    verified   boolean NOT NULL DEFAULT false,
    is_default boolean NOT NULL DEFAULT false,
    UNIQUE (tenant_id, number)
);

CREATE TABLE contact_lists (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid NOT NULL REFERENCES tenants(id),
    name       text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name)
);
CREATE TABLE contacts (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    list_id    uuid NOT NULL REFERENCES contact_lists(id) ON DELETE CASCADE,
    tenant_id  uuid NOT NULL REFERENCES tenants(id),
    phone      text NOT NULL,
    name       text,
    vars       jsonb NOT NULL DEFAULT '{}',
    verified   boolean NOT NULL DEFAULT false,   -- owner-verified number (allowed while tenant restricted)
    UNIQUE (list_id, phone)
);
CREATE TABLE dnc_numbers (
    tenant_id uuid NOT NULL REFERENCES tenants(id),
    phone     text NOT NULL,
    PRIMARY KEY (tenant_id, phone)
);

CREATE TABLE campaigns (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id      uuid NOT NULL REFERENCES tenants(id),
    name           text NOT NULL,
    type           text NOT NULL CHECK (type IN ('broadcast','ivr_survey','press1_transfer','otp','reminder',
                        'ai_outbound','predictive','progressive','preview')),
    status         text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','pending_approval','scheduled','running','paused','completed','cancelled')),
    list_id        uuid REFERENCES contact_lists(id),
    flow_id        uuid REFERENCES flows(id),
    message        jsonb NOT NULL DEFAULT '{}',     -- {"tts":{"bn":..,"en":..}} or {"audio_key":..}
    caller_id      text,
    max_retries    int NOT NULL DEFAULT 1,
    retry_minutes  int NOT NULL DEFAULT 30,
    cps            int NOT NULL DEFAULT 1,
    max_concurrent int NOT NULL DEFAULT 5,
    budget_minor   bigint,
    calling_hours  jsonb NOT NULL DEFAULT '{"start":"09:00","end":"20:00"}',
    amd            boolean NOT NULL DEFAULT false,
    schedule_at    timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE campaign_attempts (
    id          bigserial PRIMARY KEY,
    campaign_id uuid NOT NULL REFERENCES campaigns(id),
    contact_id  uuid NOT NULL REFERENCES contacts(id),
    attempt     int NOT NULL,
    status      text NOT NULL,
    call_id     text,
    dtmf        text,
    created_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (campaign_id, contact_id, attempt)
);

CREATE TABLE ai_agents (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id      uuid NOT NULL REFERENCES tenants(id),
    name           text NOT NULL,
    template       text NOT NULL DEFAULT 'custom',
    persona        jsonb NOT NULL DEFAULT '{}',     -- company, role, tone, greeting
    languages      text[] NOT NULL DEFAULT ARRAY['bn','en'],
    voice          text NOT NULL DEFAULT 'default',
    system_prompt  text NOT NULL DEFAULT '',
    tools          text[] NOT NULL DEFAULT ARRAY[]::text[],
    handoff_queue_id uuid REFERENCES queues(id),
    max_call_seconds int NOT NULL DEFAULT 600,
    enabled        boolean NOT NULL DEFAULT false,
    status         text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','published','disabled')),
    version        int NOT NULL DEFAULT 1,
    created_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name)
);
CREATE TABLE ai_kb_documents (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid NOT NULL REFERENCES tenants(id),
    ai_agent_id uuid REFERENCES ai_agents(id) ON DELETE CASCADE,
    title       text NOT NULL,
    source      text NOT NULL,          -- faq | file:<key> | url
    content     text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE onboarding_tasks (
    tenant_id uuid NOT NULL REFERENCES tenants(id),
    code      text NOT NULL,
    title     text NOT NULL,
    sort      int NOT NULL,
    done_at   timestamptz,
    PRIMARY KEY (tenant_id, code)
);

-- ---------------------------------------------------------------- connect (API, CRM, webhooks)
CREATE TABLE api_keys (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid NOT NULL REFERENCES tenants(id),
    name        text NOT NULL,
    prefix      text NOT NULL UNIQUE,
    hash        text NOT NULL,
    scopes      text[] NOT NULL,
    last_used_at timestamptz,
    revoked_at  timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE webhooks (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid NOT NULL REFERENCES tenants(id),
    url        text NOT NULL,
    secret_enc bytea NOT NULL,
    events     text[] NOT NULL,
    active     boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE webhook_deliveries (
    id          bigserial PRIMARY KEY,
    webhook_id  uuid NOT NULL REFERENCES webhooks(id) ON DELETE CASCADE,
    event_id    uuid NOT NULL,
    status      int,
    attempts    int NOT NULL DEFAULT 0,
    next_try_at timestamptz,
    last_error  text,
    created_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (webhook_id, event_id)
);
CREATE TABLE crm_connections (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid NOT NULL REFERENCES tenants(id),
    vendor     text NOT NULL CHECK (vendor IN ('zoho','hubspot','odoo','erpnext','salesforce','bitrix24','freshsales','webhook')),
    status     text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','connected','error','disabled')),
    config     jsonb NOT NULL DEFAULT '{}',
    token_enc  bytea,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, vendor)
);

CREATE TABLE device_tokens (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    platform   text NOT NULL CHECK (platform IN ('android','ios')),
    kind       text NOT NULL CHECK (kind IN ('fcm','apns_voip','apns')),
    token      text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE provisioning_qr_tokens (
    token_hash   text PRIMARY KEY,
    extension_id uuid NOT NULL REFERENCES extensions(id) ON DELETE CASCADE,
    expires_at   timestamptz NOT NULL,
    used_at      timestamptz
);

-- ---------------------------------------------------------------- Asterisk PJSIP realtime (subset of upstream schema)
-- Asterisk reads these through res_odbc / res_config_odbc (see deploy/asterisk/extconfig.conf).
-- Only the Go control plane writes them.
CREATE TABLE ps_aors (
    id                 varchar(255) PRIMARY KEY,
    max_contacts       int DEFAULT 3,
    remove_existing    varchar(3) DEFAULT 'yes',
    qualify_frequency  int DEFAULT 60,
    support_path       varchar(3) DEFAULT 'yes'
);
CREATE TABLE ps_auths (
    id        varchar(255) PRIMARY KEY,
    auth_type varchar(40) DEFAULT 'md5',
    username  varchar(255),
    password  varchar(255),
    md5_cred  varchar(255),
    realm     varchar(255)
);
CREATE TABLE ps_endpoints (
    id                   varchar(255) PRIMARY KEY,
    transport            varchar(40),
    aors                 varchar(2048),
    auth                 varchar(255),
    context              varchar(255) DEFAULT 'rt-pbx',
    disallow             varchar(255) DEFAULT 'all',
    allow                varchar(255) DEFAULT 'opus,ulaw,alaw',
    direct_media         varchar(3) DEFAULT 'no',
    callerid             varchar(255),
    webrtc               varchar(3) DEFAULT 'no',
    dtls_auto_generate_cert varchar(3),
    rtp_symmetric        varchar(3) DEFAULT 'yes',
    force_rport          varchar(3) DEFAULT 'yes',
    rewrite_contact      varchar(3) DEFAULT 'yes',
    set_var              text,                -- RT_TENANT=<uuid>;RT_EXT=<number>
    accountcode          varchar(80),
    mailboxes            varchar(255),
    device_state_busy_at int DEFAULT 1
);
CREATE TABLE ps_contacts (
    id                  varchar(255) PRIMARY KEY,
    uri                 varchar(511),
    expiration_time     bigint,
    qualify_frequency   int,
    outbound_proxy      varchar(255),
    path                text,
    user_agent          varchar(255),
    qualify_timeout     float,
    reg_server          varchar(255),
    authenticate_qualify varchar(3),
    via_addr            varchar(40),
    via_port            int,
    call_id             varchar(255),
    endpoint            varchar(255),
    prune_on_boot       varchar(3)
);

-- Voice OTP API (sent via the VoiceBlast lane)
CREATE TABLE voice_otps (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid NOT NULL REFERENCES tenants(id),
    phone       text NOT NULL,
    code_hash   text NOT NULL,
    attempts    int NOT NULL DEFAULT 0,
    call_id     text,
    expires_at  timestamptz NOT NULL,
    verified_at timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX voice_otps_tenant_idx ON voice_otps(tenant_id, created_at DESC);

-- Rendered TTS prompts (text -> sound file key used by Asterisk)
CREATE TABLE tts_cache (
    key        text PRIMARY KEY,           -- sha1(lang|voice|text)
    lang       text NOT NULL,
    text       text NOT NULL,
    status     text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','ready','failed')),
    created_at timestamptz NOT NULL DEFAULT now()
);
