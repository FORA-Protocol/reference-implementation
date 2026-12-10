#!/bin/sh
# Mints the publisher console's Ed25519 signing key for a local or end-to-end
# stack. It is NOT a deployment step: a real deployment generates the key once
# and keeps it in its secret store (see the console's deployment document).
#
# The key is a service key (scripts/lib/private-key.sh, mounted at /scripts/lib
# in the container): root owns it and the console's group, 65532, the nonroot
# user of its distroless image, reads it, so the console cannot write the key
# it reads.
#
# Idempotent: an existing service key is left alone, so restarting the stack
# does not invalidate signatures the Exchange has already learned; anything
# else at its path stops the script (ensure_service_key).
set -eu
. "$(dirname "$0")/../../scripts/lib/private-key.sh"

KEY_DIR="${KEY_DIR:-/keys}"
KEY_FILE="$KEY_DIR/console-signing-key.pem"

mkdir -p "$KEY_DIR"
ensure_service_key "$KEY_FILE" openssl genpkey -algorithm ed25519
