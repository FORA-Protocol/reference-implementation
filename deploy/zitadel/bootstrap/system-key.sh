#!/usr/bin/env sh
# system-key.sh PRIVATE PUBLIC — the Zitadel System API key pair, the one way
# every stack makes it: deploy/terraform/scripts/gen-keys.sh for a deployment,
# local-system-key.sh for a laptop or end-to-end stack.
#
#   PRIVATE  an RSA-3072 key, made once and then kept while it is a non-empty
#            0600 file (ensure_private_key stops the script on anything else):
#            Zitadel verifies System API tokens against its public half for as
#            long as the stack lives.
#            It is written by write_private_key (scripts/lib/private-key.sh,
#            which the stacks' containers mount at /scripts/lib), owner-only
#            and renamed into place only once it is whole, so an interrupted
#            run never leaves a partial key that a later run would keep.
#   PUBLIC   its public half, derived again on every run, so the file Zitadel
#            reads can never describe another key.
#
# Exit codes: 0 ok, 2 usage, 1 a key path ensure_private_key refuses or a key
# write_private_key cannot write, anything else from openssl.
set -eu
. "$(dirname "$0")/../../../scripts/lib/private-key.sh"

[ "$#" = 2 ] || { echo "usage: system-key.sh PRIVATE PUBLIC" >&2; exit 2; }
private="$1"
public="$2"

ensure_private_key "$private" openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:3072
openssl pkey -in "$private" -pubout -out "$public.tmp"
chmod 0644 "$public.tmp"
mv "$public.tmp" "$public"
