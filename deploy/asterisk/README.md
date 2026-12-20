# Asterisk media nodes (raceTalk)

Asterisk 20 LTS or 22 LTS. Each media node is stateless: endpoints, AORs, auths, contacts and
voicemail boxes come from PostgreSQL (realtime via ODBC), and every call decision comes from the
Go control plane ("Go decides, Asterisk executes").

| File | Purpose |
|---|---|
| `extensions.conf` | The whole dialplan: inbound DIDs, IVR loop, extension dialing, campaigns, click-to-call, AI hand-off, CDR posting |
| `pjsip.conf` | Transports and the static carrier trunk. Customer endpoints are realtime |
| `sorcery.conf`, `extconfig.conf` | Map PJSIP objects and voicemail to the realtime tables/views |
| `res_odbc.conf` + `odbc.ini.example` | Database connection (credentials only in `/etc/odbc.ini` on the node) |
| `ari.conf`, `http.conf` | ARI for originate (campaigns, click-to-call, voice OTP), bound to the private network |
| `modules.conf` | Loads what the dialplan needs (res_curl, func_curl, app_audiosocket, res_pjsip, res_odbc) |

## Environment on each node

Set in `/etc/default/asterisk` (systemd `EnvironmentFile`), never in this repo:

```
RT_API_URL=http://10.10.20.10:8080      # internal API VIP (control plane)
RT_INTERNAL_TOKEN=<same value as the API's RT_INTERNAL_TOKEN>
RT_AI_GATEWAY=10.10.40.10:9092          # AudioSocket listener of the AI gateway
```

## How a call flows

1. Carrier → Kamailio → Asterisk context `rt-inbound` with the DID in `${EXTEN}`.
2. The dialplan asks `GET /internal/v1/dialplan/inbound?did=…` and gets one instruction back,
   e.g. `prompt|rt/tts/<key>|<flow>|<node>|1|6|0`.
3. `rt-exec` runs it (Read / Playback / Dial / VoiceMail / AudioSocket / Hangup) and, for IVR
   input, asks `/internal/v1/dialplan/ivr` for the next step. Loop until a terminal action.
4. On hangup `rt-hangup` posts the CDR to `/internal/v1/cdrs`; the API rates it once (by call id),
   uses bundle minutes first, then the wallet, and emits `call.ended` webhooks.

TTS prompts are referenced as `rt/tts/<sha1>`; the TTS renderer writes them to
`/var/lib/asterisk/sounds/rt/tts/` (shared NFS/MinIO sync) from the `tts_cache` table.

## Before production

- Replace the carrier IPs in `pjsip.conf` (`[carrier-identify]`) with the real ones.
- Generate TLS certs for Kamailio (Asterisk only talks UDP on the private VLAN).
- Run `asterisk -rx "pjsip show endpoints"` after a signup to confirm realtime is working.
