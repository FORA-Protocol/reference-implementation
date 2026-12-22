# FORA Identity Service — Configuration Reference

This document lists every setting the Identity Service understands, what each one
does, and what happens if you leave it out. It is a reference, not a procedure — for
the step-by-step install see [`DEPLOYMENT.md`](DEPLOYMENT.md), and for day-to-day
operation see [`RUNBOOK.md`](RUNBOOK.md).

Audience: the DevOps engineer deploying the Identity Service. You do not need to read
the source code. Words that may be new are explained the first time they appear.

---

## 1. What the Identity Service needs to run

The Identity Service is a single Go binary in a container. It does two jobs: it is
the **keeper of every agent's private key**, and it is the **MCP endpoint** an AI
agent connects to in order to use FORA. ("MCP" is the Model Context Protocol, the way
agent software discovers and calls tools.)

| Dependency | Required? | Why |
|---|---|---|
| PostgreSQL | **Yes** | Its own database, separate from the Exchange's. Holds agent cards, revocations, developer accounts and the OAuth records. The binary exits if it cannot reach it. |
| HashiCorp Vault | **Yes** | The only place agent private keys are stored. See [`deploy/storage/vault/`](../../deploy/storage/vault/CONFIGURATION.md), and §4 below for the one surprise. |
| An OIDC provider | **Yes** | OIDC is OpenID Connect, the standard way one service hands sign-in to another. This is where developers actually sign in. The binary exits if it cannot reach it at start-up. It must confirm each developer's email address and say so in the ID token, which must carry `email` and `email_verified`: a sign-in whose address the provider has not confirmed is refused, and nothing is created for it. See [`deploy/zitadel/`](../../deploy/zitadel/CONFIGURATION.md). |
| A Broker address | **Yes** | Where discovery and purchase calls are sent. Only the address is needed at start-up; the Broker does not have to be answering yet. Exchange endpoints are resolved from their manifests at runtime. |
| Outbound HTTPS to publishers' delivery addresses | Yes, at runtime | When an agent buys content, this service by default fetches the licensed content itself from the address the Exchange's answer names, and returns it inside the tool result. Those addresses are not known in advance, so the service needs general outbound HTTPS, not a fixed allow-list. |
| A wildcard DNS record and a matching wildcard TLS certificate | Yes, at runtime | Every agent gets its own subdomain, and other parties fetch its public key from there. See §3. |

It listens on **one port, `:8083`**. There is no admin port and no second listener.

Three things are worth knowing before you start, because operators often look for them
and they do not exist:

- **There are no command-line flags.** Configuration is 100% environment variables.
  The binary does accept one argument: `healthcheck`, which probes the service's own
  `/healthz` and exits. It exists so a container health check can run the binary
  itself — the image has no shell or `curl` to probe with.
- **There is no `/metrics` endpoint** and no Prometheus support. Alerting is done on
  log events — see [`RUNBOOK.md`](RUNBOOK.md) §2.2.
- **There is no switch to turn the MCP endpoint off.** See §2.

---

## 2. Environment variables

"Required" means the service will not start without it. Everything else has a
default, but several of the defaults are **not** safe for production — those are
called out below and in §6.

**The Vault variables are the one place where that test misleads you**, and they are
marked accordingly: the service starts happily without them and then fails every key
operation. §4 explains why.

Durations are written in Go's format — `30s`, `5m`, `24h`, `2160h`. **Days are not a
unit**: `90d` does not parse. A duration that does not parse is replaced by the
default **silently**, with nothing logged, so check your spelling against the
defaults below. The two byte-size settings (`IDENTITY_MCP_MAX_CONTENT_BYTES` and
`IDENTITY_MCP_MAX_CALL_CONTENT_BYTES`) behave differently on purpose: a value that
is not a positive whole number **stops start-up** with an error naming the
variable, and a value above the built-in ceiling is reduced to the ceiling rather
than replaced by the default.

| Name | Required? | What it is | Example |
|---|---|---|---|
| `IDENTITY_DSN` | **Required** | The PostgreSQL connection string. Its own database — do not point it at the Exchange's. The service exits immediately if this is unset or unreachable. | `postgres://fora:PASSWORD@db.internal:5432/identity?sslmode=require` |
| `IDENTITY_AUTH_ISSUER` | **Required** | This service's own public address, used as its OAuth issuer identity. It decides far more than it looks like — read the warning below. | `https://id.example` |
| `IDENTITY_OIDC_ISSUER` | **Required** | The address of the OIDC provider developers sign in against. The service contacts it **at start-up** and exits if it cannot. | `https://login.example` |
| `IDENTITY_OIDC_CLIENT_ID` | **Required** (or the `_FILE` form) | The client id your OIDC provider issued for this service. | `fora-identity` |
| `IDENTITY_OIDC_CLIENT_ID_FILE` | Alternative to the inline form | Path to a file holding the same value, for deployments that mount secrets as files. Only read when the inline variable is empty. A file that is set but unreadable stops start-up — it is not treated as "not configured". | `/secrets/oidc_client_id` |
| `IDENTITY_OIDC_CLIENT_SECRET` | **Required** (or the `_FILE` form) | The matching client secret. | `<secret>` |
| `IDENTITY_OIDC_CLIENT_SECRET_FILE` | Alternative to the inline form | As above. | `/secrets/oidc_client_secret` |
| `IDENTITY_MCP_BROKER_URL` | **Required** | The Broker that agent discovery and purchases are relayed to: an https origin, `https://host` or `https://host:port`, with a lowercase host and no path or credentials. Any other value stops start-up. | `https://broker.example` |
| `IDENTITY_MCP_EXCHANGE_ALLOWLIST` | Optional | The Exchanges this deployment will speak to, as a comma-separated list of bare domains. Empty means every Exchange, which is how the service behaves with it unset. The default deployment does not set it. What it does and does not cover is below. | `exchange.example,exchange-b.example:8081` |
| `IDENTITY_MCP_SEARCH_FILTERS_SCHEMA` | Optional (or the `_FILE` form) | The search-filter schema: a JSON Schema naming the `search_filters` keys the Broker's catalog search applies, and the format of each value. Set it only in front of a Broker whose catalog search runs on Elasticsearch, to the same document that Broker's `BROKER_ES_FILTERS_SCHEMA_FILE` holds. `fora_discover` then shows it to agents and checks each call against it. Unset, `fora_discover` describes the music profile's keys and checks no filter itself. A document that breaks the filter-schema rules **stops start-up**, here and in the Broker alike. Details are below. | *(use the `_FILE` form)* |
| `IDENTITY_MCP_SEARCH_FILTERS_SCHEMA_FILE` | Alternative to the inline form | Path to a file holding the same document. Only read when the inline variable is empty. A file that is set but unreadable stops start-up — it is not treated as "not configured". | `/config/search-filters.json` |
| `VAULT_ADDR` | Optional, **set it** | The address of Vault. Read by the Vault client library, not by this service, so an unset value silently defaults to `https://127.0.0.1:8200` — see §4. | `https://vault.internal:8200` |
| `VAULT_TOKEN` | Optional, **set it** | The Vault token this service authenticates with. A token is the only authentication method implemented. | `<token>` |
| `IDENTITY_KV_MOUNT` | Optional | Which Vault secrets engine holds the keys. Default `secret`. | `fora-agents` |
| `IDENTITY_KV_PREFIX` | Optional | The folder inside that engine. Default `agents`. Lets Vault hold unrelated secrets alongside without colliding. | `agents` |
| `IDENTITY_ADDR` | Optional | The address the service listens on. Default `:8083`. The container image publishes port 8083, so if you change this you must change the published port too. | `:8083` |
| `IDENTITY_ASK_ADDR` | Optional | The address of the certificate ask listener, which serves `GET /tls/ask` and nothing else (§3). Default `:8087`. The ask port must not be published, and no public site may point at it. | `:8087` |
| `IDENTITY_LOG_LEVEL` | Optional | The lowest level of log record the service writes: `DEBUG`, `INFO`, `WARN` or `ERROR`, in any case. Default `INFO`. One setting covers the whole service: the agent directories, developer sign-up and the MCP endpoint. Any other value **stops start-up** with an `identity.exit` line naming the variable. Read the section below before raising it. | `INFO` |
| `IDENTITY_BASE_DOMAIN` | Optional, **set it** | The identity zone — every agent gets a subdomain of it. Default **`foramcp.org`**, which is almost certainly not yours. Every request the service signs as an agent names `https://<slug>.<zone>` as its `Signature-Agent`, so each agent's key directory must be reachable at that https origin, with the `Host` header preserved by any proxy in front. **The service refuses to start** when `https://<zone>` is not an https origin (an uppercase letter, a path or a bad port). See §3. | `agents.example` |
| `IDENTITY_SESSION_KEY` | Optional, **set it** | Encrypts the browser cookies used during sign-up, as 32 bytes in standard base64. Created automatically when unset — see below. | `<44-character base64 string>` |
| `IDENTITY_TOKEN_SIGNING_KEY` | Optional, **set it** | Signs the access tokens agents present to the MCP endpoint, as a 32-byte Ed25519 seed in standard base64. Created automatically when unset — see below. | `<44-character base64 string>` |
| `IDENTITY_TOKEN_AUDIENCE` | Optional, **set it when `/mcp` has its own hostname** | The origin agent software connects to for `/mcp`: what the access tokens are valid for, and what the MCP endpoint advertises as its protected resource. Defaults to `IDENTITY_AUTH_ISSUER`, which is right only while `/mcp` is served from the issuer's hostname. When the MCP endpoint answers under a hostname of its own, set this to that bare origin — scheme and host, no `/mcp` path. Agent software compares the advertised resource with the origin it connected to and refuses to start sign-in when they differ. | `https://mcp.example` |
| `IDENTITY_DIRECTORY_TTL` | Optional | How long a published document may be cached before it is rebuilt, and the `max-age` the service advertises to caches. Default `5m`. It bounds how quickly **this service's own** published documents reflect a change such as a revocation. The Broker and the Exchange add their own refresh delay on top, which this setting does not control — [`RUNBOOK.md`](RUNBOOK.md) §4.2 has the full timing. | `5m` |
| `IDENTITY_OIDC_SCOPES` | Optional | What the service asks the OIDC provider for, space-separated. Default `openid profile email`. Keep `email`: without it the ID token carries no address and no `email_verified`, every sign-in reads as an unconfirmed address, and every developer is refused. | `openid profile email` |
| `IDENTITY_MCP_CALL_TIMEOUT` | Optional | How long one outbound call to the Broker or an Exchange may take. Default `30s`. | `30s` |
| `IDENTITY_MCP_SIGNATURE_TTL` | Optional | How long the signature on one of those calls stays valid. Default `30s`. Raising it widens the window in which a captured request could be replayed. | `30s` |
| `IDENTITY_MCP_POP_TTL` | Optional | How long the proof of possession on a content fetch stays valid. When an agent buys content, this service fetches it from the publisher's delivery address, proving it holds the agent's key. Default `30s`. It is a separate setting from `IDENTITY_MCP_SIGNATURE_TTL` on purpose: the delivery edge keeps no record of past requests, so this value is the window in which a captured fetch could be replayed — raising the FORA signature lifetime for a slow peer must not widen it by accident. | `30s` |
| `IDENTITY_MCP_FETCH_TIMEOUT` | Optional | How long one content fetch from a publisher's delivery address may take, including reading the agent's key from Vault. Default `30s`. | `30s` |
| `IDENTITY_MCP_MAX_CONTENT_BYTES` | Optional | The largest single content body the service accepts, in bytes. Default `8388608` (8 MiB). A larger body is reported to the agent as a failure with the delivery link intact — never cut short and delivered incomplete. Values above 1 GiB are reduced to 1 GiB. Must not exceed `IDENTITY_MCP_MAX_CALL_CONTENT_BYTES` — that pair stops start-up. | `8388608` |
| `IDENTITY_MCP_CALL_CONTENT_TIMEOUT` | Optional | How long one `fora_execute` call may spend fetching content in total, across all its items. Default `2m`. Items the call ran out of time for are reported as failures with their links intact, so the agent can fetch them in a later call. | `2m` |
| `IDENTITY_MCP_MAX_CALL_CONTENT_BYTES` | Optional | The most content one `fora_execute` call may accumulate across all its items, in bytes. Default `33554432` (32 MiB). If you raise the per-item cap above, raise this with it — otherwise every batch collapses to one item, and the service refuses to start on a pair where the per-item cap is the larger. Values above 4 GiB are reduced to 4 GiB. | `33554432` |
| `IDENTITY_ROTATION_PERIOD` | Optional | How old an agent's key may get before it is replaced automatically. Default `2160h` (90 days). | `2160h` |
| `IDENTITY_ROTATION_OVERLAP` | Optional | How long the outgoing key keeps working after a replacement is created. Default `24h`. | `24h` |
| `IDENTITY_ROTATION_INTERVAL` | Optional | How often the service checks whether any agent is due. Default `1h`. | `1h` |
| `SKIP_SSRF` | Optional — **leave unset** | Setting this to `true` removes the guard that stops the service being tricked into calling internal addresses. Development only. | *(leave unset)* |
| `ALLOW_INSECURE` | Optional — **leave unset** | Setting this to `true` allows plain unencrypted `http` for those same calls. Development only. | *(leave unset)* |

### `IDENTITY_LOG_LEVEL` — what each level hides

The service writes structured JSON logs to standard output. ("Structured" means
each log line is machine-readable data, not free text.) `IDENTITY_LOG_LEVEL` sets
the lowest level it writes, and it is read once, at start-up, so a change needs a
restart. Unset means `INFO`, which is what the service wrote before the setting
existed.

- **`DEBUG`** adds routine detail for troubleshooting, such as an `http request`
  line for every request. Expect far more output.
- **`WARN`** still writes every event the alerts in [`RUNBOOK.md`](RUNBOOK.md) §2.3
  are built on, but it hides every `INFO` line: the start-up lines
  [`DEPLOYMENT.md`](DEPLOYMENT.md) tells you to expect, the sign-up lines that are
  the audit record of who signed up, one line per agent tool call, and the
  rotation lines the key procedures in [`RUNBOOK.md`](RUNBOOK.md) §4.2 search for.
- **`ERROR`** also hides those `WARN` alert events, `identity.directory.unavailable`
  and `identity.signup.ephemeral_token_key` among them. Choose it only if nothing
  alerts on the service's logs.

Run `INFO` in production. Whatever the setting, messages the Go HTTP server writes
on its own, such as a recovered panic, are logged at `ERROR`, so no level hides
them. The setting governs the service only: the revocation command
(`go run ./src/identity/cmd/operator`) always writes at `INFO`, because its
`identity.revoke` line is the record of the revocation.

### The two keys that generate themselves

`IDENTITY_SESSION_KEY` and `IDENTITY_TOKEN_SIGNING_KEY` do **not** stop the service
starting. The service creates each one itself instead, and each logs one warning:

```
{"level":"WARN","msg":"identity.signup.ephemeral_session_key","detail":"IDENTITY_SESSION_KEY unset; generated an ephemeral key (in-flight sign-ups drop on restart)"}
{"level":"WARN","msg":"identity.signup.ephemeral_token_key","detail":"IDENTITY_TOKEN_SIGNING_KEY unset; generated an ephemeral key (issued tokens invalid after restart)"}
```

The session key is the milder one: a restart interrupts sign-ups that are halfway
through, and nothing else.

**The token signing key is not mild.** It signs the access tokens agents present to
the MCP endpoint, *and* it is what verifies them. Invent a new one at every restart
and **every token ever issued stops working the moment the service restarts** — every
agent is signed out at once, with no warning to them and nothing in your logs
connecting the two events. Set it in any deployment that is not a throwaway.

Both are read as base64 and must decode to exactly 32 bytes. A wrong length is a
start-up failure, not a warning:

```
{"level":"ERROR","msg":"identity.exit","err":"sign-up config: IDENTITY_SESSION_KEY must decode to 32 bytes, got 5"}
```

> **These use standard base64, not the URL-safe form.** The Broker's
> `BROKER_ED25519_SEED` is URL-safe and 43 characters; these two are standard and 44
> characters, ending in `=`. They are not interchangeable, and the generation commands
> differ — [`DEPLOYMENT.md`](DEPLOYMENT.md) §7 has both.

### The MCP endpoint has no off switch

`IDENTITY_MCP_BROKER_URL` is required and there is no flag to disable the endpoint.
Leaving it unset, or setting it to anything but an https origin, stops start-up
before the service connects to anything. The error names the setting and never the
value:

```
{"level":"ERROR","msg":"identity.exit","err":"mcp config: IDENTITY_MCP_BROKER_URL must be an https origin, https://host or https://host:port with a lowercase host, no path, no credentials and no :443"}
```

This is deliberate. The MCP endpoint is the only way an agent uses this service, so a
deployment that could not be told where to send discovery traffic is not a working
deployment, and coming up in that state would look healthy while serving nobody.

### There is no Exchange to configure, and one optional policy over them

The account tools take the Exchange as an argument. `fora_register` requires one,
`fora_status` takes one optionally, and both name it the way `fora_report` already
did: the **bare domain** the Exchange publishes about itself — `exchange.example`,
or `exchange.example:8081` where a port is part of its identity. The endpoint is then
read from that Exchange's own `/.well-known/fora.json`, fetched through the
SSRF-guarded client, and an endpoint advertised on some other host is refused.

So there is nothing here to point at an Exchange. An account is per-Exchange, an
agent that licenses from several needs an account at each, and which one a call is
for is the agent's choice rather than a deployment's.

`IDENTITY_MCP_EXCHANGE_ALLOWLIST` is what a deployment gets instead. It is a policy,
not an address: set it and this service refuses to sign and send to a domain outside
it; leave it unset and every Exchange is reachable, which is what a deployment that
does not care wants. The default deployment leaves it unset: an agent registers at any
compatible Exchange, and that Exchange's own registration rules decide whether to accept
it. A mistyped entry **stops start-up** rather than being dropped —
a policy silently narrower than the one you wrote would first show up as a refused
registration, long after the edit. Writing out the default HTTPS port stops start-up
for the same reason: an entry such as `exchange.example:443` can never be matched,
because the check below the tools compares the canonical spelling of a domain and
that spelling drops `:443`. Write the bare host. Every other port is compared as you
wrote it — `exchange-b.example:8081` works. What the service parsed is logged once at
boot:

```
{"level":"INFO","msg":"identity.mcp.exchange_policy","allowlist":["exchange.example"],"permits_any":false}
```

**What it covers, and what it cannot.** It governs the three legs where this service
picks an Exchange and sends that Exchange a request signed with an agent's key:
`fora_register`, `fora_status`, and the usage report. It does **not** govern two
others, and neither is something an allowlist could decide:

- `fora_execute` goes through the Broker's relay, and the Broker hands the purchase
  to the Exchange named in the offer it is executing. There is no domain here to hold
  against a list.
- Verifying an offer means fetching the issuing Exchange's published key. That reads
  a public document rather than sending anything the agent signed, and refusing to
  verify would not stop the offer — only stop this service noticing a forged one.

### The search-filter schema shows agents the Broker's filter keys

A Broker whose catalog search runs on Elasticsearch applies only the `search_filters`
keys its deployment declares. It reads them from a JSON Schema file named by its
`BROKER_ES_FILTERS_SCHEMA_FILE` ([`src/broker/CONFIGURATION.md`](../broker/CONFIGURATION.md)).
Give this service the same file, through `IDENTITY_MCP_SEARCH_FILTERS_SCHEMA_FILE`.
[`deploy/broker/search-filters.example.json`](../../deploy/broker/search-filters.example.json)
is the example the repository ships for both services.

With the file set, three things change:

- `fora_discover` lists the file as the input schema of its `search_filters`
  argument, so agent software can show the keys and the format of each value before
  it calls. The tool's description says where the keys are, and no longer lists the
  music profile's keys.
- This service checks every `fora_discover` call against the file before it sends
  anything to the Broker, including a call that names URLs, whose filters the Broker
  would not read. A key the file does not list, or a value that breaks its key's
  rule, is refused. The agent gets an error that starts with `validating "arguments"`
  and names the key.
- The Broker still checks every request itself. It is the only check for software
  that calls the Broker directly, and it decides what a well-formed filter that
  matches nothing returns.

Leave the setting unset in front of a Broker on the tag-based search, or one with
no catalog search. The file would refuse the music keys such a Broker reads.

Both services read the file with the same rules, so a file that breaks one of them
stops both at start-up, for the same reason. Here the refusal looks like this:

```
{"level":"ERROR","msg":"identity.exit","err":"build server: app: mcp: search filters schema: additionalProperties must be false, so a key outside the schema is refused rather than ignored"}
```

One of those rules matters most here: **no key may have a `default`**, not even a
valid one. The MCP library this service is built on adds a key's default to every
`fora_discover` call that does not carry the key, so every search would carry that
filter whether or not the agent asked for it, while the Broker applies no default
to a request it receives directly. A file with a default stops both services at
start-up, here with `uses default` in the message.

### `IDENTITY_AUTH_ISSUER` decides more than its name suggests

It is not just a label. Everything below is derived from it:

- Every address the service advertises to agent software — the sign-in, token and
  registration endpoints in its published discovery document.
- The `iss` value on every redirect the service sends back to agent software, whether
  the sign-in was approved or refused (RFC 9207). Agent software compares it, character
  for character, with the `issuer` in that discovery document. Both come from this one
  value.
- **The redirect address your OIDC provider must have on file**, which is exactly
  `IDENTITY_AUTH_ISSUER` + `/callback`. If the two disagree by even a trailing slash,
  sign-in fails at the provider with a redirect-URI error.
- What access tokens are valid for, and what the MCP endpoint advertises as its
  protected resource, unless `IDENTITY_TOKEN_AUDIENCE` overrides it. The two must be
  split when `/mcp` is served under a different hostname than this service: the
  audience follows the hostname agent software connects to, while this value stays on
  this service's own hostname, because the `/callback` address on file at the OIDC
  provider is derived from it. Changing the audience invalidates every access token
  issued before the change.
- Whether sign-up cookies are marked secure — that switches on automatically when the
  value starts with `https://`.

Set it to the public HTTPS address of this service and do not change it without good
reason: changing it means re-registering the client with your OIDC provider
([`deploy/zitadel/RUNBOOK.md`](../../deploy/zitadel/RUNBOOK.md) §3).

---

## 3. The identity zone

Every agent that signs up is given its own subdomain of `IDENTITY_BASE_DOMAIN` — for
example `agent-ovx4iigs.agents.example`. That subdomain is the agent's public
identity: the Broker and the Exchange fetch its public key from there in order to
check that a request really came from it.

Consequences:

- **You need one wildcard DNS record** (`*.agents.example`) and **TLS for every name
  under it**: one wildcard certificate, or a proxy that issues each name's certificate
  on demand, as the reference compose stack's Caddy does. Agents are created by
  developers signing themselves up, so there is no moment at which an operator could
  add a record or a certificate by hand.
- **A proxy that issues on demand must ask this service first.** Point its check at
  `GET /tls/ask?domain=<name>` on this service's ask listener, `IDENTITY_ASK_ADDR`
  (Caddy: `on_demand_tls { ask http://<this service>:8087/tls/ask }`). It answers `200` only for a name a registered
  agent holds, written exactly as the proxy sends it (lower case, no port, one
  `domain` value), `404` for every other name, and `503` while PostgreSQL is down.
  The service's public listener does not serve the route, so no public site
  needs a rule for it.
- **The zone must be reachable from the public internet over HTTPS.** The Broker and
  the Exchange fetch these documents themselves, from wherever they run.
- **This service must reach the zone over HTTPS too.** Sign-up hands a new agent out
  only once the agent's key directory answers at its public address, read the way the
  Broker and the Exchange read it: through the public name and a certificate this
  service trusts. Under on-demand issuance that first read is what orders the
  certificate, so it is done before anyone else needs it. Sign-up waits up to 45
  seconds; past that the sign-in answers `503` and the developer tries again. Under a
  wildcard certificate the read answers at once.
- **Exactly one label is allowed.** `agent-x.agents.example` works;
  `a.b.agents.example` and the bare `agents.example` both return `404`.
  That matches what a wildcard certificate actually covers.

The default is **`foramcp.org`**, which is a development value. A deployment left on
the default publishes agent addresses in a domain it does not control, and every
signature check against them fails.

---

## 4. Key storage — and the one surprise

Agent private keys live in Vault, at `<mount>/<prefix>/<subdomain>/<key>`. Nothing
else stores them, and there is no local or file-based alternative — a local key store
is **not implemented yet**.

**Vault is not contacted at start-up.** The service builds its Vault client and
carries on without checking that it works, so:

- A wrong `VAULT_ADDR`, a missing `VAULT_TOKEN`, an expired token or a sealed Vault
  all produce a service that **starts normally and reports healthy**.
- The failure appears later, per request: an agent's published documents return `503`
  and no new agent can be created.

This is the single most misread failure on this service. `/healthz` will not tell you
— see [`RUNBOOK.md`](RUNBOOK.md) §2.1.

The token needs a narrow policy, not root. The exact policy, the mount setup and what
you must back up are in
[`deploy/storage/vault/CONFIGURATION.md`](../../deploy/storage/vault/CONFIGURATION.md).

---

## 5. Putting TLS in front of it

**The Identity Service can sit behind a proxy that terminates HTTPS, and needs no
special setting for it.** If you have read the Broker's configuration document, this
is the question you are about to ask, and the answer is simpler here.

The Exchange and the Broker *verify* signatures over the request URL, so behind a
proxy that changes `https` to `http` they need `FORA_TRUST_PROXY_HEADERS=true` to
recover the original scheme (§4 of each of their configuration documents explains
the conditions). The Identity Service verifies no such signatures — the documents it
publishes are public, and the MCP endpoint is protected by a token rather than a
signature. It only ever *makes* signed requests, never checks them, so there is no
flag to set here.

What does matter: whatever sits in front must serve the whole wildcard zone on a
certificate that covers it, and must pass the `Host` header through unchanged. The
service picks the agent out of the `Host` header, so a proxy that rewrites it makes
every agent's documents disappear behind a `404`.

---

## 6. Development defaults you must not copy

The compose files in this repository exist to run automated tests on a private
network. Several of their settings are deliberately unsafe:

| Setting | Why it is there | Why it must not ship |
|---|---|---|
| `SKIP_SSRF: "true"` | Test services live on private addresses the guard blocks. | Removes the protection against the service being steered into your internal network. |
| `ALLOW_INSECURE: "true"` | Same reason. | Same consequence. |
| `sslmode=disable` in the DSN | The database is on the same private bridge. | Correct only while the connection stays on one host. On a network you do not control exclusively TLS is required: without it every row travels in the clear, and what the login exposes depends on the cluster's authentication method ([`deploy/storage/postgres/CONFIGURATION.md`](../../deploy/storage/postgres/CONFIGURATION.md) §2.3). |
| A `-dev` Vault, and `VAULT_TOKEN: "e2e-identity-scoped-token"` | The test Vault starts unsealed with the root token `root` and no storage. The Identity Service never gets that root token. The one-shot `identity-vault-init` container uses it for setup, and the test runner uses it to arrange and check state the scoped token must not reach. `identity-vault-init` writes the policy from [`deploy/storage/vault/identity-policy.hcl`](../../deploy/storage/vault/identity-policy.hcl) and creates this token with that policy only (`-no-default-policy`, 768 h TTL) before the Identity Service starts ([`tests/e2e/identity-vault-init.sh`](../../tests/e2e/identity-vault-init.sh)). | A dev-mode Vault keeps nothing across a restart, so every agent key in it would be lost. Its root token is fixed and published in this repository, so anyone who reaches that Vault can read every key. The scoped token's id is published here too. |
| `IDENTITY_TOKEN_SIGNING_KEY: "AAAA…"` | A fixed value so tests can create their own tokens. | It is published in this repository. Anyone could sign a token that this service accepts as any agent. |
| `IDENTITY_BASE_DOMAIN: "foramcp.org"` | The zone the test stack resolves internally. | Not a domain you control. |
| `user: "0"` and `IDENTITY_ADDR: ":80"` | The test stack needs the agent subdomains on the default port. | Runs the service as root for no benefit; put a proxy in front instead. |

---

## 7. Worked example

Values marked *fill in* are specific to your environment.

```
IDENTITY_DSN=postgres://fora:<password>@<db-host>:5432/identity?sslmode=require
IDENTITY_ADDR=:8083
IDENTITY_ASK_ADDR=:8087
IDENTITY_LOG_LEVEL=INFO
IDENTITY_BASE_DOMAIN=agents.example
IDENTITY_AUTH_ISSUER=https://id.example
IDENTITY_OIDC_ISSUER=https://login.example
IDENTITY_OIDC_CLIENT_ID_FILE=/secrets/oidc_client_id
IDENTITY_OIDC_CLIENT_SECRET_FILE=/secrets/oidc_client_secret
IDENTITY_SESSION_KEY=<fill in — see DEPLOYMENT.md §7>
IDENTITY_TOKEN_SIGNING_KEY=<fill in — see DEPLOYMENT.md §7>
IDENTITY_MCP_BROKER_URL=https://broker.example
VAULT_ADDR=https://vault.internal:8200
VAULT_TOKEN=<fill in — see deploy/storage/vault/DEPLOYMENT.md §5>
IDENTITY_KV_MOUNT=fora-agents
IDENTITY_KV_PREFIX=agents
```

Everything not listed is left at its default. In particular `SKIP_SSRF` and
`ALLOW_INSECURE` stay unset, and the three `IDENTITY_ROTATION_*` settings stay
at 90 days / 24 hours / 1 hour.

The secret values above (`IDENTITY_DSN`, the two OIDC credentials, the two keys and
`VAULT_TOKEN`) are read as plain environment variables, or as files for the two that
have a `_FILE` form. The service does not know or care where they came from, so the
secret store and the tooling that supplies them are your choice — the only requirement
is that they are present when the process starts.
