#!/bin/sh
# Issues the certificates of the stack's internal TLS listeners at stack-up, as
# a deployment's private CA does (deploy/terraform/modules/compose-stack/
# internal_tls.tf): a CA of the stack's own, and one certificate per listener
# for the service name its clients dial, signed by it. A client of such a
# listener trusts that CA alone, through the setting the listener's client
# reads, as on a deployment; nothing else in the stack trusts it.
#
# Usage: certs.sh <name> <path> [<name> <path> ...], one pair per listener: the
# DNS name its certificate is for, and the path its certificate and key are
# written to, without the extension, on a volume only that service mounts. The
# key is readable by the service's user alone. The CA certificate goes to
# $CA_DIR/ca.pem, for the listeners' clients.
#
# The CA's key stays in a directory deleted on exit: nothing else is ever issued
# from it. Re-issues on every run.
set -eu

. "$(dirname "$0")/install.sh"

CA_DIR="${CA_DIR:-/internal-ca}"
# The user the distroless service images run as.
SERVICE_OWNER="${SERVICE_OWNER:-65532:65532}"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# 30 days covers a stack left up for debugging.
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 30 \
    -subj "/CN=FORA e2e internal CA" -keyout "$work/ca.key" -out "$work/ca.pem" 2>/dev/null

# issue <name> <path>: a certificate for the DNS name <name>, for server
# authentication only, written to <path>.crt with its key at <path>.key.
issue() {
    openssl req -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -subj "/CN=$1" \
        -keyout "$work/leaf.key" -out "$work/leaf.csr" 2>/dev/null
    printf 'subjectAltName=DNS:%s\nextendedKeyUsage=serverAuth\nkeyUsage=digitalSignature\n' "$1" > "$work/leaf.ext"
    openssl x509 -req -in "$work/leaf.csr" -CA "$work/ca.pem" -CAkey "$work/ca.key" -CAcreateserial \
        -days 30 -extfile "$work/leaf.ext" -out "$work/leaf.crt" 2>/dev/null
    mkdir -p "$(dirname "$2")"
    install_public "$work/leaf.crt" "$2.crt"
    install_key "$work/leaf.key" "$2.key" "$SERVICE_OWNER"
    echo "internal-tls: wrote $2.crt and $2.key for $1"
}

[ $# -gt 0 ] && [ $(($# % 2)) -eq 0 ] || { echo "usage: certs.sh <name> <path> [<name> <path> ...]" >&2; exit 2; }
while [ $# -gt 0 ]; do
    issue "$1" "$2"
    shift 2
done

mkdir -p "$CA_DIR"
install_public "$work/ca.pem" "$CA_DIR/ca.pem"
echo "internal-tls: wrote $CA_DIR/ca.pem"
