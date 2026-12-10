# Publisher console — configuration

Every setting the console reads, what happens when you leave it out, and the
few that stop the boot. One console process serves several tenants, each on a
console hostname of its own; §6 describes how it learns them.

---

## 1. What the service needs to run

| Dependency | Required | Why |
|---|---|---|
| PostgreSQL | **Yes** | One table, in a logical database of its own: who has signed in. Nothing a publisher owns is stored here. |
| A login provider | **Yes** | One client per console hostname, all at the same issuer. The console does not hold passwords. Sign-in, email confirmation and password recovery all belong to the provider. In the FORA deployment that is Zitadel's publishers' instance, separate from the instance MCP developers sign in to, so a publisher's account, session and sign-in pages are never a developer's ([`deploy/zitadel/CONFIGURATION.md`](../../deploy/zitadel/CONFIGURATION.md) §3). |
| The Exchange | **Yes** | Every registration is written there. The console is unusable without it, and says so rather than pretending otherwise. |
| An Ed25519 signing key | **Yes** | Every call to the Exchange is signed with it, and the Exchange verifies against the key this console publishes. |

---

## 2. Environment variables

| Variable | Required | What it does | Example |
|---|---|---|---|
| `CONSOLE_DSN` | **Required** | The PostgreSQL connection string. Its own database, not a schema inside another service's. The console exits immediately if this is unset. | `postgres://fora:PASSWORD@db.internal:5432/console?sslmode=require` |
| `CONSOLE_SESSION_KEY` | **Required** | 32 bytes, base64. Seals the sign-in cookies. **Boot fails if unset** — see §3. | `openssl rand -base64 32` |
| `CONSOLE_SIGNING_KEY_FILE` | **Required** | Path to the console's Ed25519 private key, in PEM. **Boot fails if unset.** | `/run/secrets/console-signing-key.pem` |
| `CONSOLE_PUBLIC_ORIGIN` | **Required** | The current tenant's console origin, scheme included. **Boot fails if unset.** Four things read it: its hostname is one of the hostnames the console serves (§6.1); the cookies are marked secure on every hostname when it is `https`; unless `CONSOLE_DIRECTORY_ORIGIN` is set, it is what the console names as its own directory in every signature it sends; and its `/signed-out` is the address the login provider sends a person on the current tenant back to after signing out, which must be registered there as a post-logout address. It is not a trusted origin for form posts: see §6.5. | `https://console.example` |
| `CONSOLE_DIRECTORY_ORIGIN` | Optional | The https origin the console names as its `Signature-Agent` in every request it signs to the Exchange. The Exchange fetches the console's key from `<origin>/.well-known/http-message-signatures-directory`, so it must reach this console over https with the `Host` header preserved. Default `CONSOLE_PUBLIC_ORIGIN`. Set it only when the address people open the console at is not that https origin. **Boot fails** when the value it resolves to is not an https origin: `https://`, a lowercase host, a port only when it is not 443, and nothing after it, so no path and no credentials. The refusal names the setting, not the value. | `https://console.example` |
| `CONSOLE_OIDC_ISSUER` | **Required** | The login provider's issuer URL: the publishers' instance, never the instance developers sign in to. It is the only issuer the console trusts, and every tenant's client is a client of this issuer. A session sealed under any other issuer counts as no session, so changing this value signs every publisher out once. | `https://login.console.example` |
| `CONSOLE_OIDC_CLIENT_ID` / `_FILE` | **Required** | The current tenant's client at the provider. Separate from any other service's. Every other tenant's client comes from its credentials file (§6.2). | `console` |
| `CONSOLE_OIDC_CLIENT_SECRET` / `_FILE` | **Required** | The current tenant's client secret. | *(from a secret store)* |
| `CONSOLE_OIDC_REDIRECT_URL` | **Required** | Where the provider sends a person on the current tenant back. Must be registered at the provider, exactly. | `https://console.example/auth/callback` |
| `CONSOLE_OIDC_SCOPES` | Optional | Space-separated, for every tenant's client. Default `openid profile email`. | `openid profile email` |
| `CONSOLE_EXCHANGE_URL` | **Required** | The Exchange's origin. The console calls the tenant lookup here, and every tenant's Exchange address takes its scheme, and its port, from this URL (§6.4). It must be an https origin: `https://`, a lowercase host, a port only when it is not 443, and nothing after it, so no path and no credentials. **The console refuses to start** on any other value, because every call it sends the Exchange is signed and carries the publisher's details. The refusal names the setting, not the value. | `https://exchange.example` |
| `CONSOLE_TENANT_CREDENTIALS_DIR` | Optional | The directory of credentials files, one per tenant beyond the current one (§6.2). Unset means the console serves the current tenant only. Mount it read-only. A directory the console cannot read is logged as `console.tenant_credentials_unreadable` on every refresh, and every hostname keeps what it had. | `/run/console-tenants` |
| `CONSOLE_TENANT_REFRESH` | Optional | How often the console reads the credentials directory and repeats the tenant lookup for every hostname (§6.3). Default `30s`. A value that is not a duration, or is not above zero, is the default. | `30s` |
| `CONSOLE_STATUS_ADDR` | Optional | The address of the status listener, which answers `GET /tenants` over TLS only (§6.6). Default `:8086`. Set it to an empty value to turn the listener off. Never publish this port. | `:8086` |
| `CONSOLE_STATUS_TLS_CERT_FILE` | **Required** while the status listener is on | The PEM certificate the status listener presents, for the name its clients dial. A private CA's certificate is the normal choice: only the console's private network reaches the listener. | `/keys/status-tls.crt` |
| `CONSOLE_STATUS_TLS_KEY_FILE` | **Required** while the status listener is on | The PEM private key of that certificate. With either file unset or unreadable, or a key that does not match the certificate, start-up stops and the error names both settings. | `/keys/status-tls.key` |
| `CONSOLE_CONTRIBUTOR_HOST` | Optional, **set it** | The hostname of the catalogue contributor you operate. It goes into the generated discovery document (`fora.json`), and the Exchange refuses to confirm a site whose file does not name it, so an unset value means no publisher can finish. | `catalog-contributor.exchange.example` |
| `CONSOLE_EDGE_RELEASE_REF` | Optional | The version of the edge packages the generated instructions tell a publisher to build from. The image sets it to the release tag it was built from (the `EDGE_RELEASE_REF` build argument), so leave it unset when you run a released image. An image built without that argument leaves it empty, and the generated settings then name no version. | `v1.0.0` |
| `CONSOLE_SUPPORTED_PROFILES` | Optional | Space-separated extension profiles, written into the generated file. Default `fora-news-v1`. | `fora-news-v1` |
| `CONSOLE_DEFAULT_RATE` | Optional | What a charging arrangement costs per access. Default `0.01`. Deliberately not zero — see §4. | `0.01` |
| `CONSOLE_EDGE_PACKAGE_DIR` | Optional | Where the edge packages this release built are kept. The image sets it; a deployment that leaves it empty hands publishers the settings file and the written procedure, and no package to install. | `/edge-packages` |
| `CONSOLE_SUPPORT_EMAIL` | Optional, **set it** | The address a publisher writes to for help. It is shown to a publisher whose network the console cannot set up for them; that screen is a dead end by design, so an empty value leaves them a sentence and nobody to send it to. It is also written into the README inside every edge package, as where to ask when a check keeps failing; an empty value leaves that line out. | `help@exchange.example` |
| `CONSOLE_ADDR` | Optional | Address the console binds to. Default `:8085`. | `:8085` |
| `CONSOLE_LOG_LEVEL` | Optional | `DEBUG`, `INFO`, `WARN` or `ERROR`. Default `INFO`. | `INFO` |
| `CONSOLE_FETCH_TIMEOUT` | Optional | How long one read of a publisher's own page may take. Default `10s`. | `10s` |
| `CONSOLE_EXCHANGE_TIMEOUT` | Optional | How long one call to the Exchange may take. Default `15s`. | `15s` |
| `CONSOLE_DNS_TIMEOUT` | Optional | How long one name lookup may take while guessing which network serves a site. Default `3s`. | `3s` |

`CONSOLE_EXCHANGE_DOMAIN` and `CONSOLE_EXCHANGE_WBA_URL` are retired, and the
console no longer reads them: the tenant lookup now supplies both values, for
each tenant (§6.4). Remove them from your configuration.

---

## 3. `CONSOLE_SESSION_KEY` — why the boot fails without it

The console could generate a key at startup, and it deliberately does not.

A session here lasts a working day, because setting a site up spans a DNS
change and a CDN deployment. A key generated per process means every restart
signs every publisher out, and, if you run more than one instance, a person is
signed out each time they reach a different one. Both are invisible until a
publisher reports that the console keeps forgetting them.

Generate one and keep it with your other secrets:

```
openssl rand -base64 32
```

Rotating it signs everyone out once. That is the whole cost — nothing else
reads it.

---

## 4. The default rate is not zero

`CONSOLE_DEFAULT_RATE` is what the "charge for each access" arrangement costs.
Left unset it is `0.01`, not `0`.

A zero rate is a different arrangement: it is the free one, which publishers
choose explicitly. A charging arrangement that silently became free would give
content away while the console reported it was selling it — the one wrong
answer that looks like it worked.

---

## 5. What is stored here, and what is not

The console has one table: who has signed in, keyed on the identity the login
provider assigns. It holds the address and name the provider last reported,
and whether the provider says it checked the address.

Everything else — which publisher a person acts for, which sites they
registered, which of those are confirmed — belongs to the Exchange and is read
back from it on every page that needs it. There is nothing here to keep in
step, and a person who signs in from a second device sees the same state.

---

## 6. Several tenants on one console

### 6.1 Which hostnames the console serves

The console selects the tenant of every request from its `Host` header: the
hostname without the port, compared without case. It serves these hostnames
and no others:

- the hostname of `CONSOLE_PUBLIC_ORIGIN`, the current tenant;
- the hostname of `console_origin` in every usable credentials file (§6.2).

A request on any other hostname is answered 404, and the answer names no other
hostname. The console never asks the Exchange about a hostname a request
names, so a request cannot make it call the Exchange.

Two routes answer on any hostname, without a tenant: `/healthz` and the
console's key directory, `/.well-known/http-message-signatures-directory`. The
Exchange reads the directory at `CONSOLE_DIRECTORY_ORIGIN`, which need not be a
tenant's hostname, and it needs the directory to verify the tenant lookup
itself.

### 6.2 The credentials file

Each tenant beyond the current one has one JSON file in
`CONSOLE_TENANT_CREDENTIALS_DIR`, named `<tenant_id>.json`:

```json
{
  "console_origin": "https://console.publisher.example",
  "client_id": "console-publisher",
  "client_secret": "<the client's secret>"
}
```

- `console_origin` is the tenant's console origin: `http` or `https`, a host
  and an optional port, and nothing after it. Its scheme must be the scheme
  of `CONSOLE_PUBLIC_ORIGIN`, because every hostname shares one cookie
  setting: the cookies are `Secure` when `CONSOLE_PUBLIC_ORIGIN` is https.
- `client_id` and `client_secret` are that tenant's client at the login
  provider named by `CONSOLE_OIDC_ISSUER`. The client's redirect address is
  `console_origin` + `/auth/callback`, and its post-logout address is
  `console_origin` + `/signed-out`. Register both at the provider, exactly.

The writer writes a new file under another name and renames it over the old
one, so the console never reads a partial file. The console reads only names
that end in `.json` and do not start with a dot, so the temporary name must not
end in `.json`.

The console reads the directory on every refresh. A new file, or a file whose
content changed, loads its client at that refresh. A file that did not change
is not loaded again. A file that is removed removes its hostname, which then
answers 404.

**An incomplete file** is one where a field is missing, `console_origin` is
not an http or https origin, or its scheme differs from the scheme of
`CONSOLE_PUBLIC_ORIGIN`. The console does not use it, and logs
`console.tenant_file_skipped` with the file name and the reason. A hostname that
the file served before keeps its last good client. A new incomplete file whose
`console_origin` parses makes its hostname known without a client, so the
hostname answers 503 until a complete file loads. In both cases the status entry
(§6.6) names the file and the reason in `last_error`. A file whose
`console_origin` does not parse names no hostname, and is only logged.

**A conflict** is a hostname that two files name, or that a file and
`CONSOLE_PUBLIC_ORIGIN` both name. The hostname keeps what it had: the
configured client, its last good client from a file, or no client. Nothing new
is loaded for it, even when one of the files changes. The console logs
`console.tenant_conflict`, and the status entry lists the file names in
`conflict`. The conflict ends at the first refresh after only one source names
the hostname.

### 6.3 The tenant lookup, and when it runs

For every known hostname, the current one included, the console asks the
Exchange which tenant has that console hostname:
`POST /exchange/v1/console/tenants/lookup` at `CONSOLE_EXCHANGE_URL`, signed like
every other call, with the body `{"console_hostname": "..."}`. The Exchange
answers with the tenant's `exchange_hostname`, `key_directory_url` and
`status` (`pending`, `active` or `suspended`).

- **At boot**, the first refresh starts while the listeners open. It cannot
  run earlier, because the Exchange verifies the lookup by fetching this
  console's key directory. A failure does not stop the boot: the console logs
  it, and a hostname whose lookup has not succeeded answers 503 until a later
  refresh succeeds.
- **After that**, every `CONSOLE_TENANT_REFRESH`. Each refresh reads the
  credentials directory and then refreshes every hostname at the same time.
  Each hostname has a deadline of half the interval, for the lookup and for
  loading a new client together, so a slow hostname never delays another one.
- **A failed lookup** keeps the last answer, and the hostname keeps serving
  with it. The failure is logged as `console.tenant_lookup_failed` and is
  shown in the status entry's `last_error`.
- **A `not_found` answer** means the Exchange has no tenant with this console
  hostname. The hostname then answers 404.

The Exchange records the console hostname of each tenant. For the current
tenant it takes the host of the console key directory address in its own
configuration, one time, when the current tenant is first set up. Keep that
host and the host of `CONSOLE_PUBLIC_ORIGIN` the same, or the current hostname
answers 404.

### 6.4 How a tenant's Exchange addresses are derived

From the lookup's `exchange_hostname` and `CONSOLE_EXCHANGE_URL`:

- **The Exchange address** is the address the console calls for the tenant,
  and the endpoint the generated discovery document names. It is the scheme of
  `CONSOLE_EXCHANGE_URL`, which is always `https`, `://`, and
  `exchange_hostname`. When
  `exchange_hostname` has no port and `CONSOLE_EXCHANGE_URL` has one, that port
  is added. With `CONSOLE_EXCHANGE_URL=https://exchange.example` and
  `exchange_hostname` `exchange.publisher.example`, the address is
  `https://exchange.publisher.example`.
- **The Exchange hostname** is `exchange_hostname` exactly as the lookup
  returned it. The generated discovery document (`fora.json`) and the offer
  preview name it.
- **The connect step's check** expects a deployed package to announce the host
  and port of the Exchange address, the address the package was built with.
- **The Exchange's key directory**, which the generated edge settings name, is
  the lookup's `key_directory_url`, unchanged.

Every call the console makes for a request goes to the request's tenant's
Exchange address. Only the lookup itself goes to `CONSOLE_EXCHANGE_URL`.

### 6.5 Sign-in, cookies and the `Host` header

- The current tenant signs people in with the `CONSOLE_OIDC_*` client. Every
  other tenant signs people in with the client of its credentials file. A
  sign-in that starts on one hostname must end on the same hostname: a
  callback on another hostname is sent back to that hostname's `/login`, and
  its code is never exchanged. The provider's token must name the hostname's
  client as its authorized party.
- The session cookie is set for one hostname only, so a session on one tenant
  is not a session on another.
- The console trusts no origin beyond the request's own `Host` for form posts
  and wizard calls. A post whose `Origin` names another hostname is refused,
  so one tenant's pages cannot post to another tenant. **The proxy in front of
  the console must pass the `Host` header through unchanged**: the console
  selects the tenant from it. A request whose `Host` the proxy rewrote is
  served as another tenant, or answered 404, and a post from the console's own
  pages is refused as coming from another site.
  Caddy's `reverse_proxy` passes it through by default.

### 6.6 The status listener

The status listener (`CONSOLE_STATUS_ADDR`) answers `GET /tenants` with a JSON
list, one entry per known hostname, sorted by hostname. It serves TLS only, with
the certificate `CONSOLE_STATUS_TLS_CERT_FILE` names. The seat setup program
reads it at `CONSOLE_STATUS_URL` and trusts the CA in `CONSOLE_STATUS_CA_FILE`
alone for it.

| Field | What it holds |
|---|---|
| `console_hostname` | The hostname, lower case, without a port. |
| `console_origin` | The console's origin on this hostname. |
| `source` | `configuration` for the current tenant, `file` for a tenant from a credentials file. |
| `file`, `digest` | For a tenant from a file: the file name, and `sha256:` with the hex digest of the file the client was loaded from. Empty otherwise. |
| `client_id` | The login client's id. The secret is never shown. |
| `exchange_hostname` | The lookup's `exchange_hostname`. |
| `status` | The lookup's `status`. |
| `looked_up_at` | When the lookup last succeeded, in RFC 3339. Empty when it never has. |
| `last_error` | Why the last refresh of this hostname failed. Empty when it succeeded. |
| `conflict` | The file names in a conflict (§6.2). Empty when there is none. |

The public listener does not serve this route. The listener names every
tenant's hostname and login client, so keep its port off every network a
publisher can reach.

---

## 7. Worked example

```
CONSOLE_DSN=postgres://fora:PASSWORD@db.internal:5432/console?sslmode=require
CONSOLE_SESSION_KEY=<openssl rand -base64 32>
CONSOLE_SIGNING_KEY_FILE=/run/secrets/console-signing-key.pem
CONSOLE_PUBLIC_ORIGIN=https://console.example

CONSOLE_OIDC_ISSUER=https://login.console.example
CONSOLE_OIDC_CLIENT_ID_FILE=/run/secrets/console-client-id
CONSOLE_OIDC_CLIENT_SECRET_FILE=/run/secrets/console-client-secret
CONSOLE_OIDC_REDIRECT_URL=https://console.example/auth/callback

CONSOLE_EXCHANGE_URL=https://exchange.example
CONSOLE_CONTRIBUTOR_HOST=catalog-contributor.exchange.example
CONSOLE_SUPPORT_EMAIL=help@exchange.example

# Only for a console that serves more than the current tenant:
CONSOLE_TENANT_CREDENTIALS_DIR=/run/console-tenants
```

The Exchange needs two settings of its own for any of this to work — the
address of this console's key directory, and the same contributor hostname.
Both are in the Exchange's own configuration document.
