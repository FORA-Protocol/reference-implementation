#!/usr/bin/env python3
"""Run fund-staging-agent.sh over stubbed Terraform, uv and SSH, against real
PostgreSQL 16 holding the real Exchange schema (every migration, applied in
order), through postgres_testbed.

The script reads the ledger namespace of the funded registration's seat from
fora.tenants and derives every ledger id with it. The pinned vectors in
ledger-id-derivation-test.py prove the derivation. They cannot prove that the
script refuses to post anything when the seat cannot be resolved, so these
tests drive the whole script through each path:

  - a missing registration, a seat with a NULL namespace and a failed read all
    refuse, and no ledger command reaches the VM;
  - the empty namespace and "tenant-x:" both proceed, and the ledger commands
    carry the ids the Exchange derives for that seat.

The SSH stub sends the fora-db call to psql in the test container and answers
each tigerbeetle repl call with a canned account, so the balance check at the
end of the script passes. No ledger runs here: what is under test is which ids
the script posts, not what TigerBeetle does with them.

The sweep (fund-all-agents.sh) and the balance report (agent-balances.sh) read
the namespace in their own listing query. One test each proves that a seat with
a NULL namespace is reported and skipped while the other seat is still served
under its own namespace.

Run directly; requires Docker. Never connects to AWS or a deployment.
"""

import json
from pathlib import Path
import subprocess
import tempfile
import unittest

import postgres_testbed as pg

SCRIPTS = Path(__file__).resolve().parents[1]
SCRIPT = SCRIPTS / "fund-staging-agent.sh"
SWEEP = SCRIPTS / "fund-all-agents.sh"
BALANCES = SCRIPTS / "agent-balances.sh"
MIGRATIONS = SCRIPTS.parents[2] / "src/exchange/internal/db/migrations"

REF = "00000000-0000-4000-8000-000000000000"
# The ids ledger-id-derivation-test.py pins (and the Exchange's Go tests pin)
# for REF in EUR: the unsalted ones for the empty namespace, and the ones for
# the namespace "tenant-x:".
UNSALTED = {
    "agent": 61740688024638721964878053374359432155,
    "liquidity": 329437178540122795680299142206267258359,
    "welcome": 106424205941705102778718495573608357111,
}
TENANT_X = {
    "agent": 311098918444558027392642939420885617453,
    "liquidity": 59760601018796903276770518681510729796,
    "welcome": 43166241241749356999864120070836824863,
}

TERRAFORM = """import sys
print({"vm_public_ip": "192.0.2.1"}[sys.argv[-1]], end="")
"""
# Every remote command is logged. TEST_SSH_FAIL makes the database read fail
# the way a dropped connection does. A repl call answers with one funded
# account, which is all the script's balance check reads.
SSH = (
    """import json, os, sys
command = sys.argv[-1]
with open(os.environ["TEST_SSH_LOG"], "a") as log:
    log.write(json.dumps(command) + "\\n")
if "tigerbeetle repl" in command:
    print('{"id": "1", "credits_posted": "10000000000", "debits_posted": "0"}')
    sys.exit(0)
if os.environ.get("TEST_SSH_FAIL"):
    sys.exit(255)
"""
    + pg.FORA_DB_RELAY
)

# The insert trigger gives every new seat tenant_id || ':' when the insert names
# no value or NULL, so NULL can exist only on a row that predates the column.
# The UPDATE after each insert sets the namespace under test, NULL included,
# the way such an older row holds it.
ARRANGE = f"""
INSERT INTO fora.agents (agent_id, public_key) VALUES ('agent.example', '\\x00');
INSERT INTO fora.tenants (tenant_id, domain, ed25519_key_ref) VALUES
  ('tenant-x', 'exchange-x.example', 'exchange-primary');
UPDATE fora.tenants SET ledger_namespace = %s WHERE tenant_id = 'tenant-x';
INSERT INTO fora.agent_registrations (tenant_id, agent_id, billing_ref)
VALUES ('tenant-x', 'agent.example', '{REF}');
"""
# A second seat with no namespace, and a registration on it.
UNASSIGNED_REF = "11111111-1111-4111-8111-111111111111"
ARRANGE_UNASSIGNED = f"""
INSERT INTO fora.tenants (tenant_id, domain, ed25519_key_ref) VALUES
  ('tenant-unassigned', 'exchange-u.example', 'exchange-primary');
UPDATE fora.tenants SET ledger_namespace = NULL WHERE tenant_id = 'tenant-unassigned';
INSERT INTO fora.agent_registrations (tenant_id, agent_id, billing_ref)
VALUES ('tenant-unassigned', 'agent.example', '{UNASSIGNED_REF}');
"""


class FundStagingAgent(unittest.TestCase):
    container: str

    @classmethod
    def setUpClass(cls):
        cls.container = pg.start("fora-fund-test", cls.addClassCleanup)
        pg.migrate_template(cls.container, "fora", MIGRATIONS)

    def setUp(self):
        pg.reset(self.container, "fora")
        self.temp = tempfile.TemporaryDirectory(prefix="fund-staging-agent-test-")
        self.addCleanup(self.temp.cleanup)
        work = Path(self.temp.name)
        self.ssh_log = work / "ssh.log"
        self.env = pg.operator_env(
            work,
            self.container,
            TEST_SSH_LOG=str(self.ssh_log),
            BILLING_REF=REF,
            FUND_LABEL="service-welcome",
        )
        pg.install(work, "terraform", TERRAFORM)
        pg.install(work, "ssh", SSH)
        pg.install(work, "uv", "raise SystemExit('uv is not used when BILLING_REF is set')\n")

    def seat(self, namespace_sql):
        pg.psql(self.container, "fora", ARRANGE % namespace_sql)

    def fund(self, status, script=SCRIPT):
        result = subprocess.run(
            ["bash", str(script)], env=self.env, text=True, capture_output=True, timeout=60
        )
        self.assertEqual(result.returncode, status, result.stdout + result.stderr)
        return result

    def ledger_commands(self):
        if not self.ssh_log.exists():
            return []
        commands = [json.loads(line) for line in self.ssh_log.read_text().splitlines()]
        return [c for c in commands if "tigerbeetle repl" in c]

    def assert_refused(self, message):
        result = self.fund(status=2)
        self.assertIn(message, result.stderr)
        self.assertIn("nothing was funded", result.stderr)
        self.assertEqual(self.ledger_commands(), [])

    def assert_funded_with(self, ids):
        self.fund(status=0)
        [batch] = self.ledger_commands()
        self.assertIn(f"create_accounts id={ids['liquidity']} ledger=978 code=3", batch)
        self.assertIn(f"create_accounts id={ids['agent']} ledger=978 code=1", batch)
        self.assertIn(
            f"create_transfers id={ids['welcome']} debit_account_id={ids['liquidity']} "
            f"credit_account_id={ids['agent']} ",
            batch,
        )

    def test_missing_registration_refuses(self):
        self.assert_refused(f"no registration has billing_ref {REF}")

    def test_null_namespace_refuses(self):
        self.seat("NULL")
        self.assert_refused("seat tenant-x has no ledger namespace")

    def test_failed_lookup_refuses(self):
        self.seat("'tenant-x:'")
        self.env["TEST_SSH_FAIL"] = "1"
        self.assert_refused(f"could not read the seat of billing_ref {REF}")

    def test_empty_namespace_derives_the_unsalted_ids(self):
        self.seat("''")
        self.assert_funded_with(UNSALTED)

    def test_namespaced_seat_derives_the_namespaced_ids(self):
        self.seat("'tenant-x:'")
        self.assert_funded_with(TENANT_X)

    def test_sweep_skips_a_seat_without_namespace_and_funds_the_other(self):
        self.seat("'tenant-x:'")
        pg.psql(self.container, "fora", ARRANGE_UNASSIGNED)
        self.env.pop("BILLING_REF")
        result = self.fund(status=1, script=SWEEP)
        self.assertIn("seat tenant-unassigned has no ledger namespace; skipped", result.stderr)
        # Exactly one ledger session: the unassigned seat's registration never
        # reached the ledger, and the one that did was funded under tenant-x:.
        [batch] = self.ledger_commands()
        self.assertIn(f"credit_account_id={TENANT_X['agent']} ", batch)

    def test_balance_report_skips_a_seat_without_namespace(self):
        self.seat("'tenant-x:'")
        pg.psql(self.container, "fora", ARRANGE_UNASSIGNED)
        self.env["CURRENCIES"] = "EUR"
        result = self.fund(status=1, script=BALANCES)
        self.assertIn("seat tenant-unassigned has no ledger namespace; skipped", result.stderr)
        [lookups] = self.ledger_commands()
        self.assertEqual(lookups.count("lookup_accounts"), 1)
        self.assertIn(f"lookup_accounts id={TENANT_X['agent']};", lookups)
        self.assertNotIn(UNASSIGNED_REF, result.stdout)


if __name__ == "__main__":
    unittest.main()
