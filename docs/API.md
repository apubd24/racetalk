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

## Internal (Asterisk and AI gateway only; X-Internal-Token; blocked at nginx)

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

Local development only (`RT_ENV=local`): `GET /dev/v1/inbox` shows captured SMS and emails; the `mock` payment pages exist only outside production.
