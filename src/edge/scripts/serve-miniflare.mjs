// Serve a pre-built worker bundle via Miniflare for local E2E / docker use.
// Reads env vars and exposes them to the worker as bindings, matching the
// shape parseEnv() expects in src/config.ts.
//
// Miniflare listens on loopback, one port above PORT, and PORT is served by the
// scheme front (scheme-front.mjs), which hands the worker the URL the client
// used: behind a TLS-terminating proxy that is an https URL, as on Cloudflare.
// SCHEME_FRONT_TRUSTED_PEER is that proxy's address, the one peer whose
// X-Forwarded-Proto the front takes.
//
// Usage:
//   EXCHANGE_URL=... EXCHANGE_WBA_URL=... ORIGIN_URL=... SCHEME_FRONT_TRUSTED_PEER=... \
//     node scripts/serve-miniflare.mjs

import process from 'node:process';
import { Miniflare } from 'miniflare';

import { startSchemeFront } from './scheme-front.mjs';

import { WORKERS_COMPAT } from './workers-compat.mjs';

const port = Number.parseInt(process.env.PORT ?? '8787', 10);
const runtimePort = port + 1;

function requireEnv(name) {
  const value = process.env[name];
  if (!value) {
    console.error(`missing required env ${name}`);
    process.exit(2);
  }
  return value;
}

const mf = new Miniflare({
  modules: true,
  scriptPath: process.env.WORKER_SCRIPT ?? 'dist/worker.mjs',
  host: '127.0.0.1',
  port: runtimePort,
  ...WORKERS_COMPAT,
  bindings: {
    EXCHANGE_URL: requireEnv('EXCHANGE_URL'),
    // EXCHANGE_WBA_URL points at the Exchange's Web Bot Auth directory
    // (/.well-known/http-message-signatures-directory); the worker resolves
    // signed-URL verify keys from its keys[] by RFC 7638 thumbprint.
    EXCHANGE_WBA_URL: requireEnv('EXCHANGE_WBA_URL'),
    ORIGIN_URL: requireEnv('ORIGIN_URL'),
    // Optional D5 pre-provisioned verify keys (inline JWK array). Passed only
    // when set so the worker falls back to fetching the WBA directory otherwise.
    ...(process.env.FORA_VERIFY_KEYS ? { FORA_VERIFY_KEYS: process.env.FORA_VERIFY_KEYS } : {}),
    // Optional self-publish signing key(s) served in the WBA directory's keys[]
    // (no kid) so the Exchange learns a catalog-writer's key via the well-known
    // fetch (Gate-1 self-signup) instead of a DB pre-seed. Passed only when set.
    ...(process.env.WBA_KEYS_JSON ? { WBA_KEYS_JSON: process.env.WBA_KEYS_JSON } : {}),
    ...(process.env.WBA_REVOCATION_URL
      ? { WBA_REVOCATION_URL: process.env.WBA_REVOCATION_URL }
      : {}),
    // Optional pre-signed directory response, served verbatim in place of the
    // unsigned directory. Passed only when set.
    ...(process.env.WBA_SIGNED_DIRECTORY_JSON
      ? { WBA_SIGNED_DIRECTORY_JSON: process.env.WBA_SIGNED_DIRECTORY_JSON }
      : {}),
  },
});

await mf.ready;
const front = startSchemeFront({
  port,
  runtimePort,
  style: 'original-url',
  trustedPeer: requireEnv('SCHEME_FRONT_TRUSTED_PEER'),
});
front.on('listening', () => {
  console.log(
    `edge ready: scheme front on http://0.0.0.0:${port}, Miniflare on http://127.0.0.1:${runtimePort}`,
  );
});

const shutdown = async () => {
  front.close();
  await mf.dispose();
  process.exit(0);
};
process.on('SIGTERM', shutdown);
process.on('SIGINT', shutdown);
