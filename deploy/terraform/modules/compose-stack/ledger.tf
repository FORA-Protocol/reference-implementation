# ── Public evidence page (optional) ──────────────────────────────────────────
# The fora-ledger binary in serve mode: a visitor pastes a transaction id and
# reads the evidence chain of that transaction. Nothing in this file renders
# until ledger_hostname is set.
#
# The page answers on the transaction id alone, from the public internet, and
# shows the full chain, the buyer's search text included. It runs from the
# Broker image, which carries the binary, reaches the Exchange's admin listener
# on the compose network, and reads the Broker's routing record from the
# Broker's own database. With ledger_edge_logs set it also reads the edge's
# delivery record from CloudWatch Logs; without it the page says that leg is
# not read.

variable "ledger_hostname" {
  description = "Optional public full domain name the evidence page answers on. Null (the default) renders no page. The name needs a DNS record that points at this VM, because Caddy obtains its certificate. The page shows any transaction's full evidence chain to anyone who has the transaction id, so set it only on a demonstration deployment."
  type        = string
  default     = null

  validation {
    # Interpolated verbatim into a Caddy site address.
    condition     = var.ledger_hostname == null || can(regex(local.hostname_pattern, var.ledger_hostname))
    error_message = "ledger_hostname must be a lowercase DNS hostname (labels of letters, digits, and inner hyphens, joined by dots), with no scheme, port or path."
  }
}

variable "ledger_edge_logs" {
  description = "Optional CloudWatch access for the evidence page's delivery leg: the log groups of the edge functions, one per site, and the access key of an IAM user that may only read them. The key is given to the ledger container's environment; the metadata service is never asked, because a container that can reach it can also read the VM's user data. Null (the default) leaves the leg unread."
  type = object({
    log_groups            = list(string)
    aws_access_key_id     = string
    aws_secret_access_key = string
  })
  default   = null
  sensitive = true

  validation {
    condition = var.ledger_edge_logs == null ? true : (
      length(var.ledger_edge_logs.log_groups) > 0 &&
      alltrue([for g in var.ledger_edge_logs.log_groups : can(regex("^[A-Za-z0-9_./#-]{1,512}$", g))]) &&
      var.ledger_edge_logs.aws_access_key_id != "" && var.ledger_edge_logs.aws_secret_access_key != ""
    )
    error_message = "ledger_edge_logs needs at least one CloudWatch log group name and a non-empty access key pair."
  }
}

locals {
  ledger_enabled = var.ledger_hostname != null
}
