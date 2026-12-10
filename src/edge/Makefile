.PHONY: deps lint typecheck test test-fast dev deploy

# Biome formats and lints this package from the repository root, with the
# root biome.jsonc.

deps:
	npm install

lint:
	npm run lint
	npm run cycles

typecheck:
	npm run typecheck

test test-fast:
	npm test

dev:
	npm run dev

deploy:
	npm run deploy
