#!/bin/bash
# Issues Elasticsearch's HTTP certificate at stack-up with elasticsearch-certutil,
# the tool a deployment's private search index takes its certificates from: a CA
# of the index's own and one certificate for the name elasticsearch, signed by it.
# The Broker pins that CA (BROKER_ES_CA_FILE) the way a deployment pins its
# index's, and nothing else in the stack trusts it.
#
# Writes one volume per consumer, so each mounts only what it needs:
#
#   $CA_DIR/ca.crt              the CA certificate, for the index's clients.
#   $CERT_DIR/elasticsearch.crt
#   $CERT_DIR/elasticsearch.key Elasticsearch's certificate and key; only
#                               Elasticsearch mounts this volume, and the key is
#                               readable by its user alone.
#
# The CA's key stays in a directory deleted on exit: nothing else is ever issued
# from it. Re-issues on every run; `make e2e-down` removes both volumes.
set -euo pipefail

. "$(dirname "$0")/install.sh"

CA_DIR="${CA_DIR:-/es-ca}"
CERT_DIR="${CERT_DIR:-/es-tls}"
# The user Elasticsearch's image runs as (uid 1000, group 0).
ES_OWNER="${ES_OWNER:-1000:0}"
CERTUTIL=/usr/share/elasticsearch/bin/elasticsearch-certutil

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# 30 days covers a stack left up for debugging.
"$CERTUTIL" ca --pem --days 30 --out "$work/ca.zip" --silent
unzip -q "$work/ca.zip" -d "$work"
"$CERTUTIL" cert --pem --days 30 --ca-cert "$work/ca/ca.crt" --ca-key "$work/ca/ca.key" \
    --name elasticsearch --dns elasticsearch --out "$work/cert.zip" --silent
unzip -q "$work/cert.zip" -d "$work"

mkdir -p "$CA_DIR" "$CERT_DIR"
install_public "$work/ca/ca.crt" "$CA_DIR/ca.crt"
install_public "$work/elasticsearch/elasticsearch.crt" "$CERT_DIR/elasticsearch.crt"
install_key "$work/elasticsearch/elasticsearch.key" "$CERT_DIR/elasticsearch.key" "$ES_OWNER"

echo "es-certs: wrote $CA_DIR/ca.crt and Elasticsearch's certificate and key"
