#!/bin/sh
# Obtains a mail server's certificate at stack-up, over ACME, from the stack's
# CA (Pebble), the way a mail host obtains its own before its mail server starts.
#
# MAIL_DOMAIN is the mail server's name. The script runs as a one-shot that
# holds that network name while it runs and finishes before the mail server
# starts. So when Pebble validates the name, it finds this container at the
# name and fetches the HTTP-01 challenge from it on port 80, the way a public CA
# reaches the host a name points at. No other container answers to the name
# yet.
#
# lego writes, on the volume only the mail server and this one-shot mount:
#
#   $CERT_DIR/certificates/$MAIL_DOMAIN.crt   the certificate and its issuer, as served
#   $CERT_DIR/certificates/$MAIL_DOMAIN.key   its private key
#
# A certificate already on the volume is kept: a stack brought up again reuses
# it, and the name then belongs to the running mail server, which answers no
# challenge. Pebble's ACME directory serves under the test certificate its image
# ships; LEGO_CA_CERTIFICATES names the CA that signed it.
set -eu

: "${MAIL_DOMAIN:?MAIL_DOMAIN names the mail server the certificate is for}"
CERT_DIR="${CERT_DIR:-/certs}"
SERVER="${SERVER:-https://pebble:14000/dir}"

if [ -s "$CERT_DIR/certificates/$MAIL_DOMAIN.crt" ] && [ -s "$CERT_DIR/certificates/$MAIL_DOMAIN.key" ]; then
    echo "mail-certificate: keeping the certificate on the volume"
    exit 0
fi
exec /lego run --accept-tos --server "$SERVER" --domains "$MAIL_DOMAIN" --http --path "$CERT_DIR"
