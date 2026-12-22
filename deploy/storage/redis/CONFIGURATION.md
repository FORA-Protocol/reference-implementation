# FORA Redis — Configuration Reference

This document tells you, the DevOps engineer running the cache for the FORA
platform, what the platform needs from Redis and what every setting does. You do
not need to read the source code. Words that may be new are explained the first
time they appear.

For the step-by-step install see [`DEPLOYMENT.md`](DEPLOYMENT.md); for day-to-day
operation see [`RUNBOOK.md`](RUNBOOK.md).

---

## 1. What the platform needs from Redis

**One logical Redis instance, one database, shared by every replica of the
Exchange and the Broker.** That is the whole requirement.

| Consumer | What it stores in Redis |
|---|---|
| Exchange | A record of which signed requests it has already accepted, so the same one cannot be sent twice (the "replay" protection required by RFC 9421). |
| Broker | The same, for its two agent-facing requests, plus a spend counter per agent. |

"RFC 9421" is the HTTP Message Signatures standard: callers sign their requests,
and the receiving service must remember each signature so the same one cannot be
sent twice. That memory is what Redis holds. Nothing else in the platform uses
Redis — not the Edge worker, not the Identity Service, and no cache of any other
kind.

Two consequences worth stating before you start, because they are the opposite of
the usual Redis advice:

- **Nothing here needs to survive a restart.** The replay records live five
  minutes and rebuild themselves as traffic arrives. The Broker's spend counters
  (§3) last a month; losing them restarts each agent's count for the month, which
  loosens only the Broker's discovery-side budget check, never billing.
  Persistence is not required — see [`RUNBOOK.md`](RUNBOOK.md) §5.
- **There is nothing to shard.** The data set is tiny and the services must all
  see the *same* instance for the protection to work at all (§5).

A managed Redis with no persistence, no replication and default settings is a
good fit. Redis 7 is what the platform is developed and tested against.

---

## 2. Environment variables

Configuration is one variable, read by both services.

| Name | Required? | What it is | Example |
|---|---|---|---|
| `REDIS_URL` | Optional, **set it** | The Redis connection string, with the user the service logs in as (§8). Each service has its own user: every Broker replica gets the Broker's URL, and the Exchange, if you give it Redis, its own. Leave it unset and each process remembers signatures on its own — see §5. | `rediss://broker:PASSWORD@cache.internal:6379/0` |

**There is no separate variable for the username, the password, the port, the
database number or TLS.** All of them travel inside the URL. There is no Redis
config file the platform reads, and no command-line flag.

Accepted URL forms:

| Form | Meaning |
|---|---|
| `redis://host:6379/0` | Plain TCP, no login, database 0. A Redis that loads the ACL in §8 refuses every command from it. |
| `rediss://host:6379/0` | **TLS.** The extra `s` is the only thing that turns encryption on. |
| `redis://user:password@host:6379/0` | Username and password (Redis 6+ ACL user). **The form to use:** each service logs in as its own user (§8). |
| `rediss://:password@host:6379/0` | Password only (the built-in `default` user), over TLS. The ACL in §8 turns that user off. |
| `unix:///path/to/redis.sock` | Unix socket. |

The trailing `/0` is the database number and defaults to `0` when omitted. Any
database number works — the platform does not care which one, it only reads what
the URL gives it.

---

## 3. The three key namespaces

Everything the platform writes lands under one of three prefixes. They **never
overlap**: no two parts of the platform can ever produce the same key, which is
what makes a single instance and a single database safe for both services.

| Prefix | Written by | Holds | Lifetime |
|---|---|---|---|
| `httpsig:exchange:replay:` | Exchange | Signature nonces for every Exchange RPC | 5 minutes |
| `httpsig:broker:replay:` | Broker | Signature nonces for the agent-facing `BrokerService` RPCs (`Resolve`, `ExecuteTransaction`) | 5 minutes |
| `budget:<agent-id>:<YYYY-MM>` | Broker | Per-agent monthly spend counter | 35 days |

The two replay keys are a fixed-length hash of the caller's key id and
signature, with the value `1` — a few hundred bytes each, at most.

The Broker writes a `budget:` key on each admitted `Resolve`: it adds the winning
offer's value to the agent's counter for the month. When the agent declares a
budget, the Broker refuses a `Resolve` whose winning offer would take the counter
past it. The counter is a check on discovery, not a billing record: the Exchange
is the only component that charges money.

### Nothing here is tunable

All three lifetimes are compiled into the binaries. There is no environment
variable, no config file and no runtime setting for any of them:

| Value | Where it comes from |
|---|---|
| 5-minute replay window | `internal/replay/store.go`, constant `ReplayTTL` |
| 35-day budget-counter lifetime | `src/broker/internal/budget/budget.go`, the `NewRedis` default |
| The three prefixes | Fixed strings at each service's wiring point |

If you need a different replay window, that is a code change, not a
configuration change.

---

## 4. Memory use

**Nothing in the platform sets `maxmemory` or `maxmemory-policy`, and no Redis
config file ships with it.** Whatever your Redis instance defaults to is what you
get.

So the risk is that **memory grows forever until the instance is killed for
running out of memory**, not that keys are thrown out early. In practice the risk
is low: every key expires in five minutes and every value is tiny, so the memory
it settles at is roughly five minutes of request volume. This is arithmetic, not
a measurement: one key is on the order of 200 bytes including Redis's own per-key
overhead, so a sustained 1,000 requests per second occupies well under 100 MB.
Watch resident memory (RSS) anyway — [`RUNBOOK.md`](RUNBOOK.md) §2.2.

If you do set a `maxmemory` — recommended on a shared or small managed instance
— pair it with **`noeviction`**:

> **Never use an `allkeys-*` eviction policy.** `allkeys-lru`, `allkeys-lfu` and
> `allkeys-random` all evict live keys under pressure. Evicting a replay nonce
> before its five minutes are up reopens exactly the replay window it exists to
> close, and nothing anywhere reports that it happened. `noeviction` turns memory
> pressure into a loud write error instead of quietly weakening security.
>
> `volatile-*` policies are equally unsafe here for the same reason: every key
> the platform writes has a lifetime (a TTL), so "volatile" covers all of them.

---

## 5. What `REDIS_URL` unset costs

With `REDIS_URL` unset **both services still start**. Each process then keeps its
own private, in-memory record of the signatures it has seen.

| Service | Behaviour when `REDIS_URL` is unset |
|---|---|
| Broker | Starts, logs one `INFO` line — `broker.redis.disabled` — and uses a per-process store. |
| Exchange | Starts, logs one `INFO` line — `exchange.httpsig.replay_store_disabled` — and uses a per-process store. |

Both announce it once, at boot, and never again. That single line is the whole
signal: a service on a per-process store serves requests exactly as it would with
Redis, so nothing in the traffic will tell you.

- With **one** replica of a service, a per-process store is correct.
- With **two or more**, it is not: a signature already used against replica A is
  unknown to replica B, so it can be replayed there. **Nothing warns you.**

**If more than one replica of either service runs, `REDIS_URL` is mandatory, and
every replica must point at the same Redis.** Do not give each replica its own
instance and do not give the Exchange and the Broker separate instances — the
prefixes in §3 exist so that they can share one.

The reverse case is loud, not silent: with `REDIS_URL` **set** but Redis
unreachable, both services fail their start-up ping and **refuse to start**.

---

## 6. Development defaults you must not copy

The Redis service in this repository's development compose file exists to run
local stacks. It runs with persistence off — `--save ""` and no volume — which is
safe to copy, and publishes its port on `127.0.0.1` only. One setting is not safe
to copy:

| Setting | Why it is there | Why it must not ship |
|---|---|---|
| No ACL and no password | The stack is for one developer's machine, and its port is reachable from that machine only. | Anything that can reach the port could read and change the replay records and the spend counters. Load the ACL in §8, so each service logs in as its own user. |

---

## 7. Worked example

The Broker's value, set identically on every Broker replica:

```
REDIS_URL=rediss://broker:<password>@<redis-host>:6379/0
```

The Exchange, if you give it Redis, gets the same URL with its own user (§8).
The example uses `rediss://` because `<redis-host>` is reached across a network;
when Redis runs on the same host as its clients, on a network only they join,
TLS is not needed ([`DEPLOYMENT.md`](DEPLOYMENT.md) §3).

Apart from the ACL file (§8), the platform needs no setting on the Redis
instance: in particular it sets no `maxmemory` and no `maxmemory-policy`.
Persistence is your choice, because nothing here must survive a restart (§1):
this repository's development and e2e compose files turn it off, and the
Terraform stacks' Redis takes a snapshot every 60 seconds
([`RUNBOOK.md`](RUNBOOK.md) §5).
The URL above ends in `/0` only because `0` is the database Redis gives you by
default; any number works, as long as it is the same one everywhere (§2).

`REDIS_URL` is read as a plain environment variable and contains a password, so
treat it as a secret. The services do not know or care where it came from — the
secret store and the tooling that supplies it are your choice; the only
requirement is that the variable is present in the environment when each process
starts.

---

## 8. ACL users

An ACL (access control list) is Redis's own list of users: each user has a
password and may run only the commands and keys its rules allow. The platform's
ACL is one file, [`users.acl.template`](users.acl.template). The Terraform
stacks, the e2e stack and the tests all load it; each fills its password slots
and changes nothing else.

| User | May run | Used by |
|---|---|---|
| `default` | Nothing: it is turned off, so a client that does not log in can run no command. | Nobody |
| `broker` | Only what the Broker's code sends, on its two key prefixes (below). | The Broker's `REDIS_URL` |
| `health` | `PING` only. | The container healthcheck |
| `ops` | Everything. | Operators, for the checks and procedures in [`RUNBOOK.md`](RUNBOOK.md). No service logs in as `ops`. |

Why the `broker` user has each rule:

| Rule | Why |
|---|---|
| `+ping` | The start-up check. |
| `+client\|setinfo` | The Broker's Redis client sends it on every new connection. A refusal costs nothing, but Redis logs each one. |
| `+select` | The client sends `SELECT` when the URL names a database other than 0. |
| `+set +exists` | The replay records (§3). |
| `+get` | Reading the spend counter. |
| `+incrby +expire +multi +exec` | Adding to the spend counter and setting its lifetime, in one transaction. |
| `~httpsig:broker:replay:* ~budget:*` | The only keys it may touch. |

Logging in (`AUTH`, `HELLO`) needs no rule: Redis always allows it.

**Password slots.** Each user's line holds `#@<USER>_PASSWORD_SHA256@`. Before
Redis loads the file, replace each slot with the SHA-256 of that user's password
in lowercase hex: the first field of `printf '%s' "$PASSWORD" | sha256sum`. The
file then holds hashes only, never a password, so it is not a secret. Redis
refuses to start on a slot left unfilled, because it is not a valid hash, and on
any line that does not start with `user`, so the file can hold no comments.

**What the ACL cannot stop.** It allows or refuses a command, not the command's
options. Someone who holds the Broker's password can still overwrite one replay
record whose name they know with a very short lifetime, or expire one spend
counter. They cannot flush the instance, list or delete keys, run scripts, start
replication, change the configuration, or touch keys outside the two prefixes.

**The Exchange's user.** The Terraform stacks do not give the Exchange Redis: it
runs as one replica there, with its own in-process store (§5). If you give the
Exchange `REDIS_URL`, add a user for it to the file:

```
user exchange on #<sha256 of its password> resetchannels -@all +ping +client|setinfo +select +set +exists ~httpsig:exchange:replay:*
```

These rules are taken from the Exchange's code; this repository's stacks do not
run them.

In the Terraform stacks the passwords are generated. The Broker's and the
healthcheck's travel in the compose file; the `ops` password is the
`redis_ops_password` output only.
