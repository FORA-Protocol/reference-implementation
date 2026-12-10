# ── Internal TLS ─────────────────────────────────────────────────────────────
# The keys live in Terraform state, beside the database passwords and session
# keys the module already holds there. A certificate renews on the apply that
# falls inside its last year.

locals {
  # Listener => the compose service name its certificate is issued for, and
  # the path under /opt/fora its certificate and key are written to, without
  # the extension.
  internal_tls_listeners = local.console_enabled ? {
    console-status = { dns_name = "console", path = "keys/console/status-tls" }
  } : {}

  # The files, by their path under /opt/fora, with the mode each is written
  # at. The key directories are re-owned for the services afterwards, as every
  # key there is. Written by this module's cloud-init, or by a stack that
  # delivers the bundle another way and takes them from the internal_tls_files
  # output.
  internal_tls_files = merge(
    length(local.internal_tls_listeners) == 0 ? {} : {
      "internal-tls/ca.pem" = { content = tls_self_signed_cert.internal_ca[0].cert_pem, mode = "0644" }
    },
    [for name, listener in local.internal_tls_listeners : {
      "${listener.path}.crt" = { content = tls_locally_signed_cert.internal[name].cert_pem, mode = "0600" }
      "${listener.path}.key" = { content = tls_private_key.internal[name].private_key_pem_pkcs8, mode = "0600" }
    }]...
  )
}

resource "tls_private_key" "internal_ca" {
  count       = length(local.internal_tls_listeners) == 0 ? 0 : 1
  algorithm   = "ECDSA"
  ecdsa_curve = "P256"
}

resource "tls_self_signed_cert" "internal_ca" {
  count           = length(local.internal_tls_listeners) == 0 ? 0 : 1
  private_key_pem = tls_private_key.internal_ca[0].private_key_pem

  subject {
    common_name = "FORA deployment internal CA"
  }

  is_ca_certificate     = true
  validity_period_hours = 10 * 365 * 24
  early_renewal_hours   = 365 * 24
  allowed_uses          = ["cert_signing", "crl_signing"]
}

resource "tls_private_key" "internal" {
  for_each    = local.internal_tls_listeners
  algorithm   = "ECDSA"
  ecdsa_curve = "P256"
}

resource "tls_cert_request" "internal" {
  for_each        = local.internal_tls_listeners
  private_key_pem = tls_private_key.internal[each.key].private_key_pem
  dns_names       = [each.value.dns_name]

  subject {
    common_name = each.value.dns_name
  }
}

resource "tls_locally_signed_cert" "internal" {
  for_each              = local.internal_tls_listeners
  cert_request_pem      = tls_cert_request.internal[each.key].cert_request_pem
  ca_private_key_pem    = tls_private_key.internal_ca[0].private_key_pem
  ca_cert_pem           = tls_self_signed_cert.internal_ca[0].cert_pem
  validity_period_hours = 5 * 365 * 24
  early_renewal_hours   = 365 * 24
  allowed_uses          = ["digital_signature", "server_auth"]
}
