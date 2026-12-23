-- 0005: media node cluster and call distribution, external object storage, external ClickHouse,
-- AI runtime settings, RAG chunks and richer AI call sessions. Everything here is managed from
-- the Global Admin (Super Admin) console; secrets are stored sealed (AES-256-GCM), never plain.

-- ---------------------------------------------------------------- media nodes (Asterisk)

CREATE TABLE media_nodes (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name            text NOT NULL UNIQUE,
    site            text NOT NULL DEFAULT 'dc1',
    pools           text[] NOT NULL DEFAULT ARRAY['pbx'],      -- pbx | callcenter | voiceblast | ai
    sip_uri         text NOT NULL,                             -- sip:10.20.0.21:5060 (private VLAN)
    ari_url         text NOT NULL DEFAULT '',                  -- http://10.20.0.21:8088 (health, load, originate)
    ari_user        text NOT NULL DEFAULT '',
    ari_secret      bytea,                                     -- sealed
    weight          int  NOT NULL DEFAULT 100 CHECK (weight BETWEEN 1 AND 1000),
    priority        int  NOT NULL DEFAULT 1   CHECK (priority BETWEEN 1 AND 99),   -- 1 = first choice
    max_channels    int  NOT NULL DEFAULT 500 CHECK (max_channels > 0),
    state           text NOT NULL DEFAULT 'active' CHECK (state IN ('active','draining','disabled')),
    -- live health, written by the monitor
    healthy         boolean NOT NULL DEFAULT false,
    health_reason   text NOT NULL DEFAULT 'not checked yet',
    fail_count      int NOT NULL DEFAULT 0,
    active_channels int NOT NULL DEFAULT 0,
    asterisk_version text NOT NULL DEFAULT '',
    last_check_at   timestamptz,
    last_ok_at      timestamptz,
    routed_total    bigint NOT NULL DEFAULT 0,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE distribution_policies (
    pool            text PRIMARY KEY CHECK (pool IN ('pbx','callcenter','voiceblast','ai')),
    algorithm       text NOT NULL DEFAULT 'round_robin'
                    CHECK (algorithm IN ('round_robin','least_loaded','weighted','priority_failover')),
    sticky_tenant   boolean NOT NULL DEFAULT false,    -- keep one tenant on one node while it is healthy
    high_water_pct  int NOT NULL DEFAULT 95 CHECK (high_water_pct BETWEEN 10 AND 100),
    resume_pct      int NOT NULL DEFAULT 85 CHECK (resume_pct BETWEEN 5 AND 100),
    max_attempts    int NOT NULL DEFAULT 3 CHECK (max_attempts BETWEEN 1 AND 10),
    failover_codes  text NOT NULL DEFAULT '408,480,500,502,503,504',
    fallback_pool   text CHECK (fallback_pool IN ('pbx','callcenter','voiceblast','ai')),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    updated_by      uuid
);
-- four separate pools; no pool borrows another pool's nodes unless the admin sets a fallback pool
INSERT INTO distribution_policies(pool, algorithm) VALUES
    ('pbx','round_robin'), ('callcenter','least_loaded'), ('voiceblast','weighted'), ('ai','least_loaded');

-- one sample per node per check (kept 48 h) for the monitoring charts
CREATE TABLE node_metrics (
    node_id   uuid NOT NULL REFERENCES media_nodes(id) ON DELETE CASCADE,
    at        timestamptz NOT NULL DEFAULT now(),
    channels  int NOT NULL,
    healthy   boolean NOT NULL,
    latency_ms int NOT NULL DEFAULT 0,
    PRIMARY KEY (node_id, at)
);

-- Kamailio's own dispatcher table (fallback when the routing API cannot be reached).
-- raceTalk rewrites it from media_nodes; Kamailio reads it with search_path=kamailio.
CREATE SCHEMA IF NOT EXISTS kamailio;
CREATE TABLE kamailio.version (
    table_name    varchar(32) NOT NULL PRIMARY KEY,
    table_version int NOT NULL DEFAULT 0
);
INSERT INTO kamailio.version VALUES ('dispatcher', 4);
CREATE TABLE kamailio.dispatcher (
    id          serial PRIMARY KEY,
    setid       int NOT NULL DEFAULT 0,
    destination varchar(192) NOT NULL DEFAULT '',
    flags       int NOT NULL DEFAULT 0,
    priority    int NOT NULL DEFAULT 0,
    attrs       varchar(128) NOT NULL DEFAULT '',
    description varchar(64) NOT NULL DEFAULT ''
);

-- ---------------------------------------------------------------- external object storage

CREATE TABLE storage_connections (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name         text NOT NULL UNIQUE,
    provider     text NOT NULL CHECK (provider IN ('rustfs','minio','seaweedfs','aws_s3','gcs','s3_compatible')),
    endpoint     text NOT NULL,                 -- host[:port], no scheme (s3.amazonaws.com, storage.googleapis.com, 10.30.0.40:9000)
    use_ssl      boolean NOT NULL DEFAULT true,
    path_style   boolean NOT NULL DEFAULT true,
    region       text NOT NULL DEFAULT 'us-east-1',
    bucket       text NOT NULL,
    prefix       text NOT NULL DEFAULT '',
    access_key   text NOT NULL,
    secret       bytea NOT NULL,                -- sealed
    status       text NOT NULL DEFAULT 'untested' CHECK (status IN ('untested','ok','error')),
    last_error   text NOT NULL DEFAULT '',
    last_test_at timestamptz,
    created_at   timestamptz NOT NULL DEFAULT now()
);

-- which connection stores which kind of file; tenant_id NULL = platform default
CREATE TABLE storage_assignments (
    id            bigserial PRIMARY KEY,
    purpose       text NOT NULL CHECK (purpose IN ('recordings','voicemail','logos','images','files','tts_cache','exports')),
    tenant_id     uuid REFERENCES tenants(id) ON DELETE CASCADE,
    connection_id uuid NOT NULL REFERENCES storage_connections(id),
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX storage_assignments_uq ON storage_assignments(purpose, coalesce(tenant_id, '00000000-0000-0000-0000-000000000000'::uuid));

-- every stored object remembers its connection, so changing an assignment never loses old files
CREATE TABLE stored_objects (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id     uuid REFERENCES tenants(id),
    purpose       text NOT NULL,
    connection_id uuid NOT NULL REFERENCES storage_connections(id),
    object_key    text NOT NULL,
    content_type  text NOT NULL DEFAULT 'application/octet-stream',
    size_bytes    bigint NOT NULL DEFAULT 0,
    status        text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','stored','deleted')),
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX stored_objects_tenant ON stored_objects(tenant_id, purpose, created_at DESC);

ALTER TABLE cdrs ADD COLUMN recording_object_id uuid REFERENCES stored_objects(id);
ALTER TABLE tenants ADD COLUMN logo_object_id uuid REFERENCES stored_objects(id);

CREATE TABLE voicemail_messages (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id    uuid NOT NULL REFERENCES tenants(id),
    mailbox      text NOT NULL,
    caller       text NOT NULL DEFAULT '',
    duration_s   int NOT NULL DEFAULT 0,
    object_id    uuid REFERENCES stored_objects(id),
    heard        boolean NOT NULL DEFAULT false,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX voicemail_messages_tenant ON voicemail_messages(tenant_id, mailbox, created_at DESC);

-- ---------------------------------------------------------------- external ClickHouse

CREATE TABLE clickhouse_connections (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name           text NOT NULL UNIQUE,
    urls           text[] NOT NULL,              -- http(s)://host:8123, one per replica; tried in order
    database       text NOT NULL DEFAULT 'racetalk',
    username       text NOT NULL DEFAULT 'default',
    password       bytea,                        -- sealed
    cluster        text NOT NULL DEFAULT '',     -- ON CLUSTER name; empty = single node / no Distributed tables
    export_enabled boolean NOT NULL DEFAULT false,
    streams        text[] NOT NULL DEFAULT ARRAY['cdrs','ai_sessions','node_metrics'],
    status         text NOT NULL DEFAULT 'untested' CHECK (status IN ('untested','ok','error')),
    server_version text NOT NULL DEFAULT '',
    last_error     text NOT NULL DEFAULT '',
    last_test_at   timestamptz,
    schema_ready   boolean NOT NULL DEFAULT false,
    created_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE analytics_cursors (
    connection_id uuid NOT NULL REFERENCES clickhouse_connections(id) ON DELETE CASCADE,
    stream        text NOT NULL,
    last_at       timestamptz NOT NULL DEFAULT 'epoch',
    last_id       text NOT NULL DEFAULT '',
    exported      bigint NOT NULL DEFAULT 0,
    last_run_at   timestamptz,
    last_error    text NOT NULL DEFAULT '',
    PRIMARY KEY (connection_id, stream)
);

-- ---------------------------------------------------------------- platform settings (AI providers, ...)

CREATE TABLE platform_settings (
    key        text PRIMARY KEY,
    value      jsonb NOT NULL DEFAULT '{}',
    secret     bytea,                 -- sealed API key for the provider, if any
    updated_at timestamptz NOT NULL DEFAULT now(),
    updated_by uuid
);

-- ---------------------------------------------------------------- AI runtime

CREATE TABLE ai_kb_chunks (
    id          bigserial PRIMARY KEY,
    document_id uuid NOT NULL REFERENCES ai_kb_documents(id) ON DELETE CASCADE,
    tenant_id   uuid NOT NULL REFERENCES tenants(id),
    ai_agent_id uuid REFERENCES ai_agents(id) ON DELETE CASCADE,
    idx         int NOT NULL,
    title       text NOT NULL,
    body        text NOT NULL,
    tsv         tsvector GENERATED ALWAYS AS (to_tsvector('simple', title || ' ' || body)) STORED
);
CREATE INDEX ai_kb_chunks_tsv ON ai_kb_chunks USING gin(tsv);
CREATE INDEX ai_kb_chunks_tenant ON ai_kb_chunks(tenant_id, ai_agent_id);

ALTER TABLE ai_call_sessions
    ADD COLUMN status           text NOT NULL DEFAULT 'active' CHECK (status IN ('active','ended','transferred','failed')),
    ADD COLUMN gateway          text NOT NULL DEFAULT '',
    ADD COLUMN language         text NOT NULL DEFAULT '',
    ADD COLUMN turns            jsonb NOT NULL DEFAULT '[]',
    ADD COLUMN next_action      text NOT NULL DEFAULT '',     -- dialplan target after the AI leg (queue:<id>, hangup)
    ADD COLUMN end_reason       text NOT NULL DEFAULT '',
    ADD COLUMN barge_ins        int NOT NULL DEFAULT 0,
    ADD COLUMN stt_ms_total     int NOT NULL DEFAULT 0,
    ADD COLUMN llm_ms_total     int NOT NULL DEFAULT 0,
    ADD COLUMN tts_ms_total     int NOT NULL DEFAULT 0,
    ADD COLUMN last_activity_at timestamptz NOT NULL DEFAULT now();
CREATE INDEX ai_call_sessions_active ON ai_call_sessions(status, last_activity_at) WHERE status = 'active';

CREATE TABLE ai_messages_taken (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid NOT NULL REFERENCES tenants(id),
    session_id  uuid REFERENCES ai_call_sessions(id),
    caller_name text NOT NULL DEFAULT '',
    phone       text NOT NULL DEFAULT '',
    message     text NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now()
);

-- existing knowledge documents become one chunk each (new documents are chunked by the API)
INSERT INTO ai_kb_chunks(document_id, tenant_id, ai_agent_id, idx, title, body)
SELECT id, tenant_id, ai_agent_id, 0, title, content FROM ai_kb_documents;

-- ---------------------------------------------------------------- key account managers (KAM)

CREATE TABLE kams (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text NOT NULL UNIQUE,
    team       text NOT NULL DEFAULT 'sales' CHECK (team IN ('sales','digital_marketing','partner','enterprise')),
    email      text NOT NULL DEFAULT '',
    phone      text NOT NULL DEFAULT '',
    user_id    uuid REFERENCES users(id),           -- optional console login of the KAM
    is_default_web boolean NOT NULL DEFAULT false,  -- receives every website self-signup
    active     boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX kams_one_default_web ON kams(is_default_web) WHERE is_default_web;
INSERT INTO kams(name, team, is_default_web) VALUES ('Digital Marketing', 'digital_marketing', true);

ALTER TABLE tenants
    ADD COLUMN kam_id uuid REFERENCES kams(id),
    ADD COLUMN acquisition_channel text NOT NULL DEFAULT 'website'
        CHECK (acquisition_channel IN ('website','sales','partner','migration'));
UPDATE tenants SET kam_id = (SELECT id FROM kams WHERE is_default_web);

CREATE TABLE kam_assignments (
    id          bigserial PRIMARY KEY,
    tenant_id   uuid NOT NULL REFERENCES tenants(id),
    kam_id      uuid NOT NULL REFERENCES kams(id),
    assigned_by uuid,
    assigned_at timestamptz NOT NULL DEFAULT now()
);
