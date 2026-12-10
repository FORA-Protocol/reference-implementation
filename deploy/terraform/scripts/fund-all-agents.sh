#!/usr/bin/env bash
# Adds prepaid test money to EVERY registered agent's account — the sweep
# variant of fund-staging-agent.sh, for demo sessions where people sign up
# through the Identity Service and their fresh agents need a balance without
# a per-agent command.
#
# Per the operator-mediated balance policy this stays operator tooling: the
# operator runs it and the commands are printed before they run. The one
# service-side credit that exists is the tenant-configured default credit the
# Register flow grants a new agent (ADR-009 amendment 2026-08-13, disabled at
# the default of 0). This sweep ADDS money on top of that grant: an agent that
# was granted 1 EUR at Register and is then swept for 100 EUR ends at 101 EUR.
# It is safe to re-run at any moment — during a demo, on a loop: the transfer
# id is derived from (billing_ref, currency, amount, label), so agents already
# funded in this currency under the same label AND amount are no-ops while newly
# signed-up agents get their money. To top everyone up a second time, change
# FUND_LABEL or AMOUNT.
#
# It funds ONE currency per run — the one CURRENCY names (default EUR). A
# deployment billing in two currencies is swept twice, once per currency: each
# currency is a separate ledger and a separate account, so there is nothing to
# combine and no way to fund both in one transfer.
#
# Do NOT set FUND_LABEL=service-welcome here. That reserved label derives its
# transfer id from the billing ref alone, with no amount in it, and shares one
# ledger slot with the Register grant (see fund-staging-agent.sh). The sweep
# can never claim that slot first — it finds agents by reading billing_ref
# from fora.agent_registrations, and a billing ref only exists after Register, which is
# exactly when the grant takes the slot. Every sweep transfer would be
# rejected as a duplicate id while the script still reported success, because
# its verification only requires credits_posted > 0 and the grant already
# satisfies that. The label stays reachable for its one real use: prefunding a
# named agent through fund-staging-agent.sh before a manual activation.
#
# How it works: reads every billing_ref from the Exchange's
# fora.agent_registrations table over SSH (the same documented operator-SQL path
# the seed step uses, read-only here), together with its seat and the seat's
# ledger namespace (fora.tenants.ledger_namespace), then runs
# fund-staging-agent.sh once per reference with BILLING_REF set. All ledger
# mechanics, validation, the namespace lookup and derivation, and the balance
# check are in that script, in one place. An agent registers with each seat
# separately and holds one billing_ref per seat, so an agent registered on two
# seats is funded once on each, each time under that seat's namespace. The sweep
# covers every seat of the deployment.
#
# A registration whose seat has no ledger namespace (NULL, unassigned) is
# reported as "seat <tenant_id> has no ledger namespace; skipped" and is not
# funded: there is no namespace the Exchange would derive its account under,
# and funding it under another namespace would strand the money. A skipped
# registration makes the sweep exit non-zero at the end, after the other
# registrations are funded.
#
# Env (all optional):
#   STACK_DIR    default deploy/terraform/stacks/staging-aws
#   AMOUNT       amount to add per agent, default 100
#   CURRENCY     the ISO 4217 alpha code to fund, default EUR. Passed through to
#                fund-staging-agent.sh, which derives that currency's ledger.
#                Run the sweep once per currency you bill in.
#   FUND_LABEL   names this sweep, default "initial" — the same default
#                fund-staging-agent.sh uses; change it to top up again
#   LEDGER       passed through to fund-staging-agent.sh, which defaults it from
#                CURRENCY; set it only to override
#
# Usage:
#   deploy/terraform/scripts/fund-all-agents.sh

set -euo pipefail

. "$(dirname "${BASH_SOURCE[0]}")/lib/staging-env.sh"
. "$(dirname "${BASH_SOURCE[0]}")/lib/agent-registrations.sh"
FUND_LABEL="${FUND_LABEL:-initial}"
CURRENCY="${CURRENCY:-EUR}"

command -v terraform >/dev/null 2>&1 || { echo "missing: terraform" >&2; exit 2; }

load_ssh_cmd

# One line per registration, in the format lib/agent-registrations.sh defines.
# A failed read stops the script (set -e).
LIST_SQL="$(registration_sql)"
echo "== list registered agents (read-only, via ${SSH_CMD[*]}) =="
echo "${LIST_SQL}"
REFS="$(remote_psql fora -tA -v ON_ERROR_STOP=1 -c "${LIST_SQL}")"

if [ -z "${REFS}" ]; then
    echo "no agent has a billing_ref yet — nothing to fund (agents get one at Register)"
    exit 0
fi

# Into an array FIRST, then loop over the array: the child runs ssh, and
# ssh forwards its stdin to the remote command — a loop feeding refs through
# its own stdin would have the remaining refs eaten by the first child,
# ending the sweep after one agent while still reporting success. This
# read-loop is safe because it runs no child; it only fills the array.
# (Built without mapfile on purpose — macOS ships bash 3.2.)
AGENT_REFS=()
SKIPPED=0
while read -r ref ns seat; do
    if ! registration_namespace "${ref}" "${ns}" "${seat}"; then
        echo "seat ${seat} has no ledger namespace; skipped (billing_ref ${ref})" >&2
        SKIPPED=$((SKIPPED + 1))
        continue
    fi
    AGENT_REFS+=("${ref}")
done <<< "${REFS}"
COUNT="${#AGENT_REFS[@]}"
echo "found ${COUNT} agent account(s) to fund, ${SKIPPED} skipped; funding each in ${CURRENCY} with label '${FUND_LABEL}'"

FAILED=0
# The ${a[@]+...} form keeps an empty array (every seat skipped) from tripping
# set -u on bash 3.2.
for ref in ${AGENT_REFS[@]+"${AGENT_REFS[@]}"}; do
    echo
    echo "──── agent ${ref} ────"
    # fund-staging-agent.sh validates the ref shape, prints the ledger
    # commands, posts the idempotent transfer, and verifies the balance.
    # stdin is closed explicitly so the child's ssh cannot read the
    # operator's terminal.
    if ! BILLING_REF="${ref}" FUND_LABEL="${FUND_LABEL}" CURRENCY="${CURRENCY}" \
        "$(dirname "${BASH_SOURCE[0]}")/fund-staging-agent.sh" < /dev/null; then
        echo "FAILED for ${ref} — continuing with the rest" >&2
        FAILED=$((FAILED + 1))
    fi
done

echo
if [ "${FAILED}" -gt 0 ]; then
    echo "sweep finished: ${FAILED} of ${COUNT} account(s) FAILED — see above" >&2
    exit 1
fi
if [ "${SKIPPED}" -gt 0 ]; then
    echo "sweep finished: ${COUNT} account(s) funded, ${SKIPPED} skipped because their seat has no ledger namespace" >&2
    exit 1
fi
echo "sweep finished: all ${COUNT} account(s) funded in ${CURRENCY} (label '${FUND_LABEL}')"
