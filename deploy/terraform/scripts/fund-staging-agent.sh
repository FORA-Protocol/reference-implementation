#!/usr/bin/env bash
# Adds prepaid test money to the smoke agent's TigerBeetle account, so the
# paid articles in the demo feed can actually be bought (the smoke check's
# canary article costs a flat 9.99 EUR per run).
#
# A freshly deployed stack starts with an EMPTY ledger. There is no API to add
# money on purpose: per ADR-009 D2 balance is created by an operator's manual
# credit into TigerBeetle, with ONE narrow exception (the ADR-009 amendment of
# 2026-08-13): an Exchange configured with a welcome credit in this currency
# (EXCHANGE_DEFAULT_AGENT_CREDIT) grants that amount once, at Register, under the
# "service-welcome:" + billing_ref + ":" + currency transfer id.
# This script IS the manual credit for staging — the ledger analogue of
# seed-staging.sh's documented one-time SQL. The commands are printed in full
# before they run, never hidden.
#
# How it works: account and transfer ids in TigerBeetle are derived
# deterministically (low 16 bytes of sha256, little-endian — the same
# derivation as src/exchange/internal/billing/tigerbeetle/ids.go), so this
# script computes them locally and posts one settled credit transfer from a
# staging "liquidity" source account into the agent's account, using the
# `tigerbeetle repl` client inside the running tigerbeetle container over SSH.
#
# Every id also carries the ledger namespace of the agent's seat: the text the
# seat row holds in fora.tenants.ledger_namespace. The Exchange puts a scope in
# front of the business id: nothing for the empty namespace, and a NUL byte and
# then the namespace for any other. It derives sha256(prefix || currency || ":"
# || scope || business id) for an account and sha256(scope || key) for a
# transfer. The NUL byte keeps a namespaced id apart from every id of the empty
# namespace. Bash cannot hold a NUL byte, so the embedded python below adds it.
# The
# script reads that namespace from the database, from the seat row the
# registration's tenant_id points at, through the same operator SQL path the
# seed step uses. There is deliberately no variable to set it by hand: a value
# typed in could fund an account the Exchange never derives. The script refuses
# to run when the registration does not exist, when the seat has no namespace
# (NULL, unassigned), or when the read itself fails. The empty namespace is a
# valid value: the seat that kept the ledger's ids from before namespaces
# existed, and its ids are the unsalted ones.
#
# The agent's account id is derived from its BILLING_REF, not its agent id.
# The billing_ref is a random handle the Exchange mints at Register and stores
# as the agent's registration on the seat it registered with (one reference per
# seat); it is the only string the Exchange ever hashes into an account id. Funding an account derived from the agent id would credit money
# nothing will ever debit. Because the ref is random it cannot be computed
# locally, so this script asks the Exchange for it through the same Register
# RPC the seed step used — Register is idempotent, so re-asking returns the
# already-minted ref and changes nothing.
#
# Safe to re-run: the transfer id is derived from (billing_ref, amount, label),
# so running it again with the same values is a no-op (TigerBeetle rejects the
# duplicate id; the balance is not doubled). To add MORE money later, set a
# new FUND_LABEL (e.g. FUND_LABEL=topup-2026-08-01).
#
# The label "service-welcome" is reserved: its transfer id is
# scope + "service-welcome:" + billing_ref + ":" + currency (no amount in
# the derivation) — the SAME id the Exchange's Register flow derives for the
# tenant-configured welcome credit in that currency
# (billing.WelcomeCreditKey in src/exchange/internal/billing/welcome.go, the Go
# owner of this derivation; a pinned-vector test there breaks when the two sides
# drift). A service-welcome prefund and the service's grant therefore occupy one
# ledger slot per currency: whichever lands first wins and the other is a no-op,
# so an agent is never double-credited. The currency is in the derivation because
# a TigerBeetle transfer id is unique per cluster, not per ledger — without it,
# the EUR and USD grants would share one slot and the second would silently do
# nothing. Every other label — including plain "welcome" — keeps the
# amount-bearing derivation below and stacks deliberately.
#
# Env (all optional):
#   STACK_DIR    default deploy/terraform/stacks/staging-aws
#   BILLING_REF  skip the Register lookup and fund this ref directly. For
#                recovering a specific account; normally leave it unset.
#   AMOUNT       amount to add, decimal string, default 100
#   CURRENCY     ISO 4217 alpha code to fund, default EUR. Sets LEDGER, and is
#                part of the derived account and transfer ids, so funding EUR
#                and funding USD touch two separate accounts.
#   FUND_LABEL   names this top-up, default "initial" — change it to top up again
#   LEDGER       TigerBeetle ledger id. Derived from CURRENCY by default; set it
#                only to override. It MUST be the numeric code of CURRENCY and
#                MUST be one of the stack's billing_ledger tfvar entries — a
#                mismatch would create the account on the wrong ledger and
#                break the Exchange's own account creation with a conflict.
#
# There is deliberately no AGENT_ID setting: the funded account is whichever
# one the key at keys/agent-key.json is registered under — the Register call
# is signed with that key, and the Exchange resolves the caller from the
# signature, not from any name this script could pass.
#
# Usage:
#   deploy/terraform/scripts/fund-staging-agent.sh

set -euo pipefail

. "$(dirname "${BASH_SOURCE[0]}")/lib/staging-env.sh"
. "$(dirname "${BASH_SOURCE[0]}")/lib/agent-registrations.sh"
AMOUNT="${AMOUNT:-100}"
CURRENCY="${CURRENCY:-EUR}"
FUND_LABEL="${FUND_LABEL:-initial}"
# The currency-to-ledger table, the same one the Exchange keeps in
# src/exchange/internal/billing/tigerbeetle/currency.go. LEDGER may be set
# explicitly to override, but it must still name CURRENCY's ledger.
case "${CURRENCY}" in
    EUR) DEFAULT_LEDGER=978 ;;
    USD) DEFAULT_LEDGER=840 ;;
    *)   echo "unsupported CURRENCY '${CURRENCY}' (supported: EUR, USD)" >&2; exit 2 ;;
esac
LEDGER="${LEDGER:-${DEFAULT_LEDGER}}"
if [ "${LEDGER}" != "${DEFAULT_LEDGER}" ]; then
    echo "LEDGER '${LEDGER}' is not the ledger for CURRENCY '${CURRENCY}' (${DEFAULT_LEDGER})" >&2
    exit 2
fi

command -v terraform >/dev/null 2>&1 || { echo "missing: terraform" >&2; exit 2; }
command -v python3 >/dev/null 2>&1 || { echo "missing: python3" >&2; exit 2; }
command -v uv >/dev/null 2>&1 || { echo "missing: uv" >&2; exit 2; }

load_ssh_cmd

# The account handle to fund. Asking Register is a no-op for an agent the seed
# step already registered — it returns the stored ref (ADR-021 D4, "the stored
# id wins"). It fails loudly if the agent was never seeded, which is the right
# outcome: there is no account to fund yet.
if [ -z "${BILLING_REF:-}" ]; then
    echo "== resolve the smoke agent's billing_ref =="
    BILLING_REF="$(
        FORA_STAGING_EXCHANGE_URL="$(tf_out exchange_url)" \
        FORA_STAGING_AGENT_KEY="${KEYS_DIR}/agent-key.json" \
            uv run --project "${REPO_ROOT}/tests/e2e" \
            python "${REPO_ROOT}/tests/e2e/register_staging_agent.py"
    )"
fi
if [ -z "${BILLING_REF}" ]; then
    echo "could not resolve the smoke agent's billing_ref — run seed-staging.sh first" >&2
    exit 2
fi
# Register mints refs with uuid.NewString, so anything else here is not a real
# account handle — most likely stray stdout from the resolver or a mistyped
# override. Without this check the garbage would be sha256'd into a valid-looking
# account id and funded successfully, stranding the money in an account the
# Exchange never debits.
if ! [[ "${BILLING_REF}" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]]; then
    echo "billing_ref does not look like the UUID Register mints: '${BILLING_REF}'" >&2
    exit 2
fi

# The seat's ledger namespace, read from the seat row of this registration.
# Reading and interpreting are two steps on purpose: a failed read (SSH, psql or
# SQL error) refuses here, and only a read that succeeded can say "no such
# registration". The answer is one registration line, in the format
# lib/agent-registrations.sh defines.
# BILLING_REF was checked against the UUID shape above, so it is safe to put in
# the SQL text. billing_ref is unique across registrations, so at most one row
# comes back.
NS_SQL="$(registration_sql "r.billing_ref = '${BILLING_REF}'")"
echo "== resolve the seat ledger namespace (read-only, via ${SSH_CMD[*]}) =="
echo "${NS_SQL}"
if ! NS_ROW="$(remote_psql fora -tA -v ON_ERROR_STOP=1 -c "${NS_SQL}")"; then
    echo "could not read the seat of billing_ref ${BILLING_REF}; nothing was funded" >&2
    exit 2
fi
if [ -z "${NS_ROW}" ]; then
    echo "no registration has billing_ref ${BILLING_REF}; nothing was funded" >&2
    exit 2
fi
read -r REF NS_FIELD SEAT <<< "${NS_ROW}"
if ! registration_namespace "${REF}" "${NS_FIELD}" "${SEAT}"; then
    echo "seat ${SEAT} has no ledger namespace; nothing was funded" >&2
    exit 2
fi
SEAT_NAMESPACE="${REG_NAMESPACE}"

# Derive the ids and the integer amount locally. The Exchange stores amounts
# at asset scale 8 (10^8 minor units per euro — see tigerbeetle_adapter.go),
# and account ids as the little-endian low 16 bytes of
# sha256(prefix || currency || ":" || scope || business id), where scope is
# empty for the empty namespace and NUL + namespace otherwise.
#
# The program is read into a variable and piped, rather than written as a
# heredoc directly inside the "$( ... )" that captures its output. Bash 3.2 —
# which is the bash macOS ships, and what /usr/bin/env bash resolves to on a Mac
# without a newer one installed — misparses that shape: it keeps tracking quotes
# through the heredoc body while looking for the closing parenthesis, and aborts
# the whole script with "unexpected EOF while looking for matching `)'" before a
# single line runs. The read builtin returns non-zero when it stops at end of
# input rather than a delimiter, which is the normal case here, so the || true
# is required under set -e and does not hide a real failure.
read -r -d '' FUND_IDS_PY <<'PY' || true
import hashlib
import sys
from decimal import Decimal, InvalidOperation

billing_ref, amount, label, currency, namespace = sys.argv[1:6]

def tb_id(s: str) -> int:
    return int.from_bytes(hashlib.sha256(s.encode()).digest()[:16], "little")

# The scope the Exchange puts in front of every business id of the seat: empty
# for the empty namespace, otherwise a NUL byte and then the namespace. The
# process prefix is empty on every deployment these scripts fund.
scope = "\0" + namespace if namespace else ""

try:
    minor = Decimal(amount).scaleb(8)
except InvalidOperation:
    sys.exit(f"AMOUNT is not a decimal number: {amount!r}")
if minor != minor.to_integral_value() or minor <= 0:
    sys.exit(f"AMOUNT must be positive with at most 8 decimal places: {amount!r}")

# The currency is part of every account id, because a TigerBeetle id is unique
# per cluster and not per ledger: without it an agent's EUR and USD accounts
# would derive the same id and the second ledger could never create its
# account. Same derivation as the Exchange's AccountID (ids.go), with the seat
# scope in front of the business id:
# sha256(prefix || currency || ":" || scope || business_id).
# The liquidity source is the seat's own platform liquidity account.
print(f"AGENT_ACC={tb_id(f'agent:{currency}:{scope}{billing_ref}')}")
print(f"LIQ_ACC={tb_id(f'platform:{currency}:{scope}liquidity')}")
# The reserved service-welcome label shares its transfer-id slot with the
# Exchange's Register welcome credit for this currency (same derivation as the
# adapter: sha256(scope + "service-welcome:" + ref + ":" + currency);
# billing.WelcomeCreditKey is the Go owner, with a pinned-vector test), so a
# prefund and the service grant can never both apply. Every other label keeps
# the amount-bearing staging derivation, which also carries the currency so one
# label can top up each currency separately, and the scope like every
# transfer id.
if label == "service-welcome":
    print(f"TRANSFER={tb_id(f'{scope}service-welcome:{billing_ref}:{currency}')}")
else:
    print(f"TRANSFER={tb_id(f'{scope}staging-fund:{billing_ref}:{currency}:{amount}:{label}')}")
print(f"MINOR={int(minor)}")
PY
IDS="$(printf '%s' "${FUND_IDS_PY}" | python3 - "${BILLING_REF}" "${AMOUNT}" "${FUND_LABEL}" "${CURRENCY}" "${SEAT_NAMESPACE}")"
eval "${IDS}"

# The four ledger commands, in order:
#
#   1. Create the "liquidity" account — the money source. TigerBeetle is a
#      double-entry ledger: money never appears from nowhere, every credit to
#      one account must be a debit from another. This account is that other
#      side. It starts at zero and goes negative by the amount handed out,
#      which is allowed for it (no spending limit flag) and is the normal
#      shape for an operator funding account.
#   2. Create the agent's account — prepaid: the flag forbids spending more
#      than was put in.
#   3. Move the money from 1 into 2. The only command that changes a balance.
#   4. Read the agent's account back — the check at the bottom of this script
#      parses this answer to confirm the money is really there.
#
# The codes and flags copy the Exchange adapter exactly (ids.go,
# DefaultFlagsForCode: code 1 = agent prepaid account, code 3 = platform
# account). The agent's account normally exists already — Register creates it
# when it mints the billing_ref — so create_accounts here answers "already
# exists" and that is expected, not a failure. It stays in the batch because
# whichever side runs first must win, and the fields match exactly either way.
STMTS=(
    "create_accounts id=${LIQ_ACC} ledger=${LEDGER} code=3 flags=history;"
    "create_accounts id=${AGENT_ACC} ledger=${LEDGER} code=1 flags=debits_must_not_exceed_credits;"
    "create_transfers id=${TRANSFER} debit_account_id=${LIQ_ACC} credit_account_id=${AGENT_ACC} amount=${MINOR} ledger=${LEDGER} code=1;"
    "lookup_accounts id=${AGENT_ACC};"
)

echo "== funding agent account (billing_ref ${BILLING_REF}, seat ${SEAT}, ledger namespace '${SEAT_NAMESPACE}') with ${AMOUNT} ${CURRENCY} (label: ${FUND_LABEL}) =="
echo "== ledger commands (via ${SSH_CMD[*]}) =="
printf '%s\n' "${STMTS[@]}"
echo "=========================================================="

# The repl is interactive-only in this TigerBeetle version (it refuses a
# piped stdin with "ANSI escape sequences not supported"), so each statement
# goes through its non-interactive --command flag instead — which runs
# exactly ONE statement per invocation, hence one repl call per statement,
# all in a single SSH session. Statements are joined with ';' on purpose:
# "already exists" answers are EXPECTED on re-runs (accounts on every run,
# the transfer when this exact top-up already happened), so a failed create
# must not stop the batch — the balance check below is the real verdict.
REPL="sudo docker compose -f ${VM_COMPOSE_FILE} exec -T tigerbeetle /tigerbeetle repl --cluster=0 --addresses=3000"
REMOTE=""
for stmt in "${STMTS[@]}"; do
    REMOTE+="${REPL} --command=\"${stmt}\"; "
done
REPL_OUT="$("${SSH_CMD[@]}" "${REMOTE}" 2>&1)"
echo "${REPL_OUT}"

# The lookup at the end of the batch reports the agent account as it is NOW.
# credits_posted must be > 0 (money arrived, this run or an earlier one);
# print the spendable balance so the operator knows how many smoke runs are
# left. Exits non-zero if the account is missing or still empty. The output
# is handed over via the environment — never spliced into the code.
REPL_OUT="${REPL_OUT}" CURRENCY="${CURRENCY}" python3 - <<'PY'
import os
import re
import sys
from decimal import Decimal

out = os.environ["REPL_OUT"]
def field(name: str) -> Decimal:
    m = re.search(rf'"{name}":\s*"?(\d+)"?', out)
    if m is None:
        sys.exit(f"could not find {name} in the ledger answer — funding NOT confirmed")
    return Decimal(m.group(1))

balance = (field("credits_posted") - field("debits_posted")).scaleb(-8)
if field("credits_posted") <= 0:
    sys.exit("agent account still has no money — funding FAILED")
print(f"agent balance is now {balance.normalize():f} {os.environ['CURRENCY']}")
PY
