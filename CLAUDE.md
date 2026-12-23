# raceTalk repository guide (for Claude Code sessions)

Product: **raceTalk**, Unified Voice Communication Platform (multi-tenant Cloud PBX, Call Center,
VoiceBlast, AI agents, CRM/API, mobile apps, self-signup, billing). Owner: Apurba (Asia/Dhaka);
offer Bangla summaries for long technical write-ups, keep technical terms in English.

Read first: `README.md`, `docs/FEATURES.md` (status per feature), `docs/PLAN.md` (phases, gates,
open owner decisions), `docs/API.md`.

## Ground rules
- "Go decides, Asterisk executes": all call logic lives in `backend/internal/callcontrol` + `flow`;
  `deploy/asterisk/extensions.conf` only runs the instruction it gets back. Keep it that way.
- Asterisk runs as 4 separate pools (pbx, callcenter, voiceblast, ai). Node choice is made by
  `backend/internal/cluster` with the pool's policy from Global Admin; Kamailio only asks
  `/internal/v1/route/select`. No local load balancer: the owner's GSLB fronts web and SIP.
- Files go to the owner's external buckets via `internal/storage` (never a built-in cluster);
  analytics go to the owner's ClickHouse via `internal/analytics`. Both are configured in the UI.
- Money is integer poisha. Every balance change goes through `billing.Post` (immutable ledger,
  idempotency key). Never UPDATE wallets directly.
- Packages, minute packs, rates and the starter kit live in `deploy/seed/*.yaml`; quote any YAML
  value that contains a comma inside `{ }` flow maps.
- Payments activate only from verified gateway callbacks (`payments.Complete`). The mock gateway is
  refused in production by config.
- SIP credentials are shown only in the portal (audited) or via one-time QR; never send them by
  SMS/email or log them.
- No secrets, server IPs, phone numbers or customer data in git, logs, website or app builds.
- Production changes, live payment keys, store publishing, real SMS/email/calls: ask the owner first.

## Checks before pushing
```
cd backend && gofmt -l . && go vet ./... && go test ./...      # needs local PostgreSQL
cd mobile && flutter analyze && flutter test
```
For website/portal changes, run the API locally (README) and click through the page.
