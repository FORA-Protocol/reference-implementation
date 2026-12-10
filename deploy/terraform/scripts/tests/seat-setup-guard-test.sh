#!/usr/bin/env bash
# Prove seat-setup.sh parses and stays standalone: bash reads the whole script
# without running it, and no line outside a comment names lib/staging-env.sh or
# runs terraform, so the host script cannot read Terraform state. Its behaviour
# is proved by seat-setup-flow-test.py.
#
# Run directly; the deployment's guard suite also runs it.
set -euo pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/seat-setup.sh"

fail() { echo "seat-setup guard test FAILED: $1" >&2; exit 1; }

bash -n "${SCRIPT}" || fail "bash cannot parse the script"
code="$(grep -v '^[[:space:]]*#' "${SCRIPT}" | sed 's/[[:space:]]#.*$//')"
grep -q 'staging-env' <<<"${code}" && fail "the script sources or names lib/staging-env.sh"
grep -q 'terraform' <<<"${code}" && fail "the script invokes terraform"

echo "seat-setup guard test passed (parses; standalone)"
