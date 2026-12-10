# FORA Edge Worker — Deployment Instructions

This document tells you, the DevOps engineer deploying the Worker, everything you
need to put it on a publisher's Cloudflare zone. You do not need to read the
source code. Words that may be new are explained the first time they appear.
Follow the steps in order.

Every setting mentioned here is described in full in
[`CONFIGURATION.md`](CONFIGURATION.md). Once the Worker is running, day-to-day
operation is in [`RUNBOOK.md`](RUNBOOK.md).

---

## 1. What this Worker is, and where it sits

This Worker is a small program that runs on Cloudflare's network, in front of a
publisher's article pages. (A "Worker" is code Cloudflare runs at its edge, close
to the visitor, before the request reaches the real website.) It looks at every
request for an article and decides what to do:

- A normal human with a browser passes straight through to the real website.
- A search engine crawler (for example Googlebot) passes through for free.
- An AI bot with no payment gets a `403` response (HTTP "forbidden") plus
  instructions on how to buy access.
- A paid AI agent sends a "signed URL" (a web address with a cryptographic
  signature attached). The Worker checks the signature and, if it is valid,
  serves the article.

The important idea: the article web address is the **same for everyone**. There
is no separate paid link. This one Worker is the only gate that decides each
request.

```
visitor / crawler / AI bot / paying agent ──► Cloudflare zone ──► Worker ──► Origin
```

The publisher owns the zone, the Worker and the origin. The Exchange — a separate
service, run by the Exchange operator — owns pricing, the signing keys and
settlement. The Worker never holds a private key and never talks to the Exchange
except to fetch its **public** keys.

---

## 2. What you need before you start

| What | Where it goes | How to check you have it |
|---|---|---|
| A Cloudflare account | — | `wrangler whoami` names your account |
| The publisher's zone, active in that account | Worker routes (§6) | The zone appears as **Active** on the account's Websites page |
| An API token with the scopes below | `CLOUDFLARE_API_TOKEN` in your shell | `wrangler whoami` succeeds with the token exported |
| Node.js 20 or newer, and npm | — | `node --version` |
| The address of the Exchange, and its key directory | `EXCHANGE_URL`, `EXCHANGE_WBA_URL` | `curl -s https://exchange.example.com/.well-known/http-message-signatures-directory` returns JSON with a `keys` array |
| The publisher's discovery document | The publisher's own origin, at `/.well-known/fora.json` — not a Worker setting | `curl -s https://<origin>/.well-known/fora.json` returns the `fora.json` the Exchange operator handed over, payee id included — [`CONFIGURATION.md`](CONFIGURATION.md) §3.5 |
| The origin arrangement | `SAME_ZONE_ORIGIN` or `ORIGIN_URL` | [`CONFIGURATION.md`](CONFIGURATION.md) §3.1 |

**The API token needs exactly three permissions:**

| Permission | Level | What it is for |
|---|---|---|
| Workers Scripts:Edit | Account | Uploading the Worker script |
| Workers Routes:Edit | Zone | Attaching the Worker to the article addresses |
| DNS:Edit | Zone | Confirming and fixing the proxied DNS records (§6) |

Check the token before you go further:

```bash
export CLOUDFLARE_API_TOKEN=<the token>
npx wrangler whoami
# Expect: "You are logged in with an API Token", your account name and ID,
#         and a table of token permissions.
```

**There are no secrets to set up.** Every value the Worker reads is public
configuration, so no secret store and no `wrangler secret` are involved — see
[`CONFIGURATION.md`](CONFIGURATION.md) §1.

---

## 3. Build the bundle

"Bundling" means packing all the source files into one file the runtime can load.
`wrangler deploy` (§5) does this for you, so this step is only needed if you want
to inspect the built file first, or if your pipeline uploads the script directly
rather than calling `wrangler`.

```bash
cd src/edge
npm ci
# Expect: "added N packages" and no error.

npm run build:worker
# Expect: an esbuild summary ending with
#   dist/worker.mjs   <size>
#   built dist/worker.mjs from src/entries/cloudflare.ts (workerd)
```

The single output file is `dist/worker.mjs`. The entry point it is built from is
`src/entries/cloudflare.ts`.

---

## 4. Configure

Every variable, its default, and what happens when it is missing is in
[`CONFIGURATION.md`](CONFIGURATION.md). It is not repeated here.

Fill in the environment block in `wrangler.toml` — `[env.staging]` for staging,
and a matching `[env.production]` block for production. The two items that most
often go wrong, both covered in that document:

1. Exactly one origin mode must be set, or the Worker fails with an error on every request
   (§3.1 there).
2. The publisher's discovery document is a file on its origin, not a variable
   here: the Worker passes `/.well-known/fora.json` and `/rsl.txt` through to the
   origin (§3.4 there). A deployment upgrading from a release that answered them
   itself puts both files on the origin first (§2 there).

Keep `wrangler.toml` as the single authoritative configuration. Variables edited
in the Cloudflare dashboard are overwritten by the next `wrangler deploy`.

---

## 5. Deploy

```bash
cd src/edge
npx wrangler deploy --env staging
# Expect, in order:
#   Total Upload: <size> KiB / gzip: <size> KiB
#   Uploaded fora-edge-staging (N sec)
#   Deployed fora-edge-staging triggers (N sec)
#     staging.publisher.example/*
#   Current Version ID: <uuid>
```

The listed triggers are the routes from the environment block. If the list is
empty, or a route you expected is missing, stop and fix the block before going
on — the Worker is uploaded but nothing is sending traffic to it.

Replace `staging` with `production` for the production environment. Deploy each
environment separately; they are independent Workers with independent variables.

---

## 6. Zone-side settings the deploy command does not cover

`wrangler deploy` uploads the script, its variables and its routes. Four things
live on the zone and must be right independently.

### 6.1 Routes must cover every path the Worker owns

A "route" tells Cloudflare which addresses this Worker handles.

- The routes must cover **all** article paths on the publisher's site.
- The routes must **also** cover `/.well-known/http-message-signatures-directory`
  when the publisher publishes its own signing keys (`WBA_KEYS_JSON`): the Worker
  serves that directory itself.
- The discovery document and the RSL file need no route of their own. They are
  the publisher's files on its origin; on a covered path the Worker passes them
  through to it, and on an uncovered one the origin answers them directly. Either
  way a bot sent to read `/.well-known/fora.json` gets the publisher's file.

A single wildcard such as `staging.publisher.example/*` satisfies all of this,
and it is what the console's package uses. Scenario 2 in §7.2 requires it. The
attached routes are printed by the deploy command (§5); confirm the discovery
document is reachable through them,
for an AI agent too:

```bash
curl -s -o /dev/null -w '%{http_code}\n' -A "GPTBot/1.0" \
  https://staging.publisher.example/.well-known/fora.json
# Expect: 200, the publisher's own file. A 404 means the origin has no file at
#         that address.
```

For what that document should contain, see the filled-in copies in
[`../../deploy/publisher-wellknown/`](../../deploy/publisher-wellknown/).

### 6.2 DNS records must be proxied

For every hostname the Worker serves, the zone's DNS record must be **proxied** —
the orange cloud icon in the dashboard, `proxied = true` in an API call. The
Worker runs on proxied traffic only. A record set to "DNS only" (grey cloud) means
the Worker never runs and the gate is bypassed entirely, with no error anywhere.

```bash
curl -sI https://staging.publisher.example/ | grep -i '^server:'
# Expect: server: cloudflare
# Anything else means the record is not proxied.
```

### 6.3 `workers_dev` must be off

By default Cloudflare gives every Worker a free hostname like
`fora-edge.<account>.workers.dev`. If it is left on, anyone can reach the Worker
through that hostname, bypassing the zone — which also breaks same-zone origin forwarding,
because there is no zone to forward within. `workers_dev = false` is already set
in the checked-in environment block; confirm it is still set after any edits.

```bash
curl -s -o /dev/null -w '%{http_code}\n' https://fora-edge-staging.<account>.workers.dev/
# Expect: curl fails to resolve the host — the hostname is not published.
#         Any HTTP response at all means workers_dev is still on.
```

### 6.4 Observability must be on

"Observability" here means Cloudflare keeps the structured records the Worker
writes — Workers Logs. `head_sampling_rate = 1` means keep 100% of them (`0.1`
would keep one in ten). [`RUNBOOK.md`](RUNBOOK.md) depends on reading these
records; without them you cannot see what the Worker is doing.

The `[observability]` block at the top of `wrangler.toml` applies this on every
`wrangler deploy`. If you deploy by another route, enable it on the Worker in the
Cloudflare dashboard — see §9.

---

## 7. Zone security settings and the Worker

Cloudflare's own security features run **before** the Worker: WAF custom rules,
managed rules, Bot Fight Mode, Super Bot Fight Mode, the AI crawler and agent
policies (once called "Block AI bots") and AI Crawl Control. A caller that one of
them blocks or challenges never reaches the Worker. Three kinds of request have
to reach it:

- **Signed requests.** A paying agent fetches an article with a signed address:
  the article address with `agent_id`, `exp`, `kid` and `sig` added. The Worker
  verifies every request that carries `sig`, on every path its route covers,
  except the few addresses it answers itself or passes straight to the origin,
  such as the discovery documents. It refuses a request whose signature does not
  check out with a `403` and a JSON body. So letting these requests through the
  zone's bot protection does not weaken access control: a request with a forged
  `sig` is refused by the Worker instead of by the zone.
- **The two discovery documents**, `/.well-known/fora.json` and `/rsl.txt`. AI
  agents and the Exchange read them, so automated clients have to reach them.
- **AI bots without a licence**, in the setup we recommend. The Worker refuses
  them with a `403` and the headers that say where to buy access
  (`x-content-rules`, `x-fora-exchange`). A bot the zone blocks first never
  learns that.

Two more readers are automated and come from data-centre addresses:

- The Exchange reads the publisher's **sitemap** to list its pages in the
  catalogue, as `FORA-Catalog-Importer/1.0 (+https://fora-protocol.org)`. If bot
  protection refuses it there, the catalogue stays empty.
- The **publisher console** checks the package by asking as an AI agent without
  a licence, as `GPTBot/1.0 (+https://openai.com/gptbot)`. While the zone refuses
  that agent, the console cannot verify the domain. The console does not check a
  verified domain again.

Choose one of the setups below. In their rules and commands, replace `<host>`
with the site's hostname and `your-article-path` with a page under the paths the
Worker licenses. The protocol describes the same setups at
<https://fora-protocol.org/components/edge-function/bot-detection/>.

### 7.1 Scenario 1 — the Worker decides for everyone (recommended)

**When to choose it:** whenever the zone can leave AI bots alone on the licensed
paths. Every AI bot then gets the Worker's answer, so it learns where to buy
access.

**The rule:** nothing in the zone blocks or challenges AI bots on the licensed
paths, the two discovery documents or the sitemap.

- On the Free plan, switch **Bot Fight Mode** off for the zone. It cannot be
  limited to some paths or skipped by any rule, because it does not run on
  Cloudflare's rules engine.
- On a plan with **Super Bot Fight Mode** (Pro, Business, and Enterprise without
  Bot Management), you can keep it for the rest of the site. Add a WAF custom rule
  with the action **Skip**, tick only **All Super Bot Fight Mode rules**, and give
  it an expression that names this hostname and its licensed paths, or only
  `http.host eq "<host>"` when the whole site is licensed.
- Do not let the AI crawler and agent policies or AI Crawl Control block AI
  crawlers on this hostname.

**What each request gets:**

- an AI bot without a licence, on a licensed path: the Worker's `403`, with
  `x-content-rules`, `x-fora-exchange` and a JSON body;
- a signed request: the article when the signature checks out, otherwise a `403`
  with a JSON body that names the reason;
- the discovery documents: the publisher's own files from the origin;
- people and search crawlers: the origin's pages, as before.

**Checks:** §8, Checks A to D.

### 7.2 Scenario 2 — Super Bot Fight Mode stays on, signed requests skip it

**When to choose it:** the zone has to keep Super Bot Fight Mode blocking
automated traffic on the licensed paths too. It needs a plan with Super Bot Fight
Mode: the Free plan's Bot Fight Mode cannot be skipped by any rule.

**Order:** if the publisher onboards in the console, finish Connect your site
first, with AI bots let through as in 7.1. Once the domain is verified, turn the
protection back on and add the rule.

**The rule:** a WAF custom rule with this expression, the action **Skip**, and
only **All Super Bot Fight Mode rules** ticked. Place it above every custom rule
that blocks or challenges: the first such rule that matches ends the evaluation,
and the skip would never be reached. Leave the managed rules as they are.

```
http.host eq "<host>" and (any(http.request.uri.args.names[*] eq "sig") or http.request.uri.path in {"/.well-known/fora.json" "/rsl.txt"})
```

- The rule names the hostname. Another hostname in the same zone has no Worker,
  so a `sig` there would reach the origin with nobody checking it.
- It names no path, so it needs the Worker on every path of the hostname: the
  route `<host>/*`, which is what the console's package uses. The paths the
  Worker licenses are set by `LICENSED_PATHS_JSON`
  ([CONFIGURATION.md](CONFIGURATION.md) §2), not by the route. If the routes
  cover only some paths, widen them to `<host>/*` before you add the rule, or a
  `sig` on a path no route covers skips Super Bot Fight Mode and reaches the
  origin unchecked. Every request on the hostname then runs the Worker, which
  passes an unsigned request outside the licensed paths on to the origin.
- It matches `sig` exactly and in lower case, the way the Worker reads it. A match
  that ignored case would let `?SIG=x` past the bot check, and the Worker treats
  that address as unsigned, so a scraper with a browser's name would be served
  the page.
- If Super Bot Fight Mode refuses automated clients at the sitemap, add the
  sitemap's path to the list in braces, or the Exchange cannot list the pages.
- The skip also takes these requests past the AI crawler and agent access
  policies, so they need no rule of their own.
- Cloudflare logs every match of a skip rule in Security Events by default. Turn
  the rule's logging off if that is too much.

If **AI Crawl Control** blocks crawlers on the zone, it does so with a custom rule
of its own, which the skip rule does not cover. Put that rule's expression in
parentheses and add this after it:

```
and not (http.host eq "<host>" and (any(http.request.uri.args.names[*] eq "sig") or http.request.uri.path in {"/.well-known/fora.json" "/rsl.txt"}))
```

It is the skip rule's expression with `and not` in front. So the crawler block
lets the same requests through on this hostname, signed requests and the two
discovery documents, and keeps blocking everywhere else. A path added to the skip
rule's list, such as the sitemap, goes into this list too. Cloudflare keeps the
edit when the crawler settings change later.

**What each request gets:**

- an AI bot without a licence, on a licensed path: Cloudflare's answer, an HTML
  block or challenge page, or a short JSON message from AI Crawl Control, without
  `x-content-rules` or `x-fora-exchange`. It does not learn where to buy access. Agents that already know the discovery document,
  such as agents that use FORA through MCP, are not affected.
- a signed request: the Worker's answer, as in 7.1.
- anyone who adds `sig` to an address: they pass Super Bot Fight Mode, and the
  Worker answers `403` with a JSON body. Nothing is served, but Super Bot Fight
  Mode no longer filters those requests.
- the discovery documents: the publisher's own files from the origin.

**Checks:**

```bash
curl -s -i -A "GPTBot/1.0" \
  "https://<host>/your-article-path?sig=check"
# Expect: HTTP/2 403
#         content-type: application/json
#         {"error":"Invalid signature","reason":"missing_exp"}
#         That is the Worker. Any other answer means Cloudflare answered, and
#         the rule does not match this address: an HTML page, or
#         {"message":"Please contact the site owner for access."} from AI Crawl
#         Control.

curl -s -D - -o /dev/null -A "GPTBot/1.0" https://<host>/your-article-path
# Expect: 403 from Cloudflare and no x-content-rules: content-type text/html,
#         or application/json from AI Crawl Control.
```

Then run §8 Check C for the discovery document. Tell the Worker's answers from
Cloudflare's by `content-type`, the body and the discovery headers: `server:
cloudflare` and `cf-ray` appear on the Worker's answers too.

### 7.3 Scenario 3 — CloudFront with AWS WAF Bot Control

The console's AWS package is a Lambda@Edge function built from the same edge code
as this Worker. It verifies every request that carries `sig` the same way, and it
runs only on the cache behaviours it is associated with.

**When to choose it:** the distribution's web ACL has to keep the Bot Control
managed rule group (`AWSManagedRulesBotControlRuleSet`) on the licensed paths. The
recommended setup is the CloudFront form of 7.1: keep Bot Control off the
licensed paths, because its AI category blocks AI bots even when they are
verified.

**Order:** the same as 7.2. Verify the domain first, then add the statement.

**The rule:** in the web ACL, edit the rule that runs Bot Control. In the rule's
JSON, put this statement inside its `ManagedRuleGroupStatement` as the
`ScopeDownStatement`. AWS WAF runs before the Lambda@Edge function, and Bot
Control then inspects only the requests the statement leaves in.

```json
{
  "NotStatement": {
    "Statement": {
      "OrStatement": {
        "Statements": [
          {
            "AndStatement": {
              "Statements": [
                {
                  "ByteMatchStatement": {
                    "FieldToMatch": { "SingleHeader": { "Name": "host" } },
                    "PositionalConstraint": "EXACTLY",
                    "SearchString": "<host>",
                    "TextTransformations": [{ "Priority": 0, "Type": "NONE" }]
                  }
                },
                {
                  "OrStatement": {
                    "Statements": [
                      {
                        "ByteMatchStatement": {
                          "FieldToMatch": { "QueryString": {} },
                          "PositionalConstraint": "STARTS_WITH",
                          "SearchString": "sig=",
                          "TextTransformations": [
                            { "Priority": 0, "Type": "NONE" }
                          ]
                        }
                      },
                      {
                        "ByteMatchStatement": {
                          "FieldToMatch": { "QueryString": {} },
                          "PositionalConstraint": "CONTAINS",
                          "SearchString": "&sig=",
                          "TextTransformations": [
                            { "Priority": 0, "Type": "NONE" }
                          ]
                        }
                      }
                    ]
                  }
                },
                {
                  "ByteMatchStatement": {
                    "FieldToMatch": { "UriPath": {} },
                    "PositionalConstraint": "STARTS_WITH",
                    "SearchString": "/your-licensed-path/",
                    "TextTransformations": [
                      { "Priority": 0, "Type": "NORMALIZE_PATH" }
                    ]
                  }
                }
              ]
            }
          },
          {
            "ByteMatchStatement": {
              "FieldToMatch": { "UriPath": {} },
              "PositionalConstraint": "EXACTLY",
              "SearchString": "/.well-known/fora.json",
              "TextTransformations": [
                { "Priority": 0, "Type": "NORMALIZE_PATH" }
              ]
            }
          },
          {
            "ByteMatchStatement": {
              "FieldToMatch": { "UriPath": {} },
              "PositionalConstraint": "EXACTLY",
              "SearchString": "/rsl.txt",
              "TextTransformations": [
                { "Priority": 0, "Type": "NORMALIZE_PATH" }
              ]
            }
          }
        ]
      }
    }
  }
}
```

- Replace `/your-licensed-path/` with the start of the path pattern of the cache
  behaviour the function is associated with, such as `/articles/` for
  `/articles/*`. For several cache behaviours, put one such statement per path in
  an `OrStatement`. A request with `sig` on a path the function does not run on
  would otherwise skip Bot Control and reach the origin with nobody checking it.
- The statement matches `sig` in the query string case-sensitively. Do not use a
  `SingleQueryArgument` match: AWS WAF compares that name without regard to case,
  and the function reads `?SIG=x` as unsigned.
- The path statements remove dot segments and repeated slashes before they
  compare (`NORMALIZE_PATH`), as CloudFront also does before it picks a cache
  behaviour. Without that, `/articles/../account/login?sig=x` would match the
  licensed prefix and skip Bot Control, while CloudFront sends it to the default
  behaviour, where the function does not run. Do not add a decoding
  transformation such as `URL_DECODE`: a path the statement decodes and
  CloudFront does not would skip Bot Control and be routed past the function.
- If Bot Control refuses automated clients at the sitemap, add an `EXACTLY`
  statement for the sitemap's path beside the two for the discovery documents.

**What each request gets:**

- an AI bot without a licence, on a licensed path: AWS WAF's `403`, CloudFront's
  "Request blocked" page, without the discovery headers;
- a signed request: the function's answer, as in 7.1;
- anyone who adds `sig` to an address on a licensed path: they skip Bot Control,
  and the function answers `403` with a JSON body. Each such request is a function
  call the publisher pays for;
- the discovery documents: the publisher's own files from the origin.

Bot Control has a monthly fee per web ACL and a fee per inspected request after a
free allowance. The scope-down statement itself costs nothing, and it lowers what
Bot Control inspects.

**Checks:** the same `curl` as in 7.2, where CloudFront's HTML page means the
statement does not match this address, and the unsigned read, which should get
CloudFront's `403` page.

### 7.4 Search crawlers and caching

Check that search crawlers are not caught by WAF managed rules. After go-live,
look at Security Events for blocked Googlebot or Bingbot traffic and add an
exception if needed. Otherwise the publisher loses indexing even though the
Worker would have allowed it.

Caching needs no special setup: routed requests always run the Worker first (the
zone cache cannot answer an article request without it), and the Worker's own
fetch to the origin simply follows whatever cache rules the zone already has.

---

## 8. Verify the deployment

Six checks. Replace `<host>` with the real article hostname and
`/some-article-path` with a real article.

**Check A — humans pass through.**

```bash
curl -s -o /dev/null -w '%{http_code}\n' \
  -A "Mozilla/5.0 (Windows NT 10.0; Win64; x64)" \
  https://<host>/some-article-path
# Expect: 200
```

**Check B — the bot gate works.**

```bash
curl -s -D - -o /dev/null -A "GPTBot/1.0" https://<host>/some-article-path
# Expect: HTTP/2 403
#         x-content-rules: https://<host>/.well-known/fora.json
#         x-fora-exchange: https://exchange.example
```

**Check C — discovery works.**

```bash
curl -s -A "GPTBot/1.0" https://<host>/.well-known/fora.json
```

The answer is the publisher's own file, passed through from the origin for every
client, an AI agent included. What a correct answer contains, and what a missing
or wrong `ext.resource_owner_id` costs, is in
[`../../deploy/publisher-wellknown/`](../../deploy/publisher-wellknown/) beside a
reference copy of the document. See also [`CONFIGURATION.md`](CONFIGURATION.md)
§3.5.

**Check D — the key directory answers correctly.**

```bash
curl -s -D - https://<host>/.well-known/http-message-signatures-directory
```

Both `200` and `404` are correct answers here, depending on whether this publisher
issues its own signing keys, and neither the status nor the content type proves
the Worker rather than the origin produced the response. Which answer to expect,
and what to compare inside the body, is in the same folder. If the body does not
match what you configured, re-check the routes in §6.1.

**Check E — signed URLs work.** Take a signed address produced by the Exchange
and request it. This needs the Exchange side done first: the publisher's site
must be registered on the Exchange with `signing_scheme = 'ED25519'` on its
`fora.publisher_domains` row.

```bash
curl -s -o /dev/null -w '%{http_code}\n' \
  "https://<host>/some-article-path?exp=…&sig=…&kid=…"
# Expect: 200
```

A `403` here with a valid, unexpired address usually means the Exchange's key
directory and the Worker disagree — [`RUNBOOK.md`](RUNBOOK.md) §3.1.

**Check F — observability is retaining records.** Open Workers Logs for this
Worker in the Cloudflare dashboard and re-run Check B. Confirm a record named
`edge.deny.bot` appears. If the log stays empty, §6.4 is not in effect and the
runbook's diagnostics will not work.

---

## 9. If a platform team applies this with Terraform

A ready-made module is available at
[`../../deploy/terraform/modules/cloudflare-edge/`](../../deploy/terraform/modules/cloudflare-edge/),
wrapped by the stack in
[`../../deploy/terraform/stacks/edge/`](../../deploy/terraform/stacks/edge/); the
step-by-step version of this page for that route is
[`../../deploy/terraform/docs/deploy-edge-standalone.md`](../../deploy/terraform/docs/deploy-edge-standalone.md).
`wrangler deploy` remains supported and is what §5 describes. A platform team
building its own configuration instead creates the same resources:

| Resource | Setting |
|---|---|
| Worker script | The pre-built `dist/worker.mjs` from §3 |
| Worker vars | The variables from [`CONFIGURATION.md`](CONFIGURATION.md) §2, as plain vars — there are no secrets |
| Worker routes | Article paths, and the key directory when the publisher publishes keys — the whole hostname covers both (§6.1) |
| DNS records | `proxied = true` for every served hostname (§6.2) |
| `workers_dev` | `false` (§6.3) |
| Compatibility | `compatibility_date = "2026-07-01"`, `compatibility_flags = ["nodejs_compat"]` |
| Bindings | none |

**Observability is a manual step under Terraform.** The Cloudflare Terraform
provider does not support the Workers Logs setting, so do not expect an
`observability` block in the Worker resource to take effect. Enable it on the
Worker in the Cloudflare dashboard with `head_sampling_rate = 1`, and verify with
Check F in §8 after every apply.

---

## 10. Where to go next

This document ends once the Worker is deployed and verified. Everything you do to
it afterwards lives in [`RUNBOOK.md`](RUNBOOK.md):

| Task | Where |
|---|---|
| What to alert on, and what to ignore | `RUNBOOK.md` §2.3 |
| A sudden wave of `403` responses — how to tell normal traffic from a real problem | `RUNBOOK.md` §3.1 |
| Reading the decision for one request | `RUNBOOK.md` §3.2 |
| Deploying a code change, or only changing variables | `RUNBOOK.md` §4.1 |
| Updating the bot pattern lists | `RUNBOOK.md` §4.1 |
| Onboarding another publisher | `RUNBOOK.md` §4.2 |
| What to do when the Exchange rotates its keys | `RUNBOOK.md` §4.2 |
| Rolling back, and the emergency shutdown options | `RUNBOOK.md` §4.3 |
| Why there is nothing to back up | `RUNBOOK.md` §5 |
| Known limitations | `RUNBOOK.md` §6 |
