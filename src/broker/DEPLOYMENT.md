# FORA Broker — Deployment Instructions

This document tells you, the DevOps engineer, everything you need to deploy the
FORA Broker on your own infrastructure. You do not need to read the source code.
Follow the steps in order.

Every setting mentioned here is described in full in
[`CONFIGURATION.md`](CONFIGURATION.md). Once the Broker is running, day-to-day
operation is in [`RUNBOOK.md`](RUNBOOK.md).

Words that may be new are explained the first time they appear.

---

## 1. What the Broker is, and where it sits

The Broker is the front door for AI agents. An agent asks the Broker "what would it
cost to use these URLs?"; the Broker asks the relevant Exchange, ranks the answers
and hands them back. When the agent decides to buy, it sends that purchase to the
Broker, which forwards it to the Exchange. The Exchange returns a signed download
link.

```
Agent ──► Broker ──► Exchange ──► (signed link) ──► CDN ──► Origin
```

The Broker is **not** on the download path. It never holds an agent's private key,
never creates a download link, and never sees the content.

**One dependency to know about before you start.** The Exchange treats the Broker
as the final word on which keys have been withdrawn. The Exchange refuses to start
only when its `EXCHANGE_BROKER_WELLKNOWN_URL` setting is empty — it does not fetch
the Broker's document at boot. If the Broker is down, or DNS and certificates are
not ready yet, the Exchange still starts normally; it then rejects every signed
request with `401` and logs `exchange.httpsig.broker_wellknown_unavailable`,
because it cannot prove a key has not been withdrawn. **So bring the Broker up
first** — until the Broker answers, the Exchange authenticates nobody, even though
both processes look healthy.

---

## 2. What you need before you start

| What | Where it goes | How to check you have it |
|---|---|---|
| A PostgreSQL database and a user that owns it | `BROKER_DSN` | `psql "$BROKER_DSN" -c 'select 1'` |
| A Redis instance that loads the platform's ACL, and the Broker's user in the URL ([`deploy/storage/redis/CONFIGURATION.md`](../../deploy/storage/redis/CONFIGURATION.md) §8) | `REDIS_URL` | `redis-cli -u "$REDIS_URL" ping` → `PONG` |
| A public hostname for the Broker, with TLS | `BROKER_DOMAIN` | `curl -sI https://broker.example.com` returns anything but a DNS error |
| The address of the Exchange you route to | `BROKER_REGISTRY_FILE` (§7) | `curl -s https://exchange.example.com/.well-known/fora.json` returns JSON |
| A container runtime | — | `docker version` |
| Python 3 (to generate keys in §5) | — | `python3 --version` |
| `jq` (to read the address check D in §8 fetches) | — | `jq --version` |

**Check your TLS arrangement now, before anything else.** Read
[`CONFIGURATION.md`](CONFIGURATION.md) §4. Behind a proxy that accepts HTTPS and
forwards plain HTTP, the Broker needs `FORA_TRUST_PROXY_HEADERS=true` — without
it, every signed request fails. Never set the flag on a directly exposed service.
Decide which case yours is before deploying.

---

## 3. Build or pull the image

The image is published to the GitHub Container Registry. Set the version once —
this is the only place this document names one, and every command below reuses
it:

```bash
VERSION=1.4.0
docker pull ghcr.io/fora-protocol/broker:$VERSION
```

There is no `latest` tag, so the version is never optional. A bare
`docker pull ghcr.io/fora-protocol/broker` fails rather than fetching something
recent.

In production, deploy the digest rather than the tag. A tag is a pointer, and
whoever holds write access to the registry can move it; a digest names the
content itself and cannot be repointed. Read the digest, then deploy that:

```bash
docker buildx imagetools inspect ghcr.io/fora-protocol/broker:$VERSION
docker pull ghcr.io/fora-protocol/broker@sha256:<the digest that printed>
```

To build it yourself instead. The tag is `dev` on purpose: a local build is not
the published artifact, and giving it the release tag invites someone to push it.

```bash
# Run this from the REPOSITORY ROOT, not from src/broker.
# The build needs the shared internal/ directory as well as src/broker/.
docker build -f src/broker/Dockerfile -t ghcr.io/fora-protocol/broker:dev .
```

Facts about the image:

- **The published image is amd64 only.** No ARM variant is published and there
  is no multi-architecture image. That is a publishing decision, not a limit of
  the code: the Broker is pure Go and cross-compiles, so you can build an ARM
  image yourself if you need one. On an Apple Silicon laptop the published image
  runs under emulation, which is fine for looking at it and wrong for measuring
  it.
- It is a *distroless* image (no shell, no package manager) and runs as an
  unprivileged user, **uid 65532**. Any key or configuration file you mount must be
  readable by that uid, and the directory holding the withdrawn-keys file must be
  writable by it if you intend to update that file in place.
- It publishes **port 8082**, matching the `BROKER_ADDR` default. If you change
  `BROKER_ADDR`, change the published port to match.

---

## 4. Step 1 — prepare PostgreSQL

The Broker needs a database and a user that **owns** it. Create them however you
normally would; nothing else is required. In particular:

- **No PostgreSQL extensions are needed.**
- PostgreSQL 16 is the tested version.
- The Broker creates and uses its own schema called `broker`. It does not touch
  anything else in the database, so it can share an instance with the Exchange.

**You do not run migrations yourself.** The Broker applies its own database
migrations automatically when it starts, before it begins listening. If a migration
fails, the Broker exits rather than serving traffic on a half-built schema.

Two consequences worth planning for:

1. **Start one instance first.** Every instance runs the migration step on start.
   They coordinate with a database lock so nothing corrupts, but the clean sequence
   is: start one, confirm it is healthy, then start the rest.
2. **A failed migration blocks every instance.** If a migration is interrupted
   halfway, PostgreSQL keeps a "dirty" marker and no instance will start until it is
   cleared. Escalate rather than editing the marker by hand.

Verify you can reach the database as the owning user:

```bash
psql "$BROKER_DSN" -c "select current_user, current_database()"
# Expect: one row naming your user and database
```

The `broker` schema does not exist yet — it is created on first start. Confirming
that it was created correctly is Check A in §8.

---

## 5. Step 2 — generate the Broker's keys

The Broker uses **two separate keypairs**. They do different jobs and are not
interchangeable.

| Keypair | What it does | Set via |
|---|---|---|
| **Identity key** | The Broker's public identity. Its public half is published at `https://<your-broker>/.well-known/http-message-signatures-directory` with a 90-day validity window; other parties fetch it from there and re-fetch on their own cache schedule (once an hour by default). | `BROKER_ED25519_SEED` |
| **Relay key** | Signs the Broker's outbound calls to the Exchange, so the Exchange knows the request really came from your Broker. | `BROKER_RELAY_KEY_FILE` |

### Generate the identity key

```bash
python3 -c "import os,base64;print(base64.urlsafe_b64encode(os.urandom(32)).rstrip(b'=').decode())"
# Expect: a 43-character string, for example
# 3Qk1v8sJ0Xa2pR7mZbN4cT6hLwYuE9gD1fK5jHnOqSs
```

Store that string in your secret manager and supply it as `BROKER_ED25519_SEED`.

> **This is not optional.** The Broker refuses to start without an identity key, so
> that it never publishes one which disappears on the next restart. See
> [`CONFIGURATION.md`](CONFIGURATION.md) §2.

### Generate the relay key

```bash
BROKER_RELAY_KID=broker.example.v1 scripts/gen-broker-relay-key.sh
# Expect: "wrote <absolute path to>/deploy/broker/broker-key.json (kid=broker.example.v1)"
# The script prints the full path it resolved from the repository root.
```

This writes one file:

- `deploy/broker/broker-key.json` — the **private** key. Mount it into the Broker
  container and point `BROKER_RELAY_KEY_FILE` at it. Treat it as a secret.

There is nothing to hand to the Exchange operator: the Broker publishes the
relay **public** key in its own directory
(`/.well-known/http-message-signatures-directory`) at start-up, and the
Exchange resolves it from there via `EXCHANGE_BROKER_WELLKNOWN_URL`.

---

## 6. Step 3 — run it

Give the container the environment from [`CONFIGURATION.md`](CONFIGURATION.md) §6
and mount the key files. A minimal Docker Compose service:

```yaml
services:
  broker:
    # A digest, not a tag — §3 explains why production pins the content itself.
    image: ghcr.io/fora-protocol/broker@sha256:<the digest from §3>
    restart: unless-stopped
    ports:
      - "8082:8082"
    environment:
      BROKER_DSN: "postgres://fora:${DB_PASSWORD}@db.internal:5432/fora?sslmode=require"
      # Optional; unset means INFO. The start-up check below reads INFO lines.
      BROKER_LOG_LEVEL: "INFO"
      REDIS_URL: "rediss://broker:${REDIS_BROKER_PASSWORD}@cache.internal:6379/0"
      BROKER_ID: "broker-01"
      BROKER_DOMAIN: "broker.example"
      BROKER_ED25519_SEED: "${BROKER_ED25519_SEED}"
      BROKER_RELAY_KEY_FILE: "/keys/broker-key.json"
      BROKER_REGISTRY_FILE: "/config/exchanges.yaml"
      BROKER_REVOCATION_FILE: "/revocations/revocations.json"
    volumes:
      - ./keys:/keys:ro                  # readable by uid 65532
      - ./config:/config:ro
      - ./revocations:/revocations       # writable by uid 65532
```

Start it, then confirm it came up cleanly:

```bash
docker compose logs broker | head -20
# Expect these lines, in some order:
#   {"level":"INFO","msg":"migrations applied","version":3,"dirty":false, ...}
#   {"level":"INFO","msg":"broker.redis.ready","addr":"..."}
#   {"level":"INFO","msg":"broker.relay.signing","keyid":"0yN6xRMmYrgA78Ue3aR4..."}
#   {"level":"INFO","msg":"broker.query_discovery.disabled"}
#   {"level":"INFO","msg":"broker listening","addr":":8082"}
#
# The "keyid" is not the name you chose in BROKER_RELAY_KID — it is the key's
# fingerprint (an RFC 7638 thumbprint). That fingerprint is how every other
# party refers to the key, so keep it: you need it to withdraw the key
# (RUNBOOK.md §4.2).
```

If you see `broker.redis.disabled`, `broker.relay.key_absent` or
`broker.registry.no_bootstrap` instead, a setting is missing — see
[`CONFIGURATION.md`](CONFIGURATION.md) §3 for what each one costs.

With a catalog search configured, `broker.query_discovery.enabled` replaces the
`.disabled` line. On the `elasticsearch` provider it names the template (`id:` for
a stored one, `file:` for a file), the hit path, the authentication mode and the
filter keys, and it is followed by `broker.es.ready`. A template file and a filter
schema file are mounted beside the API key, read-only, like it. See
[`CONFIGURATION.md`](CONFIGURATION.md) §7, and if you see `broker.es.misconfigured`
or `broker.es.unreachable` instead, what it means; `broker.es.no_auth` means the
Broker sends the cluster no credentials.

---

## 7. Step 4 — register your Exchange, and remove the demo entries

The Broker only routes to Exchanges on its list. The list lives in the YAML file you
pointed `BROKER_REGISTRY_FILE` at, and is loaded into the database at every start.

Create `/config/exchanges.yaml`:

```yaml
exchanges:
  - id: exchange-01
    domain: exchange.example
    endpoint: https://exchange.example
    trust_level: VERIFIED
    priority: 100
    supported_profiles:
      - fora-news-v1
      - fora-comp-v1
      - fora-music-v1
```

`trust_level` is one of `DISCOVERED`, `VERIFIED`, `PREFERRED`, `BLOCKED`, and it
decides which operations an Exchange may take part in:

| `trust_level` | Discovery | Transactions |
|---|---|---|
| `DISCOVERED` | yes | **no** |
| `VERIFIED` | yes | yes |
| `PREFERRED` | yes | yes, and ranked first |
| `BLOCKED` | no | no |

`DISCOVERED` is the level an Exchange gets when the Broker finds it named in some
publisher's `fora.json` and nobody has reviewed it. It may be asked for prices,
which costs nothing, and it may not be paid: anyone who can edit a publisher's
`fora.json` could otherwise write themselves into the payment path. Promote to
`VERIFIED` once you have checked who runs the Exchange. Until then a transaction
naming it is refused with a settled `invalid_argument`, and no request reaches
it.

**`trust_level` is effectively required.** Omit it and the entry loads as
`DISCOVERED`, so the Exchange answers discovery and silently takes no
transactions. Write the level you mean for every entry.

Among the Exchanges allowed on an operation, the ones with an offer are ranked by
`trust_level` first (`PREFERRED`, then `VERIFIED`, then `DISCOVERED`), then by the
lower price, and `priority` only breaks a remaining tie. Use `BLOCKED` to take an
Exchange out of service without deleting it.

Apart from hosted seats, which `BROKER_SEAT_REGISTRY_FILE` adds at run time (see
[`CONFIGURATION.md`](CONFIGURATION.md) §3), nothing else fills this list. With `BROKER_REGISTRY_FILE` unset the Broker starts
with no Exchanges at all — it logs `broker.registry.no_bootstrap` once and every
discovery then returns nothing.

Start-up only *adds and updates* rows, so removing an entry from the file later does
not remove the row. Deleting one for real is in [`RUNBOOK.md`](RUNBOOK.md) §4.1.

### Create the withdrawn-keys file

`BROKER_REVOCATION_FILE` points at a file the Broker publishes so the Exchange
knows which keys have been withdrawn. Create it now, empty, so it is in place from
day one:

Copy the example that ships with the repository and set `as_of` to the current UTC
time:

```bash
cp deploy/broker/revocations.example.json /revocations/revocations.json
cat /revocations/revocations.json
# Expect: {"as_of": "2026-01-01T00:00:00Z", "revoked": []}
```

Copy it — do not mount the repository file read-only. The Broker re-reads this file
whenever it changes, so it has to live on storage you can write to, readable (and
writable, if you update it in place) by uid 65532.

Adding keys to it is §9.

---

## 8. Step 5 — verify the deployment

Five checks. Run them in order; each one builds on the last.

**Check A — the Broker is alive.**

```bash
curl -s -o /dev/null -w '%{http_code}\n' https://broker.example/healthz
# Expect: 200
```

Note this checks the database connection **only**. It stays green with Redis down —
see [`RUNBOOK.md`](RUNBOOK.md) §3.

**Check B — it advertises itself correctly.**

```bash
curl -s https://broker.example/.well-known/fora.json | head -20
# Expect: JSON containing "role": "ROLE_BROKER" and your own domain
```

**Check C — it publishes a stable identity.**

```bash
curl -s https://broker.example/.well-known/http-message-signatures-directory
# Expect: JSON with a "keys" array, and
#         "revocation_url": "https://broker.example/.well-known/fora-key-revocations.json"
#         (your BROKER_PUBLIC_ORIGIN followed by the Broker's revocation route)
```

Restart the Broker and run this again. **The keys must be identical.** If they
changed, the seed or the key file the Broker reads changed between the two starts
(something generates it at start-up instead of keeping it). Give the Broker one
stored value ([`CONFIGURATION.md`](CONFIGURATION.md) §2).

**Check D — the withdrawn-keys channel is live.**

Fetch the list at the address the directory advertises, which is the address the
Exchange polls, not at an address you type:

```bash
url=$(curl -s https://broker.example/.well-known/http-message-signatures-directory | jq -r '.revocation_url')
curl -sS -o /dev/null -w '%{http_code}\n' "$url"
# Expect: 200. The Broker serves the list at that address itself and never
# redirects it, so a 3xx means a proxy in front of the Broker rewrites the route:
# fix the proxy so the address answers directly.
curl -s "$url"
# Expect: JSON with an "as_of" timestamp close to now.
# If as_of is "1970-01-01T00:00:00Z", BROKER_REVOCATION_FILE is unset or the file
# is missing — the Exchange will believe no key has ever been withdrawn.
```

**Check E — the Exchange list contains exactly what you expect.**

```bash
psql "$BROKER_DSN" -c \
  "SELECT exchange_id, domain, trust_level, probe_state FROM broker.exchanges"
#  exchange_id     |         domain         | trust_level | probe_state
# -----------------+------------------------+-------------+-------------
#  exchange-01 | exchange.example | VERIFIED  | LIVE
#
# Expect: only your own Exchange rows, at probe_state = LIVE. Any mp.*.example
# row means §7 was not completed.
```

**If `probe_state` is not `LIVE`, find out why before you go further.** A new row
starts `LIVE`. It becomes one of two other values, and they need different work
from you.

`DOWN` means the Broker could not reach that Exchange's `/healthz` at the moment
it checked. During a first bring-up that is usually a genuine misconfiguration —
DNS not resolving yet, the Exchange not up, or a `fora.json` advertising an
address that does not answer.

`REFUSED` means the Broker DID read that Exchange's `/.well-known/fora.json` and
would not use it: the document carries a version this Broker does not implement,
it advertises no endpoint, or it advertises one on a host the document does not
speak for. Waiting will not clear this one — the same document is read on every
pass. Fix what the Exchange publishes.

Both states correct themselves once the cause is gone. The Broker re-probes every
Exchange it has not `BLOCKED` once per 30-second cycle, `DOWN` and `REFUSED` rows
included, and returns a row to `LIVE` on the first pass that resolves its
well-known and gets a 200 from `/healthz`. A row that is still not `LIVE` a couple
of minutes later is reporting a live problem rather than a stuck value. Do not
edit the column by hand; fix the Exchange. Diagnosis is in
[`RUNBOOK.md`](RUNBOOK.md) §4.1.

Note which address is probed: the one the Exchange advertises in its **own**
`/.well-known/fora.json`, not the `endpoint` you wrote in the registry file. That
column is a bootstrap seed the Broker keeps current from the same well-known, so a
value that was wrong from the start shows up as a `broker.registry.endpoint_changed`
line rather than as a permanent outage.

---

## 9. Stopping and removing

```bash
docker compose stop broker      # pause; database and Redis keep their contents
docker compose down             # remove containers; named volumes survive
```

Stopping the Broker stops agents using the platform: they can no longer discover
offers or make purchases. It does **not** affect visitors reading the publisher's
site, and it does not invalidate download links already issued.

Note that while the Broker is stopped, the **Exchange** stops authenticating: it
stays up, but it rejects every signed request with `401` because it cannot reach
the Broker's published withdrawn-keys document (§1). Bring the Broker back and the
Exchange recovers on its own, without a restart.

---

## 10. Where to go next

This document ends once the Broker is deployed and verified. Everything you do to it
afterwards lives in [`RUNBOOK.md`](RUNBOOK.md):

| Task | Where |
|---|---|
| Rotating the identity or relay key | `RUNBOOK.md` §4.2 |
| Withdrawing a compromised key immediately | `RUNBOOK.md` §4.2 |
| Upgrading and rolling back | `RUNBOOK.md` §4.3 |
| Adding, removing or quarantining an Exchange | `RUNBOOK.md` §4.1 |
| Diagnosing an Exchange whose health probe keeps failing | `RUNBOOK.md` §4.1 |
| Running more than one instance | `RUNBOOK.md` §4.1 |
| What to alert on, and what to ignore | `RUNBOOK.md` §2.3 |
| Something is broken and you need to know why | `RUNBOOK.md` §3 |
