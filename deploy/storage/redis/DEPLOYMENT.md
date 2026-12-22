# FORA Redis — Deployment Instructions

This document tells you, the DevOps engineer running the cache for the FORA
platform, how to set up Redis and point the services at it. You do not need to
read the source code. Words that may be new are explained the first time they
appear. Follow the steps in order.

Every setting mentioned here is described in full in
[`CONFIGURATION.md`](CONFIGURATION.md). Once Redis is running, day-to-day
operation is in [`RUNBOOK.md`](RUNBOOK.md).

---

## 1. What Redis is used for, and how little it needs

The Exchange and the Broker authenticate their callers with HTTP Message
Signatures (RFC 9421): each caller signs its request, and the receiving service
must remember every signature it has accepted so the same one cannot be sent
twice. Redis is where that memory lives, so that all replicas of both services
share one view of it.

That is almost the entire job. The data is a set of short-lived markers, each
expiring five minutes after it is written, each rebuilt the next time a caller
signs a request. The Broker also keeps one spend counter per agent per month
([`CONFIGURATION.md`](CONFIGURATION.md) §3).

**A managed Redis with no persistence and default settings is a good fit and
needs no special preparation.** Concretely, this deployment needs none of the
following:

| Not needed | Why |
|---|---|
| Persistence (RDB snapshots or AOF) | Losing the data costs a five-minute replay window and this month's spend counts — §5 of [`RUNBOOK.md`](RUNBOOK.md). |
| Backups | Same reason. There is nothing to restore. |
| Replication or failover | An empty replay store is a safe starting state; a fresh instance is correct, just briefly empty. |
| Cluster mode or sharding | The whole data set is a few minutes of request volume, and every service replica must see the *same* instance. |
| Redis modules, Lua, keyspace notifications, pub/sub | The platform issues `PING` at start-up and then only `SET … NX EX`, `EXISTS`, `GET`, and `INCRBY` + `EXPIRE` in a transaction, and its Redis client adds `SELECT` and `CLIENT SETINFO` when it connects. Nothing else: the ACL ([`CONFIGURATION.md`](CONFIGURATION.md) §8) allows exactly these. |
| A tuned eviction policy | See [`CONFIGURATION.md`](CONFIGURATION.md) §4 — the correct answer is `noeviction`, or nothing at all. |
| More than one database | The three key prefixes are disjoint, so a single database serves both services. |

Redis 7 is what the platform is developed and tested against.

---

## 2. What you need before you start

| What | How to check you have it |
|---|---|
| A Redis 7 instance reachable from the Exchange and from every Broker replica, and from nothing else | Step 2 below |
| A password for each ACL user, `broker`, `health` and `ops` ([`CONFIGURATION.md`](CONFIGURATION.md) §8) | You know where each one is stored |
| Each service's connection URL, with its user and password, held in that service's `REDIS_URL` | `echo "${REDIS_URL:?not set}"` prints a `redis://` or `rediss://` URL with a user |
| The `redis-cli` client, and the `ops` password in `REDISCLI_AUTH`, to run the checks in this document | `redis-cli --version` prints a version |

---

## 3. Step 1 — set up the instance

Create one Redis 7 instance however you normally would — managed service or your
own container (§7). Settings to apply:

| Setting | Value | Why |
|---|---|---|
| Persistence | **Off** | Nothing here is data you must keep. Leaving it on is harmless: it keeps the month's spend counters across a restart. |
| ACL | **Load [`users.acl.template`](users.acl.template)**, with its password slots filled | It turns off the built-in user that needs no password, and gives each service its own user, allowed only what that service needs — [`CONFIGURATION.md`](CONFIGURATION.md) §8. |
| Network | **Only the services that use it** | Put Redis on a network that only its clients join. The Terraform stacks use an internal Docker network that only the Broker joins. |
| TLS | **Follows the network path** | Not needed when Redis runs on the same host as its clients, on a network only they join: the traffic stays on that host. Strongly recommended on a private network you control end to end. Required on any network you do not control alone, such as a managed Redis service: use the `rediss://` scheme. |
| `maxmemory-policy` | `noeviction`, or leave unset | An `allkeys-*` policy silently reopens the replay window it exists to close — [`CONFIGURATION.md`](CONFIGURATION.md) §4. |

Then collect the connection URL — see [`CONFIGURATION.md`](CONFIGURATION.md) §2
for the accepted forms.

---

## 4. Step 2 — verify reachability

From a host on the same network as the services:

```bash
redis-cli -u "$REDIS_URL" ping
# Expect: PONG
```

```bash
redis-cli --user ops info server | grep redis_version
# Expect: redis_version:7.x.x
```

The first check logs in as the service does. The second runs as `ops`, with its
password in `REDISCLI_AUTH`; add your instance's `-h`, `-p` and, with TLS,
`--tls`.

If `ping` hangs, the network path or the port is wrong. If it returns
`NOAUTH Authentication required` or `WRONGPASS`, the credentials in the URL are
wrong. Fix this before continuing — both services **refuse to start** when
`REDIS_URL` is set but the instance does not answer.

---

## 5. Step 3 — set `REDIS_URL` on both services

Each service logs in as its own user, so each gets its own URL, and every
replica of a service gets that service's URL. There is no separate variable for
the user, the password or TLS — they are inside the URL.

```yaml
services:
  exchange:
    environment:
      REDIS_URL: "rediss://exchange:${REDIS_EXCHANGE_PASSWORD}@cache.internal:6379/0"
  broker:
    environment:
      REDIS_URL: "rediss://broker:${REDIS_BROKER_PASSWORD}@cache.internal:6379/0"
```

The `exchange` user is not in the template: add it as
[`CONFIGURATION.md`](CONFIGURATION.md) §8 shows. `cache.internal` is a separate
host here, so the example uses TLS (§3).

> **The Exchange is not given `REDIS_URL` in any compose file in this
> repository.** If you copy a compose file from here as a starting point, adding
> that line to the Exchange service is a step you must not skip.

Restart both services so they pick the value up.

---

## 6. Step 4 — confirm the boot signals

Each service logs its choice once at boot. The event names differ — each names the
subsystem that owns the store — but the shape is the same: one line, always.

**The Broker:**

```bash
docker compose logs broker | grep broker.redis
# Expect: {"level":"INFO","msg":"broker.redis.ready","addr":"cache.internal:6379"}
# broker.redis.disabled instead means REDIS_URL is unset — see CONFIGURATION.md §5.
```

**The Exchange:**

```bash
docker compose logs exchange | grep replay_store
# Expect: {"level":"INFO","msg":"exchange.httpsig.replay_store_ready","addr":"cache.internal:6379"}
# exchange.httpsig.replay_store_disabled instead means REDIS_URL is unset.
```

> **No output at all is the failure case** — not a pass. Every boot emits one of
> the two lines, so an empty result means you are reading the wrong container or
> the wrong time range, and you have learned nothing about the replay store.

**Then confirm both are really writing to the instance.** Send any signed request
through the platform — one agent discovery is enough — and look for keys:

```bash
redis-cli --user ops --scan --pattern 'httpsig:*' | head
# Expect: at least one httpsig:exchange:replay:… and one httpsig:broker:… key.
# Keys expire after five minutes, so run this within that window.
```

That is the deployment verified. Note that neither service's `/healthz` covers
Redis — see [`RUNBOOK.md`](RUNBOOK.md) §2.1.

---

## 7. If you self-host it

This is the shape the Terraform stacks run. They also take a snapshot every
60 seconds to a volume, where this example follows §3 and turns persistence off:

```yaml
services:
  redis:
    image: redis:7-alpine
    command: ["redis-server", "--save", "", "--loglevel", "warning", "--aclfile", "/etc/redis/users.acl"]
    environment:
      # The healthcheck's login: the health user may only PING.
      REDISCLI_AUTH: "${REDIS_HEALTH_PASSWORD}"
    volumes:
      # users.acl.template with its password slots filled (CONFIGURATION.md §8).
      - ./users.acl:/etc/redis/users.acl:ro
    networks: [redis-net]
    healthcheck:
      # redis-cli exits with 0 even when the login fails, so read the reply.
      test: ["CMD-SHELL", "redis-cli --user health ping | grep -qx PONG"]
      interval: 5s
      timeout: 3s
      retries: 20
  broker:
    environment:
      REDIS_URL: "redis://broker:${REDIS_BROKER_PASSWORD}@redis:6379/0"
    networks: [default, redis-net]

networks:
  redis-net:
    # Only Redis and its clients join it, and it has no route out of the host.
    internal: true
```

`--save ""` disables snapshotting. The traffic stays on one host, on a network
only Redis and the Broker join, so the URL needs no TLS (§3).

```bash
docker compose up -d redis
# Expect: the service reaches state "healthy" within about 15 seconds
```

The repository's own compose files differ on purpose. The e2e stack loads the
same ACL file but keeps Redis on the stack's single network. The development
file runs Redis without an ACL, on `127.0.0.1` only: read
[`CONFIGURATION.md`](CONFIGURATION.md) §6 before you copy it.

---

## 8. Where to go next

| Task | Where |
|---|---|
| What to alert on | `RUNBOOK.md` §2.3 |
| Mass authentication failures after no code change | `RUNBOOK.md` §3.1 |
| Inspecting what is in the instance | `RUNBOOK.md` §3.2 |
| Upgrading Redis | `RUNBOOK.md` §4.3 |
| Why there is no backup procedure | `RUNBOOK.md` §5 |
