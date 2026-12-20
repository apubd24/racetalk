# raceTalk: final feature list

raceTalk is a multi-tenant Unified Voice Communication Platform: Cloud PBX, Call Center,
VoiceBlast, AI voice agents, CRM integration, open API and mobile apps, sold online with
self-signup, auto-provisioning and prepaid / postpaid / unlimited billing.

This list merges the earlier planning documents (2026-11-28 architecture, 2026-11-30 feature
spec, 2026-12-11 server requirements, 2026-12-17 complete feature set) with what is built in this
repository. Status:

- **Built**: in this repo, covered by tests or checked in a browser / on Asterisk.
- **Next (R1)**: needed before the first public release; small and well defined.
- **Later**: planned for a later phase (P3 to P6 in [PLAN.md](PLAN.md)).

## 1. Self-registration and auto-provisioning

| Feature | Status |
|---|---|
| Public signup wizard: package → company → mobile OTP → email link → number → payment → live | Built |
| Account name (slug) check, Bangla/English, business profile | Built |
| SMS OTP (hashed, 5-minute expiry, 5 tries, 5 sends) and email verification link | Built |
| Number search and 15-minute hold (30 minutes while paying), auto-release | Built |
| Quote with VAT 15%, trial without card, one trial per mobile/email | Built |
| Risk score (disposable email, repeated IP/mobile) → KYC review queue for trials | Built |
| 13-step provisioning saga with retries, rollback and refund event on failure | Built |
| **Starter kit**: number, ext 101 + 102, Agent 1 + 2, "Sales" queue, "Welcome" IVR (Bangla + English) on the number, demo VoiceBlast campaign (draft, own verified mobile only), AI Receptionist (live if the package has AI, draft preview otherwise), onboarding checklist | Built |
| Welcome SMS and email without SIP credentials (credentials only in portal / QR) | Built |
| CAPTCHA on signup, voice OTP fallback for signup | Next (R1) |
| Trial-to-paid nudges (day 3/10/13), in-app banner | Next (R1) |

## 2. Packages, billing and payments

| Feature | Status |
|---|---|
| Package catalogue from YAML, versioned (customers keep the version they bought) | Built |
| 9 packages: Free Trial, PBX Starter, PBX Business, PBX Unlimited, Call Center Pro (per seat, postpaid), VoiceBlast PAYG, AI Agents, Unified Suite, Enterprise (contact sales) | Built (prices illustrative) |
| Billing modes: **prepaid** wallet, **postpaid** invoice with credit limit, **unlimited** BD calling with fair use | Built |
| Voice and AI **minute packs** (500 / 1,000 / 5,000 / 20,000 BD minutes; 100 / 500 / 2,000 AI minutes) | Built |
| Add-ons: extra extension, agent seat, number, premium number, recording storage, AI agent | Built (catalogue) |
| Immutable ledger, idempotent postings, rating by longest prefix, per-plan increments | Built |
| Rating order: fair-use → package/pack minutes → wallet; call authorisation with max talk time | Built |
| Monthly/yearly renewals, past-due and suspension, VAT invoices (RT-YYYY-NNNNNN) | Built |
| Self-service package change, starting now, with credit for unused time (proration) | Built |
| Payment gateways: SSLCommerz (cards, Nagad, banks), bKash tokenized checkout, test gateway (non-production only) | Built (needs live merchant keys) |
| Server-verified callbacks only, amount/currency checks, idempotent completion, never store card data | Built |
| Top-up, pay invoice, buy minute pack (wallet or gateway) | Built |
| Invoice PDF download, coupons, referral credit, auto-recharge | Later |

## 3. Cloud PBX

| Feature | Status |
|---|---|
| Extensions with realtime PJSIP (no reloads), SIP secret rotation, credentials reveal (audited) | Built |
| One-time QR to set up the mobile app (credentials never typed or sent) | Built |
| Numbers (DIDs) and inbound routing to IVR, queue, extension, AI agent or voicemail | Built |
| IVR flows: menu, play, time check (office hours, BD holidays), collect, transfer, hangup | Built |
| Voicemail (realtime view), DND, recording flag, forwarding field | Built |
| Internal calls, outbound PSTN with caller ID and balance-limited talk time | Built (dialplan tested on Asterisk 20) |
| Call logs with cost and bundle minutes used | Built |
| TTS prompts (Bangla + English) cached by hash | Built (renderer worker: Next R1) |
| Ring groups, follow-me, call park/pickup, paging, conference rooms, BLF | Later |
| Desk-phone auto-provisioning (Yealink, Grandstream, Fanvil) | Later |
| Drag-and-drop IVR builder | Later (form editor built) |

## 4. Call Center

| Feature | Status |
|---|---|
| Agents bound to extensions, agent states (available, break, logged out), invite agents as users | Built |
| Queues with strategies and members; queue calls ring available agents | Built |
| Click-to-call from CRM / API | Built |
| Strategy-aware ACD across nodes, skills, priorities, callbacks | Later (P3) |
| Supervisor live wall, listen / whisper / barge, wallboards, QA scorecards | Later (P3) |
| Predictive / progressive dialer for agents | Later (P3) |

## 5. VoiceBlast

| Feature | Status |
|---|---|
| Contact lists, CSV upload, do-not-call list | Built |
| Campaigns: broadcast, press-1, survey, reminder; TTS message in Bangla + English | Built |
| Dialer: calls per second, concurrency, Dhaka calling hours, budget cap, retries | Built |
| New/trial accounts can only call verified numbers until approved | Built |
| Test call to own verified number, start / pause / cancel, live stats | Built |
| Voice OTP API | Built |
| AMD, A/B tests, CRM-triggered campaigns, best-time-to-call | Later |

## 6. AI voice agents

| Feature | Status |
|---|---|
| Agents with template, persona, languages (bn/en), instructions, tools, hand-off queue | Built |
| Knowledge base (text documents) with retrieval | Built (word overlap; pgvector later) |
| Claude as the brain (official Go SDK, strict tools: transfer, take message, end call), offline rules brain as fallback | Built |
| Simulator in the portal (chat) | Built |
| Publish gate (needs AI entitlement), per-call AI sessions, AudioSocket hand-off in dialplan | Built |
| AI gateway service (Bangla STT/TTS streaming between Asterisk and the brain) | Next (R2, vendor choice pending) |
| Post-call summary, sentiment, AI outbound campaigns | Later (P4) |

## 7. CRM, API and webhooks

| Feature | Status |
|---|---|
| Scoped API keys (`rtk_…`), REST API for extensions, calls, campaigns, billing, OTP | Built |
| Signed webhooks (HMAC-SHA256, timestamped) with retries and outbox | Built |
| CRM connections: Zoho, HubSpot, Salesforce, Odoo, ERPNext, Bitrix24, Freshsales, generic webhook (token stored encrypted) | Built (connection records + screen-pop lookup; vendor sync jobs Later) |
| Public API docs portal, embeddable call widget, browser extension | Later |

## 8. Mobile apps (Flutter, Android + iOS)

| Feature | Status |
|---|---|
| QR phone setup, credentials in Keystore/Keychain | Built |
| WebRTC softphone: register over WSS, dial pad, incoming/outgoing, mute, hold, DTMF | Built (needs real-device tests) |
| Owner screens: wallet, minutes, top-up, minute packs, agents on/off, campaigns, recent calls | Built |
| Push token registration API | Built |
| Push-woken calls (FCM + ConnectionService, PushKit + CallKit) | Next (needs Firebase/Apple keys) |
| Contacts, history, transfer, visual voicemail, biometric unlock, store release | Later (P4) |

## 9. Customer portal and Super Admin

| Feature | Status |
|---|---|
| Portal: dashboard + onboarding checklist, extensions, numbers & IVR, call logs, agents & queues, VoiceBlast, AI agents (with simulator), billing & minutes, users, API & integrations | Built |
| Super Admin: platform KPIs, signup funnel, tenants (suspend/activate, open as tenant), signups (approve KYC, retry provisioning) | Built |
| RBAC roles: super_admin, platform_support, reseller, tenant_admin, supervisor, agent, pbx_user, billing, developer | Built |
| MFA for admins, SSO, IP allowlist, reseller console | Later |

## 10. Website

| Feature | Status |
|---|---|
| Landing page: hero with starter kit, 8 modules, how signup works, packages from the live catalogue (monthly/yearly, by category), compare table, minute packs, add-ons, call rates, cost calculator, developers, trust, FAQ | Built |
| Bangla / English switch on every section | Built |
| Legal pages (terms, privacy) | Placeholders: owner must supply text |
| "Call our AI" demo line, public status page | Later |

## 11. Platform and operations

| Feature | Status |
|---|---|
| Go control plane (stdlib HTTP, pgx), PostgreSQL migrations with advisory lock | Built |
| Kamailio SIP edge: TLS/WSS/UDP, flood bans, NAT, Path, dispatcher, rtpengine | Built (config check passes) |
| Asterisk media nodes: realtime ODBC, single dialplan driven by the API | Built (tested on Asterisk 20) |
| Docker image, Docker Compose (DB, API, Mailpit), nginx (3 hosts, /internal blocked), systemd, GitHub Actions CI | Built |
| HA data tier, observability stack, second site, 10k concurrent calls | Later (P1, P5) |
