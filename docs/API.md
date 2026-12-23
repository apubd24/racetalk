# raceTalk API overview

All JSON. Money is in poisha (`*_minor`, 1 BDT = 100). Errors look like
`{"error":{"code":"...","message":"..."}}`. Authentication: `POST /public/v1/auth/login` returns
`access_token` (15 minutes) and `refresh_token` (30 days); send `Authorization: Bearer <access_token>`.
API keys (`rtk_<prefix>.<secret>`, created in the portal) work the same way, limited to their scopes.

Webhooks are signed: `X-RaceTalk-Signature: t=<unix>,v1=<hex HMAC-SHA256(secret, "<t>.<body>")>`; reject
if the timestamp is more than 5 minutes old.

## Public (no sign-in)

| Method | Path |
|---|---|
| POST | `/public/v1/auth/login` |
| POST | `/public/v1/auth/refresh` |
| POST | `/public/v1/auth/set-password` |
| GET | `/public/v1/catalogue` |
| POST | `/public/v1/devices/push` |
| GET | `/public/v1/numbers/search` |
| GET | `/public/v1/payment-status/{tran_id}` |
| GET | `/public/v1/payments/methods` |
| POST | `/public/v1/payments/{gateway}/ipn` |
| GET | `/public/v1/payments/{gateway}/return` |
| POST | `/public/v1/payments/{gateway}/return` |
| POST | `/public/v1/provision/qr` |
| GET | `/public/v1/rates` |
| POST | `/public/v1/signup` |
| POST | `/public/v1/signup/email/verify` |
| POST | `/public/v1/signup/{id}/checkout` |
| POST | `/public/v1/signup/{id}/email/resend` |
| POST | `/public/v1/signup/{id}/number-hold` |
| POST | `/public/v1/signup/{id}/otp/send` |
| POST | `/public/v1/signup/{id}/otp/verify` |
| GET | `/public/v1/signup/{id}/status` |
| GET | `/public/v1/slug-available` |

Signup robot check: `GET /public/v1/captcha` (provider and site key, or a built-in challenge);
send the answer as `captcha_token` in `POST /public/v1/signup`. Mobile app: `POST
/public/v1/devices/call-event` (`X-Device-Key`, body `{call_id, event: answered|declined}`).

## Customer API (Bearer token or API key; platform users add ?tenant_id=)

| Method | Path |
|---|---|
| GET | `/api/v1/agents` |
| POST | `/api/v1/agents` |
| POST | `/api/v1/agents/{id}/state` |
| GET | `/api/v1/ai/agents` |
| POST | `/api/v1/ai/agents` |
| PATCH | `/api/v1/ai/agents/{id}` |
| GET | `/api/v1/ai/agents/{id}/knowledge` |
| POST | `/api/v1/ai/agents/{id}/knowledge` |
| POST | `/api/v1/ai/agents/{id}/publish` |
| POST | `/api/v1/ai/agents/{id}/simulate` |
| GET | `/api/v1/api-keys` |
| POST | `/api/v1/api-keys` |
| DELETE | `/api/v1/api-keys/{id}` |
| POST | `/api/v1/billing/bundles/{code}/buy` |
| POST | `/api/v1/billing/change-package` |
| GET | `/api/v1/billing/invoices` |
| GET | `/api/v1/billing/invoices/{id}` |
| POST | `/api/v1/billing/invoices/{id}/pay` |
| GET | `/api/v1/billing/ledger` |
| GET | `/api/v1/billing/summary` |
| POST | `/api/v1/billing/topup` |
| POST | `/api/v1/calls/click-to-call` |
| GET | `/api/v1/campaigns` |
| POST | `/api/v1/campaigns` |
| GET | `/api/v1/campaigns/{id}` |
| POST | `/api/v1/campaigns/{id}/{action}` |
| GET | `/api/v1/cdrs` |
| GET | `/api/v1/contact-lists` |
| POST | `/api/v1/contact-lists` |
| POST | `/api/v1/contact-lists/{id}/contacts` |
| GET | `/api/v1/crm/lookup` |
| GET | `/api/v1/dashboard` |
| POST | `/api/v1/dnc` |
| GET | `/api/v1/extensions` |
| POST | `/api/v1/extensions` |
| DELETE | `/api/v1/extensions/{id}` |
| PATCH | `/api/v1/extensions/{id}` |
| POST | `/api/v1/extensions/{id}/credentials` |
| POST | `/api/v1/extensions/{id}/qr` |
| POST | `/api/v1/extensions/{id}/rotate-secret` |
| GET | `/api/v1/flows` |
| POST | `/api/v1/flows` |
| PUT | `/api/v1/flows/{id}` |
| GET | `/api/v1/integrations` |
| DELETE | `/api/v1/integrations/{vendor}` |
| POST | `/api/v1/integrations/{vendor}` |
| GET | `/api/v1/me` |
| GET | `/api/v1/numbers` |
| PUT | `/api/v1/numbers/{id}/route` |
| POST | `/api/v1/onboarding/{code}/done` |
| POST | `/api/v1/otp/voice` |
| POST | `/api/v1/otp/voice/{id}/verify` |
| GET | `/api/v1/queues` |
| POST | `/api/v1/queues` |
| PUT | `/api/v1/queues/{id}/members` |
| GET | `/api/v1/users` |
| POST | `/api/v1/users/invite` |
| GET | `/api/v1/webhooks` |
| POST | `/api/v1/webhooks` |
| DELETE | `/api/v1/webhooks/{id}` |

## Super Admin

| Method | Path |
|---|---|
| GET | `/admin/v1/funnel` |
| GET | `/admin/v1/signups` |
| POST | `/admin/v1/signups/{id}/approve` |
| POST | `/admin/v1/signups/{id}/retry` |
| GET | `/admin/v1/stats` |
| GET | `/admin/v1/tenants` |
| POST | `/admin/v1/tenants/{id}/status` |
| GET | `/admin/v1/ai/runtime` |
| PUT | `/admin/v1/ai/runtime` |
| POST | `/admin/v1/ai/runtime/test` |
| GET | `/admin/v1/ai/sessions` |
| GET | `/admin/v1/analytics/reports/{report}` |
| GET | `/admin/v1/clickhouse/connections` |
| POST | `/admin/v1/clickhouse/connections` |
| DELETE | `/admin/v1/clickhouse/connections/{id}` |
| PATCH | `/admin/v1/clickhouse/connections/{id}` |
| GET | `/admin/v1/clickhouse/connections/{id}/ddl` |
| POST | `/admin/v1/clickhouse/connections/{id}/schema` |
| POST | `/admin/v1/clickhouse/connections/{id}/test` |
| GET | `/admin/v1/cluster/monitor` |
| GET | `/admin/v1/cluster/nodes` |
| POST | `/admin/v1/cluster/nodes` |
| DELETE | `/admin/v1/cluster/nodes/{id}` |
| PATCH | `/admin/v1/cluster/nodes/{id}` |
| POST | `/admin/v1/cluster/nodes/{id}/check` |
| POST | `/admin/v1/cluster/nodes/{id}/state` |
| GET | `/admin/v1/cluster/policies` |
| PUT | `/admin/v1/cluster/policies/{pool}` |
| GET | `/admin/v1/cluster/simulate` |
| GET | `/admin/v1/kams` |
| POST | `/admin/v1/kams` |
| PATCH | `/admin/v1/kams/{id}` |
| GET | `/admin/v1/reports/kam-sales` |
| GET | `/admin/v1/reports/kam-sales/{id}/customers` |
| GET | `/admin/v1/storage/assignments` |
| PUT | `/admin/v1/storage/assignments/{purpose}` |
| GET | `/admin/v1/storage/connections` |
| POST | `/admin/v1/storage/connections` |
| DELETE | `/admin/v1/storage/connections/{id}` |
| PATCH | `/admin/v1/storage/connections/{id}` |
| POST | `/admin/v1/storage/connections/{id}/test` |
| POST | `/admin/v1/tenants/{id}/kam` |

Call distribution, storage, ClickHouse, AI runtime and KAM endpoints need the `super_admin` role
(read-only monitor also `platform_support`). Secrets (ARI passwords, bucket keys, ClickHouse
passwords, speech/LLM keys) are write-only: stored encrypted, never returned.

| GET | `/admin/v1/signup/captcha` |
| PUT | `/admin/v1/signup/captcha` |
| GET | `/admin/v1/push/config` |
| PUT | `/admin/v1/push/config` |
| POST | `/admin/v1/push/test` |
| GET | `/admin/v1/push/log` |

### Customer endpoints for media and AI

| Method | Path |
|---|---|
| GET | `/api/v1/ai/messages` |
| GET | `/api/v1/ai/sessions` |
| GET | `/api/v1/ai/sessions/{id}` |
| POST | `/api/v1/branding/logo` |
| GET | `/api/v1/recordings/{cdr}/url` |
| GET | `/api/v1/voicemail` |
| GET | `/api/v1/voicemail/{id}/url` |
| GET | `/public/v1/logos/{tenant}` |

## Internal (Kamailio, Asterisk, AI gateway and media-sync only; X-Internal-Token; blocked at nginx)

| Method | Path |
|---|---|
| POST | `/internal/v1/ai/converse` |
| GET | `/internal/v1/ai/sessions/{id}` |
| POST | `/internal/v1/calls/authorize` |
| POST | `/internal/v1/cdrs` |
| GET | `/internal/v1/dialplan/campaign` |
| GET | `/internal/v1/dialplan/inbound` |
| GET | `/internal/v1/dialplan/ivr` |
| GET | `/internal/v1/dialplan/outbound` |
| GET | `/internal/v1/dialplan/tenant` |
| GET | `/internal/v1/dialplan/ainext` |
| GET | `/internal/v1/dialplan/record` |
| GET | `/internal/v1/route/select` |
| GET | `/internal/v1/push/wake` |
| GET | `/internal/v1/push/ready` |
| POST | `/internal/v1/storage/uploads` |
| POST | `/internal/v1/storage/uploads/{id}/done` |

AI Voice Agent Runtime (`racetalk ai-runtime`, own port, voice VLAN only): `POST /v1/sessions/{id}/start`,
`POST /v1/sessions/{id}/turn` (WAV in, reply WAV + text out), `POST /v1/sessions/{id}/end`, `GET /healthz`.

Local development only (`RT_ENV=local`): `GET /dev/v1/inbox` shows captured SMS and emails; the `mock` payment pages exist only outside production.
