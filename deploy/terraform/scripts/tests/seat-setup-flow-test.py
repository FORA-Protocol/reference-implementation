#!/usr/bin/env python3
"""Run the real seat-setup.sh against a stubbed docker, with a real flock.

Only the host's fixed paths and the phase deadlines are relocated. docker is
the boundary: a stub on PATH records every call as one JSON event and plays
the phases (fora-seat in the seat-setup service, caddy validate and reload,
the bootstrap's tenant-mode container). fora-seat itself is proved by its own
integration tests, the bootstrap's tenant mode on a real Zitadel and the Caddy
validation in a real Caddy; this test proves what the host script does with
them: the order of the phases and their arguments, what the result line
decides, where a failure stops the run and with which status, the deadline of
each phase, and the seat lock.

flock and timeout are the host's own tools. Where they are missing (macOS), a
small stand-in uses the same kernel primitives: flock(2) on the inherited
descriptor, and a child that gets TERM, then KILL, at the deadline.
"""

import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import sys
import tempfile
import time
import unittest

SCRIPT = Path(__file__).resolve().parents[1] / "seat-setup.sh"
TOKEN = "publishers-instance-token-value"
TENANT = "tenant-seat-c"
CONSOLE = "console-c.publisher.example"
ISSUER = "https://login.publisher.example"
PREPARE_ARGS = [
    "--tenant",
    TENANT,
    "--domain",
    "third.exchange.example",
    "--console-hostname",
    CONSOLE,
    "--public-address",
    "192.0.2.10",
    "--broker-exchange-id",
    "exchange-third",
]
PHASES = ("prepare", "validate", "reload", "bootstrap", "activate")
DEADLINES = {
    "prepare": "deadline_prepare",
    "validate": "deadline_caddy",
    "reload": "deadline_caddy",
    "bootstrap": "deadline_bootstrap",
    "activate": "deadline_seat",
}

# The docker stand-in. Each call appends one event; the phase it plays then
# hangs, fails or prints what state.json says.
STUB = r"""
import json, os, pathlib, sys, time
root = pathlib.Path(os.environ["FIXTURE"])
args = sys.argv[1:]
with (root / "events").open("a") as stream:
    stream.write(json.dumps(args) + "\n")
state = json.loads((root / "state.json").read_text())
phase = None
if args[0] == "compose":
    rest = args[1:]
    while rest and rest[0] in ("-p", "-f"):
        rest = rest[2:]
    if rest[0] == "config":
        console = {"environment": {"CONSOLE_OIDC_ISSUER": state["issuer"]}} if state.get("issuer") else {}
        print(json.dumps({"services": {"console": console} if console else {}}))
        sys.exit(0)
    if rest[0] == "run":
        phase = rest[rest.index("seat-setup") + 1]
    elif rest[0] == "exec":
        phase = rest[-3]
elif args[0] == "run":
    phase = "bootstrap"
if phase is None:
    sys.exit(97)
if phase in state.get("hang", []):
    (root / ("entered-" + phase)).touch()
    deadline = time.monotonic() + 60
    while not (root / "release").exists() and time.monotonic() < deadline:
        time.sleep(.02)
if phase in state.get("fail", {}):
    sys.exit(state["fail"][phase])
if phase == "prepare" and not state.get("no_result"):
    print("a line before the result")
    print(json.dumps({"tenant_id": "tenant-seat-c", "domain": "third.exchange.example",
                      "console_hostname": "console-c.publisher.example", "current_seat": state.get("current", False),
                      "status": "pending", "steps": [], "exit": 0}))
"""

FLOCK = r"""
import fcntl, sys
flags = fcntl.LOCK_EX | (fcntl.LOCK_NB if "-n" in sys.argv[1:-1] else 0)
try:
    fcntl.flock(int(sys.argv[-1]), flags)
except BlockingIOError:
    sys.exit(1)
"""

TIMEOUT = r"""
import subprocess, sys
args = sys.argv[1:]
grace = None
if args[0] == "-k":
    grace, args = float(args[1]), args[2:]
child = subprocess.Popen(args[1:])
try:
    code = child.wait(float(args[0]))
    sys.exit(code if code >= 0 else 128 - code)
except subprocess.TimeoutExpired:
    child.terminate()
    try:
        child.wait(grace)
        sys.exit(124)
    except subprocess.TimeoutExpired:
        child.kill()
        child.wait()
        sys.exit(137)
"""


def executable(path, body):
    path.write_text("#!" + sys.executable + "\n" + body)
    path.chmod(0o755)


class SeatSetupFlow(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(prefix="seat-setup-flow-")
        self.addCleanup(tmp.cleanup)
        self.work = Path(tmp.name)
        self.opt = self.work / "opt"
        self.seats = self.work / "seats"
        (self.seats / "locks").mkdir(parents=True)
        (self.seats / "console").mkdir()
        (self.opt / "zitadel-bootstrap").mkdir(parents=True)
        (self.opt / "zitadel-bootstrap/bootstrap.sh").write_text("# the bootstrap\n")
        (self.opt / "zitadel-bootstrap-lib").mkdir()
        (self.opt / "zitadel-bootstrap-lib/private-key.sh").write_text("# the key writer\n")
        (self.opt / "zitadel-publishers").mkdir()
        (self.opt / "zitadel-publishers/bootstrap.pat").write_text(TOKEN)
        self.bin = self.work / "bin"
        self.bin.mkdir()
        executable(self.bin / "docker", STUB)
        if not shutil.which("flock"):
            executable(self.bin / "flock", FLOCK)
        if not shutil.which("timeout"):
            executable(self.bin / "timeout", TIMEOUT)
        self.env = dict(
            os.environ, FIXTURE=str(self.work), PATH=str(self.bin) + os.pathsep + os.environ["PATH"]
        )
        (self.work / "events").touch()
        self.write_state(issuer=ISSUER)
        self.script = self.make_script()

    def make_script(self, **deadlines):
        source = SCRIPT.read_text()
        source = source.replace("/var/lib/fora/seats", str(self.seats)).replace(
            "/opt/fora", str(self.opt)
        )
        for variable, seconds in {
            "deadline_prepare": 30,
            "deadline_caddy": 30,
            "deadline_bootstrap": 30,
            "deadline_seat": 30,
            **deadlines,
        }.items():
            line = next(line for line in source.splitlines() if line.startswith(variable + "="))
            source = source.replace(line, f"{variable}={seconds}")
        path = self.work / f"seat-setup-{len(list(self.work.glob('seat-setup-*')))}.sh"
        path.write_text(source)
        return path

    def write_state(self, **state):
        (self.work / "state.json").write_text(json.dumps(state))

    def command(self, *args, script=None):
        return ["bash", str(script or self.script), *args]

    def run_setup(self, *args, script=None):
        result = subprocess.run(
            self.command(*args, script=script),
            env=self.env,
            text=True,
            capture_output=True,
            timeout=60,
        )
        return result.returncode, result.stdout, result.stderr

    def events(self):
        return [json.loads(line) for line in (self.work / "events").read_text().splitlines()]

    def phases(self):
        named = []
        for event in self.events():
            if event[0] == "run":
                named.append("bootstrap")
            elif "seat-setup" in event:
                named.append(event[event.index("seat-setup") + 1])
            elif "exec" in event:
                named.append(event[-3])
        return named

    def assert_lock_free(self):
        code, _, err = self.run_setup("suspend", "--tenant", TENANT, "--reason", "probe")
        self.assertEqual(code, 0, err)

    def test_setup_runs_each_phase_in_order_with_its_arguments(self):
        code, out, err = self.run_setup("setup", *PREPARE_ARGS)
        self.assertEqual(code, 0, err)
        self.assertEqual(self.phases(), list(PHASES))
        self.assertIn('"current_seat": false', out)
        events = self.events()
        prefix = ["compose", "-p", "fora", "-f", str(self.opt / "docker-compose.yml")]
        self.assertEqual(
            events[0],
            prefix + ["run", "--rm", "-T", "--user", "0", "seat-setup", "prepare", *PREPARE_ARGS],
        )
        self.assertEqual(
            events[2],
            prefix
            + ["exec", "-T", "caddy", "caddy", "validate", "--config", "/etc/caddy/Caddyfile"],
        )
        self.assertEqual(
            events[3],
            prefix + ["exec", "-T", "caddy", "caddy", "reload", "--config", "/etc/caddy/Caddyfile"],
        )
        self.assertEqual(
            events[-1],
            prefix
            + ["run", "--rm", "-T", "--user", "0", "seat-setup", "activate", "--tenant", TENANT],
        )
        bootstrap = events[4]
        for env in (
            "ZITADEL_INSTANCE_ROLE=tenant",
            "ZITADEL_INSTANCE_HOST=login.publisher.example",
            "ZITADEL_PAT_FILE=/publishers/bootstrap.pat",
            f"TENANT_ID={TENANT}",
            f"TENANT_CONSOLE_ORIGIN=https://{CONSOLE}",
            "CONSOLE_OUT_DIR=/console-oidc",
        ):
            self.assertEqual(bootstrap[bootstrap.index(env) - 1], "-e", env)
        self.assertIn(
            f"{self.opt}/zitadel-publishers/bootstrap.pat:/publishers/bootstrap.pat:ro", bootstrap
        )
        self.assertIn(f"{self.seats}/console:/console-oidc", bootstrap)
        self.assertIn(f"{self.opt}/zitadel-bootstrap-lib:/scripts/lib:ro", bootstrap)
        self.assertEqual(bootstrap[bootstrap.index("--user") + 1], "0")
        self.assertEqual(bootstrap[-2:], ["curlimages/curl:8.11.1", "/zitadel/bootstrap.sh"])

    def test_the_token_is_in_no_argument_list(self):
        self.assertEqual(self.run_setup("setup", *PREPARE_ARGS)[0], 0)
        self.assertNotIn(TOKEN, (self.work / "events").read_text())

    def test_the_current_seat_skips_validate_reload_and_bootstrap(self):
        self.write_state(issuer=ISSUER, current=True)
        code, _, err = self.run_setup("setup", *PREPARE_ARGS)
        self.assertEqual(code, 0, err)
        self.assertEqual(self.phases(), ["prepare", "activate"])
        self.assertFalse(any("config" in e for e in self.events()))

    def test_no_result_line_stops_after_prepare(self):
        self.write_state(issuer=ISSUER, no_result=True)
        code, _, err = self.run_setup("setup", *PREPARE_ARGS)
        self.assertEqual(code, 1, err)
        self.assertIn("phase prepare printed no result line", err)
        self.assertEqual(self.phases(), ["prepare"])

    def test_a_failing_phase_stops_the_run_with_its_status_and_name(self):
        for i, phase in enumerate(PHASES):
            for status in (1, 2):
                with self.subTest(phase=phase, status=status):
                    (self.work / "events").write_text("")
                    self.write_state(issuer=ISSUER, fail={phase: status})
                    code, _, err = self.run_setup("setup", *PREPARE_ARGS)
                    self.assertEqual(code, status, err)
                    self.assertIn(f"phase {phase} failed (exit {status})", err)
                    self.assertEqual(self.phases(), list(PHASES[: i + 1]))
                    self.write_state(issuer=ISSUER)
                    self.assert_lock_free()

    def test_a_deployment_without_the_console_stops_before_validate(self):
        self.write_state()
        code, _, err = self.run_setup("setup", *PREPARE_ARGS)
        self.assertEqual(code, 2, err)
        self.assertIn("CONSOLE_OIDC_ISSUER", err)
        self.assertEqual(self.phases(), ["prepare"])

    def test_a_missing_publishers_token_stops_before_validate(self):
        (self.opt / "zitadel-publishers/bootstrap.pat").unlink()
        code, _, err = self.run_setup("setup", *PREPARE_ARGS)
        self.assertEqual(code, 2, err)
        self.assertIn("bootstrap.pat", err)
        self.assertEqual(self.phases(), ["prepare"])

    def test_a_missing_key_writer_stops_before_validate(self):
        (self.opt / "zitadel-bootstrap-lib/private-key.sh").unlink()
        code, _, err = self.run_setup("setup", *PREPARE_ARGS)
        self.assertEqual(code, 2, err)
        self.assertIn("zitadel-bootstrap-lib/private-key.sh", err)
        self.assertEqual(self.phases(), ["prepare"])

    def test_a_phase_that_hangs_is_stopped_at_its_deadline(self):
        for phase in PHASES:
            with self.subTest(phase=phase):
                (self.work / "events").write_text("")
                self.write_state(issuer=ISSUER, hang=[phase])
                script = self.make_script(**{DEADLINES[phase]: 1})
                started = time.monotonic()
                code, _, err = self.run_setup("setup", *PREPARE_ARGS, script=script)
                self.assertLess(time.monotonic() - started, 20)
                self.assertEqual(code, 4, err)
                self.assertIn(f"phase {phase} did not finish within its deadline of 1s", err)
                self.assertEqual(self.phases()[-1], phase)
                self.write_state(issuer=ISSUER)
                self.assert_lock_free()

    def test_lifecycle_subcommands_pass_their_arguments_through(self):
        for args in (
            ("suspend", "--tenant", TENANT, "--reason", "unpaid invoice"),
            ("resume", "--tenant", TENANT, "--reason", "paid"),
            ("rotate", "--tenant", TENANT, "--switch"),
            ("rotate", f"--tenant={TENANT}", "--revoke", "ed25519-20260101T000000Z"),
            ("status", "--tenant", TENANT),
        ):
            with self.subTest(args=args):
                (self.work / "events").write_text("")
                code, _, err = self.run_setup(*args)
                self.assertEqual(code, 0, err)
                (event,) = self.events()
                self.assertEqual(event[event.index("seat-setup") + 1 :], list(args))
        self.write_state(issuer=ISSUER, fail={"rotate": 2})
        code, _, err = self.run_setup("rotate", "--tenant", TENANT)
        self.assertEqual(code, 2, err)
        self.assertIn("phase rotate failed (exit 2)", err)

    def test_bad_usage_is_refused_before_any_call(self):
        for args in (
            (),
            ("create", "--tenant", TENANT),
            ("setup",),
            ("setup", "--tenant", "../other"),
            ("suspend", "--tenant", ".hidden", "--reason", "x"),
            ("resume", "--tenant", ""),
        ):
            with self.subTest(args=args):
                code, _, err = self.run_setup(*args)
                self.assertEqual(code, 2, err)
                self.assertEqual(self.events(), [])
        self.assertEqual(sorted(p.name for p in (self.seats / "locks").iterdir()), [])

    @staticmethod
    def stop(process):
        if process.poll() is None:
            process.kill()
        process.communicate(timeout=10)

    def start_hanging(self, phase):
        self.write_state(issuer=ISSUER, hang=[phase])
        first = subprocess.Popen(
            self.command("setup", *PREPARE_ARGS),
            env=self.env,
            text=True,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
        )
        self.addCleanup(self.stop, first)
        self.addCleanup((self.work / "release").touch)
        deadline = time.monotonic() + 30
        while (
            not (self.work / ("entered-" + phase)).exists()
            and first.poll() is None
            and time.monotonic() < deadline
        ):
            time.sleep(0.02)
        self.assertTrue(
            (self.work / ("entered-" + phase)).exists(), f"the first run never reached {phase}"
        )
        return first

    def test_a_second_run_for_the_same_seat_exits_3_and_calls_nothing(self):
        first = self.start_hanging("prepare")
        before = self.events()
        for args in (("setup", *PREPARE_ARGS), ("suspend", "--tenant", TENANT, "--reason", "x")):
            with self.subTest(args=args):
                code, _, err = self.run_setup(*args)
                self.assertEqual(code, 3, err)
                self.assertIn(f"another run for seat {TENANT}", err)
                self.assertEqual(self.events(), before)
        # status only reads: it answers while the seat is locked.
        code, _, err = self.run_setup("status", "--tenant", TENANT)
        self.assertEqual(code, 0, err)
        before = self.events()
        # Another seat is not locked by this one.
        code, _, err = self.run_setup("suspend", "--tenant", "tenant-seat-d", "--reason", "x")
        self.assertEqual(code, 0, err)
        (self.work / "release").touch()
        out, err = first.communicate(timeout=60)
        self.assertEqual(first.returncode, 0, out + err)
        self.assertEqual(self.phases().count("prepare"), 1)
        self.assertEqual(self.phases().count("activate"), 1)

    def test_a_killed_run_leaves_the_seat_lock_free(self):
        first = self.start_hanging("activate")
        first.send_signal(signal.SIGKILL)
        first.wait(timeout=10)
        # The hung phase is still running, and the lock is free regardless.
        self.write_state(issuer=ISSUER)
        started = time.monotonic()
        self.assert_lock_free()
        self.assertLess(time.monotonic() - started, 10)


if __name__ == "__main__":
    unittest.main()
