#!/usr/bin/env bash
# Seat setup: create one seat of the deployment, configure the shared
# deployment for it, check it from outside and activate it; or suspend, resume
# or rotate the keys of a seat that exists.
#
# The operator runs this ON THE HOST, as root, after the seat's DNS is ready.
# STANDALONE on purpose: bash, docker, flock, timeout and python3, nothing else. It
# never reads Terraform state or outputs; every deployment value it needs is in
# the installed compose file.
#
# setup runs these phases, in order:
#
#   prepare      fora-seat prepare in the compose service seat-setup, with
#                every argument after the subcommand passed through: create
#                the seat pending (or find it), its key file once, the DNS
#                check, the seat's proxy site file and its Broker entry
#                when it has none: BLOCKED for a pending seat, VERIFIED for
#                an active one. Its last stdout line is the JSON result; this script
#                reads current_seat and console_hostname from it.
#   validate     caddy validate of the whole proxy configuration, in the
#                running Caddy. A failure stops the run before the reload, so
#                the running proxy keeps its configuration.
#   reload       caddy reload: the same process takes the seat's site file.
#   bootstrap    the Zitadel bootstrap's tenant mode, which creates or updates
#                the seat's console client in the publishers' instance and
#                writes the seat's credentials file. Its container is the only
#                one that gets the publishers' instance token, as a read-only
#                mount of its file, never as a value on a command line.
#   activate     fora-seat activate: the checks from outside, then pending to
#                active and the Broker entry VERIFIED.
#
# The current seat (the Exchange's own domain) skips validate, reload and
# bootstrap: its site blocks and its console client belong to the template and
# the ordinary bootstrap.
#
# suspend, resume and rotate run the fora-seat subcommand of the same name with
# every argument passed through. status does too: it prints the seat as stored,
# its status, when and why that was set, its signing key and its key history,
# and changes nothing.
#
# One run per seat at a time: the run holds flock on the seat's lock file for
# its whole length. status only reads, so it takes no lock and answers while
# another run holds the seat. A second run for a seat that is locked exits 3 and changes
# nothing. No phase inherits the lock's file descriptor, because a killed run's
# container keeps running in the Docker daemon whatever this script holds. That
# container is serialized by fora-seat itself: each run holds the seat's run
# lock (<seat>.run.lock, another file) until it ends, and a later run waits
# for it at most 30 seconds, then exits 4 and changes nothing.
#
# Each phase has a deadline: prepare 3 min, validate 1 min, reload 1 min,
# bootstrap 5 min, activate, suspend, resume, rotate and status 5 min each. A phase
# that does not finish in time is stopped.
#
# Usage:
#   seat-setup.sh setup --tenant <id> --domain <host> --console-hostname <host>
#       --public-address <ip> [--public-address <ip>] [--broker-exchange-id <id>]
#       [--allow-broker-relay] [--activate-new-agents]
#       [--terms-uri <uri>] [--terms-digest <digest>] [--default-credits <json>]
#   seat-setup.sh suspend --tenant <id> --reason <text>
#   seat-setup.sh resume --tenant <id> --reason <text>
#   seat-setup.sh rotate --tenant <id> [--publish-only | --switch | --retire | --revoke <ref>]
#   seat-setup.sh status --tenant <id>
#
# Exit: 0 done; 2 bad usage or a missing prerequisite, before any phase; 3
# another run holds the seat; 4 a phase's deadline expired; otherwise the
# failing phase's own status (fora-seat: 1 a failed step, 2 bad input or a
# conflict, 4 its own deadline). A failure names the phase on stderr.

set -euo pipefail

COMPOSE=(docker compose -p fora -f /opt/fora/docker-compose.yml)
SEAT_DIR="/var/lib/fora/seats"
# The bootstrap directory bootstrap-identity.sh uploads, and the publishers'
# instance token it keeps.
BOOTSTRAP_DIR="/opt/fora/zitadel-bootstrap"
# The key writer bootstrap.sh sources, which bootstrap-identity.sh uploads.
BOOTSTRAP_LIB_DIR="/opt/fora/zitadel-bootstrap-lib"
PUBLISHERS_DIR="/opt/fora/zitadel-publishers"
CURL_IMAGE="curlimages/curl:8.11.1"
NETWORK="fora_default"
deadline_prepare=180
deadline_caddy=60
deadline_bootstrap=300
deadline_seat=300

refuse() { echo "seat-setup: $*" >&2; exit 2; }
usage() { refuse "usage: seat-setup.sh setup|suspend|resume|rotate|status --tenant <id> [the flags of fora-seat prepare, suspend, resume or rotate]"; }

[ $# -ge 1 ] || usage
cmd="$1"
shift
case "${cmd}" in
    setup | suspend | resume | rotate | status) ;;
    *) usage ;;
esac
args=("$@")
tenant=""
while [ $# -gt 0 ]; do
    case "$1" in
        --tenant | -tenant) tenant="${2:-}"; shift ;;
        --tenant=* | -tenant=*) tenant="${1#*=}" ;;
    esac
    shift
done
# The tenant id names the lock file, so it must be a plain file name.
case "${tenant}" in
    "" | .* | *[!A-Za-z0-9._-]*) refuse "--tenant must be letters, digits, '.', '_' and '-', not '${tenant}'" ;;
esac
for tool in docker flock timeout python3; do
    command -v "${tool}" >/dev/null 2>&1 || refuse "missing: ${tool}"
done

if [ "${cmd}" != status ]; then
    lock="${SEAT_DIR}/locks/${tenant}.lock"
    { exec 9>>"${lock}"; } 2>/dev/null || refuse "cannot open ${lock}: run as root, on a host with the seat directory"
    flock -n 9 || { echo "seat-setup: another run for seat ${tenant} holds ${lock}; nothing changed" >&2; exit 3; }
fi
work="$(mktemp -d)"
trap 'exec 9>&-; rm -rf "${work}"' EXIT

# phase <name> <seconds> <command...> — runs the command under its deadline,
# without the lock's descriptor. Its stdout is kept in ${work}/out and printed
# after it. A failure ends the run with the phase's status, 4 for the deadline.
phase() {
    local name="$1" limit="$2" status=0
    shift 2
    echo "== ${name} ==" >&2
    timeout -k 10 "${limit}" "$@" >"${work}/out" 9>&- || status=$?
    cat "${work}/out"
    case "${status}" in
        0) return 0 ;;
        124 | 137)
            echo "seat-setup: phase ${name} did not finish within its deadline of ${limit}s" >&2
            exit 4 ;;
        *)
            echo "seat-setup: phase ${name} failed (exit ${status})" >&2
            exit "${status}" ;;
    esac
}

# json_field <key>... — the value at that path in the JSON on stdin: a string
# as it is, a boolean as true or false, anything else (or no such key) empty.
json_field() {
    python3 -c 'import json, sys
v = json.load(sys.stdin)
for k in sys.argv[1:]:
    v = v.get(k) if isinstance(v, dict) else None
print(str(v).lower() if isinstance(v, bool) else v if isinstance(v, str) else "")' "$@"
}

seat() { # seat <deadline> <subcommand> <args...>
    local limit="$1" sub="$2"
    shift 2
    phase "${sub}" "${limit}" "${COMPOSE[@]}" run --rm -T --user 0 seat-setup "${sub}" "$@"
}

if [ "${cmd}" != setup ]; then
    seat "${deadline_seat}" "${cmd}" "${args[@]}"
    exit 0
fi

seat "${deadline_prepare}" prepare "${args[@]}"
result="$(tail -n 1 "${work}/out")"
current="$(json_field current_seat <<<"${result}" 2>/dev/null || true)"
case "${current}" in true | false) ;; *) current="" ;; esac
[ -n "${current}" ] || { echo "seat-setup: phase prepare printed no result line with current_seat" >&2; exit 1; }

if [ "${current}" = false ]; then
    console_hostname="$(json_field console_hostname <<<"${result}")"
    [ -n "${console_hostname}" ] || { echo "seat-setup: phase prepare reported no console hostname" >&2; exit 1; }
    issuer="$("${COMPOSE[@]}" config --format json 9>&- | json_field services console environment CONSOLE_OIDC_ISSUER)"
    [ -n "${issuer}" ] || refuse "the installed compose file runs no console with CONSOLE_OIDC_ISSUER, so the seat's console client cannot be made"
    [ -f "${BOOTSTRAP_DIR}/bootstrap.sh" ] || refuse "missing ${BOOTSTRAP_DIR}/bootstrap.sh: run bootstrap-identity.sh first"
    [ -f "${BOOTSTRAP_LIB_DIR}/private-key.sh" ] || refuse "missing ${BOOTSTRAP_LIB_DIR}/private-key.sh: run bootstrap-identity.sh first"
    [ -s "${PUBLISHERS_DIR}/bootstrap.pat" ] || refuse "missing ${PUBLISHERS_DIR}/bootstrap.pat: run bootstrap-identity.sh first"
    issuer_host="${issuer#*://}"
    issuer_host="${issuer_host%%/*}"

    phase validate "${deadline_caddy}" "${COMPOSE[@]}" exec -T caddy caddy validate --config /etc/caddy/Caddyfile
    phase reload "${deadline_caddy}" "${COMPOSE[@]}" exec -T caddy caddy reload --config /etc/caddy/Caddyfile
    # --init: the shell would be PID 1 and ignore the TERM a deadline sends.
    phase bootstrap "${deadline_bootstrap}" docker run --rm --init --entrypoint sh --user 0 --network "${NETWORK}" \
        -v "${PUBLISHERS_DIR}/bootstrap.pat:/publishers/bootstrap.pat:ro" -v "${SEAT_DIR}/console:/console-oidc" -v "${BOOTSTRAP_DIR}:/zitadel:ro" -v "${BOOTSTRAP_LIB_DIR}:/scripts/lib:ro" \
        -e ZITADEL_INSTANCE_ROLE=tenant -e ZITADEL_BASE_URL=http://zitadel:8080 \
        -e "ZITADEL_INSTANCE_HOST=${issuer_host}" -e ZITADEL_PAT_FILE=/publishers/bootstrap.pat \
        -e "TENANT_ID=${tenant}" -e "TENANT_CONSOLE_ORIGIN=https://${console_hostname}" \
        -e CONSOLE_OUT_DIR=/console-oidc -e WAIT_SECONDS=60 \
        "${CURL_IMAGE}" /zitadel/bootstrap.sh
fi

seat "${deadline_seat}" activate --tenant "${tenant}"
echo "seat-setup: seat ${tenant} set up" >&2
