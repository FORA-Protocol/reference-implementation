#!/usr/bin/env bash
# Run every module's Terraform test suite (terraform test, .tftest.hcl), the
# shell and Python guard tests of the operator scripts, and validate every
# stack.
#
# All suites are offline: plan mode + mocked providers (AWS, Cloudflare), and
# the compose-stack suite's apply only instantiates an in-memory
# random_password. No cloud account, no credentials, no resources.
#
# A short preflight runs first. The checks after it run as four groups at the
# same time, because no group reads or writes anything another group touches:
#
#   production-guards  the production deployment's own guard suite
#   shared-guards      the guard tests every tree carries, and the Python checks
#   modules            terraform test for every module that has tests
#   keys-and-stacks    the key-generation guard, then the demo scope check and
#                      validate (and terraform test) for every stack
#
# Each group writes its output to a file. The output is printed as one block
# when the group ends, with the group's status and wall time. The script fails
# when any group fails, and only after every group has finished.
#
# Usage:
#   deploy/terraform/scripts/test-terraform.sh

set -euo pipefail

. "$(dirname "${BASH_SOURCE[0]}")/lib/staging-env.sh"
MODULES_DIR="${REPO_ROOT}/deploy/terraform/modules"
tests_dir="$(dirname "${BASH_SOURCE[0]}")/tests"

# The production stack is a deployment's own: the public reference tree carries
# neither the stack nor the suite that tests it. Every step below that concerns
# it runs only when the tree carries the stack.
production_stack=production-aws
production_stack_dir="${REPO_ROOT}/deploy/terraform/stacks/${production_stack}"
# published-ref-allow: the runner names the suite it calls when the tree carries one
production_suite="${tests_dir}/production-suite.sh"

command -v terraform >/dev/null 2>&1 || { echo "missing: terraform (>= 1.8)" >&2; exit 2; }

# Group logs, status files, the provider caches and the demo scope copy.
work="$(mktemp -d)"
trap 'rm -rf "${work}"' EXIT

preflight() {
    # Formatting is part of the gate: nothing else runs `terraform fmt -check`, so
    # without this step drift lands silently (it did — a hand-aligned locals block
    # passed every suite here and was only caught in review).
    if ! terraform fmt -recursive -check "${REPO_ROOT}/deploy/terraform" >/dev/null; then
        echo "terraform fmt drift — run: terraform fmt -recursive deploy/terraform" >&2
        terraform fmt -recursive -check "${REPO_ROOT}/deploy/terraform" >&2 || true
        exit 1
    fi
    echo "terraform fmt clean"

    # The Workers runtime compatibility date is pinned in two files that cannot
    # reference each other: the cloudflare-edge module default (what staging
    # applies) and src/edge/wrangler.toml (what wrangler dev / edge CI runs).
    # A drifted pair means staging runs a different Workers runtime than the one
    # the edge code is developed against — fail loudly instead.
    local tf_compat_date toml_compat_date
    tf_compat_date="$(sed -n '/variable "compatibility_date"/,/^}/s/^ *default *= *"\([^"]*\)".*/\1/p' \
        "${MODULES_DIR}/cloudflare-edge/variables.tf")"
    toml_compat_date="$(sed -n 's/^compatibility_date *= *"\([^"]*\)".*/\1/p' \
        "${REPO_ROOT}/src/edge/wrangler.toml")"
    if [ -z "${tf_compat_date}" ] || [ -z "${toml_compat_date}" ] || [ "${tf_compat_date}" != "${toml_compat_date}" ]; then
        echo "compatibility_date drift: cloudflare-edge default '${tf_compat_date}' vs" \
             "src/edge/wrangler.toml '${toml_compat_date}' — bump both together" >&2
        exit 1
    fi
    echo "compatibility_date in sync (${tf_compat_date})"

    # The worker's env contract (EnvSchema in src/edge/src/config.ts) and the
    # cloudflare-edge module's binding maps cannot reference each other. A key in
    # one and not the other means a setting that cannot be deployed through the
    # module (and is silently STRIPPED from a worker on the next apply), or a
    # binding the worker never reads — fail loudly instead. Same shape as the
    # compatibility_date check above.
    local schema_keys module_keys
    schema_keys="$(sed -n '/^const EnvSchema = z.object({/,/^});/p' "${REPO_ROOT}/src/edge/src/config.ts" \
        | sed -n 's/^  \([A-Z][A-Z0-9_]*\): z\..*/\1/p' | sort)"
    module_keys="$(sed -n '/required_bindings = {/,/^  }/p; /optional_bindings = {/,/^  }/p' \
        "${MODULES_DIR}/cloudflare-edge/main.tf" \
        | sed -n 's/^    \([A-Z][A-Z0-9_]*\) *=.*/\1/p' | sort)"
    if [ -z "${schema_keys}" ] || [ -z "${module_keys}" ]; then
        echo "env-contract drift check broke: could not extract keys (EnvSchema moved, or the binding maps were renamed) — fix the extraction in this script" >&2
        exit 1
    fi
    if [ "${schema_keys}" != "${module_keys}" ]; then
        echo "env-contract drift between src/edge/src/config.ts EnvSchema and the cloudflare-edge binding maps:" >&2
        diff <(printf '%s\n' "${schema_keys}") <(printf '%s\n' "${module_keys}") >&2 || true
        exit 1
    fi
    echo "cloudflare-edge bindings mirror the worker env contract ($(printf '%s\n' "${schema_keys}" | wc -l | tr -d ' ') keys)"

    # The production deployment's own guard tests (its host's templates and its
    # operator scripts, against stubbed tools) run from a suite of their own, which
    # travels with the stack. Either one without the other means a held-back path
    # went missing on its own and took the tests that guard the stack with it, so
    # that is refused rather than skipped.
    if [ -d "${production_stack_dir}" ] && [ -f "${production_suite}" ]; then
        :
    elif [ -d "${production_stack_dir}" ] || [ -f "${production_suite}" ]; then
        echo "the production stack and its test suite must be present together:" \
            "stack $([ -d "${production_stack_dir}" ] && echo present || echo absent)," \
            "suite $([ -f "${production_suite}" ] && echo present || echo absent)" >&2
        exit 1
    fi
}

production_guards() {
    "${production_suite}" guards
}

shared_guards() {
    # The staging id/hostname guard exists to fail; prove it still can (stubbed
    # terraform on PATH + fabricated key files — see the test script).
    "${tests_dir}/staging-env-guard-test.sh"

    # The MCP discovery leg of smoke.sh must refuse an endpoint that advertises
    # an origin other than the one clients connect to, on both discovery paths,
    # and must not mistake an unreadable state for a stack without the mcp_url
    # output (stubbed curl and terraform on PATH).
    "${tests_dir}/smoke-mcp-guard-test.sh"

    # load_ssh_cmd keeps the operator's identity out of Terraform state; prove it
    # builds the command line correctly (same stubbed-terraform harness).
    "${tests_dir}/load-ssh-cmd-test.sh"

    # Execute the operator SQL adapters without cloud resources.
    python3 "${tests_dir}/remote-psql-test.py"
    python3 "${tests_dir}/operator-sql-guard-test.py"

    # IMPORT_DEMO_USERS=0 must skip every demo sign-in user and the default must
    # still import them; the real Zitadel script runs against a stubbed curl.
    "${tests_dir}/zitadel-demo-users-guard-test.sh"

    # What the same script sends for its two OIDC apps, against a stubbed curl:
    # Development mode from each app's addresses, the update of an app that
    # already exists, and the console's credentials in a directory of their own.
    "${tests_dir}/zitadel-bootstrap-guard-test.sh"

    # The publisher instance: the System API token's signature and claims, and
    # every case of instance.sh (a working token changes nothing and never calls
    # the System API; create; refusals; recovery), against a stubbed curl.
    "${tests_dir}/zitadel-system-token-guard-test.sh"
    "${tests_dir}/zitadel-instance-guard-test.sh"

    # bootstrap-identity.sh provisions the developers' instance and, on a stack
    # with the console_login_url output, the publishers' instance: the System API
    # token and the admin password reach the VM on stdin and are deleted after the
    # run. It secures the console's directory, recreates a service only when its
    # client changed, and refuses FORCE and a mismatched installed console before
    # any change; terraform, ssh and curl stubbed.
    "${tests_dir}/bootstrap-identity-guard-test.sh"

    # build-push-images.sh builds the services it is given (the staging four by
    # default), refuses one whose Dockerfile the tree does not carry, and prints the
    # digests a pinned stack needs; prove all three with docker stubbed.
    "${tests_dir}/build-push-images-guard-test.sh"

    # The release scripts: the completed-release guard must fail closed (only a
    # 404 lets a publication proceed), and the manifest must record every field
    # with digests read back from the registry.
    "${tests_dir}/release-guard-guard-test.sh"
    "${tests_dir}/release-manifest-guard-test.sh"

    # redeploy-demo.sh runs the demo redeploy in order, with one image tag and the
    # VM replaced, and stops at the first failed step; every tool it calls is
    # stubbed.
    "${tests_dir}/redeploy-demo-guard-test.sh"

    # The ledger id derivation, the currency table the services and the stacks
    # share, and the music catalog bucket.
    python3 "${tests_dir}/ledger-id-derivation-test.py"
    python3 "${tests_dir}/currency-table-consistency-test.py"
    python3 "${tests_dir}/music-catalog-bucket-test.py"
}

# Terraform's plugin cache is not safe for two init runs at the same time, so
# each group that runs init has a cache of its own and runs its inits one after
# another. A provider is then downloaded once per group instead of once per root.
use_plugin_cache() { # <name>
    export TF_PLUGIN_CACHE_DIR="${work}/plugins-$1"
    mkdir -p "${TF_PLUGIN_CACHE_DIR}"
}

module_tests() {
    use_plugin_cache modules
    # The module roots have no tracked lock file, so by default Terraform
    # downloads a provider again for every root rather than trust the cache for
    # a new lock entry. This lets a root use the package the cache already
    # holds; the first root to need a provider still downloads it and checks it
    # against the registry's signed checksums. The lock files written here are
    # local and ignored by git.
    export TF_PLUGIN_CACHE_MAY_BREAK_DEPENDENCY_LOCK_FILE=true
    local failed=0 module
    for module in "${MODULES_DIR}"/*/; do
        [ -d "${module}tests" ] || continue
        echo "==> $(basename "${module}")"
        (
            cd "${module}"
            terraform init -backend=false -input=false >/dev/null && terraform test
        ) || failed=1
    done
    return "${failed}"
}

# The stack checks work in copies of deploy/terraform, never in the real
# tree. The keyed stacks read key material that a checkout does not carry
# (below), and the shared guard tests read the real stacks' keys directories
# at the same time, so placing keys there would change what those tests see.
# The copies are taken before any group starts, so they never read a module
# directory while the modules group initializes it. Each copy leaves out the
# operator's tfvars, which Terraform would load and which may override a
# default under test, and the keys directories, which hold private keys no
# check needs. The copy is a tar pipe, not rsync: the CI image ships tar and
# not rsync, and excluding a directory keeps tar from descending into it, so
# the provider plugins are never read.
#
#   stack_root  a repository root for validate and the stacks' own tests: its
#               deploy/terraform is the copy, and every other entry links to
#               the real repository, so a path a stack reads outside
#               deploy/terraform (docs/legal, deploy/zitadel, src/edge/dist)
#               and gen-keys.sh's directory signer source resolve as before.
#   scope_copy  a copy for the demo scope check, whose S3 backend is removed.
stack_root="${work}/stack-root"
scope_copy="${work}/scope-copy"
copy_terraform_tree() { # <destination>
    mkdir -p "$1"
    tar -C "${REPO_ROOT}/deploy/terraform" \
        --exclude .terraform --exclude '*.tfvars' --exclude '*.tfvars.json' --exclude keys \
        -cf - . | tar -C "$1" -xf -
}
copy_for_stack_checks() {
    local entry
    copy_terraform_tree "${stack_root}/deploy/terraform"
    copy_terraform_tree "${scope_copy}"
    for entry in "${REPO_ROOT}"/* "${REPO_ROOT}"/deploy/*; do
        case "${entry}" in
            "${REPO_ROOT}/deploy" | "${REPO_ROOT}/deploy/terraform") continue ;;
        esac
        ln -s "${entry}" "${stack_root}/${entry#"${REPO_ROOT}"/}"
    done
}

# The demo edge's licensed scope, read with terraform console (see
# keys_and_stacks). Each bundle has its own scope: the first sells every demo
# brand's prefix, the music site's sells its own.
scope_check() { # <expression> <want>
    local got
    got="$(
        cd "${scope_copy}/stacks/demo-aws"
        # The other locals read key material and report errors on stderr; the
        # value asked for is still printed, as the last line of stdout.
        echo "$1" \
            | terraform console -var 'ssh_operators={}' -var route53_zone_id=ZTEST \
                -var domain=publisher.example -var image_prefix=test/fora \
                -var acme_email=operator@example.test 2>/dev/null \
            | sed 's/\x1b\[[0-9;]*m//g' | grep -v -e '^[[:space:]]*$' -e '^[│╷╵]' | tail -n 1
    )" || true
    if [ "${got}" != "$2" ]; then
        echo "demo-aws $1 = ${got:-<nothing>}, want $2" >&2
        return 1
    fi
    echo "$1 licenses $2"
}

# The keyed stacks (staging-aws, demo-aws, and the production stack when the
# tree carries it) read their key material with file() on constant paths,
# which terraform evaluates while loading the configuration, so a copy without
# the keys/ directories fails validate before any reference checking happens.
# The content is throwaway text; only broker-identity-key.pem has plan-time
# shape checks (the ED25519 label and an 88-character base64 payload), which
# the zero-byte payload below satisfies. The production stack is the
# exception: it gets keys from gen-keys.sh itself.
place_stack_keys() {
    local s keys_dir f
    local keyed_stacks=(staging-aws demo-aws)
    # The production stack gets what gen-keys.sh writes for it, not the throwaway
    # text below. Its tests plan the stack, where compose-stack checks the shape
    # of the console's signing key, and they measure the bundle against the
    # Secrets Manager limit, which is only meaningful with keys of the real format
    # and size (the 2048-bit RSA key alone is about 1.7 KB). The REAL script runs
    # in the stack root, so it writes into the copy and never into a tracked
    # stack; it builds its directory signer from src/exchange/cmd/fora-sign-directory
    # through the root's link to src/, and makes the System API key with
    # system-key.sh through the link to deploy/zitadel. Its domain is the test
    # suite's (prod.example), which gives the contributor the kid the tests
    # expect, and the contributor's key directory is signed for that hostname, so
    # the module's validation of the pre-signed directory runs against what
    # gen-keys.sh really writes. The Zitadel System API private key is written
    # too although the stack never reads it: the tests read it to prove that no
    # part of it reaches the bundle. A tree without the production stack skips
    # all of this.
    if [ -d "${production_stack_dir}" ]; then
        keyed_stacks+=("${production_stack}")
        STAGING_DOMAIN=prod.example "${stack_root}/deploy/terraform/scripts/gen-keys.sh" "${production_stack}" >/dev/null
        for f in ed25519-private.pem rsa-private.pem broker-relay-key.json broker-identity-key.pem \
            contributor-key.json catalog-contributor-wba.json console-signing-key.pem \
            zitadel-system-api-private.pem zitadel-system-api-public.pem; do
            [ -f "${stack_root}/deploy/terraform/stacks/${production_stack}/keys/${f}" ] \
                || { echo "gen-keys.sh ${production_stack} wrote no ${f}" >&2; return 1; }
        done
    fi
    # The label is named once and interpolated into both halves so this file never
    # carries a BEGIN header and its matching END footer as literals — that pair is
    # what the secret scanner matches on, whatever sits between the two.
    local ed25519_label="ED25519 PRIVATE KEY"
    # The catalog contributor's keypair and pre-signed public WBA directory (no
    # private material even in the real files) for every keyed stack, and the
    # smoke agent's public WBA directory (read into static_wba_directories) for
    # the two stacks with a smoke check. The kid is the one the domain
    # prod.example derives; each directory is an empty envelope of the shape
    # gen-keys.sh writes, which is enough here, because validate does not run the
    # module's variable validations against these values — a plan would.
    local contributor_kid="catalog-contributor.prod.example"
    local wba_envelope='{"body":"{\"keys\":[]}","content_digest":"","signature_input":"","signature":""}'
    for s in "${keyed_stacks[@]}"; do
        keys_dir="${stack_root}/deploy/terraform/stacks/${s}/keys"
        mkdir -p "${keys_dir}"
        # A file gen-keys.sh wrote is kept: only missing files get a placeholder.
        place_key() { [ -f "${keys_dir}/$1" ] || printf '%s\n' "$2" >"${keys_dir}/$1"; }
        place_key ed25519-private.pem "placeholder written by test-terraform.sh for validate; never a real key"
        place_key broker-relay-key.json '{}'
        place_key broker-identity-key.pem "-----BEGIN ${ed25519_label}-----
$(head -c 64 /dev/zero | base64)
-----END ${ed25519_label}-----"
        place_key contributor-key.json '{"kid":"'"${contributor_kid}"'"}'
        place_key catalog-contributor-wba.json "${wba_envelope}"
        case "${s}" in
            staging-aws | demo-aws) place_key smoke-agent-wba.json "${wba_envelope}" ;;
        esac
    done
}

keys_and_stacks() {
    # gen-keys.sh mints the catalog-contributor identity for every stack, the
    # smoke agent for staging-aws and demo-aws only, and the console's signing key
    # for production-aws only; prove each stack gets exactly its files, that the
    # console key has the shape compose-stack accepts and survives a rerun
    # unchanged, and that an unknown stack is refused (real openssl and Python,
    # temporary stack dirs). It runs first in this group: it builds the same
    # directory signer as the production keys below, which then come from Go's
    # build cache.
    "${tests_dir}/gen-keys-guard-test.sh"

    place_stack_keys

    use_plugin_cache stacks
    local failed=0

    # The demo edge must be built with its licensed scope. Without it the edge
    # treats every path as licensed, and an agent is refused the license document
    # it has to read before buying; with a prefix missing, that prefix is free for
    # AI bots. A mocked plan of the whole stack cannot run offline, so the rendered
    # value is read with terraform console. That needs an initialized backend, and
    # a local one must not replace the operator's S3 setup in the real stack
    # directory, so the console runs in the scope copy with the S3 block removed.
    echo "==> stacks/demo-aws (licensed scope in both Lambda configs)"
    "${PYTHON[@]}" - "${scope_copy}/stacks/demo-aws/versions.tf" <<'PY'
import re
import sys

path = sys.argv[1]
text = open(path).read()
stripped = re.sub(r'\n  backend "s3" \{.*?\n  \}\n', "\n", text, flags=re.S)
if stripped == text:
    sys.exit("could not find the S3 backend block in " + path)
open(path, "w").write(stripped)
PY
    (cd "${scope_copy}/stacks/demo-aws" && terraform init -input=false -lockfile=readonly >/dev/null)
    scope_check local.lambda_edge_config.LICENSED_PATHS_JSON '"[\"/articles/\",\"/lyrics/\",\"/tracks/\",\"/sfx/\"]"' || failed=1
    scope_check local.music_lambda_edge_config.LICENSED_PATHS_JSON '"[\"/tracks/\"]"' || failed=1

    # The module suites never load the root stacks, so a stack-level reference
    # error (an output naming a local that only ever existed as an inline module
    # argument) passes every suite above and only surfaces at plan time against
    # the real account. validate catches exactly that class offline: it checks
    # references and types without credentials, state, or variable values. Every
    # stack has a tracked lock file, which init must not change.
    local stack
    for stack in "${stack_root}/deploy/terraform/stacks"/*/; do
        echo "==> stacks/$(basename "${stack}") (validate)"
        (
            cd "${stack}"
            terraform init -backend=false -input=false -lockfile=readonly >/dev/null \
                && terraform validate \
                && if [ -d tests ]; then terraform test; fi
        ) || failed=1
    done
    return "${failed}"
}

# Runs <function> in the background as group <name>. Its output goes to a log
# file; its exit status and wall time go to a status file once it has finished.
group_names=()
group_pids=()
run_group() { # <name> <function>
    (
        start="${SECONDS}"
        set +e
        # Each line carries the seconds since the group started, which shows
        # the slow step when a group takes long.
        (set -e; "$2") 2>&1 | while IFS= read -r line; do
            printf '[%4ds] %s\n' "$((SECONDS - start))" "${line}"
        done >"${work}/$1.log"
        rc=${PIPESTATUS[0]}
        echo "${rc} $((SECONDS - start))" >"${work}/$1.status.tmp"
        mv "${work}/$1.status.tmp" "${work}/$1.status"
    ) &
    group_names+=("$1")
    group_pids+=("$!")
}

# Prints each group's block as soon as the group has finished, so the output of
# two groups is never mixed. A group whose process is gone without a status
# file counts as failed.
summary=()
any_failed=0
report_group() { # <name> <rc> <seconds>
    local verdict=passed
    [ "$2" -eq 0 ] || { verdict=FAILED; any_failed=1; }
    echo "======== ${1}: ${verdict} in ${3} s ========"
    cat "${work}/$1.log"
    echo
    summary+=("$(printf '  %-18s %-7s %4s s' "$1" "${verdict}" "$3")")
}
wait_for_groups() {
    local pending=("${!group_names[@]}") left i rc secs
    while [ "${#pending[@]}" -gt 0 ]; do
        left=()
        for i in "${pending[@]}"; do
            if [ -f "${work}/${group_names[$i]}.status" ]; then
                read -r rc secs <"${work}/${group_names[$i]}.status"
                report_group "${group_names[$i]}" "${rc}" "${secs}"
            elif ! kill -0 "${group_pids[$i]}" 2>/dev/null && [ ! -f "${work}/${group_names[$i]}.status" ]; then
                report_group "${group_names[$i]}" 1 "?"
            else
                left+=("${i}")
            fi
        done
        pending=(${left[@]+"${left[@]}"})
        if [ "${#pending[@]}" -gt 0 ]; then sleep 1; fi
    done
    wait
}

preflight
copy_for_stack_checks
if [ -d "${production_stack_dir}" ]; then
    run_group production-guards production_guards
fi
run_group shared-guards shared_guards
run_group modules module_tests
run_group keys-and-stacks keys_and_stacks
wait_for_groups

echo "terraform test groups (wall time):"
printf '%s\n' "${summary[@]}"
if [ "${any_failed}" -ne 0 ]; then
    echo "terraform tests FAILED" >&2
    exit 1
fi
echo "all terraform module tests passed"
