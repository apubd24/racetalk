# Changelog

Each version is kept on its own branch (`claude/release-vX.Y.Z`) and should be published as a GitHub Release with tag `vX.Y.Z`.

## v1.2.0 (2026-12-23)

Adds signup protection and push-woken calls on top of v1.1.0. Nothing from v1.1.0 was removed.

- Robot check on website signup: built-in proof-of-work check that needs no account (on by default outside local/test), or Cloudflare Turnstile, hCaptcha or Google reCAPTCHA v2; chosen in Global Admin > Signups; verified on the server, single-use, with pass/block counters
- Push-woken calls: the phone rings when the raceTalk app is closed. Android uses Firebase Cloud Messaging and a full-screen call screen; iPhone uses PushKit VoIP and CallKit. The caller hears ringing while the app starts; Decline stops the wait; dead tokens are removed
- Global Admin > Mobile push: Firebase and Apple keys (stored encrypted), ring wait, test wake-up, wake-up log
- Dialplan: `rt-wake` before dialing an extension or queue whose phone has the app
- App version 1.2.0

Needs from the owner before it works for real: Firebase project and service account, Apple APNs key, and a test on real phones. Native app builds were not compiled in the Claude environment.

## v1.1.0 (2026-12-23), commit 7fed5f4

Adds the 2026-12-23 requirements on top of v1.0.0. Nothing from v1.0.0 was removed.

- 4 separate Asterisk pools (CloudPBX, Call Center, VoiceBlast, AI), each with its own policy: round-robin, least loaded, weighted, priority/failover; managed and monitored in Global Admin
- Kamailio asks the platform which node takes each call (dispatcher as fallback)
- AI Media Gateway (AudioSocket, VAD, barge-in) and AI Voice Agent Runtime (STT, LLM + RAG, tool calling, TTS, sessions)
- External storage: RustFS, MinIO, SeaweedFS, AWS S3, GCS buckets connected in Global Admin; recordings and voicemail uploaded by media-sync
- External ClickHouse cluster connected in Global Admin, with export and reports
- KAMs, website signups under the Digital Marketing KAM, sales report by KAM; customer type shown per customer
- No local load balancer (GSLB in front); per-role Docker Compose files

Not yet tested on real phones or with a real Bangla speech vendor.

## v1.0.0 (2026-12-20), commit 34b1e6f

First complete build of raceTalk (2026-12-20).

- Go control plane: signup with OTP, auto-provisioning starter kit (2 extensions, 2 agents, 1 IVR, 1 demo VoiceBlast campaign, AI agent), packages and minute packs, prepaid / postpaid / unlimited billing, SSLCommerz and bKash payments
- Cloud PBX, IVR, Call Center queues, VoiceBlast dialer, AI agents (Claude), CRM connections, API keys and webhooks
- Landing website with packages and prices (Bangla/English), customer portal and Super Admin
- Asterisk realtime dialplan, Kamailio edge, Docker Compose, nginx, systemd, CI
- Flutter app for Android and iOS (QR setup, WebRTC softphone, owner screens)

Not yet tested on real phones or staging. Prices are illustrative.
