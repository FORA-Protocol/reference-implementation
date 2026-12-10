#!/usr/bin/env python3
"""Run deploy/zitadel/bootstrap/bootstrap.sh in its tenant mode against the
publishers' instance of a real Zitadel; read each seat's client back from
Zitadel and its credentials file back from the volume.

Requires Docker. zitadel_testbed.py describes the Zitadel and how the scripts
run; the publishers' instance is created through the System API and
provisioned with publishers.sh first, as every stack does it.

  1. a fresh seat: the client fora-console-<id> is created with exactly the
     two addresses, Development mode off for an https origin, and the
     credentials file is written whole, root:65532 mode 0640, with nothing
     left beside it.
  2. the same inputs again: Zitadel answers "No changes", the secret is kept
     and the file is byte-identical.
  3. a changed origin: the addresses are updated, the secret kept, and the
     file names the new origin.
  4. a lost file: a new secret is minted and the file written whole again.
  5. ROTATE_CLIENT_SECRET=1: a new secret, and the old one is refused.
  6. the publishers run after a tenant run leaves the seat's client unchanged,
     and a tenant run leaves fora-console and its files unchanged.
  7. the developers' instance token: refused before any write.
  8. a run for seat B leaves seat A's client and file unchanged.
  9. a run stopped after the client is created and before the file is written
     (CONSOLE_OUT_DIR is not a directory): the client exists and no file; the
     rerun with a writable directory ends with the client, its two addresses
     and a complete file.
  10. a Zitadel that accepts and never answers: the run fails within the
     request deadline, and no file is written.
"""

import json
import time
import unittest

import zitadel_testbed as tb

PAT_FILE = "/publishers/bootstrap.pat"
ADMIN_PASSWORD = "Publisher-Admin-1!"
CONSOLE = "http://console.example"
DIR = "/console-oidc/tenants"
SEAT_A = "tenant-seat-a"
ORIGIN_A = "https://console-a.example"
MOVED_A = "https://console-moved.example"
SEAT_B = "tenant-seat-b"
ORIGIN_B = "http://console-b:8085"
HOST = tb.PUBLISHERS
# The deadline lib.sh gives every request, in seconds.
DEADLINE = 30


class ZitadelTenantMode(unittest.TestCase):
    bed: tb.Testbed
    started: float

    @classmethod
    def setUpClass(cls):
        cls.started = time.monotonic()
        cls.bed = tb.Testbed(cls.addClassCleanup, system_api=True)
        cls.bed.start()
        cls.bed.system_key()
        cls.bed.shell(f"mkdir -p {DIR}")

    def pat(self):
        return self.bed.publisher_pat()

    def publishers_run(self):
        status, _, err = self.bed.run(
            "publishers.sh",
            {
                "ZITADEL_BASE_URL": tb.ZITADEL,
                "ZITADEL_INSTANCE_HOST": HOST,
                "ZITADEL_PAT_FILE": PAT_FILE,
                "ZITADEL_SYSTEM_TOKEN_FILE": "/systemapi/token",
                "ZITADEL_ISSUER": "http://zitadel-publishers:8080",
                "CONSOLE_PUBLIC_ORIGIN": CONSOLE,
                "CONSOLE_OUT_DIR": "/console-oidc",
                "ZITADEL_ADMIN_PASSWORD": ADMIN_PASSWORD,
                "IMPORT_DEMO_USERS": "0",
            },
        )
        self.assertEqual(status, 0, err)

    def tenant(self, tenant_id, origin, **extra):
        """The tenant mode, as a seat setup runs it; (status, stdout, stderr)."""
        environment = {
            "ZITADEL_INSTANCE_ROLE": "tenant",
            "ZITADEL_BASE_URL": tb.ZITADEL,
            "ZITADEL_INSTANCE_HOST": HOST,
            "ZITADEL_PAT_FILE": PAT_FILE,
            "TENANT_ID": tenant_id,
            "TENANT_CONSOLE_ORIGIN": origin,
            "CONSOLE_OUT_DIR": DIR,
            **extra,
        }
        return self.bed.run("bootstrap.sh", environment)

    def must_tenant(self, tenant_id, origin, **extra):
        status, out, err = self.tenant(tenant_id, origin, **extra)
        self.assertEqual(status, 0, err)
        self.assertEqual(out, "", "the tenant mode prints no exports")
        return err

    def apps(self):
        return self.bed.apps(HOST, self.pat())

    def raw(self, path):
        """A file's exact bytes as text; None when absent."""
        result = tb.docker("exec", self.bed.client, "cat", path, check=False)
        return result.stdout if result.returncode == 0 else None

    def listing(self, directory=DIR):
        return tb.docker("exec", self.bed.client, "ls", "-A", directory).stdout.split()

    def creds(self, tenant_id, directory=DIR):
        """The seat's credentials file, checked whole: exactly the three fields,
        owned by root with the console's group, mode 0640."""
        path = f"{directory}/{tenant_id}.json"
        content = self.raw(path)
        self.assertIsNotNone(content, f"no {path}")
        parsed = json.loads(content)
        self.assertEqual(sorted(parsed), ["client_id", "client_secret", "console_origin"], content)
        self.assertTrue(all(parsed.values()), content)
        owner = tb.docker("exec", self.bed.client, "stat", "-c", "%u:%g %a", path).stdout.strip()
        self.assertEqual(owner, "0:65532 640", path)
        self.assertEqual(
            tb.writer_leftovers(self.listing(directory), [f"{tenant_id}.json"]),
            [],
            "a temporary file was left beside the credentials file",
        )
        return parsed

    def assert_seat(self, tenant_id, origin, dev_mode):
        """The seat's client has exactly the two addresses, the file names it
        and the origin, and its secret works; returns the file's fields."""
        config = self.apps()["fora-console-" + tenant_id]
        tb.assert_app(self, config, [origin + "/auth/callback"], [origin + "/signed-out"], dev_mode)
        tb.assert_sign_in(self, self.bed, HOST, config, [origin + "/auth/callback"])
        creds = self.creds(tenant_id)
        self.assertEqual(creds["client_id"], config["clientId"])
        self.assertEqual(creds["console_origin"], origin)
        self.assert_secret_works(creds)
        return creds

    def assert_secret_works(self, creds):
        self.assertNotEqual(
            self.bed.token_error(HOST, creds["client_id"], creds["client_secret"]),
            "invalid_client",
            "the secret is refused",
        )

    def assert_secret_refused(self, creds):
        self.assertEqual(
            self.bed.token_error(HOST, creds["client_id"], creds["client_secret"]),
            "invalid_client",
            "an old secret still works",
        )

    def test_each_seat_gets_its_own_client_and_credentials_file(self):
        self.publishers_run()
        console_files = (
            self.raw("/console-oidc/console_client_id"),
            self.raw("/console-oidc/console_client_secret"),
        )

        # 1. A fresh seat.
        err = self.must_tenant(SEAT_A, ORIGIN_A)
        self.assertIn(f"app fora-console-{SEAT_A} created", err)
        self.assertIn(f"wrote {DIR}/{SEAT_A}.json", err)
        first = self.assert_seat(SEAT_A, ORIGIN_A, False)
        self.assertEqual(self.listing(), [SEAT_A + ".json"])
        # The tenant mode ran no other step.
        for step in ("login policy", "label policy", "languages", "zadmin", "google"):
            self.assertNotIn(step, err)

        # 2. The same inputs: no change at Zitadel, the secret kept, the file
        # byte for byte as it was.
        before = self.raw(f"{DIR}/{SEAT_A}.json")
        err = self.must_tenant(SEAT_A, ORIGIN_A)
        for line in (
            f"app fora-console-{SEAT_A} already existed with these settings",
            f"app fora-console-{SEAT_A} kept its secret",
            f"{DIR}/{SEAT_A}.json unchanged",
        ):
            self.assertIn(line, err)
        self.assertEqual(self.raw(f"{DIR}/{SEAT_A}.json"), before)

        # 3. A changed origin: new addresses, the same secret.
        err = self.must_tenant(SEAT_A, MOVED_A)
        self.assertIn(f"app fora-console-{SEAT_A} already existed; updated its settings", err)
        self.assertIn(f"app fora-console-{SEAT_A} kept its secret", err)
        moved = self.assert_seat(SEAT_A, MOVED_A, False)
        self.assertEqual(
            (moved["client_id"], moved["client_secret"]),
            (first["client_id"], first["client_secret"]),
        )
        tb.assert_sign_in(
            self,
            self.bed,
            HOST,
            self.apps()["fora-console-" + SEAT_A],
            [],
            refused=[ORIGIN_A + "/auth/callback"],
        )

        # 4. A lost file: Zitadel never shows a secret twice, so a new one.
        self.bed.shell(f"rm {DIR}/{SEAT_A}.json")
        err = self.must_tenant(SEAT_A, MOVED_A)
        self.assertIn(f"app fora-console-{SEAT_A} got a new secret (no stored secret)", err)
        relost = self.assert_seat(SEAT_A, MOVED_A, False)
        self.assertEqual(relost["client_id"], first["client_id"])
        self.assertNotEqual(relost["client_secret"], first["client_secret"])
        self.assert_secret_refused(first)

        # 5. Rotation asked for: a new secret, the old one refused.
        err = self.must_tenant(SEAT_A, MOVED_A, ROTATE_CLIENT_SECRET="1")
        self.assertIn(f"app fora-console-{SEAT_A} got a new secret (rotation requested)", err)
        rotated = self.assert_seat(SEAT_A, MOVED_A, False)
        self.assertNotEqual(rotated["client_secret"], relost["client_secret"])
        self.assert_secret_refused(relost)

        # 6. The publishers run leaves the seat's client alone, and a tenant run
        # leaves fora-console and its files alone.
        apps = self.apps()
        self.publishers_run()
        self.assertEqual(self.apps(), apps)
        self.assert_secret_works(rotated)
        self.must_tenant(SEAT_A, MOVED_A)
        self.assertEqual(self.apps(), apps)
        self.assertEqual(
            (
                self.raw("/console-oidc/console_client_id"),
                self.raw("/console-oidc/console_client_secret"),
            ),
            console_files,
        )
        self.assertEqual(self.creds(SEAT_A), rotated)

        # 7. The developers' instance token: refused before anything is written.
        editor = self.bed.user_id(tb.DEVELOPERS, self.bed.developer_pat())
        events = self.bed.events_by(tb.DEVELOPERS, self.bed.developer_pat(), editor)
        status, _, err = self.tenant(
            "tenant-seat-x",
            "https://console-x.example",
            ZITADEL_INSTANCE_HOST=tb.DEVELOPERS,
            ZITADEL_PAT_FILE="/bootstrap/zadmin.pat",
        )
        self.assertEqual(status, 2, err)
        self.assertIn("the tenant role needs the instance 'fora-publishers', but zitadel is ", err)
        self.assertEqual(
            self.bed.events_by(tb.DEVELOPERS, self.bed.developer_pat(), editor),
            events,
            "a refused run wrote events",
        )
        self.assertEqual(self.bed.apps(tb.DEVELOPERS, self.bed.developer_pat()), {})
        self.assertIsNone(self.raw(f"{DIR}/tenant-seat-x.json"))

        # 8. Seat B, plain http as on the e2e stack: its own client in
        # Development mode; seat A's client and file are left as they were.
        a_file = self.raw(f"{DIR}/{SEAT_A}.json")
        self.must_tenant(SEAT_B, ORIGIN_B)
        b = self.assert_seat(SEAT_B, ORIGIN_B, True)
        self.assertNotEqual(b["client_id"], rotated["client_id"])
        after = self.apps()
        self.assertEqual(
            {name: config for name, config in after.items() if name != "fora-console-" + SEAT_B},
            apps,
        )
        self.assertEqual(self.raw(f"{DIR}/{SEAT_A}.json"), a_file)
        self.assert_secret_works(rotated)

        # 9. Stopped after the client is created and before its file is
        # written: the directory is a plain file, so the write fails.
        seat_c, origin_c, blocked = (
            "tenant-seat-c",
            "https://console-c.example",
            "/console-oidc/interrupted",
        )
        self.bed.shell(f"touch {blocked}")
        status, _, err = self.tenant(seat_c, origin_c, CONSOLE_OUT_DIR=blocked)
        self.assertEqual(status, 1, err)
        self.assertIn(f"app fora-console-{seat_c} created", err)
        self.assertIn(f"writing {blocked}/{seat_c}.json failed", err)
        self.assertIn("fora-console-" + seat_c, self.apps())
        self.assertIsNone(self.raw(f"{DIR}/{seat_c}.json"))
        self.bed.shell(f"rm {blocked} && mkdir {blocked}")
        err = self.must_tenant(seat_c, origin_c, CONSOLE_OUT_DIR=blocked)
        self.assertIn(f"app fora-console-{seat_c} got a new secret (no stored secret)", err)
        config = self.apps()["fora-console-" + seat_c]
        tb.assert_app(
            self, config, [origin_c + "/auth/callback"], [origin_c + "/signed-out"], False
        )
        c = self.creds(seat_c, blocked)
        self.assertEqual(c["client_id"], config["clientId"])
        self.assert_secret_works(c)

        # 10. A Zitadel that accepts the connection and never answers: the run
        # fails at the first request's deadline, and writes nothing.
        self.bed.start_sink()
        begun = time.monotonic()
        status, _, err = self.tenant(
            "tenant-seat-d", "https://console-d.example", ZITADEL_BASE_URL=tb.SINK
        )
        elapsed = time.monotonic() - begun
        self.assertEqual(status, 2, err)
        self.assertIn(f"did not answer within {DEADLINE}s", err)
        self.assertGreaterEqual(elapsed, DEADLINE, "the run gave up before the deadline")
        self.assertLess(elapsed, DEADLINE + 30, "the run outlived the request deadline")
        self.assertIsNone(self.raw(f"{DIR}/tenant-seat-d.json"))
        print(f"\nreal Zitadel tenant mode: {time.monotonic() - self.started:.0f}s", flush=True)


if __name__ == "__main__":
    unittest.main()
