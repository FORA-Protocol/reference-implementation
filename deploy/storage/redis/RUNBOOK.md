# FORA Redis — Runbook

Operated by the Exchange Operator. Written for you, the DevOps engineer running
the cache for the FORA platform: you do not need to read the source code, and
words that may be new are explained the first time they appear.

**Escalation.** If §3 does not resolve it, contact Postindustria over the
existing communication channel. Send the `request_id` of a failing request
together with the matching log lines from the Exchange and the Broker.
Postindustria has no access to your infrastructure, so that correlation ID is
the only way the request can be traced.

> This runbook assumes Redis is already running and both services are pointed at
> it. For setting it up and first-boot verification, see
> [`DEPLOYMENT.md`](DEPLOYMENT.md) and [`CONFIGURATION.md`](CONFIGURATION.md).

---

## 1. Overview

Redis holds two kinds of data. The first is **RFC 9421 replay nonces** — a
marker per accepted request signature, recording that the signature has been
used. "RFC 9421" is the HTTP Message Signatures standard; the markers are what
stop the same signed request being sent twice. Every marker expires after five
minutes, and both the Exchange and the Broker write them. The second is the
Broker's **spend counters**, one per agent per month (§6). The keys sit under
three namespaces that never overlap (§4.1), which is why one instance and one
database serve both services.

**Almost every operator instinct about Redis is wrong here.** There is nothing to
back up (§5), no eviction policy to tune (§4.1), and nothing to shard (§3.3) —
the data rebuilds itself as traffic arrives, and an empty replay store is a safe
starting state. The one thing that *really matters*: **all replicas of both
services must see the same instance**, or the protection silently stops working.

**Running the commands.** The commands in this runbook run as the `ops` user,
the one user that may run anything (the users are in
[`CONFIGURATION.md`](CONFIGURATION.md) §8). The services' own users cannot: the
Broker's, for example, may run only what the Broker needs. Give `redis-cli` the
`ops` password through `REDISCLI_AUTH`, never `-a`, which puts it in the process
list:

```bash
export REDISCLI_AUTH='<the ops password>'
```

In the Terraform stacks, `terraform output -raw redis_ops_password` prints the
password. Redis there publishes no port and sits on a network only the Broker
joins, so run the commands, the `export` included, inside the Redis container
(`docker compose exec redis sh`), where `redis-cli` needs no host argument.
Elsewhere, add your instance's `-h`, `-p` and, with TLS, `--tls` to each command.

---

## 2. Monitoring

### 2.1 Health

```bash
redis-cli --user ops ping && redis-cli --user ops dbsize
# Expect: PONG, then a small integer: the replay markers of the last five
# minutes, plus one spend counter for each agent that resolved offers this month.
```

> **`/healthz` on the Exchange and the Broker does not cover Redis.** Both ping
> PostgreSQL and nothing else, so both stay green — `200` — through a total cache
> outage. Do not use them to infer anything about Redis.

### 2.2 Logs

Redis has no log line the platform depends on. The signals live in the two
services' logs (Broker & Exchange). Each service logs exactly one of these at start-up, and the event
names differ because each names it after the subsystem that uses it:

| Service | Signal at start-up | Meaning |
|---|---|---|
| Broker | `broker.redis.ready` (INFO) | Shared replay store in use. |
| Broker | `broker.redis.disabled` (INFO) | `REDIS_URL` unset — per-process store. |
| Exchange | `exchange.httpsig.replay_store_ready` (INFO) | Shared replay store in use. |
| Exchange | `exchange.httpsig.replay_store_disabled` (INFO) | `REDIS_URL` unset — per-process store. |

**Check the line after every deploy of either service.** It is emitted once, at
boot, and never repeated — and a service on a per-process store answers requests
exactly as it would with Redis, so nothing else will ever tell you.

**Memory.** Watch resident memory, because nothing limits it (§2.3):

```bash
redis-cli --user ops info memory | grep -E 'used_memory_rss_human|maxmemory_human'
# Expect: used_memory_rss_human in the low megabytes; maxmemory_human:0B
# (0B means no limit is set — see CONFIGURATION.md §4)
```

### 2.3 Alerts

**These are recommendations, not configured alerts** — conditions for you to wire
into whatever monitoring you already run.

| Signal | Severity | First action |
|---|---|---|
| `PING` gets no `PONG` for 2 minutes. Send it logged in, as the `health` user may: without a login Redis answers `NOAUTH`, and `redis-cli` still exits with 0. | **Wake on-call** | The platform refuses requests rather than letting them through, but the outage **shows up as mass authentication failures, not 503s** — see §3.1. Restore Redis. |
| `used_memory_rss` growing steadily and not plateauing | Business hours | No `maxmemory` is set anywhere in the platform, so memory can grow forever until the instance is killed for running out of memory, rather than keys being thrown out early. Confirm keys are expiring (§3.2), then size the instance or set `maxmemory` with `noeviction`. |

---

## 3. Troubleshooting

### 3.1 Symptom → cause → fix

| Symptom | Why | What to do |
|---|---|---|
| **Mass authentication failures with no code change** | Redis is unreachable. The replay check refuses the request rather than letting it through, and the store error is recorded as a *signature* failure — it reaches the client as `CodeUnauthenticated` (HTTP `401`) and is audit-logged with `outcome=signature`. **The outage looks like a key problem.** | **Check Redis before chasing keys.** `redis-cli --user ops ping`, run as in "Running the commands" (§1), must answer `PONG`. |
| Requests fail after a Broker upgrade, and `redis-cli --user ops acl log` lists refusals for the `broker` user | The ACL refuses a command the Broker sends: the ACL file is older than the Broker, or was changed by hand. A refused replay check fails the request like a Redis outage does. | Load the ACL file from the same release as the Broker ([`CONFIGURATION.md`](CONFIGURATION.md) §8), then restart Redis. |
| A service refuses to start, error mentions redis | `REDIS_URL` is set but the instance did not answer the start-up ping, the URL is malformed, or the login is refused: `NOAUTH` means the URL has no user, `WRONGPASS` a wrong user or password. | Verify with the commands in [`DEPLOYMENT.md`](DEPLOYMENT.md) §4. |
| Replay rejections behave oddly after a restart — signatures accepted that were used moments before | Expected when `REDIS_URL` is unset: the per-process store is discarded with the process. | Set `REDIS_URL`. Confirm with §3.2. |
| **The same signed request succeeds against two different replicas** | `REDIS_URL` is unset on that service, so each process has its own store and neither knows what the other has seen. The boot log said so once (§2.2) and nothing has repeated it since. Note the Exchange is **not** given `REDIS_URL` in any compose file in this repository. | Set `REDIS_URL` on every replica of both services, pointing at the **same** instance. |
| A relay route returns `500` instead of `401` during a Redis outage | The Broker's two hand-written relay routes treat a store error as internal rather than as a signature failure. Same root cause, different code. | Same fix — restore Redis. |

### 3.2 Diagnostics

**Inspect the three key namespaces**, and confirm keys really expire — the guard
against memory growing forever. Run within five minutes of live traffic, or the
keys will already have gone:

```bash
redis-cli --user ops --scan --pattern 'httpsig:*' | cut -d: -f1-4 | sort | uniq -c
# Expect: counts under the prefixes carrying traffic — httpsig:exchange:replay
# and httpsig:broker:replay

redis-cli --user ops --scan --pattern 'budget:*' | wc -l
# Expect: one key for each agent that resolved offers this month (§6)

redis-cli --user ops --scan --pattern 'httpsig:*' | head -1 | \
  xargs -I{} redis-cli --user ops ttl {}
# Expect: an integer between 1 and 300 (seconds). -1 would mean no TTL was set.
```

**Which store each service actually selected at boot:**

```bash
docker compose logs broker | grep -c broker.redis.ready
# Expect: 1 — a 0 means the Broker is on a per-process store

docker compose logs exchange | grep -c exchange.httpsig.replay_store_ready
# Expect: 1 — a 0 means the Exchange is on a per-process store, and
# exchange.httpsig.replay_store_disabled will be there instead
```

### 3.3 Gotchas

- **One shared logical instance is mandatory once you run more than one
  replica.** Do not shard, partition, or give each service replica its own Redis.
  Every replica of both services must see the same instance, or replay protection
  stops working while every request still succeeds. Each replica reports its own
  choice once at boot (§2.2); no line reports a *mismatch* between them.

---

## 4. Procedures

### 4.1 Routine operations

**The three key namespaces, and why one database serves both services.** Two
replay prefixes — `httpsig:exchange:replay:` from the Exchange and
`httpsig:broker:replay:` from the Broker — plus `budget:<agent-id>:<YYYY-MM>`.
They never overlap, so no two parts of the platform can produce the same key and
the Exchange and every Broker replica share one database safely. Full table in
[`CONFIGURATION.md`](CONFIGURATION.md) §3.

**All three lifetimes are hardcoded in the service binaries — five minutes for
every replay prefix, 35 days for `budget:`. There is nothing to tune:** no
environment variable, no config file, no runtime setting.

**Flushing the instance.**

```bash
redis-cli --user ops flushall
# Expect: OK
```

The cost is **a five-minute replay window and this month's spend counters**: for
the next five minutes, a signature captured just before the flush could be
replayed, and every agent's spend count for the month starts again from zero
(§6). No request fails, and no service needs restarting.

**Changing a password or moving the instance.** A service's login and TLS are
part of its `REDIS_URL`; there is no separate variable for either. Change the
hash in the ACL file and the password in that service's URL together, then
restart Redis and every replica of the service — the URL is read only at boot.
In the Terraform stacks, replace the user's generated password and apply, which
renders both again; for the Broker's:
`terraform apply -replace=module.compose_stack.random_password.redis_broker`.
The apply only renders the files. The new password is in force once they are
on the host and Redis and the service have restarted. In the staging and demo
stacks, the same apply does that, because it replaces the VM. Until then the
old password keeps working, so a leaked password stays usable until then.

**Memory limit.** Nothing in the platform sets one. If you set a `maxmemory`, pair
it with `noeviction`:

```bash
redis-cli --user ops config set maxmemory-policy noeviction
# Expect: OK
```

Never use an `allkeys-*` or `volatile-*` policy: evicting a replay nonce before
its five minutes are up silently reopens the replay window it exists to close.

### 4.2 Onboarding and key procedures

**None run against Redis.** Key rotation, revocation, publisher onboarding and
every other periodic operator procedure are owned by the Exchange and Broker —
see `src/exchange/RUNBOOK.md` and `src/broker/RUNBOOK.md`.

### 4.3 Upgrade

The image is pinned to `redis:7-alpine`. Upgrading within the 7.x line needs no
coordination with the services.

```bash
docker compose pull redis && docker compose up -d redis
# Expect: the redis service reaches state "healthy" within about 15 seconds
```

A rolling restart, a failover or a full replacement of the instance is
**harmless** and costs a five-minute replay window (§4.1). No service restart is
needed afterwards — both reconnect on their own. Deploy a specific tag, never
`latest`.

---

## 5. Backup and recovery

**Backup is not required. There is nothing to back up, and no restore procedure
exists because none is needed.**

Almost every key Redis holds for this platform is a replay nonce with a
five-minute lifetime, and it rebuilds itself as traffic arrives — each is simply
a record that a signature was seen, re-created the next time a caller signs a
request. The one longer-lived class is the Broker's `budget:` counters, one per
agent per month (§6).

**An empty replay store is a safe starting state.** A fresh, empty instance can
only allow a replay of a signature created in the preceding five minutes; older
signatures are refused on their own expiry, independently of Redis. Losing the
data therefore costs a five-minute replay window, and restarts every agent's
spend count for the month, which loosens only the Broker's discovery-side budget
check, never billing.

This is why [`DEPLOYMENT.md`](DEPLOYMENT.md) §3 turns persistence off, and why
the development and e2e compose files run Redis with `--save ""` and no data
volume.
The Terraform stacks' Redis takes a snapshot to a volume every 60 seconds, so a
restart there keeps the counters; a crash loses at most the last minute of
changes.

---

## 6. Limitations

- **The budget counters are a check on discovery, not a billing record.** On each
  admitted `Resolve` the Broker adds the winning offer's value to the agent's
  counter for the month, and when the agent declares a budget it refuses a
  `Resolve` whose winning offer would take the counter past it. The Exchange is
  the only component that charges money; the counters never move money.
- **There is no Redis-backed discovery cache.** The publisher-manifest cache is
  per-process and in-memory; it is not shared between replicas and does not
  survive a restart.
- **Nothing in the platform sets `maxmemory`.** Memory can grow forever until the
  instance is killed for running out of memory, rather than keys being thrown out
  early — §2.3.
