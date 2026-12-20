-- 0003: objects Asterisk reads directly.

-- One row per AI-answered call. The dialplan hands the session id to the AI gateway over
-- AudioSocket; the gateway looks up tenant + agent with it (GET /internal/v1/ai/sessions/{id}).
CREATE TABLE ai_call_sessions (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid NOT NULL REFERENCES tenants(id),
    agent_id    uuid NOT NULL REFERENCES ai_agents(id),
    caller      text,
    created_at  timestamptz NOT NULL DEFAULT now(),
    ended_at    timestamptz
);
CREATE INDEX ai_call_sessions_tenant ON ai_call_sessions(tenant_id, created_at DESC);

-- Asterisk realtime voicemail (read-only view): box = extension number, context = tenant slug.
-- The PIN is derived, not stored; users change greetings from the portal/app instead of the TUI.
CREATE VIEW rt_voicemail AS
SELECT e.id::text                         AS uniqueid,
       t.slug                             AS context,
       e.number                           AS mailbox,
       right(md5(e.id::text), 6)          AS password,
       e.name                             AS fullname,
       NULL::text                         AS email,
       'yes'::text                        AS attach,
       'no'::text                         AS saycid,
       'no'::text                         AS envelope
FROM extensions e JOIN tenants t ON t.id = e.tenant_id
WHERE e.status = 'active' AND e.voicemail;
