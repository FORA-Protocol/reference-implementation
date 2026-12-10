"""Guard: mail in the stack travels over TLS, as a deployment's does.

Zitadel sends every email both of its instances send (sign-up codes, password
resets) to mailpit. A deployment's mail leaves over TLS to a relay whose
certificate it verifies, so the stack does the same:

* Zitadel's SMTP settings turn TLS on (``ZITADEL_DEFAULTINSTANCE_SMTPCONFIGURATION_TLS``),
  and Zitadel trusts the stack's ACME CA through ``SSL_CERT_FILE``;
* mailpit requires TLS on its SMTP port (``MP_SMTP_REQUIRE_TLS``), under the
  certificate the mailpit-cert one-shot obtains over ACME from Pebble for the
  name mailpit (``tests/e2e/acme/mail-certificate.sh``).

An overlay that adds a mail server of its own cannot reuse the base file's
definitions, because anchors do not cross files and compose's ``extends`` merges
the network aliases, the environment and ``depends_on`` instead of replacing
them. So it writes them out: its certificate one-shot runs mailpit-cert's image,
entrypoint, CA setting and mounts, with only the mail name and the certificate
volume its own, and its server runs mailpit's image. A check holds each overlay's
copies equal to the base file's.

The compose checks read the files. The running check, in-network only, opens two
connections to mailpit's SMTP port: a plain one, which must get no greeting,
and one that starts with a TLS handshake verified against the stack's CA alone,
which must be greeted. The sign-up suites, which read the codes Zitadel mailed,
are what show that Zitadel's mail gets through.
"""

from __future__ import annotations

from collections.abc import Callable

import pytest
import yaml

from ._compose import COMPOSE_FILE, stack_overlays
from .guard_harness import guard_marks
from .local_ca import require_in_network, smtp_greeting

pytestmark = guard_marks(
    skip_when=not COMPOSE_FILE.is_file(),
    reason="docker-compose.e2e.yml is not beside this harness",
)

_SMTP_PORT = 1025
_MAILPIT = "mailpit"


def _mail_problems(services: dict, bundle: str) -> list[str]:
    zitadel = services["zitadel"].get("environment") or {}
    mailpit = services[_MAILPIT].get("environment") or {}
    problems = []
    if zitadel.get("ZITADEL_DEFAULTINSTANCE_SMTPCONFIGURATION_TLS") != "true":
        problems.append("Zitadel sends mail without TLS")
    if zitadel.get("SSL_CERT_FILE") != bundle:
        problems.append("Zitadel does not trust the stack's CA for its mail connection")
    if mailpit.get("MP_SMTP_REQUIRE_TLS") != "true":
        problems.append("mailpit accepts SMTP without TLS")
    if not (mailpit.get("MP_SMTP_TLS_CERT") and mailpit.get("MP_SMTP_TLS_KEY")):
        problems.append("mailpit has no certificate for SMTP")
    return problems


def test_zitadel_sends_mail_over_tls_to_a_mailpit_that_requires_it() -> None:
    document = yaml.safe_load(COMPOSE_FILE.read_text())
    problems = _mail_problems(document["services"], document["x-tls-ca-bundle"])
    assert not problems, "\n".join(problems)


def test_the_mail_check_refuses_each_plaintext_setting() -> None:
    document = yaml.safe_load(COMPOSE_FILE.read_text())
    bundle = document["x-tls-ca-bundle"]
    for service, name, value in [
        ("zitadel", "ZITADEL_DEFAULTINSTANCE_SMTPCONFIGURATION_TLS", "false"),
        ("zitadel", "SSL_CERT_FILE", ""),
        (_MAILPIT, "MP_SMTP_REQUIRE_TLS", "false"),
        (_MAILPIT, "MP_SMTP_TLS_CERT", ""),
    ]:
        services = yaml.safe_load(COMPOSE_FILE.read_text())["services"]
        services[service]["environment"][name] = value
        assert _mail_problems(services, bundle), f"{service} {name}={value!r} passed"


_MAILPIT_CERT = "mailpit-cert"
#: The setting naming the certificate a one-shot obtains, and the volume it writes
#: the certificate to: what each copy of the one-shot sets for itself.
_MAIL_DOMAIN = "MAIL_DOMAIN"
_CERTS = "/certs"


def _repository(image: str) -> str:
    """The image's name without its tag."""
    return image.rpartition(":")[0] or image


def _shared(service: dict) -> dict[str, object]:
    """What a mail certificate one-shot takes from mailpit-cert: all but its name and volume."""
    environment = dict(service.get("environment") or {})
    environment.pop(_MAIL_DOMAIN, None)
    return {
        "image": service.get("image"),
        "entrypoint": service.get("entrypoint"),
        "environment": environment,
        "volumes": [v for v in service.get("volumes") or [] if v.split(":")[1] != _CERTS],
    }


def _copy_problems(base: dict, overlay: dict) -> list[str]:
    """Where an overlay's mail certificate one-shot or mail server differs from the base file's.

    A one-shot is a service running mailpit-cert's image or entrypoint; a mail
    server is one running mailpit's image under any tag.
    """
    cert, server = _shared(base[_MAILPIT_CERT]), base[_MAILPIT]["image"]
    problems = []
    for name, service in (overlay.get("services") or {}).items():
        image = str(service.get("image", ""))
        if _repository(image) == _repository(server) and image != server:
            problems.append(f"{name} runs {image}, not {_MAILPIT}'s {server}")
        if _repository(image) == _repository(str(cert["image"])) or (
            service.get("entrypoint") == cert["entrypoint"]
        ):
            mine = _shared(service)
            problems += [
                f"{name}'s {key} is {mine[key]!r}, not {_MAILPIT_CERT}'s {cert[key]!r}"
                for key in cert
                if mine[key] != cert[key]
            ]
    return problems


def test_each_overlay_mail_server_copies_the_base_file_exactly() -> None:
    base = yaml.safe_load(COMPOSE_FILE.read_text())["services"]
    for path, overlay in stack_overlays():
        problems = _copy_problems(base, overlay)
        assert not problems, f"{path.name}: " + "\n".join(problems)


def _overlay_copy(base: dict) -> dict:
    """An overlay with a copy of the base file's one-shot and server for another name."""
    cert = {**base[_MAILPIT_CERT], "environment": {**base[_MAILPIT_CERT]["environment"]}}
    cert["environment"][_MAIL_DOMAIN] = "mail.example"
    cert["volumes"] = [v for v in cert["volumes"] if v.split(":")[1] != _CERTS] + ["own:/certs"]
    return {"services": {"svc-cert": cert, "svc": {"image": base[_MAILPIT]["image"]}}}


def test_the_copy_check_passes_an_exact_copy() -> None:
    base = yaml.safe_load(COMPOSE_FILE.read_text())["services"]
    assert not _copy_problems(base, _overlay_copy(base))


@pytest.mark.parametrize(
    ("service", "edit", "expected"),
    [
        ("svc", lambda s: s.update(image="axllent/mailpit:v0.0.1"), "svc runs axllent/mailpit"),
        ("svc-cert", lambda s: s.update(image="goacme/lego:v0.0.1"), "svc-cert's image"),
        (
            "svc-cert",
            lambda s: s["environment"].update(LEGO_CA_CERTIFICATES="/other.pem"),
            "svc-cert's environment",
        ),
        (
            "svc-cert",
            lambda s: s.update(volumes=[v for v in s["volumes"] if "acme-ca" not in v]),
            "svc-cert's volumes",
        ),
    ],
    ids=["server-tag", "one-shot-tag", "one-shot-ca", "one-shot-mount"],
)
def test_the_copy_check_refuses_each_drift(
    service: str, edit: Callable[[dict], None], expected: str
) -> None:
    base = yaml.safe_load(COMPOSE_FILE.read_text())["services"]
    overlay = _overlay_copy(base)
    edit(overlay["services"][service])
    problems = _copy_problems(base, overlay)
    assert any(p.startswith(expected) for p in problems), problems


# The one test here that talks to the stack: it reads mailpit and changes nothing,
# so its contract is the stack's, not the module's isolated one.
@pytest.mark.stack_isolation("shared-without-cleanup")
def test_mailpit_greets_only_a_client_that_starts_with_tls() -> None:
    require_in_network()
    plain = smtp_greeting(_MAILPIT, _SMTP_PORT, tls=False)
    assert plain is None, f"mailpit greeted a plaintext client: {plain!r}"
    greeting = smtp_greeting(_MAILPIT, _SMTP_PORT, tls=True)
    assert greeting is not None and greeting.startswith("220"), greeting
