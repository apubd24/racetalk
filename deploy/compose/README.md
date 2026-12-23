# Per-role Docker Compose files

| Host role | File | Containers |
|---|---|---|
| app-01..03 | `app-node.yml` | `api` (website, portal, REST API, workers) |
| ai-01..02 | `ai-node.yml` | `ai-runtime`, `ai-gateway` |
| every Asterisk node | `media-sync.yml` | `media-sync` |

All use the same image (`backend/Dockerfile`); the command picks the role. Kamailio, RTPengine
and Asterisk are installed from packages on their hosts (`deploy/kamailio`, `deploy/asterisk`)
because SIP/RTP need the host network and real-time scheduling.

There is no local load balancer: the GSLB sends web/API users to the app nodes and phones/carriers
to the Kamailio edges. Which Asterisk node takes a call is decided by the platform per pool
(CloudPBX, Call Center, VoiceBlast, AI) with the policy set in Global Admin > Call distribution.

PostgreSQL, ClickHouse and the S3 buckets are your existing services: PostgreSQL via
`RT_DATABASE_URL`; ClickHouse and buckets are connected in Global Admin.
