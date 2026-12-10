# FORA Broker — Runbook

Operated by the Exchange Operator.

**Escalation.** If §3 does not resolve it, contact Postindustria over the
existing communication channel. Send the `request_id` of a failing request
together with the matching log lines from the Broker, the Exchange and the Edge.
Postindustria has no access to your infrastructure, so that correlation ID is
the only way the request can be traced.

> This runbook assumes the Broker is already deployed. For installation,
> configuration values, applying or destroying the stack, and deploy-time
> verification, see [`DEPLOYMENT.md`](DEPLOYMENT.md) and
> [`CONFIGURATION.md`](CONFIGURATION.md).

---

## 1. Overview

The Broker is the front door for AI agents, and everything it does is relaying.
Agents ask it what a set of URLs would cost; it asks the Exchange, ranks the answers
and returns them. When the agent buys, it forwards the purchase and returns the
signed download links.

**It is not on the delivery path.** It never holds an agent's private key, never
creates a download link, never sees the content. If it is down, agents cannot
discover or buy — but the publisher's site is unaffected and links already issued
keep working.

**The Exchange depends on it for withdrawn keys.** The Broker publishes the list of
withdrawn keys, and the Exchange consults it before trusting any caller's key. The
Exchange refuses to start only when it has no address configured for that document;
with the address set but the Broker down, the Exchange stays up and instead rejects
every signed request with `401` (it fails closed, logging
`exchange.httpsig.broker_wellknown_unavailable`). So the Broker must be up before
any agent can authenticate, and withdrawing a key (§4.2) is a Broker procedure even
though the Exchange enforces it.

---

## 2. Monitoring

### 2.1 Health

**`/healthz` pings PostgreSQL and nothing else.** It stays green with Redis dead,
with every Exchange unreachable, and with an empty Exchange list. Read it as "the
process is up", not "the service works".

The three published documents are the real readiness signal:

```bash
curl -s -o /dev/null -w '%{http_code}\n' https://broker.example/healthz
# Expect: 200

curl -s https://broker.example/.well-known/fora.json
# Expect: "role":"ROLE_BROKER" and your own domain

curl -s https://broker.example/.well-known/http-message-signatures-directory
# Expect: a "keys" array plus
# "revocation_url": "https://broker.example/.well-known/fora-key-revocations.json".
# The keys MUST be identical across a restart — if not, see §3.1.

url=$(curl -s https://broker.example/.well-known/http-message-signatures-directory | jq -r '.revocation_url')
curl -sS -o /dev/null -w '%{http_code}\n' "$url"
# Expect: 200 at that address itself, never a 3xx (DEPLOYMENT.md check D).
curl -s "$url"
# Expect: an "as_of" you recognise. "1970-01-01T00:00:00Z" means the
# withdrawn-keys file is unset or missing, so the Exchange believes
# nothing has ever been withdrawn.
```

### 2.2 Logs

JSON, one object per line, on stdout — `docker compose logs broker`. **There is no
`/metrics` endpoint and no Prometheus support**, so alerting is on log events.

Everything in this section assumes the default `BROKER_LOG_LEVEL` of `INFO`. Raised to
`WARN`, the service stops writing the `INFO` lines below, and several checks and
procedures in this runbook read those; lowered to `DEBUG`, it adds routine detail,
such as an `http request` line for every request. [`CONFIGURATION.md`](CONFIGURATION.md)
§2 says what each level hides.

Every line carries `request_id`, and it is the same value across the Edge, the
Broker and the Exchange — grep it in all three to trace one request end to end.

| Event | Level | Means |
|---|---|---|
| `broker.exit` | ERROR | Refused to start. The message names the cause. |
| `broker.revocation.unavailable` | ERROR | The withdrawn-keys file is unreadable or malformed. |
| `broker.revocation.advertised` | INFO | The `revocation_url` the Broker's key directory advertises, logged once at start-up: `<BROKER_PUBLIC_ORIGIN>/.well-known/fora-key-revocations.json`. Field `revocation_url`. It is the address the Exchange polls for withdrawn keys, and the one [`DEPLOYMENT.md`](DEPLOYMENT.md) check D fetches. |
| `broker.revocation.retired_setting` | WARN | `BROKER_REVOCATION_URL` is still set, to exactly the address above, so the Broker started. Field `setting`. Expected while a deployment keeps the line so that a rollback to an image from before the Broker derived the address still advertises its list; the production template keeps it for that reason ([`CONFIGURATION.md`](CONFIGURATION.md) §2). Any other value stops the start-up instead (§3.1). |
| `broker.resolve.record` | ERROR | Could not write the audit row. The request itself succeeded. |
| `broker.httpsig.reject` | WARN | A request was rejected before it reached a handler. `outcome` says why: `signature`, `replay`, `broken_chain`, `hop_budget` or `body_too_large`. The first four are authentication outcomes and point at the caller's key, clock or relay chain. `body_too_large` is not one of them — the body passed the read cap before verification, and the caller fixes it by sending less. This Broker caps every agent-facing request body at 64 KiB. **On this Broker the line appears only for a request that went through the verification seam: every purchase (`ExecuteTransaction`), signed or not, and any other request that carried a `Signature-Input` header.** The seam is what writes it, and this Broker admits an unsigned `Resolve` to the handler without entering the seam, so an unsigned `Resolve` body past the cap is still refused and still bounded but leaves no audit line. Watching this line for over-size abuse therefore does not show you unauthenticated `Resolve` callers. |
| `foraaudience.refused` | WARN, **ERROR** for an unusable identity | A request named a recipient other than this Broker and was refused before the handler ran. Carries `path` (the RPC — the same key `broker.httpsig.reject` uses), `verdict`, `self` (the identity this service answers to) and `reason`. No agent-facing RPC names a recipient today, so on this service the line should be rare; at **ERROR** it means this Broker's own identity is unusable and every addressed request would be refused. |
| `broker.registry.no_bootstrap` | WARN | No Exchange registry file — the Broker routes to no Exchange until one is registered. |
| `broker.relay.key_absent` | WARN | No relay key — calls to the Exchange go unsigned and get 401. |
| `broker.registry.set_probe_result` | WARN | Could not **write** what a health probe pass learned — the probe state, the endpoint, or both. Fires on a failed write, not on a change. Field `exchange_id`. |
| `broker.registry.probe_state_changed` | WARN into `DOWN` or `REFUSED`, INFO back to `LIVE` | An Exchange stopped being routable, changed how, or came back. Fields `exchange_id`, `domain`, `was`, `now`; `was` and `now` carry `LIVE`, `DOWN` or `REFUSED`. This is the only line that timestamps an outage; the routing-skip line says an Exchange is not routable now but not when that started. A `DOWN` that becomes `REFUSED` is worth reading: the Exchange came back and is still unusable. |
| `broker.registry.endpoint_changed` | INFO | The address an Exchange advertises in its own `fora.json` differs from the one the registry held, and the registry now holds the advertised one. Fields `exchange_id`, `domain`, `was`, `now`. Expected once after a bootstrap file names an address the Exchange has outgrown; repeating every polling interval means the Exchange is advertising an address that does not stay put. |
| `broker.registry.resolve` | WARN | A probe pass could not read an Exchange's own `fora.json`, so it learned nothing about where that Exchange is. Fields `domain`, `err`. The pass keeps the address already stored and marks the row `DOWN`, because routing resolves the same way and could not reach it either. The same failure on the request path is `broker.routing.resolve`, also a WARN. |
| `broker.registry.resolve.refused` | WARN | A probe pass DID read an Exchange's own `fora.json` and would not use it — a document version this Broker does not implement, no endpoint, or an endpoint on a host the document does not speak for. Fields `domain`, `err`. The row is marked `REFUSED`. Unlike the line above, waiting does not clear this: every pass reads the same document, so it repeats until the Exchange republishes. |
| `broker.registry.list` | WARN | A probe pass could not read the registry at all and did no work. Field `err`. Every Exchange keeps its last known state until the next pass. |
| `broker.registry.refresh` | WARN | The same fault, reported by the polling loop. Field `err`. Paired with the line above for one failure. |
| `broker.routing.skipped` | INFO (`unhealthy`, `refused`, `blocked`), DEBUG (`unregistered`) | A manifest named an Exchange that discovery then declined. Fields `domain`, `reason`. `unhealthy` clears when the Exchange answers `/healthz` again; `refused` only when the Exchange republishes a `fora.json` this Broker can use; `blocked` only when an operator restores trust; `unregistered` means the manifest names an Exchange this Broker has never heard of, which is common and logged at DEBUG. |
| `broker.discover` | WARN | An Exchange failed the discovery call. Field `exchange`. |
| `broker.discover.offer_rejected` | WARN | An offer arrived but failed signature verification. Fields `exchange`, `uri`, `reason`. |
| `broker.routing.resolve` | WARN | A request could not reach a registered Exchange's `fora.json`. Transient; the request answers retryably. |
| `broker.routing.resolve.refused` | WARN | A request read a registered Exchange's `fora.json` and would not use it. Fields `domain`, `err`. Settled: the URL answers "not in catalog" rather than "try again", because the retry reads the same document. |
| `broker.resolve.probe` | WARN | Could not read a publisher's `fora.json`. Field `domain`. The prober's own copy of the same failure, `broker.probe`, carries no `request_id` and is logged at DEBUG. |
| `broker.routing.lookup` | WARN | Reading a registered Exchange from the database failed with a real error (not "not registered"). Field `domain`. That Exchange is skipped for the current request. |
| `broker.execute_transaction` | INFO for `VALIDATED`, **ERROR** for `REJECTED_INTERNAL`, WARN for every other outcome | The purchase audit trail: one record per refusal the purchase service makes or fault it meets, carrying `outcome` and, when it concerns one Exchange, `exchange`, plus one `VALIDATED` record per purchase the Broker sent. The outcomes are listed below. A request that the strict wire validation refuses (no items, or an item with no offer) is refused before the purchase service and leaves no record here; the agent still receives the violated field. The level follows the outcome: a refusal of the caller or a fault at an Exchange is WARN, and `REJECTED_INTERNAL`, a fault on the Broker's own side, is ERROR. One exception, for a fault only: a `REJECTED_INTERNAL` or `UPSTREAM_REFUSED` record whose `err` is the request itself ending — the agent disconnected, or its deadline passed, while the Broker read its registry or waited on an Exchange — is DEBUG, because nothing failed on either side. A refusal of the caller never moves: `REJECTED_AUTHZ`, `REJECTED_INVALID` and `REJECTED_EXCHANGE` stay WARN whatever the caller does. |
| `broker.redis.ready` / `.disabled` | INFO | Whether replay protection is shared or per-process. |
| `broker.exa.disabled` | INFO | `EXA_API_KEY` is unset. Logged once at start-up; free-text query requests will fail with `no domains for query`. |
| `broker.exa.init_failed` | WARN | The key is set but the search client could not be built. Field `err`. The Broker starts anyway, and free-text query requests fail exactly as if the key were unset. |
| `broker.relay.signing` | INFO | The relay key in use. `keyid` is a fingerprint, not the name you chose. |
| `broker.query_discovery.disabled` / `.enabled` | INFO | Which catalog search this Broker runs, logged once at start-up. `.enabled` carries `provider` and that provider's settings, never a credential. |
| `broker.es.ready` | INFO | The start-up probe rendered the search template and ran it. |
| `broker.es.misconfigured` | WARN | The start-up probe reached the cluster, which cannot serve the configured search: the stored template is missing, the template does not render as a JSON object, the index is missing, or the probe's hit carries no URL at `BROKER_ES_HIT_URL_PATH`. Field `err`. The Broker started; every query answers `TEMPORARILY_UNAVAILABLE` until it is fixed. |
| `broker.es.unreachable` | WARN | The start-up probe got no usable answer. Field `err`. The Broker started, and queries work again once the cluster does, without a restart. |
| `broker.es.no_auth` | WARN | Logged once at start-up when `BROKER_ES_AUTH=none`: the Broker sends the cluster no credentials. Field `endpoint`. |
| `broker.es.search` | INFO | One Elasticsearch search. Fields `index`, `hits` and `took_ms`, the cluster's own timing. Neither the query text nor a filter value is logged. |
| `broker.query_search` | INFO | One tag search on the `in_memory` provider, with the tags it used and `matches`. |
| `broker.resolve.query_search_failed` | WARN | A catalog search failed, and the agent got `TEMPORARILY_UNAVAILABLE`. Field `err` names the cause: for Elasticsearch the status, then the error type and reason the cluster reported. The reason is the cluster's own text, and it can quote the agent's query text or a filter value. Requests that name URLs are unaffected. |

The four `broker.registry.*` failures at WARN above (`set_probe_result`, `resolve`,
`list` and `refresh`) are written at DEBUG instead when the failure is the Broker
shutting down: a probe pass cut short by a stop is neither a registry fault nor an
Exchange outage.

### 2.3 Alerts

**These are recommendations, not configured alerts.** Nothing here ships an alerting
rule — the Broker has no metrics endpoint, so these are log conditions for you to wire
into whatever monitoring you already run. **"Wake on-call" means call the engineer
on duty, at any hour.**

| Signal | Severity | First action |
|---|---|---|
| `/healthz` non-200 for 2 minutes | **Wake on-call** | PostgreSQL is unreachable. |
| Redis unreachable | **Wake on-call** | The Broker rejects requests rather than letting them through, but this **shows up as mass authentication failures, not 503s**. Check Redis before chasing key problems — the most misread outage on this service. |
| No Exchange at `probe_state = LIVE` for more than 3 polling intervals (~90s) | **Wake on-call** | Agents get empty offer lists. A single interval is not an alert: the Broker re-probes every Exchange it has not blocked, so one failed probe clears itself on the next pass. Sustained means the Exchanges really are unreachable, the Broker cannot make outbound calls at all, or every Exchange is publishing a `fora.json` this build refuses. |
| `broker.httpsig.reject` rate spikes | **Wake on-call** | Key rotation, clocks that are out of sync, or a TLS proxy newly placed in front. |
| `broker.revocation.unavailable` | **Wake on-call** | While broken, the Exchange cannot learn of any withdrawal. |
| `broker.discover.offer_rejected` in bulk | Business hours | Exchange key rotation, or clocks that are out of sync between the two. |
| `broker.resolve.query_search_failed` sustained | Business hours | The catalog search is failing, so queries answer `TEMPORARILY_UNAVAILABLE`. Requests that name URLs and purchases still work. Read `err`, then §3.1. |
| `broker.es.no_auth` at start-up in production | Business hours | The Broker sends the cluster no credentials. Confirm it was meant: `BROKER_ES_AUTH` ([`CONFIGURATION.md`](CONFIGURATION.md) §7). |

**Purchase `outcome` values.** Every refusal the purchase service records begins with
`REJECTED_`, so one filter on that prefix catches all of them, and each stays
searchable on its own. A request whose signature does not verify never reaches the
purchase service; it is recorded as `broker.httpsig.reject` instead. A request the
strict wire validation refuses never reaches it either, and is not recorded.

| `outcome` | Means |
|---|---|
| `VALIDATED` | Every item passed admission and the sub-requests were sent. `exchanges` counts them. |
| `REJECTED_AUTHZ` | `requester.domain` is not the host of the directory the request was signed from. |
| `REJECTED_INVALID` | The purchase passed the wire checks but cannot be executed as sent: an item without its agent acceptance, no request acceptance, a request acceptance that does not describe this request, or two items presenting one `offer_id`. The message and the `field` metadata say which. Nothing was sent. |
| `REJECTED_EXCHANGE` | An item named an Exchange the Broker will not send a purchase to: unregistered or `BLOCKED` (reported the same, because an agent is owed no distinction between "withdrawn" and "never registered"), down at its last health probe, refused at its last manifest read, not approved to be paid (`DISCOVERED`), or advertising no endpoint the Broker can use. The message says which. A down Exchange is routine and clears on its own. |
| `REJECTED_INTERNAL` | The Broker's own fault, such as a registry read that failed. Nothing is wrong with the Exchange; do not chase it. |
| `UPSTREAM_REFUSED` | An Exchange was reached, or could not be reached, and its items are reported refused. `code` carries the refusal code. |
| `UPSTREAM_UNATTRIBUTABLE` | An Exchange answered, but not item by item, so every item sent to it is reported refused with `internal`. |
| `TOTALS_OMITTED` | The purchase was answered, but the costs of the charged items could not be totalled, so the answer carries no totals. The items themselves are unaffected. Field `err`. |

---

## 3. Troubleshooting

### 3.1 Symptom → cause → fix

| Symptom | Why | What to do |
|---|---|---|
| **Agents get empty offer lists, and it does not clear within a couple of minutes** | No Exchange is at `probe_state = LIVE`. The Broker keeps probing a `DOWN` or `REFUSED` Exchange and brings it back on its own, so a state that persists is a real fault rather than a stuck value. | §4.1 — find out why the probe fails; do not edit the column. |
| **One Exchange is unroutable while others work** | Its probe is failing, its `fora.json` was refused, or an operator has `BLOCKED` it. `broker.routing.skipped` names the Exchange and says which. | Read the `reason` on that line. `unhealthy` points at the Exchange's `/healthz`; `refused` points at what the Exchange publishes at `/.well-known/fora.json`; `blocked` is an operator decision and only an operator reverses it. |
| Every signed request rejected, `outcome=signature` | A proxy in front terminates HTTPS and forwards HTTP, so the URL the agent signed is not the URL the Broker checks | Set `FORA_TRUST_PROXY_HEADERS=true` — [`CONFIGURATION.md`](CONFIGURATION.md) §4. Only behind a proxy you control, never on a directly-exposed Broker. |
| Mass authentication failures, no code change | Redis is down; the Broker rejects the request rather than letting it through, and the error reaches the client as an auth failure | Check Redis first. |
| Discovery returns nothing **and the logs are empty** | Several paths return "no offers" silently | §3.2 — read the `absence_reason` the agent got. |
| Refuses to start: "no Broker identity key" | Neither `BROKER_ED25519_SEED` nor `BROKER_ED25519_KEY_FILE` is set. The Broker will not mint one for you, because the key it publishes must survive a restart | Set a seed: [`DEPLOYMENT.md`](DEPLOYMENT.md) §5. |
| Refuses to start, naming `BROKER_REVOCATION_URL` | The setting is retired. The Broker derives the address of its withdrawn-keys list from `BROKER_PUBLIC_ORIGIN`, as `<BROKER_PUBLIC_ORIGIN>/.well-known/fora-key-revocations.json`, and a value that is still set must be exactly that address. The refusal names the setting, not the value | Unset it. While an image from before the derivation is still a rollback target, set it to exactly that address instead: [`CONFIGURATION.md`](CONFIGURATION.md) §2. |
| The Exchange answers the Broker with 401 | Relay key missing, or its public half not loaded by the Exchange | Check for `broker.relay.signing` at start-up, then confirm the key with the Exchange operator. |
| Broker will not start | `BROKER_DSN` unset or the database unreachable, or `BROKER_LOG_LEVEL` set to something other than `DEBUG`, `INFO`, `WARN` or `ERROR` | Read the `broker.exit` line; it names the cause. |
| Ed25519 PEM rejected at start-up | `openssl genpkey` writes a format the Broker does not accept | Use `BROKER_ED25519_SEED`: [`CONFIGURATION.md`](CONFIGURATION.md) §3. |
| A withdrawn key still works | The published list is empty — file unset or missing, or `as_of` did not move forward | Fetch the revocations document (§2.1). Procedure: §4.2. |
| Revocations route returns 500 | The withdrawn-keys file is malformed | **Urgent** — while broken the Exchange learns of no withdrawal. The `broker.revocation.unavailable` line carries the exact error. |
| Queries answer `TEMPORARILY_UNAVAILABLE` while requests that name URLs work | The catalog search is failing. `broker.resolve.query_search_failed` carries the cause. | For `elasticsearch`: a connection error or a timeout points at the cluster or its address, `security_exception` at the key, `index_not_found_exception` at `BROKER_ES_INDEX`. |
| The same, with `resource_not_found_exception` or `script_exception` in `err`, or `broker.es.misconfigured` at start-up | The stored template `BROKER_ES_TEMPLATE_ID` names does not exist, or the template does not render: a Mustache error, or a body that is not valid JSON. | Render it yourself with `_render/template` and the parameters the Broker sends: [`SEARCH-TEMPLATE.md`](SEARCH-TEMPLATE.md) §6. |
| The same, with `search hit carries no usable URL` in `err` | A hit has no URL at `BROKER_ES_HIT_URL_PATH`, or not an absolute one: the template does not project the field the path names, or a document lacks it. | `err` names the hit and the path. Correct the path or the template's projection ([`SEARCH-TEMPLATE.md`](SEARCH-TEMPLATE.md) §3), or have the document fixed: one bad hit fails the whole search. |
| Every query answers `NOT_IN_CATALOG` | With `elasticsearch`, read `hits` on `broker.es.search`. At 0, the template matches nothing for these queries. Above 0, the documents' URLs differ from the URIs the Exchange stores, so no hit gets an offer. | At 0, render the template for one query and run it ([`SEARCH-TEMPLATE.md`](SEARCH-TEMPLATE.md) §6). Above 0, compare one document's URL with the catalog, byte for byte: [`CONFIGURATION.md`](CONFIGURATION.md) §7. |
| Search filters answer `UNIMPLEMENTED` on `search_filters.<key>` | The key is not one the `elasticsearch` provider applies: it is not in the deployment's filter schema, or no schema is configured. | Add the key to the schema and the template if it should apply ([`SEARCH-TEMPLATE.md`](SEARCH-TEMPLATE.md) §4), or tell the agent the key is not offered. |
| Search filters answer `UNIMPLEMENTED` on the field `search_filters` | `BROKER_QUERY_PROVIDER=none`: there is no catalog search to apply a fora-music-v1 filter, and an answer without it would answer a different question. A key outside that profile is ignored rather than refused. | Choose a provider that applies the filters ([`CONFIGURATION.md`](CONFIGURATION.md) §7), or tell the agent this Broker takes no filters. |
| Refuses to start, naming `BROKER_QUERY_PROVIDER`, a `BROKER_IN_MEMORY_` setting or a `BROKER_ES_` setting | A setting is missing or invalid, or the cluster refused the credentials. | The `broker.exit` line names every fault at once. [`CONFIGURATION.md`](CONFIGURATION.md) §7. |
| An agent starts getting `NOT_AUTHORIZED` part-way through the month | Spend accumulates per agent per calendar month: every admitted discovery adds the winning offer's value to that agent's counter, and a request is refused once the counter has reached the request's budget limit. The counters live in Redis (or per process without Redis) and reset at the month boundary. | Working as designed — §6. |

### 3.2 Diagnostics

**Which Exchanges are registered, and their health**

```sql
SELECT exchange_id, domain, endpoint, trust_level, probe_state, last_health_check
  FROM broker.exchanges ORDER BY priority DESC;
```

Two things to watch for in that output. `last_health_check` is **not a regular
check-in time** — it is written only when a pass learns something the row does not
already say, either a state change or a new address, so an Exchange that has been
`LIVE` and stationary since bootstrap shows `NULL` forever. And `probe_state` is a
live reading, not a latch: the Broker probes every non-`BLOCKED` Exchange each
interval, `DOWN` and `REFUSED` rows included, and returns a row to `LIVE` by
itself once its well-known resolves and `/healthz` answers 200 again. A row
sitting at `DOWN` means the probe is still failing right now; one sitting at
`REFUSED` means the Broker read the Exchange's `fora.json` this pass and still
would not use it.

**Why one discovery returned no offers.** Start with the logs, but expect nothing:

```bash
docker compose logs broker | grep '"request_id":"<ID>"'
```

An Exchange declined for its registry state does leave a line:
`broker.routing.skipped` carries the `domain` and a `reason` of `unhealthy`,
`refused` or `blocked`, at INFO. The quiet causes are the rest — the publisher has no
`fora.json`, its hostname could not be read, or the manifest names an Exchange
this Broker has never heard of (that last one logs at DEBUG, below the default
floor; restart with `BROKER_LOG_LEVEL=DEBUG` to see it). A zero-offer discovery also writes **no audit row**, so there is no
database trail either. The reliable signal is the `absence_reason` in the response
the agent received:

| `absence_reason` | Meaning |
|---|---|
| `NOT_IN_CATALOG` | A publisher returned 404 for its `fora.json` — or, as a fallback, everything routed nowhere, or the Exchange had nothing to offer. A requester whose scopes cover none of a resource's terms lands here too: the Exchange answers it with no offer and no reason, so the resource stays hidden. Check the Exchange list next. |
| `TEMPORARILY_UNAVAILABLE` | Manifest fetches or Exchange calls failed. Correlate with `broker.resolve.probe` and `broker.discover`. |
| `NOT_AUTHORIZED` | The budget check refused — the agent's accumulated spend this month has reached the request's limit, or the top-ranked offer would push it past. This path **does** write an audit row (`outcome=budget_exhausted`). |

An `absence_reason` may also be passed through unchanged from the Exchange. When the
Broker's logs are clean, the answer is in the Exchange's logs, same `request_id`.

**Audit trail for one request**

```sql
SELECT log_id, rationale->>'outcome', created_at
  FROM broker.selection_log WHERE request_id = '<ID>';
```

No row means the discovery produced no offers. `outcome` is `discovered` or
`budget_exhausted`.

### 3.3 Gotchas

- **Redis-less mode is silent and per-process** — correct at one instance, unsafe
  above one, marked by a single `INFO` line.
- **The Exchange authenticates nobody while the Broker is down.** The Exchange
  starts and stays up without the Broker (only the document address must be
  configured), but it fails closed: every signed request is rejected with `401`
  until the Broker's published documents are reachable again. Both processes look
  healthy while nothing works.
- **With no catalog search, free-text search needs `EXA_API_KEY` — and still
  returns no offers.** At `BROKER_QUERY_PROVIDER=none`, without the key, a request
  that carries only a free-text query fails at once with `no domains for query`.
  With it, EXA supplies candidate publisher domains, but the query itself is never
  forwarded to the Exchange: the Exchange receives a call with no URLs, a compliant
  Exchange rejects that, and the agent sees `TEMPORARILY_UNAVAILABLE`. Requests
  that name URLs work without the key. A configured catalog search does not use
  EXA ([`CONFIGURATION.md`](CONFIGURATION.md) §7).
- **There is no shared key file.** The Broker learns an agent's public key by
  fetching that agent's own published directory, and publishes its own keys
  (identity and relay) in its own directory for the Exchange to fetch.
- **A stored search template is not checked by the Broker.** The Broker refuses a
  template file that inserts a value unescaped (`{{{ }}}`, `{{& }}`, `{{#join}}`)
  or changes the delimiters (`{{= }}`), but its read-only key cannot read a stored
  template, so a stored one is the index owner's to keep free of them
  ([`SEARCH-TEMPLATE.md`](SEARCH-TEMPLATE.md) §2).
- **The schema and the template must agree.** A key the filter schema declares and
  the template has no section for is accepted and has no effect. Change both
  together, and give the identity service the same schema file.

---

## 4. Procedures

### 4.1 Routine operations

**Restart.** Takes about ten seconds and loses nothing.

**Everything needs a restart** except the withdrawn-keys file, which is re-read
whenever it changes.

**Add an Exchange.** Add it to the YAML that `BROKER_REGISTRY_FILE` points at (format
in [`DEPLOYMENT.md`](DEPLOYMENT.md) §7) and restart. That file is the source of truth
and is applied to the database at every start.

**Remove or quarantine one.** Start-up only adds and updates, so deleting an entry
from the file does **not** delete the row — do it directly. Quarantining keeps the
row but takes it out of service:

```bash
psql "$BROKER_DSN" -c "DELETE FROM broker.exchanges WHERE exchange_id = '<id>'"
psql "$BROKER_DSN" -c \
  "UPDATE broker.exchanges SET trust_level = 'BLOCKED' WHERE exchange_id = '<id>'"
```

**Bring an Exchange back after it stopped being `LIVE`.** There is nothing to do in
the database, and editing `probe_state` by hand is not a supported fix. The Broker
re-probes every Exchange it has not blocked, once per 30-second cycle, `DOWN` and
`REFUSED` rows alike, and returns the row to `LIVE` itself on the first pass that
resolves the well-known and gets a 200 from `/healthz`. A row that stays at `DOWN`
is telling you the probe is still failing. A row at `REFUSED` is telling you the
Exchange is reachable and publishing a `fora.json` this Broker will not use, which
only the Exchange can fix.

Fix the cause instead. The Broker probes the address the Exchange advertises in
its **own** `/.well-known/fora.json`, never the `endpoint` column, so check that
address:

```bash
# What the Exchange says about itself, and whether that address answers.
curl -s https://<exchange-domain>/.well-known/fora.json | jq -r '.endpoint'
curl -sS -o /dev/null -w '%{http_code}\n' "$(curl -s https://<exchange-domain>/.well-known/fora.json | jq -r '.endpoint')/healthz"
```

The usual causes are that the Exchange is down, that its `fora.json` advertises an
address that no longer answers, or that the address it advertises is one the
Broker's outbound guard refuses — a private or link-local target. `/healthz`
answering 200 from your own shell but not from the Broker points at the last one.
Once it answers, recovery costs at most one polling interval; `broker.registry.probe_state_changed`
records the moment it comes back.

**Running more than one instance.** Above one instance `REDIS_URL` is mandatory and
every instance must use the **same** Redis, or replay protection is per-process and
nothing warns you.
Start one instance first so it applies migrations alone, confirm `/healthz`, then
add the rest.

### 4.2 Key and identity procedures

**Rotate the identity key.** Other parties re-fetch the Broker's directory on their
own cache schedule — on the Exchange that is `EXCHANGE_DIRECTORY_TTL`, one hour by
default — so the change is not instant. Generate a new seed
([`DEPLOYMENT.md`](DEPLOYMENT.md) §5), set `BROKER_ED25519_SEED`, restart. Then
**wait for those caches to refresh** before assuming every other party has the new
key — verify with the directory command in §2.1 from a machine that has not talked
to the Broker before. Signatures made with the old key stop being recognised once
the other parties refresh, so pick a quiet time. There is no live reload. Separately,
every published key carries a 90-day validity window, so a key that is never
rotated or re-published stops verifying on its own after that window.

**Rotate the relay key.**

1. `BROKER_RELAY_ROTATE=1 BROKER_RELAY_KID=broker.example.v2
   scripts/gen-broker-relay-key.sh` — replaces the private keypair file.
   Without `BROKER_RELAY_ROTATE=1` the script keeps an existing file and
   changes nothing — a plain re-run must never rotate the live identity.
2. Point `BROKER_RELAY_KEY_FILE` at the new private key and restart. The Broker
   publishes the new public key in its own directory at start-up; the Exchange
   picks it up from there on its next directory fetch — there is no file to
   hand over.
3. Check `docker compose logs broker | grep relay.signing` — the `keyid` must be
   the new one — then run one real agent request. If the first request after the
   switch fails with `401`, the Exchange is still serving its cached copy of
   your directory; it refreshes within its directory cache lifetime
   (`EXCHANGE_DIRECTORY_TTL` on the Exchange side).

**Withdraw a key immediately.** Rotation is the planned path; withdrawal is the
emergency one. It takes effect **without restarting either service**. There is no
tool — you edit the file `BROKER_REVOCATION_FILE` points at, and the Broker re-reads
it as soon as it changes.

Keys are identified by fingerprint, not by the name you gave them. For the relay key
it is the `keyid` in the `broker.relay.signing` log line; for any published key:

```bash
curl -s https://broker.example/.well-known/http-message-signatures-directory \
| python3 -c "
import sys,json,hashlib,base64
for k in json.load(sys.stdin)['keys']:
    jwk=json.dumps({'crv':'Ed25519','kty':'OKP','x':k['x']},separators=(',',':'),sort_keys=True)
    print(base64.urlsafe_b64encode(hashlib.sha256(jwk.encode()).digest()).rstrip(b'=').decode(), k['x'])
"
# Expect: one "<fingerprint> <key>" line per published key
```

Write the file — a complete list every time, not an addition to the old one — then
confirm:

```json
{ "as_of": "2026-07-27T13:11:29Z", "revoked": ["9Ck0OUYRJ7PQ_02CfEhVXztFlFD99KVOkcEiTYpf95M"] }
```

```bash
curl -s "$(curl -s https://broker.example/.well-known/http-message-signatures-directory | jq -r '.revocation_url')"
# Expect: your as_of, and your fingerprint in "revoked"
```

> **`as_of` must move forward every time you edit this file.** Consumers ignore a
> snapshot that is not newer than the one they hold, so a repeated timestamp silently
> does nothing. Per ADR-003, verifiers treat a list that goes backwards as an attempt
> to undo a withdrawal (a rollback attack) and reject it.

A `500` on that route means the file is malformed; the `broker.revocation.unavailable`
log line carries the exact error. **Fix it immediately** — while broken, the Exchange
cannot learn about any withdrawal at all. A withdrawal is permanent: to bring a key
back, generate a new one and rotate to it.

**Onboarding a publisher — the Broker's part.** The Broker holds no publisher
configuration. Its only involvement: the publisher's `fora.json` must name an
Exchange that is in the Broker's list, at `probe_state = LIVE` and not `BLOCKED`, or that publisher's
URLs return no offers silently (§3.2). Add it per §4.1 before the publisher goes
live. The rest belongs to the Exchange and is covered by its own runbook.

### 4.3 Upgrade and rollback

**Upgrade:** pull the new tag, stop the container, start the new one. Migrations are
applied on start, so start one instance first, confirm `/healthz`, then start the
rest.

**Roll back:** start the previous tag. The schema stays where the newer version left
it — the binary never migrates backwards. Whether the older image can run against it
depends on what the release's migrations did: one that **added** a table, a column or
an enum value is safe, because the older code never mentions the new object; one that
**renamed or dropped** a column is not, because the older code still queries the old
name. The failure is loud — at boot or on the first query that touches the column.
If you cannot tell which kind a release contained, treat it as the second.

**Do not reverse a migration by hand.** Down-migration files ship inside the image but
nothing runs them; escalate instead. The reasons are in
[`deploy/storage/postgres/RUNBOOK.md`](../../deploy/storage/postgres/RUNBOOK.md) §4.4.

Always deploy a specific tag, never `latest`.

---

## 5. Backup and recovery

**The Broker owns no durable state of its own — there is nothing to back up.**
Everything lives in PostgreSQL and Redis, which are backed up separately.

| What | Where | If you lose it |
|---|---|---|
| Exchange list | `broker.exchanges` | Re-created from `BROKER_REGISTRY_FILE` on the next start — provided that file is set, since nothing else fills it. Brief discovery outage, no data loss. Probe state needs no restoring: the first probe pass after start-up sets each state from what the Exchange actually answers. |
| Selection audit log | `broker.selection_log` | An audit-trail gap. No functional impact; nothing reads it at runtime. |
| Replay records | Redis | A short window in which an old signed request could be replayed. Losing Redis entirely is safe — an empty replay store is a safe starting state. |

Two things to plan for rather than react to:

- **`broker.selection_log` grows forever** — append-only, nothing removes rows, one
  row per discovery that produced offers, each carrying the full offer set as JSON.
  How long to keep them is your decision; nothing removes old rows for you.
- **A restore brings back out-of-date probe states**, and they correct themselves
  within one 30-second probe pass. If a row is still `DOWN` or `REFUSED` after
  a couple of minutes, investigate the continuing fault (§4.1).

PostgreSQL and Redis are covered by their own operating guides.

---

## 6. Limitations

- **Behind a TLS-terminating proxy, `FORA_TRUST_PROXY_HEADERS=true` is
  required** — and forbidden anywhere else. [`CONFIGURATION.md`](CONFIGURATION.md) §4.
- **The identity key cannot be reloaded without a restart**, and there is no built-in
  way to persist one — you must supply `BROKER_ED25519_SEED` yourself.
- **Withdrawing a key means editing a file by hand** — no tool, and no validation
  until after you save, so a typo stops the withdrawn-keys route from working until
  it is fixed.
- **The budget cap is a discovery-side guard, not a billing record.** Every admitted
  discovery adds the winning offer's value to the agent's counter for the current
  calendar month (in Redis, or per process without Redis), and later discoveries
  are refused once that counter reaches the request's limit. The counter is never
  shown to the agent, and the Exchange remains the only component that charges
  money — this guard bounds brokered offer value, it does not bill.
- **No rate-limit information is returned to agents.**
- **The reported discovery method depends on the path.** Offers for requests that
  name URLs are reported as `EXCHANGE`; offers for free-text query requests are
  reported as `SEARCH`.
- **Free-text search needs a catalog search provider.** With
  `BROKER_QUERY_PROVIDER=none` and `EXA_API_KEY` set, EXA supplies candidate
  publisher domains, but the query is never forwarded to the Exchange, so a
  compliant Exchange returns no offers for a free-text request (§3.3). The `in_memory`
  and `elasticsearch` providers return offers.
- **The `elasticsearch` provider runs the index owner's template.** The Broker does
  not interpret a query, and it applies only the `search_filters` keys the
  deployment's filter schema declares; any other key is refused
  ([`CONFIGURATION.md`](CONFIGURATION.md) §7).
