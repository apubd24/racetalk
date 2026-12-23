-- v1.2.0: signup CAPTCHA and push-woken calls for the mobile app.

-- Built-in CAPTCHA (proof of work): each challenge can be used once.
CREATE TABLE captcha_nonces (
    nonce      text PRIMARY KEY,
    expires_at timestamptz NOT NULL
);
CREATE INDEX captcha_nonces_exp ON captcha_nonces(expires_at);

-- Signups blocked by the CAPTCHA, for the Global Admin counter.
CREATE TABLE captcha_events (
    id         bigserial PRIMARY KEY,
    provider   text NOT NULL,
    ok         boolean NOT NULL,
    reason     text,
    ip         text,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX captcha_events_at ON captcha_events(created_at);

-- Push wake-ups sent for a call (one row per device). The dialplan waits until the woken
-- app has registered, or the device declined, or the wait runs out.
ALTER TABLE extension_devices
    ADD COLUMN push_failures int NOT NULL DEFAULT 0,
    ADD COLUMN push_ok_at    timestamptz;

CREATE TABLE push_wakes (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    call_id      text NOT NULL,
    tenant_id    uuid NOT NULL REFERENCES tenants(id),
    device_id    uuid NOT NULL REFERENCES extension_devices(id) ON DELETE CASCADE,
    sip_username text NOT NULL,
    kind         text NOT NULL,                  -- fcm | apns_voip
    status       text NOT NULL,                  -- sent | failed | declined | answered
    error        text,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX push_wakes_call ON push_wakes(call_id);
CREATE INDEX push_wakes_at ON push_wakes(created_at);
