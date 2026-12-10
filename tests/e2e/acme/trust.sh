#!/bin/sh
# Writes the e2e stack's trust anchor at stack-up: the root of the ACME CA that
# issues every certificate the stack's TLS endpoint serves. The CA is Pebble (the
# pebble service in docker-compose.e2e.yml), which makes a new root each time it
# starts, so the root is read from Pebble's management interface and never
# committed. A deployment's clients trust its public CA through their system
# roots instead.
#
# Writes, on the tls-ca volume every client mounts read-only:
#
#   $CA_DIR/ca.pem          the root alone: NODE_EXTRA_CA_CERTS adds it to Node's
#                           built-in roots, and the harness builds a context that
#                           trusts nothing else from it.
#   $CA_DIR/ca-bundle.pem   the system root bundle with the root appended, for the
#                           SSL_CERT_FILE consumers. That setting replaces the
#                           default bundle file. Go and OpenSSL still read their
#                           certificate directory beside it, but httpx reads
#                           nothing else, so pointing it at ca.pem alone would
#                           leave the Python runner without a public root.
#
# Pebble's management interface serves under the test certificate its image
# ships, signed by the CA its image ships beside it ($PEBBLE_CA), which the
# acme-ca volume carries. Pebble takes a moment to listen after it starts, so the
# read is retried until it answers.
set -eu

. "$(dirname "$0")/install.sh"

CA_DIR="${CA_DIR:-/tls-ca}"
PEBBLE_CA="${PEBBLE_CA:-/acme-ca/pebble.minica.pem}"
ROOT_URL="${ROOT_URL:-https://pebble:15000/roots/0}"
SYSTEM_BUNDLE="${SYSTEM_BUNDLE:-/etc/ssl/certs/ca-certificates.crt}"

root="$(mktemp)"
bundle="$(mktemp)"
trap 'rm -f "$root" "$bundle"' EXIT
curl --fail --silent --show-error --retry 30 --retry-delay 1 --retry-all-errors \
    --cacert "$PEBBLE_CA" "$ROOT_URL" -o "$root"
grep -q 'BEGIN CERTIFICATE' "$root"
cat "$SYSTEM_BUNDLE" "$root" >"$bundle"

mkdir -p "$CA_DIR"
# World-readable: the Go services run as a non-root user.
install_public "$root" "$CA_DIR/ca.pem"
install_public "$bundle" "$CA_DIR/ca-bundle.pem"

echo "acme-trust: wrote $CA_DIR/ca.pem and $CA_DIR/ca-bundle.pem from $ROOT_URL"
