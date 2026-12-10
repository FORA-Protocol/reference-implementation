# ── AWS ──────────────────────────────────────────────────────────────────────

variable "aws_region" {
  description = "AWS region for the staging VM."
  type        = string
  default     = "us-east-1"
  nullable    = false
}

variable "aws_profile" {
  description = "AWS CLI profile to authenticate with. Leave unset (null) to use the default AWS credential chain (AWS_PROFILE env var, default profile, or env keys)."
  type        = string
  default     = null
}

variable "name_prefix" {
  description = "Prefix for AWS resource names."
  type        = string
  default     = "fora-staging"
  nullable    = false
}

variable "instance_type" {
  description = "EC2 instance type (amd64 only)."
  type        = string
  default     = "t3.large"
  nullable    = false
}

variable "ssh_operators" {
  description = "Operators allowed to SSH in, keyed by name. Each key is installed with an OpenSSH from= restriction limiting it to that operator's own addresses; the security group opens the union. WARNING: editing this map replaces the VM and destroys its data."
  type = map(object({
    public_key   = string
    source_cidrs = set(string)
  }))
  nullable = false
}

# ── Cloudflare ───────────────────────────────────────────────────────────────

variable "cloudflare_api_token" {
  description = "Cloudflare API token: DNS:Edit + Workers Routes:Edit on the zone, Workers Scripts:Edit on the account. Keep it in gitignored secrets.auto.tfvars or TF_VAR_cloudflare_api_token."
  type        = string
  sensitive   = true
  nullable    = false
}

variable "cloudflare_account_id" {
  description = "Cloudflare account id."
  type        = string
  nullable    = false
}

variable "cloudflare_zone_id" {
  description = "Cloudflare zone id of `domain`."
  type        = string
  nullable    = false
}

variable "domain" {
  description = "Zone apex the staging hostnames live under, e.g. staging-zone.example. All hostnames are <subdomain>.<domain>."
  type        = string
  nullable    = false
}

# ── Hostnames (labels under `domain`) ────────────────────────────────────────

variable "exchange_subdomain" {
  description = "Label for the Exchange hostname."
  type        = string
  default     = "exchange"
  nullable    = false
}

variable "broker_subdomain" {
  description = "Label for the Broker hostname."
  type        = string
  default     = "broker"
  nullable    = false
}

variable "identity_subdomain" {
  description = "Label for the Identity Service hostname — the OAuth issuer developers sign up against, and the MCP endpoint agents connect to unless mcp_subdomain gives that endpoint its own label. Agent Web Bot Auth directories are published one label below it, at <agent-slug>.<identity_subdomain>.<domain>, which is why the stack also creates a wildcard record for it."
  type        = string
  default     = "mcp"
  nullable    = false
}

variable "mcp_subdomain" {
  description = "Optional label for the MCP endpoint when it should answer under a name of its own. Set, the token audience follows <mcp_subdomain>.<domain> while the issuer and the agent-directory wildcard stay on identity_subdomain. Null keeps the MCP endpoint on the Identity hostname. Changing it on a running stack replaces the VM (the compose file is in its user data) and invalidates every issued bearer."
  type        = string
  default     = null
}

variable "zitadel_subdomain" {
  description = "Label for the bundled Zitadel hostname, the upstream OIDC provider developer sign-in redirects to."
  type        = string
  default     = "login"
  nullable    = false
}

variable "origin_subdomain" {
  description = "Label for the demo publisher origin hostname (the edge worker's ORIGIN_URL target)."
  type        = string
  default     = "origin"
  nullable    = false
}

variable "publisher_subdomain" {
  description = "Label for the demo publisher hostname the edge worker fronts (the domain agents fetch signed URLs from)."
  type        = string
  default     = "demo"
  nullable    = false
}

# ── Container images ─────────────────────────────────────────────────────────

variable "image_registry" {
  description = "Container registry host. GitLab Container Registry by default; GHCR/Docker Hub/ECR work through the same three variables."
  type        = string
  default     = "registry.gitlab.com"
  nullable    = false
}

variable "image_prefix" {
  description = "Path under the registry the images live at, e.g. \"<group>/<project>\". Must be lowercase (Docker repository paths reject uppercase; GitLab publishes under the lowercased project path). Images are <registry>/<prefix>/{exchange,broker,identity,publisher}:<tag> — matching scripts/build-push-images.sh."
  type        = string
  nullable    = false

  validation {
    condition     = lower(var.image_prefix) == var.image_prefix
    error_message = "image_prefix must be lowercase — the registry stores repository paths lowercased, and docker pull on the VM would fail with an uppercase path."
  }
}

variable "image_tag" {
  description = "Image tag to deploy."
  type        = string
  default     = "latest"
  nullable    = false
}

variable "registry_username" {
  description = "Registry username for the VM's docker login (e.g. a GitLab deploy-token username). Null when the images are public."
  type        = string
  default     = null
}

variable "registry_password" {
  description = "Registry password/token for the VM's docker login. Null when the images are public."
  type        = string
  default     = null
  sensitive   = true
}

# ── Stack behavior ───────────────────────────────────────────────────────────

variable "billing_adapter" {
  description = "Exchange billing adapter. Staging default is tigerbeetle — per-article accounting on a real ledger is the epic's hard requirement."
  type        = string
  default     = "tigerbeetle"
  nullable    = false
}

variable "default_agent_credit" {
  description = "One-time welcome credit granted to each newly registered agent, PER CURRENCY, as comma-separated CODE=AMOUNT pairs — \"EUR=100\" on the default EUR ledger grants EUR 100.00 per agent, not 100 cents. Empty (the default) disables the grant; a freshly deployed stack then starts with an empty ledger and agents are funded by the operator scripts instead. Format and full semantics: the compose-stack module's variable of the same name."
  type        = string
  default     = ""
  nullable    = false
}

variable "seat_key_folders" {
  description = "Turn the seat key folders on: the Exchange then signs every seat with the keys in its folder under the seat directory and no longer reads the single key. Off by default; turn it on only together with copying the current seat's key file into its folder, or that seat becomes unavailable. Format and full semantics: compose-stack's variable of the same name."
  type        = bool
  default     = false
  nullable    = false
}

variable "acme_email" {
  description = "Email for Let's Encrypt registration."
  type        = string
  nullable    = false
}

variable "acme_staging" {
  description = "Use the Let's Encrypt staging CA (untrusted certs, no rate limits). Turn on while iterating on apply/destroy cycles."
  type        = bool
  default     = false
  nullable    = false
}

variable "exa_api_key" {
  description = "Optional EXA API key for Broker discovery."
  type        = string
  default     = null
  sensitive   = true
}

variable "elasticsearch_search" {
  description = "Optional catalog search through an Elasticsearch index someone else maintains, run through the index owner's search template, with an optional filter schema the MCP endpoint publishes too: the shape, the rules and what each field means are compose-stack's variable of the same name. Null leaves it off."
  type = object({
    url            = string
    index          = string
    template_id    = optional(string)
    template       = optional(string)
    hit_url_path   = string
    result_limit   = number
    timeout        = optional(string)
    api_key        = string
    ca_pem         = optional(string)
    filters_schema = optional(string)
  })
  default   = null
  sensitive = true
}

variable "smoke_agent_subdomain" {
  description = "Label for the smoke agent's Web Bot Auth directory hostname. The full hostname <label>.<domain> IS the smoke agent's identity: gen-keys.sh mints the agent key with that kid, seed-staging.sh registers it, and Caddy serves the public key directory at it so the services can verify the smoke signatures. The default matches the label scripts/lib/staging-env.sh derives ids with; seeding and smoke verify the two agree before running."
  type        = string
  default     = "smoke-agent"
  nullable    = false
}

variable "catalog_contributor_subdomain" {
  description = "Label for the catalog contributor's Web Bot Auth directory hostname. The full hostname <label>.<domain> IS the identity that pushes the demo catalog (seed-staging.sh signs ingest with its key; the publisher's discovery document, which the origin serves, authorizes it), and Caddy serves its public key directory at it. The default matches the label scripts/lib/staging-env.sh derives ids with; seeding and smoke verify the two agree before running."
  type        = string
  default     = "catalog-contributor"
  nullable    = false
}

variable "resource_owner_id" {
  description = "resource_owner_id the publisher manifest attests as settlement payee."
  type        = string
  default     = "staging-resource-owner"
  nullable    = false
}

variable "worker_bundle_path" {
  description = "Path to the pre-built worker bundle. Default resolves to src/edge/dist/worker.mjs in this repo checkout; build it first with deploy/terraform/scripts/build-cloudflare-edge.sh."
  type        = string
  default     = null
}

variable "deploy_edge" {
  description = "Deploy staging's own Cloudflare edge worker fronting demo.<domain>. Off = the backend and the demo origin still run in full; use off for the publisher hand-off rehearsal, where a separately applied stacks/edge fronts another publisher's hostname against this backend (see docs/deploy-edge-standalone.md)."
  type        = bool
  default     = true
  nullable    = false
}

variable "fora_enforce_binding" {
  description = "Override agent-key proof-of-possession on staging's own edge worker (deploy_edge = true). Null keeps the module default — enforce, the production posture. Set \"false\" to let a signed URL be fetched without the bound-key proof, e.g. to smoke the backend alone without minting bound keys."
  type        = string
  default     = null

  validation {
    condition     = var.fora_enforce_binding == null || contains(["true", "false"], coalesce(var.fora_enforce_binding, "true"))
    error_message = "fora_enforce_binding must be \"true\", \"false\", or null."
  }
}

variable "create_waf_skip_rule" {
  description = "Create the zone firewall skip rule for the publisher hostname (see cloudflare-edge module README — only one custom-firewall ruleset per zone)."
  type        = bool
  default     = false
  nullable    = false
}
