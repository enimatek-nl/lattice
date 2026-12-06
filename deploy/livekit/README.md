# A LiveKit SFU next to Lattice

MatrixRTC calling needs two programs: Lattice, which decides who may join and signs a short-lived
identity for it, and a LiveKit instance, which moves the media. This directory is the second one —
the whole of what "provide the LiveKit instance" means. There is no JWT sidecar here on purpose:
MSC4195 made the token endpoints homeserver endpoints, so the service that used to sit between
Synapse and LiveKit has no job left.

## Two commands

```sh
cd deploy/livekit
printf 'KEY_ID=API%s\nSECRET=%s\n' "$(openssl rand -hex 6)" "$(openssl rand -hex 24)" > .env
docker compose up -d          # or: podman-compose up -d
```

Then tell Lattice about the same pair:

```
lattice -livekit-url wss://livekit.example.org -livekit-key "$KEY_ID" -livekit-secret "$SECRET"
```

Three flags, and MSC4195 is why three: the SFU trusts a key id and its secret, so "the URL of the
SFU" is not enough to sign anything. `-livekit-url` is handed to clients verbatim and is therefore
the address a *client* can reach; if the SFU also reports some internal address for itself, that
address is not what goes here. Without the flags, the RTC routes do not exist at all, `/versions`
stops advertising MSC4143 and MSC4195, and `GET /_matrix/client/v1/rtc/transports` answers
`M_UNRECOGNIZED` like any endpoint this server has not implemented.

## What has to match, and what is free

One thing has to match: the entry under `keys:` in `livekit.yaml` is the pair `-livekit-key` and
`-livekit-secret` name. Both containers read it from the same `.env`, which is why nothing here
holds a secret. Generate a new pair; do not reuse one that has been in a repository.

The key pair needs no rights attached to it. LiveKit reads what a caller may do out of the token
the caller signs, and Lattice signs two different ones:

- the **client's** token: `roomJoin` on one LiveKit room, `roomCreate` false, `identity` derived from
  the user id and the `member_id` it was given, valid for 30 minutes by default;
- **Lattice's own** API token: `roomAdmin`, `roomCreate` and the room, valid for one minute, never
  sent outside this process. `roomCreate` is the grant MSC4195 forbids in a client token — it doubles
  as the right to delete any room — and a running SFU was measured refusing to create a room on
  `roomAdmin` alone, which is why both are there. See "Measured against the running SFU" in
  [../docs/FINDINGS.md](../docs/FINDINGS.md).

Everything else in `livekit.yaml` is free to change. The values chosen are the ones that matter to
Lattice and are each commented with the reason: `webhook.api_key` plus `webhook.urls` (the SFU asks
Lattice again, at the moment somebody joins, whether they are still in the Matrix room — removing a
participant does not revoke the token in their pocket), `room.empty_timeout` (an empty LiveKit room
is released on the SFU's clock, since a homeserver has no event that says "nobody is talking"), and
`turn.enabled` (leave it on, or every client behind a restrictive NAT fails silently, because
LiveKit gives clients their relay credentials itself).

## The firewall, which is where a call usually fails

| Port | Protocol | Why |
| --- | --- | --- |
| 7880 | TCP | the SFU's API and websocket; `-livekit-url`'s port if it is not the default |
| 7881 | TCP | LiveKit's http port; the webhook arrives here from Lattice |
| 50000-60000 | UDP **and** TCP | RTP. A UDP-only opening is the usual cause of "joined, no audio". |

`rtc.use_external_ip` exists for an SFU behind NAT: it is the address handed to clients, and it has
to be reachable from outside or media never flows.

## LiveKit's own keys are not this key pair

An SFU signs three kinds of token. The one that matters here is the API key pair above. `keys:` in
`livekit.yaml` is a *map*, so a rotation is a second entry: add the new pair, restart Lattice with it,
remove the old one once nothing presents it any more. `/rtc/transports` reports the key id clients'
tokens were signed with, which is what makes the rotation visible from a client's side.

## What this replaces on a Synapse deployment

`synapse-livekit` (`lk-jwt-service`), its `LIVEKIT_FULL_ACCESS_HOMESERVERS` setting, the application
service registration it needed, and the OpenID exchange a client used to perform before it could
join. The access token on the request already says who is asking, and room membership is a row in
Lattice's database, so the question the sidecar existed to ask has a local answer.

Legacy is not supported by Lattice, by decision: no `/sfu/get`, no unstable route twins, no OpenID
exchange. **A client that still speaks the legacy flow will find no transport here**, and needs
upgrading (the Element Call and MatrixRTC widgets are the ones to check) or keeps using the sidecar.
The transport type this server announces is `m.livekit` — the specification's spelling, while
MSC4195's own list of implementation differences records that the reference implementations still
send `livekit`.

One item was struck from that list on 2026-12-06, and it is worth keeping the strike visible because
the mistake was easy to make: the `org.matrix.msc4143.rtc_foci` entry in
`/.well-known/matrix/client` **is** published. It had been read as the legacy sidecar's discovery
mechanism. It is not — MSC4143 puts it in the client well-known, Element Web's `CallStore` falls back
to it, and a deployment that answers `/rtc/transports` but not this sentence gets told, in a room it
hosts itself: *"The server is not configured to work with Element Call"* (`MISSING_MATRIX_RTC_TRANSPORT`).
What stays refused is the *form*: the entry names the SFU by `url`, never by `livekit_service_url`,
because that field points at a standalone JWT service and Lattice signs the tokens itself.

## What Lattice publishes so a client can find this SFU

Nothing to configure. With `-livekit-url` set, the server answers:

* `GET /_matrix/client/versions` → `org.matrix.msc4143.stable`, `org.matrix.msc4195.stable`;
* `GET /_matrix/client/v1/rtc/transports` → `{"transports":[{"type":"m.livekit","url":"<-livekit-url>"}]}`;
* `GET /.well-known/matrix/client` → `org.matrix.msc4143.rtc_foci` = that same entry plus
  `"server_name"`, and the same document back on `/login` and `/register`.

Point the client's homeserver at Lattice and the SFU comes from there. A test
(`TestTheCallTransportIsInBothPlacesAClientMayLook`) pins that all three name the one URL the operator
typed, and that none of them appears while no SFU is configured — an empty promise of a call is worse
than an absent one.

## One issuer per SFU

Lattice signs LiveKit tokens for its own users, and it only ever removes a participant from an SFU
room when the room's Matrix state ends their claim **and** the token carrying that identity came from
this server. A second signing service in front of the same SFU - the standalone `livekit-jwt` beside
a Synapse, say - mints identities Lattice cannot derive from the room's state, so Lattice leaves those
seats alone. That is deliberate: a token this server did not sign is not its to revoke.

The consequence for the deployment is that enforcement (a ban, a removal, the reconcile pass that
empties a finished call) only covers the participants whose tokens Lattice signed. Point every client
at Lattice through MSC4143 - `/versions`, `GET /v1/rtc/transports`, `rtc_foci` in the well-known -
and retire the second service when no call depends on it any more.
