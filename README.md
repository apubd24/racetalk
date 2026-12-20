# raceTalk

**Unified Voice Communication Platform**: multi-tenant Cloud PBX, Call Center, VoiceBlast,
AI voice agents, CRM integration, open API and Android/iOS apps, sold online with self-signup,
automatic provisioning and prepaid / postpaid / unlimited billing.

- What it does: [docs/FEATURES.md](docs/FEATURES.md)
- What is next: [docs/PLAN.md](docs/PLAN.md)
- API overview: [docs/API.md](docs/API.md)

## Repository

| Path | What |
|---|---|
| `backend/` | Go control plane: API, billing, payments, signup + provisioning, PBX, IVR runtime, VoiceBlast dialer, AI agents, webhooks, Asterisk call control |
| `website/` | Public website: packages and prices from the live catalogue, calculator, Bangla/English, signup wizard |
| `portal/` | Customer portal and Super Admin console (plain JS, no build step) |
| `mobile/` | Flutter app: QR phone setup, WebRTC softphone, owner wallet and tools |
| `deploy/seed/` | Packages, minute packs, add-ons, rate plans and the starter kit (YAML) |
| `deploy/asterisk/`, `deploy/kamailio/` | Media node and SIP edge configuration |
| `deploy/nginx/`, `deploy/systemd/`, `docker-compose.yml` | Web tier and service setup |

## Run it locally

Needs Go 1.25+ and PostgreSQL 16.

```bash
sudo -u postgres psql -c "CREATE ROLE rt LOGIN SUPERUSER PASSWORD 'rt'"   # local dev only
sudo -u postgres createdb -O rt racetalk                                  # or use docker compose (below)
cd backend
RT_ADMIN_EMAIL=you@example.com RT_ADMIN_PASSWORD='choose-a-password' go run ./cmd/racetalk seed
go run ./cmd/racetalk api                             # http://localhost:8080
```

- Website: http://localhost:8080/ , signup: http://localhost:8080/signup/
- Portal: http://localhost:8080/portal/ (Super Admin user name: `superadmin`)
- Locally, SMS and email are captured, not sent: the signup page shows a "Local test inbox" with
  the OTP and the email link. Payments use the test gateway. No real calls are placed unless
  `ARI_URL` is set.

Or with Docker: `cp .env.example .env && docker compose up --build`, then http://localhost:8080
(emails at http://localhost:8025).

## Tests

```bash
cd backend && go test ./...          # needs a local PostgreSQL (RT_TEST_ADMIN_URL to override)
cd mobile && flutter analyze && flutter test
```

The end-to-end tests create a throw-away database each run and cover: paid signup through the
starter kit and rated calls, trial restrictions, provisioning rollback with refund event, and
postpaid / unlimited rating.
