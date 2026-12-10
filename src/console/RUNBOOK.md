# Publisher console — runbook

What to watch, what the failures look like from the outside, and what to do
about each one.

---

## 1. Overview

The console is stateless apart from one table of accounts. It holds a session
cookie key and a signing key, and it calls the Exchange for everything a
publisher asks about. One process serves several tenants, each on its own
console hostname, and it learns each tenant from the Exchange's tenant lookup
(the configuration document beside this one, §6).

That shape decides what can go wrong. There is no queue to drain, no catalogue
to rebuild and no money in flight. The failures are: the database is gone, the
login provider is gone, the Exchange is gone, or the two services disagree
about a key or a hostname. A hostname the console cannot resolve answers 404 or
503 on its own, and the status listener (§2.4) says why.

---

## 2. Monitoring

### 2.1 Health

```bash
curl -s https://console.example/healthz
# {"status":"ok"}
```

It reports that the process is serving and checks nothing else, deliberately. A
console whose Exchange is unreachable is still one a person can sign in to and
read; a probe that failed on the Exchange's outage would restart a healthy
process and fix nothing.

### 2.2 Logs

Every line is JSON and carries a `request_id` that the Exchange logs under too,
so one publisher action is one thread across both services.

| Message | Level | What it means |
|---|---|---|
| `console.auth_failed` | ERROR | A sign-in could not be completed. The cause is on the line; the person saw a sentence, not the cause. |
| `console.exchange_call_failed` | ERROR | A call to the Exchange did not succeed. Check the status on the line before anything else. |
| `console.bundle_failed` | ERROR | A publisher's files could not be produced. Their registration is unaffected. |
| `console.render_failed` | ERROR | A page failed part-way through writing. The person saw a truncated page. |
| `console.tenant_unknown_host` | INFO | A request arrived on a hostname the console does not serve, and was answered 404. |
| `console.tenant_not_ready` | WARN | A request arrived on a known hostname whose lookup has never succeeded or whose login client is not loaded, and was answered 503. The line carries `last_error`. |
| `console.tenant_lookup_failed` | WARN | The tenant lookup of one hostname failed. The hostname keeps its last answer. |
| `console.tenant_not_found` | WARN | The Exchange has no tenant with this console hostname. The hostname answers 404. |
| `console.tenant_file_skipped` | WARN | A credentials file is incomplete or unreadable, and was not used. The line names the file and the reason. |
| `console.tenant_conflict` | WARN | Two credentials files, or a file and `CONSOLE_PUBLIC_ORIGIN`, name one hostname. Nothing new is loaded for it. |
| `console.tenant_client_failed` | WARN | The login client of a credentials file could not be loaded: the provider's discovery failed. The hostname keeps its last good client. |
| `console.tenant_client_loaded` | INFO | A credentials file's login client was loaded. The line names the file and the client id. |
| `console.tenant_credentials_unreadable` | ERROR | The credentials directory could not be read. Every hostname keeps what it had. |
| `console.read_not_found` | INFO | A dashboard page named a transaction or resource the signed-in person's publisher does not hold, and they saw the not-found page. The line carries who asked, as `oidc_issuer` and `oidc_subject`. Ordinary after a mistyped or shared address; a burst with one subject is someone trying ids. |

### 2.3 Alerts

Worth waking someone for:

- `console.exchange_call_failed` at a sustained rate. No publisher can do
  anything while it lasts.
- Any `console.auth_failed` rate above a trickle. A provider outage, or a
  secret that was rotated on one side only.

- `console.tenant_not_ready` at any sustained rate. Every publisher of that
  tenant is locked out while it lasts.
- `console.tenant_credentials_unreadable`. No credentials file change takes
  effect while it lasts.

Not worth waking someone for: `console.read_not_found`. Those are publishers
following mistyped or shared addresses.

### 2.4 The status listener

The status listener answers on `CONSOLE_STATUS_ADDR` (default `:8086`), over
TLS only. Its port is not published and the proxy does not forward it, so read
it from a machine or container on the console's private network. The console's
image has no shell and no curl. Here `console` is the console's name on that
network, and `ca.pem` is the CA its certificate chains to: on the compose bundle,
`/opt/fora/internal-tls/ca.pem` on the host.

```bash
curl -s --cacert ca.pem https://console:8086/tenants
```

It answers one entry per hostname the console knows:

```json
[
  {
    "console_hostname": "console.publisher.example",
    "console_origin": "https://console.publisher.example",
    "source": "file",
    "file": "8f0c0e2a-4c8e-4b7e-9d43-0b6f4f3e1a11.json",
    "digest": "sha256:<64 hex digits>",
    "client_id": "console-publisher",
    "exchange_hostname": "exchange.publisher.example",
    "status": "active",
    "looked_up_at": "2026-11-03T10:15:30Z",
    "last_error": "",
    "conflict": []
  }
]
```

Read it this way:

- A hostname that is missing from the list is not known: no source names it,
  and it answers 404.
- `looked_up_at` empty means the lookup never succeeded for this hostname, and
  it answers 503.
- `last_error` not empty means the last refresh of this hostname failed. The
  hostname keeps its last answer and its last good client, so it may still
  serve.
- `digest` is the digest of the file the client was loaded from. Compare it
  with `sha256sum` of the file on disk: when they differ, the file on disk has
  not been loaded, and `last_error` says why.
- `conflict` not empty means nothing new is loaded for this hostname until only
  one source names it.
- `status` is the tenant's state on the Exchange. A `pending` or `suspended`
  tenant is served: its publishers read every page, and each save shows the
  Exchange's sentence.

---

## 3. Troubleshooting

### 3.1 Symptom → cause → fix

| Symptom | Cause | Fix |
|---|---|---|
| A console hostname answers 404 | The hostname is not known, or the Exchange has no tenant with it | §3.3 |
| A console hostname answers 503 | Its lookup has never succeeded, or its login client is not loaded | §3.3 |
| Every save on one tenant shows "this Exchange is suspended and accepts no new business", or "this Exchange is not active yet and accepts no new business" | The tenant is `suspended` or `pending` on the Exchange. The console shows the Exchange's sentence and keeps every page readable | Expected while the tenant is in that state. Activate the tenant on the Exchange when it should take new business |
| Every post on one hostname is refused as coming from another site | The proxy rewrites the `Host` header | Pass the `Host` header through unchanged. The console selects the tenant from it and trusts no other origin |
| Every page says the exchange could not be reached | The Exchange is down, or `CONSOLE_EXCHANGE_URL` is wrong | Check the Exchange's own health, then the setting |
| Every registration is refused with a signature error | The Exchange is reading a different key directory than this console publishes | `CONSOLE_DIRECTORY_ORIGIN` (default `CONSOLE_PUBLIC_ORIGIN`) here and the console setting on the Exchange must name the same https origin |
| Publishers are signed out constantly | `CONSOLE_SESSION_KEY` differs between instances, or is regenerated on deploy | One key, from your secret store, the same on every instance |
| Sign-in fails at the provider, before reaching us | The redirect address does not match what is registered | Compare all three spellings; they must be identical |
| A publisher's check never passes | Their file does not match | The page names the reason. Each one is one edit to the file they downloaded |
| A publisher is told they already have 10 domains that are not verified | They hold the most domains one publisher may hold saved and not verified | They finish setting one up, or the operator releases one they do not want (the Exchange's runbook has the procedure) |
| A domain stays "Not verified" | It has no terms yet, its file is not served, its package does not answer yet, or the Exchange failed while verifying it | The domain page says what verifying needs. The publisher presses **Finish setup** on the domain: the wizard reopens on its terms if none were chosen, and on **Connect your site** otherwise. That step checks the file and the package every 15 seconds while it is open, and verifies the domain once both pass |
| Everyone is stuck on "confirm your email" | The provider is not reporting the address as verified | Check the provider's own settings; the console reads what it is told |
| A publisher who already has domains is shown the wizard's **Your business** step | The Exchange lists no publisher for the account they signed in with: they signed in with another account at the provider, or their grant was removed | Do not have them press **Next** on it: it registers a second publisher, with none of their domains. The step has no other way out, so have them sign out instead. Find their grant on the Exchange (its runbook has the queries) and repair the sign-in or the grant first |
| The sign-in page says "FORA Developers", or a developer's account signs in here | `CONSOLE_OIDC_ISSUER` names the developers' Zitadel instance | Point it at the publishers' instance and restart. Publishers' accounts live there, not in the developers' instance |
| The console exits at boot: its client id or secret file is missing | The publishers' instance has not been provisioned on this machine | Run `deploy/terraform/scripts/bootstrap-identity.sh` on a stack with the `console_login_url` output; it creates the instance and writes the two files |
| Every publisher was signed out at once, and signing in works | The console now trusts another issuer, and ends every session sealed under the old one | Expected once after the issuer changes. If it keeps happening, two consoles are running with different `CONSOLE_OIDC_ISSUER` values |

### 3.2 Diagnostics

Which tenant state the console is in: read the status listener (§2.4).


Which state the console is in:

```bash
# Is it serving at all?
curl -s -o /dev/null -w '%{http_code}\n' https://console.example/healthz

# Does the Exchange accept this console's signature? Sign in and open any page;
# a 502 with "could not reach the exchange" is a network problem, and the
# wizard's business step shown to a publisher who has domains is an identity
# problem (see the table above).
```

The accounts table answers who has signed in. `oidc_issuer` says through which
login provider: after a deployment moves its publishers to their own Zitadel instance,
rows with the old issuer are accounts nobody can sign in to again
(`deploy/terraform/scripts/drop-issuer-publishers.sh` removes them with the
publishers that only they could act for).

```sql
SELECT oidc_issuer, oidc_subject, email, email_verified, last_login_at
  FROM console.accounts ORDER BY last_login_at DESC LIMIT 20;
```

It answers nothing about what those people registered. That is the Exchange's,
by design, and its own runbook has the queries.

---

### 3.3 A hostname answers 404 or 503

Read the status listener first (§2.4).

**404: the hostname is not known, or no tenant has it.**

| What the status listener shows | Cause | Repair |
|---|---|---|
| No entry for the hostname | No credentials file names it: the file is missing, its `console_origin` names another hostname, or its `console_origin` does not parse (`console.tenant_file_skipped` names the file and the reason) | Write a complete file for the tenant, by writing it under another name and renaming it over. It takes effect at the next refresh |
| No entry, and the file is in place | The console cannot read the directory (`console.tenant_credentials_unreadable`), or the directory is not the one `CONSOLE_TENANT_CREDENTIALS_DIR` names | Fix the mount or the setting. The directory must be readable by the console's user |
| An entry whose `last_error` says no tenant has this console hostname | The Exchange has no tenant with this console hostname | Set the tenant's console hostname on the Exchange to this hostname. For the current tenant, the Exchange takes it from the host of its console key directory address, which must be the host of `CONSOLE_PUBLIC_ORIGIN` |

**503: the hostname is known, but cannot serve yet.**

| What the status listener shows | Cause | Repair |
|---|---|---|
| `looked_up_at` empty, `last_error` contains `lookup:` | The tenant lookup has never succeeded: the Exchange is unreachable from the console, or it refuses the console's signature | Check `CONSOLE_EXCHANGE_URL` and the Exchange's own health, then the signature row in §3.1. The hostname is served from the first refresh that succeeds |
| `client_id` empty, `last_error` contains `login client:` | The provider's discovery failed for the file's client | Check that the provider at `CONSOLE_OIDC_ISSUER` is reachable from the console. The next refresh tries again |
| `client_id` empty, `last_error` contains `file ` | The hostname's only file is incomplete: a field is missing, or its scheme differs from `CONSOLE_PUBLIC_ORIGIN`'s | Write a complete file with the same scheme as the console's public origin. The next refresh loads it |
| `client_id` empty and `conflict` not empty | The hostname was new and is named by two sources, so no client was ever loaded | Remove the extra file, or the file that names the current hostname. The next refresh loads the remaining one |

A client id or secret that the provider does not accept is not found by a
refresh. It fails at sign-in, as `console.auth_failed`. Correct the file; a
changed file is loaded at the next refresh.

## 4. Routine operations

### 4.1 Rotating the session key

Signs everyone out once, and nothing else. Set the new value and restart.

### 4.2 Rotating the signing key

The Exchange resolves this console's key from the directory the console
publishes, so the order matters:

1. Publish both keys in the directory, old and new.
2. Restart the console with the new private key.
3. Once no signature from the old one can still be in flight — the console
   signs for two minutes at a time — remove the old key from the directory.

Doing step 3 first refuses every in-flight call.

### 4.3 Adding or changing a tenant's login client

Write the tenant's credentials file under another name, then rename it over
`<tenant_id>.json`, in `CONSOLE_TENANT_CREDENTIALS_DIR`. The next refresh, at
most `CONSOLE_TENANT_REFRESH` later, loads it, and the status listener then
shows the new `digest` and `client_id`. Sessions are not ended: a person who
signed in before keeps their session. Removing the file removes the hostname,
which then answers 404.

### 4.4 Removing an account

Deleting the row here signs that person out and removes nothing else. Their
grants live in the Exchange, so they can sign in again and be exactly where
they were. To actually remove someone's access, remove their grant at the
Exchange. That does not stop them signing in: their next sign-in opens the
add-a-domain wizard on its business step, where **Next** registers a new
publisher, with none of the old one's domains.

### 4.5 A publisher who cannot finish

The common ones, in the order they occur:

- **Their domain stays not verified.** It is saved, and nothing on it is sold
  until it is verified. The wizard saves the domain on its domain step and the
  terms on the step after it, so a publisher who pressed **Finish later**, or
  closed the tab, ends up here too, with everything they entered kept. **Finish
  setup**, on the domain list and the domain's page, reopens the wizard on the
  terms if none were chosen, and on **Connect your site** otherwise. That step
  names what is wrong with the file: almost always it is published at the
  wrong path, or edited. It also says what the site answered when asked as an
  AI agent.
- **They have no domain at all.** Leaving the wizard before the domain step's
  **Next** saves nothing about the domain. It is an ordinary state: the console
  opens with nothing in it, and My domains has the button that adds the first
  domain. A publisher who closed the tab before naming the business is taken
  back to the wizard's business step from the home page, My domains and every
  dashboard section.
- **Their site is behind a network we do not support.** There is nothing to
  configure; this is a conversation.
- **They saved a hostname they do not control.** They cannot verify it, ever,
  and it holds the name. Releasing it is an operator action — the Exchange's
  runbook has the procedure.
