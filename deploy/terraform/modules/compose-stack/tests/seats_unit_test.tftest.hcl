# Rendering tests for the seat directory: its five directories in cloud-init,
# the read-only mounts and settings of Caddy, the console, the Broker and (only
# with seat_key_folders on) the Exchange, the seat-setup job, and the
# Caddyfile's import of the seat site files, and the write-pause switch: its
# read-only mount in Caddy (Docker creates the host directory) and its route on the Exchange
# hostname, with and without shared terms.
#
# Same properties as its siblings: `command = apply` is needed because the
# templates interpolate random_password, and the module's only resources ARE
# those in-memory random values — nothing is created outside the test process.
# The runs share one state in file order, so key_folders_on compares its
# output with key_folders_off_by_default, which has the same inputs.
#
# Run from the module directory: terraform init && terraform test

variables {
  exchange_hostname = "exchange.staging.example"
  broker_hostname   = "broker.staging.example"
  identity_hostname = "mcp.staging.example"
  zitadel_hostname  = "login.staging.example"

  default_tenant_domain = "exchange.staging.example"

  exchange_image = "registry.example.com/group/proj/exchange:test"
  broker_image   = "registry.example.com/group/proj/broker:test"
  identity_image = "registry.example.com/group/proj/identity:test"

  acme_email = "ops@example.com"

  # Dummy key material — shape only, never used cryptographically.
  ed25519_private_pem     = "-----BEGIN PRIVATE KEY-----\ndGVzdA==\n-----END PRIVATE KEY-----\n"
  broker_relay_key_json   = "{\"kid\":\"broker.test.v1\"}"
  broker_identity_key_pem = "-----BEGIN ED25519 PRIVATE KEY-----\nZmFrZSBicm9rZXIgaWRlbnRpdHkgZml4dHVyZTogZXhhY3RseSBzaXh0eS1mb3VyIGJ5dGVzIGZvciB0ZnRlcw==\n-----END ED25519 PRIVATE KEY-----\n"

  # The console and shared terms are on, so seat-setup carries every
  # deployment value it can have.
  console_hostname         = "console.staging.example"
  console_image            = "registry.example.com/group/proj/console:test"
  console_signing_key_pem  = "-----BEGIN PRIVATE KEY-----\nMC4CAQAwBQYDK2VwBCIEIGZha2UgY29uc29sZSBzaWduaW5nIGtleSBmaXh0dXJl\n-----END PRIVATE KEY-----\n"
  console_contributor_host = "catalog-contributor.staging.example"
  console_support_email    = "help@staging.example"
  console_login_hostname   = "login.console.staging.example"
  # Shape only: the body is the ASCII text "fake system api public key fixture".
  zitadel_system_api_public_key = "-----BEGIN PUBLIC KEY-----\nZmFrZSBzeXN0ZW0gYXBpIHB1YmxpYyBrZXkgZml4dHVyZQ==\n-----END PUBLIC KEY-----\n"
  exchange_terms_currency       = "EUR"
  exchange_terms_unit           = "fetches"
  exchange_legal_path           = "/legal"
  exchange_terms_documents      = { "terms-revision-1.txt" = "Terms\n" }
}

run "key_folders_off_by_default" {
  command = apply

  assert {
    condition = (
      !strcontains(output.compose_yaml, "EXCHANGE_TENANT_DIR") &&
      !strcontains(output.compose_yaml, "/seats/tenants") &&
      yamldecode(output.compose_yaml).services.exchange.volumes == ["/opt/fora/keys/exchange:/keys:ro"]
    )
    error_message = "With seat_key_folders off the Exchange must keep exactly its key mount, with no seat key folders and no EXCHANGE_TENANT_DIR."
  }

  assert {
    condition = (
      contains(yamldecode(output.compose_yaml).services.caddy.volumes, "/var/lib/fora/seats/proxy:/seats/proxy:ro") &&
      contains(yamldecode(output.compose_yaml).services.console.volumes, "/var/lib/fora/seats/console:/seats/console:ro") &&
      yamldecode(output.compose_yaml).services.console.environment.CONSOLE_TENANT_CREDENTIALS_DIR == "/seats/console" &&
      contains(yamldecode(output.compose_yaml).services.broker.volumes, "/var/lib/fora/seats/broker:/seats/broker:ro") &&
      yamldecode(output.compose_yaml).services.broker.environment.BROKER_SEAT_REGISTRY_FILE == "/seats/broker/seats.yml"
    )
    error_message = "Caddy, the console and the Broker must each mount their seat subdirectory read-only, and the console and Broker must name it."
  }

  assert {
    condition = (
      yamldecode(output.compose_yaml).services["seat-setup"].image == "registry.example.com/group/proj/exchange:test" &&
      yamldecode(output.compose_yaml).services["seat-setup"].entrypoint == ["/fora-seat"] &&
      yamldecode(output.compose_yaml).services["seat-setup"].profiles == ["seat-setup"] &&
      yamldecode(output.compose_yaml).services["seat-setup"].volumes == ["/var/lib/fora/seats:/seats", "/opt/fora/internal-tls/ca.pem:/internal-tls/ca.pem:ro"] &&
      yamldecode(output.compose_yaml).services["seat-setup"].environment == {
        EXCHANGE_DSN           = yamldecode(output.compose_yaml).services.exchange.environment.EXCHANGE_DSN
        EXCHANGE_DOMAIN        = "exchange.staging.example"
        SEAT_LEGAL_PATH        = "/legal"
        CONSOLE_OIDC_ISSUER    = "https://login.console.staging.example"
        CONSOLE_STATUS_URL     = "https://console:8086/tenants"
        CONSOLE_STATUS_CA_FILE = "/internal-tls/ca.pem"
      }
    )
    error_message = "seat-setup must run /fora-seat from the Exchange image under its own profile, mount the whole seat directory read-write and the private CA read-only, and carry the deployment values the matching services have."
  }

  assert {
    condition     = alltrue(flatten([for name, service in yamldecode(output.compose_yaml).services : [for mount in try(service.volumes, []) : !startswith(mount, "/var/lib/fora/seats:")] if name != "seat-setup"]))
    error_message = "Only seat-setup may mount the whole seat directory."
  }

  assert {
    condition     = endswith(output.caddyfile, "\nimport /seats/proxy/*.caddy\n")
    error_message = "The Caddyfile's last directive must import the seat site files."
  }

  assert {
    condition = yamldecode(output.user_data).bootcmd == [
      "mkdir -p /var/lib/fora/seats/tenants /var/lib/fora/seats/console /var/lib/fora/seats/proxy /var/lib/fora/seats/broker /var/lib/fora/seats/locks",
      "chown root:65532 /var/lib/fora/seats/tenants /var/lib/fora/seats/console",
      "chmod 0750 /var/lib/fora/seats/tenants /var/lib/fora/seats/console",
      "chown root:root /var/lib/fora/seats/proxy /var/lib/fora/seats/broker /var/lib/fora/seats/locks",
      "chmod 0755 /var/lib/fora/seats/proxy /var/lib/fora/seats/broker",
      "chmod 0700 /var/lib/fora/seats/locks",
    ]
    error_message = "cloud-init must create the five seat directories with their owners and modes on every boot (bootcmd), touching only the directories."
  }

  assert {
    condition = (
      length([for f in yamldecode(output.user_data).write_files : f if startswith(f.path, "/var/lib/fora/seats")]) == 0 &&
      length([for c in yamldecode(output.user_data).runcmd : c if strcontains(c, "/var/lib/fora/seats")]) == 0
    )
    error_message = "cloud-init must write no file into the seat directory."
  }
}

run "key_folders_on" {
  command = apply

  variables {
    seat_key_folders = true
  }

  assert {
    condition = (
      yamldecode(output.compose_yaml).services.exchange.environment.EXCHANGE_TENANT_DIR == "/seats/tenants" &&
      yamldecode(output.compose_yaml).services.exchange.volumes == ["/opt/fora/keys/exchange:/keys:ro", "/var/lib/fora/seats/tenants:/seats/tenants:ro"]
    )
    error_message = "With seat_key_folders on the Exchange must mount the seat key folders read-only beside its unchanged key mount, and name them in EXCHANGE_TENANT_DIR."
  }

  assert {
    condition = (
      yamldecode(output.compose_yaml).services.exchange.environment == merge(yamldecode(run.key_folders_off_by_default.compose_yaml).services.exchange.environment, { EXCHANGE_TENANT_DIR = "/seats/tenants" }) &&
      alltrue([for name, service in yamldecode(run.key_folders_off_by_default.compose_yaml).services : name == "exchange" || yamldecode(output.compose_yaml).services[name] == service]) &&
      output.caddyfile == run.key_folders_off_by_default.caddyfile
    )
    error_message = "seat_key_folders must change only the Exchange's mount and its EXCHANGE_TENANT_DIR."
  }
}

run "no_shared_terms_no_legal_path" {
  command = apply

  variables {
    exchange_terms_documents = {}
  }

  assert {
    condition     = !can(yamldecode(output.compose_yaml).services["seat-setup"].environment.SEAT_LEGAL_PATH)
    error_message = "Without shared terms seat-setup must carry no SEAT_LEGAL_PATH: a seat gets no legal route."
  }
}

run "seat_setup_on_external_postgres" {
  command = apply

  variables {
    external_postgres = {
      host   = "db.staging.example"
      port   = 5543
      ca_pem = "-----BEGIN CERTIFICATE-----\nZmFrZSBjYQ==\n-----END CERTIFICATE-----\n"
    }
  }

  assert {
    condition = (
      yamldecode(output.compose_yaml).services["seat-setup"].environment.EXCHANGE_DSN == yamldecode(output.compose_yaml).services.exchange.environment.EXCHANGE_DSN &&
      yamldecode(output.compose_yaml).services["seat-setup"].volumes == ["/var/lib/fora/seats:/seats", "/opt/fora/internal-tls/ca.pem:/internal-tls/ca.pem:ro", "/opt/fora/database/ca.pem:/db-ca/ca.pem:ro"]
    )
    error_message = "On external PostgreSQL seat-setup must use the Exchange's verified-TLS DSN and mount the CA file."
  }
}

run "write_pause_with_terms" {
  command = apply

  assert {
    condition = (
      contains(yamldecode(output.compose_yaml).services.caddy.volumes, "/opt/fora/pause:/srv/pause:ro") &&
      strcontains(output.caddyfile, "try_files /exchange") &&
      strcontains(output.caddyfile, "not path /.well-known/* /healthz /readyz /legal/*") &&
      strcontains(output.caddyfile, "header Retry-After 300")
    )
    error_message = "The write pause needs its read-only Caddy mount and its route on the Exchange hostname that leaves the well-known documents, the health checks and the terms open."
  }
}

run "write_pause_without_terms" {
  command = apply

  variables {
    exchange_terms_documents = {}
  }

  assert {
    condition = (
      strcontains(output.caddyfile, "not path /.well-known/* /healthz /readyz\n") &&
      strcontains(output.caddyfile, "header Retry-After 300")
    )
    error_message = "Without shared terms the write pause must still be rendered, with no legal path in its exemptions."
  }
}
