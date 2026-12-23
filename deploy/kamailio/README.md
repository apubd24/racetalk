# Kamailio SIP edge

`kamailio.cfg` is the edge for all public SIP: desk phones (UDP/TCP 5060, TLS 5061), the browser
softphone and mobile app (WSS 443) and carriers. It protects the media nodes (pike + bans, scanner
drop, sanity), handles NAT, adds `Path` to registrations and sends each call to an Asterisk node
chosen by the platform. rtpengine converts WebRTC DTLS-SRTP to plain RTP for Asterisk.

There is no load balancer in front: the GSLB points `sip.<domain>` at the Kamailio edges.

## How a node is chosen
Asterisk nodes are in 4 separate pools: CloudPBX, Call Center, VoiceBlast and AI. Each pool has
its own policy (round-robin, least loaded, weighted or priority/failover, optional sticky per
customer), set in Global Admin > Call distribution. For every INVITE and REGISTER Kamailio calls
`GET <RT_API>/internal/v1/route/select?src=carrier|edge&ruri=..&from=..` and gets an ordered list of
SIP URIs; it tries them in order on 500/503/408. Carrier calls go to the pool of the DID's
destination (queue → Call Center, AI agent → AI, otherwise CloudPBX); phones go to CloudPBX,
sticky per customer. If the API cannot answer, Kamailio uses dispatcher set 1 (pbx). The
platform writes sets 1-4 (pbx, callcenter, voiceblast, ai) to `kamailio.dispatcher` and calls
`dispatcher.reload` on each edge (`RT_KAMAILIO_RPC_URLS`, JSON-RPC on `/RPC`, private addresses
only). Set 9 holds the carrier SBC addresses and is yours to maintain.

Per-site values go in `/etc/kamailio/kamailio-local.cfg` (not in git):

```
#!define PUBLIC_IP "x.x.x.x"
#!define PRIVATE_IP "10.10.10.11"
#!define DBURL "postgres://kamailio:<secret>@10.10.30.10/racetalk"
#!define RT_API "http://10.10.40.10:8080"
#!define RT_TOKEN "<same value as RT_INTERNAL_TOKEN>"
```

Database role: `ALTER ROLE kamailio SET search_path = kamailio, public;` so the dispatcher module
reads `kamailio.dispatcher`. Carrier SBCs (set 9), example:
`INSERT INTO kamailio.dispatcher(setid,destination,flags,priority,description) VALUES (9,'sip:<carrier-sbc>:5060',0,0,'carrier-1');`

Needs the `kamailio-utils-modules` package (http_client).

Validate before reload: `kamailio -c -f /etc/kamailio/kamailio.cfg`.
