# Rendering tests for Redis: the ACL file the module renders from
# deploy/storage/redis/users.acl.template, the Redis and Broker services that
# use it, and the private network between them. Separate from
# render_unit_test.tftest.hcl only because that file is long.
#
# Same properties as its siblings: `command = apply` is needed because the
# templates interpolate random_password, and the module's only resources ARE
# those in-memory random values — nothing is created outside the test process.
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

run "redis_runs_the_shared_acl_on_a_network_only_the_broker_joins" {
  command = apply

  # Putting each user's placeholder back where its hash stands must give the
  # shared template exactly. So the module ships the template's rules
  # unchanged, and each hash sits in its own user's slot: swap two passwords
  # and the slots no longer match.
  assert {
    condition = replace(replace(replace(output.redis_acl,
      sha256(random_password.redis_broker.result), "@BROKER_PASSWORD_SHA256@"),
      sha256(random_password.redis_health.result), "@HEALTH_PASSWORD_SHA256@"),
    sha256(random_password.redis_ops.result), "@OPS_PASSWORD_SHA256@") == file("../../../storage/redis/users.acl.template")
    error_message = "The rendered Redis ACL must be the shared template with each user's slot filled by that user's password hash, and nothing else changed."
  }

  assert {
    condition = !can(regex("@[A-Z_]+_SHA256@", output.redis_acl)) && alltrue([
      for password in [random_password.redis_broker.result, random_password.redis_health.result, random_password.redis_ops.result] :
      !strcontains(output.redis_acl, password)
    ])
    error_message = "The Redis ACL file must hold password hashes only: no unfilled slot and no plain password."
  }

  assert {
    condition = alltrue([
      for password in [random_password.redis_broker.result, random_password.redis_health.result, random_password.redis_ops.result] :
      can(regex("^[A-Za-z0-9]{32}$", password))
    ])
    error_message = "Each Redis password must be 32 letters and digits, so REDIS_URL carries it without escaping."
  }

  assert {
    condition = (
      strcontains(join(" ", yamldecode(output.compose_yaml).services.redis.command), "--aclfile /etc/redis/users.acl") &&
      contains(yamldecode(output.compose_yaml).services.redis.volumes, "/opt/fora/redis/users.acl:/etc/redis/users.acl:ro")
    )
    error_message = "Redis must load the ACL file the cloud-init writes to /opt/fora/redis/users.acl; without it the built-in user with full rights and no password is back."
  }

  assert {
    condition     = yamldecode(output.compose_yaml).services.broker.environment.REDIS_URL == "redis://broker:${random_password.redis_broker.result}@redis:6379/0"
    error_message = "The Broker must log in to Redis as the broker user with its generated password."
  }

  # The health user may only PING, and redis-cli exits with 0 even when the
  # login fails, so the check must read the reply.
  assert {
    condition = (
      yamldecode(output.compose_yaml).services.redis.environment.REDISCLI_AUTH == random_password.redis_health.result &&
      yamldecode(output.compose_yaml).services.redis.healthcheck.test == ["CMD-SHELL", "redis-cli --user health ping | grep -qx PONG"]
    )
    error_message = "The Redis healthcheck must log in as the health user and pass only on a PONG reply."
  }

  assert {
    condition = (
      yamldecode(output.compose_yaml).networks["redis-net"].internal == true &&
      yamldecode(output.compose_yaml).services.redis.networks == ["redis-net"] &&
      toset(yamldecode(output.compose_yaml).services.broker.networks) == toset(["default", "redis-net"]) &&
      toset([
        for name, service in yamldecode(output.compose_yaml).services : name
        if contains(try(tolist(service.networks), try(keys(service.networks), [])), "redis-net")
      ]) == toset(["broker", "redis"])
    )
    error_message = "Redis must sit on the internal redis-net network alone, and the Broker must be the only other service on it."
  }

  assert {
    condition = (
      !strcontains(output.compose_yaml, random_password.redis_ops.result) &&
      !strcontains(output.user_data, random_password.redis_ops.result) &&
      output.redis_ops_password == random_password.redis_ops.result
    )
    error_message = "The ops password must reach operators through the redis_ops_password output only, never the VM."
  }

  assert {
    condition = (
      strcontains(output.user_data, "- path: /opt/fora/redis/users.acl\n    permissions: \"0644\"") &&
      strcontains(output.user_data, sha256(random_password.redis_broker.result))
    )
    error_message = "The cloud-init must write the rendered ACL to /opt/fora/redis/users.acl, readable by the redis user in the container."
  }
}
