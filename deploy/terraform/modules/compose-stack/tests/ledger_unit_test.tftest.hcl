# Rendering tests for the optional public evidence page: fora-ledger in serve
# mode, run from the Broker image. Separate from render_unit_test.tftest.hcl
# because that file is long.
#
# `command = apply` because the templates interpolate random_password, and the
# module's only resources are those in-memory random strings: nothing is
# created outside the test process.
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
}

run "ledger_is_optional" {
  command = apply

  # "ledger" alone also matches TigerBeetle's comments, so the checks name the
  # binary and the upstream instead.
  assert {
    condition     = !strcontains(output.compose_yaml, "/fora-ledger") && !strcontains(output.compose_yaml, "  ledger:")
    error_message = "With no ledger_hostname the compose file must carry no evidence page service."
  }

  assert {
    condition     = !strcontains(output.caddyfile, "ledger:8086")
    error_message = "With no ledger_hostname the Caddyfile must carry no evidence page site."
  }
}

run "ledger_renders_when_configured" {
  command = apply

  variables {
    ledger_hostname = "evidence.demo.staging.example"
  }

  assert {
    condition     = strcontains(output.compose_yaml, "  ledger:\n    image: registry.example.com/group/proj/broker:test\n")
    error_message = "The evidence page must run from the Broker image reference exactly as given."
  }

  assert {
    condition     = strcontains(output.compose_yaml, "    entrypoint: [\"/fora-ledger\"]\n    command: [\"-listen\", \":8086\", \"-timeout\", \"20s\"]\n")
    error_message = "The evidence page must start the ledger binary in serve mode on :8086."
  }

  assert {
    condition     = strcontains(output.compose_yaml, "      FORA_LEDGER_ADDR: \":8086\"\n") && strcontains(output.compose_yaml, "      FORA_ADMIN_URL: \"http://exchange:8082\"\n")
    error_message = "The evidence page must probe its own address and reach the Exchange's admin listener on the compose network."
  }

  assert {
    # The page reads the Broker's routing record with the Broker's own DSN.
    condition = strcontains(output.compose_yaml, format("      BROKER_DB_URL: %s\n",
    trimprefix(regex("BROKER_DSN: [^\n]+", output.compose_yaml), "BROKER_DSN: ")))
    error_message = "The evidence page must get the same DSN the broker service gets."
  }

  assert {
    condition     = strcontains(output.compose_yaml, "      test: [\"CMD\", \"/fora-ledger\", \"healthcheck\"]\n")
    error_message = "The evidence page's health check must be the binary's own probe."
  }

  assert {
    # The service block runs from "  ledger:" to the next top-level service;
    # it must map no host port. Without ledger_edge_logs it gets no CloudWatch
    # access at all.
    condition     = !can(regex("  ledger:\n(    [^\n]*\n|      [^\n]*\n)*    ports:", output.compose_yaml)) && !strcontains(output.compose_yaml, "FORA_EDGE_LOG_GROUP") && !strcontains(output.compose_yaml, "AWS_ACCESS_KEY_ID")
    error_message = "The evidence page must publish no host port and, without ledger_edge_logs, no edge log group or AWS key."
  }

  assert {
    condition     = strcontains(output.compose_yaml, "      exchange:\n        condition: service_healthy\n")
    error_message = "The evidence page must wait for a healthy Exchange."
  }

  assert {
    condition     = strcontains(output.caddyfile, "evidence.demo.staging.example {\n\treverse_proxy ledger:8086\n}")
    error_message = "Caddy must serve the evidence page on its hostname."
  }
}

run "ledger_reads_the_edge_logs_when_given_access" {
  command = apply

  variables {
    ledger_hostname = "evidence.demo.staging.example"
    ledger_edge_logs = {
      log_groups            = ["/aws/lambda/us-east-1.demo-edge", "/aws/lambda/us-east-1.demo-music-edge"]
      aws_access_key_id     = "AKIATESTLEDGER"
      aws_secret_access_key = "test-secret"
    }
  }

  assert {
    condition     = strcontains(output.compose_yaml, "      FORA_EDGE_LOG_GROUP: \"/aws/lambda/us-east-1.demo-edge,/aws/lambda/us-east-1.demo-music-edge\"\n")
    error_message = "The evidence page must get every edge log group, comma-separated."
  }

  assert {
    condition     = strcontains(output.compose_yaml, "      AWS_ACCESS_KEY_ID: \"AKIATESTLEDGER\"\n      AWS_SECRET_ACCESS_KEY: \"test-secret\"\n      AWS_EC2_METADATA_DISABLED: \"true\"\n")
    error_message = "The evidence page must get its own key and never ask the metadata service."
  }

  assert {
    # The key is the ledger's alone: only one service carries it.
    condition     = length(regexall("AKIATESTLEDGER", output.compose_yaml)) == 1
    error_message = "The ledger's AWS key must appear in the ledger service only."
  }
}

run "ledger_edge_logs_without_a_group_is_refused" {
  command = plan

  variables {
    ledger_hostname = "evidence.demo.staging.example"
    ledger_edge_logs = {
      log_groups            = []
      aws_access_key_id     = "AKIATESTLEDGER"
      aws_secret_access_key = "test-secret"
    }
  }

  expect_failures = [var.ledger_edge_logs]
}

run "ledger_hostname_with_a_scheme_is_refused" {
  command = plan

  variables {
    ledger_hostname = "https://evidence.demo.staging.example"
  }

  expect_failures = [var.ledger_hostname]
}
