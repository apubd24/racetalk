# raceTalk build and rollout plan

Status as of 2026-12-23 (v1.2.0). Feature status per module is in [FEATURES.md](FEATURES.md).

## Where we are

The whole "sell online" path works end to end on a single node:
website → signup (OTP, email, number, payment) → automatic starter kit → portal / mobile app →
calls through Asterisk → rating against minutes and wallet → invoices.

| Area | State | How it was checked |
|---|---|---|
| Go control plane (5 migrations) | Built | `go test ./...`: 9 end-to-end tests (paid signup → starter kit → calls rated; trial restrictions; provisioning rollback + refund event; postpaid and unlimited rating; call distribution pools; external S3 storage + media-sync; ClickHouse export + reports; KAM assignment + sales report; AI call through gateway and runtime), plus unit tests |
| Call distribution (4 pools), AI Media Gateway + Runtime, S3 storage, ClickHouse, KAM | Built (2026-12-23) | End-to-end tests above with fake ARI, fake S3 and fake ClickHouse; Global Admin pages clicked through in headless Chrome |
| Website + signup wizard | Built | Headless Chrome: full signup with the test gateway, account live in seconds |
| Portal + Super Admin | Built | Headless Chrome: all 13 pages load with real data, no script errors |
| Asterisk dialplan | Built | Real Asterisk 20: inbound DID → IVR prompt → retries → queue → voicemail → CDR posted and rated |
| Kamailio edge | Built | `kamailio -c` passes; node-list parsing from the route API run on Kamailio 5.7 |
| Docker image | Built | Built and served site, portal and API |
| Flutter app | Built | `flutter analyze` clean, unit tests pass; not yet run on a real phone |

## Phases and gates

Each phase ends with a gate; the next phase starts only after the gate passes.

### R1: Private beta on staging (next 3 to 4 weeks)
1. Staging servers: 1 Kamailio + rtpengine, 2 Asterisk (one node in each of two pools to start), 1 API, 1 AI node, PostgreSQL; connect your existing S3 buckets and ClickHouse in Global Admin. Your GSLB fronts web and SIP (no local load balancer).
2. Carrier SIP trunk on staging, 5 test DIDs; replace placeholders in `deploy/asterisk/pjsip.conf`.
3. SMS gateway (`RT_SMS_DRIVER=http`) and SMTP; SSLCommerz and bKash **sandbox** keys.
4. TTS renderer worker (Bangla + English) filling `tts_cache` → sound files on media nodes.
5. Signup robot check is built (v1.2.0): pick the provider in Global Admin. Still to do: trial nudges, low-balance alerts.
6. Real-device tests of the app (Android + iOS) through WSS.
7. Owner reviews package prices and the legal pages.

**Gate R1**: 20 test signups across all packages; every one provisions; 500 test calls rated
correctly against minutes and wallet; zero card data stored; security review of public endpoints.

### R2: Public launch of PBX + VoiceBlast + Call Center basics (weeks 5 to 8)
1. Production fleet stage A (7 VMs) with HA PostgreSQL; backups and restore drill.
2. Payment gateways **live** (owner approval), real SMS sender ID.
3. Push-woken calls are built (v1.2.0): add the Firebase and Apple keys in Global Admin > Mobile push, build the app with the Firebase values, test on real phones; then store listings and release.
4. Monitoring: Prometheus, Grafana, Loki, Homer; alerts to the on-call phone.
5. Pick the Bangla STT/TTS vendor in Global Admin > AI runtime (Google or your own speech server are wired), tune VAD/barge-in on real calls; AI Agents package goes live.

**Gate R2**: 72-hour soak at 300 concurrent calls; failover of one media node with no dropped
registrations; restore from backup tested; owner sign-off on go-live checklist.

### P3: Contact center depth (after launch)
Strategy-aware ACD across nodes, skills, callbacks, supervisor wall (listen/whisper/barge),
wallboards, QA scorecards, predictive dialer, CRM sync jobs, SSO.

### P4: AI and mobile depth
AI outbound campaigns, post-call summaries and sentiment, pgvector knowledge base, visual
voicemail, contacts and history in the app, agent mode.

### P5 to P6: Scale and channel
Second site, 10k concurrent calls (85-server plan), reseller console and white-label apps,
public API docs portal, WFM.

## Decisions the owner still needs to make

1. Final package prices and trial terms (current numbers are illustrative).
2. First payment gateway to go live: SSLCommerz (cards + Nagad + banks) is proposed first, bKash second.
3. Bangla STT/TTS vendor for the AI runtime (Google is wired; a self-hosted speech server also works).
4. Carrier for DIDs and termination, and the number ranges to sell.
5. SMS gateway provider and sender ID.
6. Legal text (terms, privacy, refund policy) for the website and app stores.

7. Confirm these readings of the 2026-12-23 requirements:
   - The 4 Asterisk pools are fully separate (no overflow to another pool by default; Global Admin
     can set a fallback pool per pool). Each pool has its own distribution policy.
   - The GSLB replaces only the load balancer in front of the web/API and the SIP edge; which
     Asterisk node inside a pool takes a call is still decided by the platform.
   - Customer type (prepaid / postpaid / unlimited) is the billing mode of the customer's package.

## Production safety rules (kept from the deploy guide)

- No secrets, server IPs, test numbers or customer data in git, logs, website or app builds.
- Staging before production; production changes, live payments, store publishing and anything
  that sends real SMS/email or places real calls need the owner's go-ahead.
- SIP credentials only in the portal and QR, never by SMS or email.
- Payments activate only on server-verified callbacks; card data is never stored.
