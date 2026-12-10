#!/usr/bin/env python3
"""The seat site files the seat setup command writes, in a real Caddy with the
Caddyfile the compose-stack module renders.

Requires Docker and terraform. terraform renders the module's Caddyfile
template (terms on, the console on); the seat files are the two shapes of the
seat's site file, read from the files the seat setup code's own test compares
its output with (src/exchange/internal/seatsetup/testdata/proxy): a seat that
uses the deployment's shared terms, and one that names its own. Caddy runs the
image the module deploys, with Let's Encrypt replaced by Caddy's own local
CA so certificates exist at once, in front of one stub that answers on every
upstream address the Caddyfile names and logs each request it gets.

  1. each seat's two hostnames reach the right upstream, and the template's
     own hostnames still do.
  2. a legal document on the shared-terms seat is served by Caddy's file
     server and never reaches the Exchange; on the other seat it does.
  3. a Host no site names reaches no upstream, and a name no site names gets
     no certificate.
  4. caddy validate refuses a broken seat file, and the running Caddy keeps
     serving the sites it has.
  5. caddy validate refuses a seat file for a hostname the template holds.
  6. caddy reload with a further seat file serves its hostnames, in the same
     container process.
  7. caddy adapt of the module's own rendering with the seat files: the TLS
     automation policies name only the template's and the seat files'
     hostnames, and only the agent-directory wildcard issues on demand.
  8. with the write-pause file present, the Exchange hostname answers 503 with
     Retry-After to its RPCs and registration routes and forwards none of them,
     while its manifest, key directory, terms and health checks, and the other
     hostnames, still answer. Removing the file ends the pause without a reload.
  9. caddy adapt of the module's rendering without shared terms: it parses,
     and the Exchange hostname's route still checks the write-pause file.

Like zitadel_testbed.py, no port is published and no host path is mounted.
"""

import json
from pathlib import Path
import re
import subprocess
import tempfile
import time
import unittest
import uuid

import zitadel_testbed as tb

SEAT_FILES = tb.REPO / "src/exchange/internal/seatsetup/testdata/proxy"
SHARED, OWN = (SEAT_FILES / name for name in ("shared-terms.caddy", "own-terms.caddy"))
# The template's hostnames, as this test renders it.
TEMPLATE = {
    "exchange": "exchange.example",
    "broker": "broker.example",
    "identity": "id.example",
    "zitadel": "login.example",
    "console_login": "console-login.example",
    "console": "console.example",
}
WILDCARD = "*." + TEMPLATE["identity"]
# Every upstream address the rendered Caddyfile names; the stub answers on each.
UPSTREAMS = {"exchange": 8081, "broker": 8082, "identity": 8083, "console": 8085, "zitadel": 8080}
# The legal path the seat setup code's test renders the shared-terms file with.
LEGAL = "/legal"
DOCUMENT = "terms-v1.txt"
SEATS_IN_CADDY = "/seats/proxy/"


def sites(text):
    """The hostnames of a seat file's site addresses, in order: its domain, its
    console. Only the hostname, so a renamed copy keeps any scheme or port."""
    return re.findall(r"^(?:[a-z]+://)?([^\s:/{]+)\S* \{$", text, re.MULTILINE)


def render(legal_path, terms_enabled=True):
    """The module's Caddyfile template, rendered by terraform."""
    variables = {
        "legal_path": legal_path,
        "terms_enabled": terms_enabled,
        "exchange_hostname": TEMPLATE["exchange"],
        "broker_hostname": TEMPLATE["broker"],
        "identity_hostname": TEMPLATE["identity"],
        "mcp_hostname": TEMPLATE["identity"],
        "mcp_split": False,
        "zitadel_hostname": TEMPLATE["zitadel"],
        "origin_sites": {},
        "origin_ports": {},
        "origin_documents": False,
        "onboarding_hostname": None,
        "ledger_hostname": None,
        "console_hostname": TEMPLATE["console"],
        "acme_email": "ops@exchange.example",
        "acme_staging": False,
        "acme_ca": None,
        "acme_eab": False,
        "console_login_hostname": TEMPLATE["console_login"],
        "developer_login_css": (tb.REPO / "deploy/zitadel/developer-login.css").read_text(),
        "publisher_login_css": (tb.REPO / "deploy/zitadel/publisher-login.css").read_text(),
        "system_api_enabled": True,
        "static_wba_sites": {},
    }
    with tempfile.TemporaryDirectory() as work:
        # JSON is valid HCL for a variables file, and a null in it is a null.
        Path(work, "main.tf.json").write_text(
            json.dumps(
                {
                    "variable": {"v": {}},
                    "output": {
                        "caddyfile": {"value": f'${{templatefile("{tb.MODULE_CADDYFILE}", var.v)}}'}
                    },
                }
            )
        )
        Path(work, "v.auto.tfvars.json").write_text(json.dumps({"v": variables}))
        for command in (
            ["init", "-input=false"],
            ["apply", "-auto-approve", "-input=false"],
            ["output", "-raw", "caddyfile"],
        ):
            result = subprocess.run(
                ["terraform", "-chdir=" + work, *command],
                capture_output=True,
                text=True,
                check=False,
                timeout=120,
            )
            assert result.returncode == 0, result.stderr
    return result.stdout


def stub_config():
    """One Caddy site per upstream address; each answers with its name and logs the request."""
    blocks = [
        f'http://:{port} {{\n\tlog\n\trespond "{name} {{host}}{{uri}}"\n}}'
        for name, port in UPSTREAMS.items()
    ]
    # h2c: the Caddyfile reaches Zitadel over HTTP/2 without TLS.
    return (
        "{\n\tadmin off\n\tservers {\n\t\tprotocols h1 h2c\n\t}\n}\n\n" + "\n\n".join(blocks) + "\n"
    )


class SeatProxy(unittest.TestCase):
    shared: str
    own: str
    production: str

    @classmethod
    def setUpClass(cls):
        cls.shared, cls.own = SHARED.read_text(), OWN.read_text()
        cls.production = render(LEGAL)
        # Caddy's local CA instead of Let's Encrypt: the only change to what the
        # module renders, so certificates exist without a network.
        config, changed = re.subn(
            r"^\{$",
            "{\n\tlocal_certs\n\tskip_install_trust",
            cls.production,
            count=1,
            flags=re.MULTILINE,
        )
        assert changed == 1, "the rendered Caddyfile has no global options block"

        name = "seat-proxy-test-" + uuid.uuid4().hex[:10]
        cls.network, cls.caddy, cls.stub, cls.client = (
            name + "-net",
            name + "-caddy",
            name + "-stub",
            name + "-client",
        )
        cls.addClassCleanup(tb.docker, "network", "rm", cls.network, check=False)
        for container in (cls.caddy, cls.stub, cls.client):
            cls.addClassCleanup(tb.docker, "rm", "-f", "-v", container, check=False)
        tb.docker("network", "create", cls.network)

        aliases = [part for upstream in UPSTREAMS for part in ("--network-alias", upstream)]
        tb.docker(
            "create",
            "--name",
            cls.stub,
            "--network",
            cls.network,
            *aliases,
            tb.caddy_image(),
            timeout=300,
        )
        tb.docker(
            "cp",
            "-",
            cls.stub + ":/",
            input=tb.file_archive("etc/caddy/Caddyfile", stub_config().encode()),
        )
        tb.docker("start", cls.stub)

        tb.docker(
            "create",
            "--name",
            cls.caddy,
            "--network",
            cls.network,
            "--network-alias",
            "caddy",
            tb.caddy_image(),
            timeout=300,
        )
        tb.docker(
            "cp",
            "-",
            cls.caddy + ":/",
            input=tb.file_archive("etc/caddy/Caddyfile", config.encode()),
        )
        # The module's own rendering, beside the running one, for caddy adapt.
        tb.docker(
            "cp",
            "-",
            cls.caddy + ":/",
            input=tb.file_archive("production/Caddyfile", cls.production.encode()),
        )
        tb.docker(
            "cp",
            "-",
            cls.caddy + ":/",
            input=tb.file_archive("srv/exchange-terms/" + DOCUMENT, b"the terms\n"),
        )
        cls.put("shared.caddy", cls.shared)
        cls.put("own.caddy", cls.own)
        tb.docker("start", cls.caddy)

        tb.docker(
            "run",
            "-d",
            "--name",
            cls.client,
            "--network",
            cls.network,
            "--entrypoint",
            "sleep",
            tb.CURL_IMAGE,
            "3600",
            timeout=300,
        )
        deadline = time.monotonic() + 120
        while not cls.get(TEMPLATE["exchange"], "/")[1].startswith("exchange "):
            running = (
                tb.docker("inspect", "-f", "{{.State.Running}}", cls.caddy).stdout.strip() == "true"
            )
            if not running or time.monotonic() > deadline:
                logs = tb.docker("logs", cls.caddy, check=False)
                raise AssertionError(f"Caddy did not serve:\n{logs.stdout}{logs.stderr}")
            time.sleep(0.5)

    # ── helpers ─────────────────────────────────────────────────────────────

    @classmethod
    def put(cls, name, text):
        tb.docker(
            "cp",
            "-",
            cls.caddy + ":/",
            input=tb.file_archive(SEATS_IN_CADDY.lstrip("/") + name, text.encode()),
        )

    @classmethod
    def remove(cls, name):
        tb.docker("exec", cls.caddy, "rm", SEATS_IN_CADDY + name)

    @classmethod
    def get(cls, host, path, sni=None):
        """(curl exit status, body) of an HTTPS GET to Caddy with this Host, and
        sni as the TLS server name (host when None)."""
        result = tb.docker(
            "exec",
            cls.client,
            "curl",
            "-sk",
            "--max-time",
            "10",
            "--connect-to",
            "::caddy:443",
            "-H",
            "Host: " + host,
            f"https://{sni or host}{path}",
            check=False,
        )
        return result.returncode, result.stdout

    @classmethod
    def status(cls, host, path, method="GET"):
        """(HTTP status, Retry-After header or None) of a request to Caddy with this Host."""
        result = tb.docker(
            "exec",
            cls.client,
            "curl",
            "-sk",
            "--max-time",
            "10",
            "--connect-to",
            "::caddy:443",
            "-X",
            method,
            "-o",
            "/dev/null",
            "-D",
            "-",
            "-H",
            "Host: " + host,
            f"https://{host}{path}",
        )
        lines = result.stdout.splitlines()
        retry = [
            line.split(":", 1)[1].strip()
            for line in lines
            if line.lower().startswith("retry-after:")
        ]
        return int(lines[0].split()[1]), (retry[0] if retry else None)

    def caddy_cmd(self, *args):
        return tb.docker("exec", self.caddy, "caddy", *args, check=False)

    def validate(self):
        return self.caddy_cmd("validate", "--config", "/etc/caddy/Caddyfile")

    def requests_at_stub(self):
        """Every (host, uri) the stub has answered, from its access log."""
        logs = tb.docker("logs", self.stub)
        hits = []
        for line in (logs.stdout + logs.stderr).splitlines():
            if line.startswith("{") and '"http.log.access' in line:
                request = json.loads(line)["request"]
                hits.append((request["host"], request["uri"]))
        return hits

    def assert_routes(self, host, upstream):
        self.assertEqual(self.get(host, "/probe"), (0, f"{upstream} {host}/probe"), host)

    def assert_seat_routes(self, text):
        domain, console = sites(text)
        self.assert_routes(domain, "exchange")
        self.assert_routes(console, "console")

    # ── the cases ───────────────────────────────────────────────────────────

    def test_1_seat_and_template_hostnames_route_by_host(self):
        self.assert_seat_routes(self.shared)
        self.assert_seat_routes(self.own)
        for key, upstream in (
            ("exchange", "exchange"),
            ("console", "console"),
            ("broker", "broker"),
            ("identity", "identity"),
        ):
            self.assert_routes(TEMPLATE[key], upstream)

    def test_2_legal_document_on_a_shared_terms_seat_is_a_file(self):
        shared, own = sites(self.shared)[0], sites(self.own)[0]
        path = f"{LEGAL}/{DOCUMENT}"
        before = len(self.requests_at_stub())
        self.assertEqual(self.get(shared, path), (0, "the terms\n"))
        self.assertEqual(self.requests_at_stub()[before:], [])
        # The seat that names its own terms has no legal route: the Exchange answers.
        self.assertEqual(self.get(own, path), (0, f"exchange {own}{path}"))

    def test_3_unknown_names_reach_nothing(self):
        before = len(self.requests_at_stub())
        status, body = self.get("unknown.example", "/probe", sni=TEMPLATE["exchange"])
        self.assertEqual(
            (status, body), (0, ""), "a Host no site names must get an empty answer from Caddy"
        )
        self.assertEqual(self.requests_at_stub()[before:], [])
        # No certificate for a name no site names: the TLS handshake fails (curl 35).
        self.assertEqual(self.get("unknown.example", "/probe")[0], 35)
        self.assertEqual(self.requests_at_stub()[before:], [])

    def test_4_validate_refuses_a_broken_seat_file_and_caddy_keeps_serving(self):
        broken = (
            self.own.replace(sites(self.own)[0], "broken.exchange.example")
            .replace(sites(self.own)[1], "console-broken.example")
            .rstrip()
            .removesuffix("}")
        )
        self.put("broken.caddy", broken)
        try:
            result = self.validate()
            self.assertNotEqual(result.returncode, 0, result.stderr)
            self.assert_seat_routes(self.shared)
            self.assert_routes(TEMPLATE["exchange"], "exchange")
        finally:
            self.remove("broken.caddy")

    def test_5_validate_refuses_a_seat_file_for_a_template_hostname(self):
        taken = self.own.replace(sites(self.own)[0], TEMPLATE["exchange"]).replace(
            sites(self.own)[1], "console-taken.example"
        )
        self.put("taken.caddy", taken)
        try:
            result = self.validate()
            self.assertNotEqual(result.returncode, 0, result.stderr)
            self.assertIn("ambiguous site definition: " + TEMPLATE["exchange"], result.stderr)
        finally:
            self.remove("taken.caddy")

    def test_6_reload_adds_a_seat_in_the_same_process(self):
        started = tb.docker(
            "inspect", "-f", "{{.State.Pid}} {{.State.StartedAt}}", self.caddy
        ).stdout
        third = self.own.replace(sites(self.own)[0], "third.exchange.example").replace(
            sites(self.own)[1], "console-third.example"
        )
        self.put("third.caddy", third)
        self.assertEqual(
            self.get("third.exchange.example", "/probe")[0], 35, "served before the reload"
        )
        for step in ("validate", "reload"):
            result = self.caddy_cmd(step, "--config", "/etc/caddy/Caddyfile")
            self.assertEqual(result.returncode, 0, result.stderr)
        deadline = time.monotonic() + 60
        while self.get("third.exchange.example", "/probe")[0] != 0 and time.monotonic() < deadline:
            time.sleep(0.5)
        self.assert_seat_routes(third)
        self.assert_seat_routes(self.shared)
        self.assertEqual(
            tb.docker("inspect", "-f", "{{.State.Pid}} {{.State.StartedAt}}", self.caddy).stdout,
            started,
        )

    def test_7_tls_policies_name_only_known_hostnames(self):
        result = self.caddy_cmd("adapt", "--config", "/production/Caddyfile")
        self.assertEqual(result.returncode, 0, result.stderr)
        policies = json.loads(result.stdout)["apps"]["tls"]["automation"]["policies"]
        # A policy without subjects applies to every name, so each must have some.
        self.assertTrue(all(policy.get("subjects") for policy in policies), policies)
        named = {subject for policy in policies for subject in policy["subjects"]}
        seats = {host for name in self.seat_files() for host in sites(self.read_seat(name))}
        self.assertEqual(named, set(TEMPLATE.values()) | seats | {WILDCARD})
        self.assertEqual(
            [policy["subjects"] for policy in policies if policy.get("on_demand")], [[WILDCARD]]
        )

    def test_8_write_pause_refuses_writes_and_keeps_reads(self):
        exchange = TEMPLATE["exchange"]
        paused = [
            ("POST", "/fora.v1.ExchangeService/RequestOffer"),
            ("POST", "/exchange/v1/agents/register"),
            ("POST", "/exchange/v1/console/publishers/register"),
            ("GET", "/anything"),
        ]
        open_ = [
            "/.well-known/fora.json",
            "/.well-known/http-message-signatures-directory",
            "/healthz",
            "/readyz",
        ]
        tb.docker("exec", self.caddy, "mkdir", "-p", "/srv/pause")
        tb.docker("exec", self.caddy, "touch", "/srv/pause/exchange")
        try:
            before = len(self.requests_at_stub())
            for method, path in paused:
                self.assertEqual(self.status(exchange, path, method), (503, "300"), path)
            self.assertEqual(
                self.requests_at_stub()[before:], [], "a paused request reached the Exchange"
            )
            for path in open_:
                self.assertEqual(self.get(exchange, path), (0, f"exchange {exchange}{path}"), path)
            self.assertEqual(self.get(exchange, f"{LEGAL}/{DOCUMENT}"), (0, "the terms\n"))
            for key, upstream in (
                ("console", "console"),
                ("broker", "broker"),
                ("identity", "identity"),
            ):
                self.assert_routes(TEMPLATE[key], upstream)
        finally:
            tb.docker("exec", self.caddy, "rm", "-f", "/srv/pause/exchange")
        self.assertEqual(
            self.status(exchange, "/fora.v1.ExchangeService/RequestOffer", "POST"), (200, None)
        )
        self.assert_routes(exchange, "exchange")

    def test_9_the_pause_parses_without_terms(self):
        text = render(LEGAL, terms_enabled=False)
        tb.docker(
            "cp", "-", self.caddy + ":/", input=tb.file_archive("no-terms/Caddyfile", text.encode())
        )
        result = self.caddy_cmd("adapt", "--config", "/no-terms/Caddyfile")
        self.assertEqual(result.returncode, 0, result.stderr)
        routes = json.loads(result.stdout)["apps"]["http"]["servers"]["srv0"]["routes"]
        exchange = [r for r in routes if TEMPLATE["exchange"] in r["match"][0].get("host", [])]
        self.assertEqual(len(exchange), 1, routes)
        self.assertIn('"try_files":["/exchange"]', json.dumps(exchange[0], separators=(",", ":")))

    def seat_files(self):
        listing = tb.docker("exec", self.caddy, "ls", SEATS_IN_CADDY).stdout.split()
        self.assertTrue(listing)
        return listing

    def read_seat(self, name):
        return tb.docker("exec", self.caddy, "cat", SEATS_IN_CADDY + name).stdout


if __name__ == "__main__":
    unittest.main(verbosity=2)
