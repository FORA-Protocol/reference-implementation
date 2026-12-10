.PHONY: deps typecheck

# Typecheck for the WBA oracle sidecar; the root `typecheck` target descends
# here, so this TypeScript is held to the edge worker's tsc strictness flags.
# Biome formats and lints it from the repository root, with the root
# biome.jsonc. It has no test target of its own: what it does is exercised
# through the e2e harness, by tests/e2e/harness/test_wba_oracle_ts.py against
# the running container.

deps:
	npm ci

typecheck:
	npm run typecheck
