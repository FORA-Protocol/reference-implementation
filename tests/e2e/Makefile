.PHONY: deps lint typecheck deadcode test-fast

# Lint targets for the full-stack E2E harness (`tests/e2e/`).
# tests/e2e/pyproject.toml carries the dev dependencies; the ruff config is the
# root ruff.toml, and the root Makefile lints and formats every Python file in
# the repository from the root with it.
#
# Root delegation: the project Makefile's `lint` target descends here, closing
# the lint-coverage gap the build-tag pocket audit surfaced.
#
# STACK-DRIVING test execution lives in docker-compose (`make test-e2e` at root)
# and is intentionally absent from this Makefile — the runner container resolves
# its own venv via tests/e2e/Dockerfile. The `test-fast` target below is the
# exception: it runs ONLY the harness tests that need no stack at all.

deps:
	uv sync

# The harness bans of ADR-028 D8 (ruff-harness.toml): what a test module may not
# call. The root `lint` target checks this directory with every other Python
# file; this command walks this directory, which is what applies the file's
# test-module scope, and runs with --ignore-noqa, so no file can exempt itself.
# harness/test_harness_bans.py runs each ban on a sample violation and checks
# that this recipe still carries these arguments.
lint:
	uv run ruff check --config ruff-harness.toml --ignore-noqa .

# The root `typecheck` target descends here. When the repo's only mypy
# invocation lived under src/mcp/, deleting that tree took the whole Python
# type gate with it, so `make quality` reported green with no Python type
# checking at all while the harness kept growing. This restores the gate.
#
# Not --strict: the harness is untyped in places and interacts with untyped
# third-party stubs, so strict mode would be a wall of errors rather than a
# gate anyone keeps green. It checks what it can and is wired into `quality`,
# which is the property that was actually missing. This narrower gate is
# deliberate: the alternative on offer was no Python type gate at all.
#
# The scope is the harness and the code that drives it. A typecheck narrower
# than that leaves files that look covered and are not: the standalone drivers
# (`register_staging_agent.py`, `smoke_staging.py`) are linted, and they
# construct the harness's own types — exactly the arity/shape drift a type
# checker catches and a linter does not. The stub servers the stack runs
# (`agent-directory/`, `fake-bedrock/`, `sites/`) are linted only.
#
# The second command checks that mypy itself refuses the forms the harness types
# exist to refuse, using pairs of probe modules that are deliberately outside the
# first command's scope: each bad probe's docstring states the form it refuses,
# and it exists to produce errors. typecheck_probes/check.py requires exactly the
# errors the bad probes mark and nothing else. It runs here rather than in
# test-fast because mypy already runs in this target, so the cache is warm. The
# checker itself is in the first command's scope.
#
# vulture_whitelist.py is checked too: it names each symbol it excuses, so an entry
# whose symbol was removed or renamed fails here instead of excusing nothing.
typecheck:
	uv run mypy harness/ register_staging_agent.py smoke_staging.py \
		typecheck_probes/check.py vulture_whitelist.py
	uv run python typecheck_probes/check.py

# ADR-028 D8 H8: no dead harness code. vulture reads its scope, confidence and
# exclusions from [tool.vulture] in pyproject.toml, which says why each is there.
# harness/test_harness_deadcode.py runs the same configuration on sample dead code
# and checks that this recipe still runs vulture with no arguments of its own.
deadcode:
	uv run vulture

# The Python leg of the root `test-fast` (and so of `make quality`), which testing
# doctrine point 5 requires on every commit. It went missing when src/mcp was
# retired: `fmt`, `lint`, and `typecheck` each got a tests/e2e replacement for the
# deleted `-C src/mcp` call and this one did not, leaving the per-commit tier with
# no Python test execution at all.
#
# The selection is by name: every module in harness/ named test_guards_*.py or
# test_harness_*.py, and the files listed after the two patterns, whose names
# fit neither. A module with either prefix must need nothing brought up: no
# compose stack and no container. A suite that needs the stack takes another
# name, and the e2e runner collects it with the rest of the harness; run here,
# the compose_stack fixture would build and start the whole stack on every
# commit. A new suite with either prefix runs here with no edit to this file.
# Add a named file only if it needs nothing brought up. Vector and signing
# tests are here because their breakage otherwise surfaces much later, as a
# wall of unexplained signature rejections.
#
# A name that matches no file stops the whole selection. The shell passes a
# pattern that matches nothing to pytest as written, and pytest refuses a path
# that does not exist before it collects anything, so the run fails and make
# quality fails with it. Under pytest-xdist the refusal itself is not printed:
# the run reports only that no tests ran.
#
# The patterns do not cover every suite this tier has to run. A suite that
# skips in the e2e runner image, because a file or a tool it needs is not
# there, can run only on the host. If such a suite has neither prefix and is
# not named here, no gate runs it, and nothing reports that.
#
# The published-* and image-version guard modules earn their place for a
# different reason than the rest: they watch gates that `make quality` itself
# relies on. Running them in a later tier would mean a green quality run could
# keep asserting a property no longer being checked.
#
# The publish tool has three guard suites. Two were one module until their
# combined length passed the cap on a test file, and the third covers the paths it
# holds back. All three belong in this tier for the same reason, so a split that
# moved any one of them out would quietly remove part of the coverage this tier
# gives the publish tool.
#
# The workflow-script guard belongs here for a third reason: it is the only test
# that reads the real publishing workflow, and nothing else in this repository
# parses that file at all — there is no actionlint, no yamllint and no yq. Run it
# in a later tier and a green `make quality` would say nothing about the shell
# that publishes the images.
#
# The lambda-edge invoker guard belongs here for a fourth reason: the files it
# reads — the emulator's Dockerfile and its container probe — are not copied
# into the e2e runner image, so on that tier it can only skip. This is the one
# tier where it runs at all, and what it guards is a property whose breakage
# surfaces as an intermittent failure somewhere else entirely.
#
# The release-tool guard belongs here for the image-version reason: it drives the
# tool that performs the release edit, and that tool is what the image-version
# gate is protecting the tree from. The two share one fixture, so a change to
# either has to run both, and both run in the tier that gates every commit.
#
# The ver-wire guard is a pure AST scan of this tree: no stack, no Docker, well
# under a second, which is exactly the criterion above. It belongs in the
# per-commit tier because what it catches is invisible at run time — no service
# validates `ver` on the way in, and the two that read it echo it straight back
# to the caller, so a body that ships an empty or hand-written version passes the
# whole e2e suite. A guard whose subject cannot fail a test has to fail the commit.
# Its three pure-scan siblings, the single-offer-wire, denial-reason-key and
# no-redundant-or guards, meet the same criterion and run here too.
#
# The Web Bot Auth oracle suite belongs here because the conformance tests take
# its verdicts on trust. It pins the Python oracle to the draft's own test
# vectors and fires each of its named checks on the defect that check names: pure
# parsing and signatures, no stack, under a second. If the oracle drifts, every
# conformance verdict it gives is suspect, so the drift has to fail the commit.
#
# The stack-address guard belongs here for the buildx guard's reason: it reads
# scripts/e2e-stack.sh, which is not copied into the e2e runner image, so this is
# the one tier where it runs. It checks every address a stack can hold against the
# SDK's own SSRF classifier, and a block the guard refuses would otherwise surface
# only as every guarded fetch in a run being refused.
#
# The no-test-switches guard belongs here because a switch set again in a compose
# file passes every e2e run: it only relaxes a check. It reads the compose files.
#
# The key-file guard belongs here because the scripts and deploy/ are not in the
# e2e runner image (of scripts/ it carries only the key library), so on that tier
# it skips. It refuses a key generator that writes a
# private key and restricts its mode afterwards, which no run of anything shows: the
# file ends at the right mode either way, and was readable by others in between.
# It reads files.
#
# The mail-TLS guard belongs here for the no-test-switches guard's reason: mail
# sent without TLS still arrives, so every e2e run passes. It reads the compose
# file; its running check skips off the stack's network.
#
# The TLS-front guard belongs here because the Caddyfile and Pebble's
# configuration it reads are not in the e2e runner image, so on that tier it
# skips. It holds the front's sites equal to the names the hosts entries and the
# DNS sidecar point at it, which an e2e run otherwise finds only as a handshake
# failure in whichever test first reaches a missing name. It reads files.
#
# The self-contained-stack guard belongs here because what it catches passes
# every e2e run. It reads the e2e compose files and refuses a published host
# port, a written-out address, a fixed address outside the upper half of the
# stack's own /24, and a checkout folder mounted with write access. A stack that
# breaks one of these still comes up and passes when it runs alone. It fails only
# when a second stack shares the Docker daemon, and no gate starts two. The guard
# reads files and brings nothing up.
#
# The buildx guard belongs here for the lambda-edge invoker's reason, in its
# strongest form: the script it reads, scripts/check-buildx.sh, is not copied
# into the e2e runner image, so on that tier its skip mark fires and the module
# does not run. This is the one tier where it can run at all. Before this tier
# ran it, it ran on no tier, and the gate could be inverted or emptied with
# every tier still passing. It meets the criterion above: a docker stub on PATH
# and one subprocess, no stack brought up.
#
# The identity-list guard belongs here for the lambda-edge invoker's reason: it
# reads scripts/gen-e2e-keys.sh, which the e2e runner image does not carry, so on
# that tier it skips. It is also what checks that every per-test agent's host
# resolves to the agent-directory service, a fault that would otherwise surface
# only as signature refusals in the money-path suites. It reads two files and
# needs nothing brought up.
#
# The publisher-sites guard belongs here for the identity-list guard's reasons:
# it checks that every per-test publisher site resolves to the sites service and
# that the stack's importer job matches the production compose template, which
# the e2e runner image does not carry, so on that tier the template checks skip.
# A broken zone shows up there only as "no CDN detected" in the publisher suites.
# It reads two files and needs nothing brought up.
#
# The two obligation-registry modules test the registry machinery itself, not an
# obligation: the parser, the enum and decorator, the quote check and the
# end-of-session report, each in temporary trees and pytester subprocesses. No
# stack, no Docker. The quote check over the real registry needs the go binary
# to find the pinned protocol module, which only the host has, so this is the
# one tier where that check runs.
#
# The harness-seams module drives the send seam's own checks against a loopback
# stub: the strict shape check refusing an unknown field, the declared-negative
# verdict check, and the lint ban that keeps ClientConfig in one module. Those
# checks never fire against a healthy stack, so this is where each is seen to
# fail. No stack, no Docker.
#
# The harness-bans module runs ruff with ruff-harness.toml on one sample
# violation per ban, for the same reason: a misconfigured ban passes silently.
# It needs ruff, which only the host has, so this is the one tier it runs in.
#
# The harness-deadcode module does the same for vulture (H8): the real
# [tool.vulture] table on sample dead code, and the recipes that run it. It needs
# vulture, which only the host has.
#
# The fixture-git-env guard belongs here because its subject is this tier. The
# pre-push hook runs this tier with a GIT_DIR naming the developer's repository,
# and the guard is what shows that the suites here keep their git commands
# inside their own scratch repositories under that environment. It runs a
# sample of them in a child pytest, a few seconds per hook shape.
#
# The e2e-images guard belongs here for the lambda-edge invoker's reason: the
# service Dockerfiles, the publishing workflow and the push scripts it reads are
# not in the e2e runner image, so on that tier it skips. It is what keeps the
# e2e-only control service and the operator CLI out of the production images.
# It reads files and needs nothing brought up.
#
# The WBA entry-shape guard belongs here because the key-directories entrypoint
# it reads is not in the e2e runner image, so on that tier it skips. It runs the entrypoint's render step against the shared key helpers, and
# is what keeps every fixed identity's directory entry in the one shape the
# key-generation scripts write. It runs a Python subprocess and needs nothing
# brought up.
#
# The health-timing guard belongs here because the compose files it reads are not
# in the e2e runner image, so on that tier it skips. It is what keeps every health
# check paced by the shared timing: often while a container starts, rarely once it
# is healthy, which is most of the load the stack's checks put on a host. It reads
# files and needs nothing brought up.
#
# The compose-version guard belongs here for the buildx guard's reason: it drives
# scripts/check-compose-version.sh, which the e2e runner image does not carry,
# against a stub docker. A current machine never runs the gate's refusing branch,
# so this is where it is seen to fire.
#
# The CI-load guard belongs here for the same reason: scripts/host-load.sh and
# deploy/ci/buildkitd.toml are not in the e2e runner image, so on that tier it
# skips. It checks that the CI build's step limit is a key BuildKit reads, since
# BuildKit ignores a misspelled one without an error, and it runs the host-load
# script's summary on records whose answers are known and its recorder against
# stub commands. Nothing else checks either: the CI job passes with no limit, and
# prints whatever the summary says. It needs nothing brought up; the two cases
# that sample the real vmstat take about a second each.
#
# The stack-isolation guard belongs here beside the collection guard. That guard
# collects the real harness, so the conftest check refuses a test that declares no
# stack_isolation mode before any e2e run; but it passes just as well if the check
# stops refusing anything. This one feeds the check one stand-in test per kind of
# violation and requires each refusal. Pure Python, under a second.
#
# The SDK pin suites are three, one per form the gate checks: a final release, a
# tagged prerelease (a beta or a release candidate) and the commit form. All three
# drive scripts/check-sdk-pin-consistency.sh, which the e2e runner image does not
# carry, so this is the only tier they run in.
#
# FAST_TEST_WORKERS sets the number of pytest-xdist workers for this selection
# only. It is a command-line -n, so it overrides the -n 1 in pyproject.toml for
# this run alone; a pytest that one of these tests starts as a child process
# does not receive it.
FAST_TEST_WORKERS ?= 1

test-fast:
	uv run pytest -q -n $(FAST_TEST_WORKERS) \
		harness/test_guards_*.py harness/test_harness_*.py \
		harness/test_acceptance.py harness/test_httpsig_signer.py \
		harness/test_obligation_registry.py harness/test_obligation_report_plugin.py \
		harness/test_recipient.py harness/test_shards.py harness/test_wba_oracle.py \
		harness/test_public_file.py
