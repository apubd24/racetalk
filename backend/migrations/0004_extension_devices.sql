-- 0004: phones set up by QR. Each app install gets a device key (hashed here) so it can
-- register its push token without a portal login. The push sender (FCM / APNs VoIP) wakes the
-- app for incoming calls when the extension has no live registration.
CREATE TABLE extension_devices (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    extension_id    uuid NOT NULL REFERENCES extensions(id) ON DELETE CASCADE,
    tenant_id       uuid NOT NULL REFERENCES tenants(id),
    device_key_hash text NOT NULL UNIQUE,
    platform        text CHECK (platform IN ('android','ios')),
    push_kind       text CHECK (push_kind IN ('fcm','apns_voip')),
    push_token      text,
    app_version     text,
    created_at      timestamptz NOT NULL DEFAULT now(),
    last_seen_at    timestamptz
);
CREATE INDEX extension_devices_ext ON extension_devices(extension_id);
