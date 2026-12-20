# Kamailio SIP edge

`kamailio.cfg` is the edge for all public SIP: desk phones (UDP/TCP 5060, TLS 5061), the browser
softphone and mobile app (WSS 443) and carriers. It protects the media nodes (pike + bans, scanner
drop, sanity), handles NAT, adds `Path` to registrations and load-balances to Asterisk with the
dispatcher module (set 1 = media nodes, set 2 = carrier SBCs). rtpengine converts WebRTC
DTLS-SRTP to plain RTP for Asterisk.

Per-site values go in `/etc/kamailio/kamailio-local.cfg` (not in git):

```
#!define PUBLIC_IP "x.x.x.x"
#!define PRIVATE_IP "10.10.10.11"
#!define DBURL "postgres://kamailio:<secret>@10.10.30.10/racetalk"
```

Dispatcher rows (example): `INSERT INTO dispatcher(setid,destination,flags,priority,description) VALUES
(1,'sip:10.10.20.21:5080',0,0,'ast-01'), (1,'sip:10.10.20.22:5080',0,0,'ast-02');`

Validate before reload: `kamailio -c -f /etc/kamailio/kamailio.cfg`.
