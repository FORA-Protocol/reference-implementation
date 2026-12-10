// CloudFront canned-policy signed-URL verifier used as a local stand-in for
// a real CloudFront distribution in the FORA demo E2E. Runs the exact
// cryptographic check CloudFront performs (RSA-SHA1 over the canned policy
// JSON) against the Exchange-minted URL; if valid, proxies to the origin. The
// publisher's own discovery document and RSL file are forwarded to the origin
// with no signed URL asked for, as a distribution's behaviour for them would.
//
// The canned-policy format is:
//
//   <URL>?Expires=<epoch>&Signature=<cloudfront-base64url>&Key-Pair-Id=<kid>
//
// with Signature := RSA-SHA1(private_key, canonical-policy-JSON), and
// CloudFront-base64url is standard base64 with + -> -, / -> ~, = -> _.
//
// Env:
//   ORIGIN_URL         e.g. http://publisher:8003         (proxy on success)
//   PORT               listen port (default 8788)
//   SCHEME_FRONT_TRUSTED_PEER
//                      the address of the proxy that forwards here: the one
//                      peer whose X-Forwarded-Proto is believed

import { createHash, createPublicKey, createVerify } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { createServer } from 'node:http';

import { clientScheme, trustedPeerAddress } from './scheme-front.mjs';
// Shared with the Hono edge worker (src/edge/src/well-known.mjs, copied
// into the image at build time) so this shim cannot drift from the canonical
// discovery addresses and key-directory shapes.
import {
  PUBLISHER_DOCUMENT_PATHS,
  WBA_DIRECTORY_CONTENT_TYPE,
  WBA_PATH,
  buildPublisherWba,
  signedDirectoryFrom,
  signedDirectoryHeaders,
} from './well-known.mjs';

const PORT = Number.parseInt(process.env.PORT ?? '8788', 10);
const ORIGIN_URL = required('ORIGIN_URL');
const TRUSTED_PEER = trustedPeerOrExit(required('SCHEME_FRONT_TRUSTED_PEER'));
// This publisher's signing key(s), served in the WBA directory's keys[] (no kid)
// so the Exchange learns them via the well-known fetch (no DB pre-seed). Optional.
const WBA_KEYS = process.env.WBA_KEYS_JSON ? JSON.parse(process.env.WBA_KEYS_JSON) : undefined;
// Optional directory-level revocation_url advertised in the WBA directory.
const WBA_REVOCATION_URL = process.env.WBA_REVOCATION_URL || undefined;
// Optional pre-signed directory response (WBA_SIGNED_DIRECTORY_JSON), made
// offline for this host and served verbatim in place of the unsigned directory.
// Read at start-up so a malformed value stops the shim rather than every fetch.
const WBA_SIGNED = process.env.WBA_SIGNED_DIRECTORY_JSON
  ? signedDirectoryFrom(process.env.WBA_SIGNED_DIRECTORY_JSON)
  : undefined;
// CloudFront RSA verify key provisioned out-of-band (trusted key group model);
// the cdn-keys.json route is retired (D4). MUST be the public half of the
// Exchange's RSA key. Read from FORA_CF_PUBLIC_PEM, or the file at
// FORA_CF_PUBLIC_PEM_FILE (the e2e stack writes an ephemeral key to a shared
// volume at stack-up rather than committing it).
const CF_PUBLIC_PEM = pemFromEnvOrFile('FORA_CF_PUBLIC_PEM');

let publicKey;

// The trusted peer, refused at start as every other start-up check here refuses:
// a message on stderr and exit 2, not a stack trace.
function trustedPeerOrExit(raw) {
  try {
    return trustedPeerAddress(raw);
  } catch (err) {
    console.error(err instanceof Error ? err.message : String(err));
    process.exit(2);
  }
}

function required(name) {
  const v = process.env[name];
  if (!v) {
    console.error(`missing env ${name}`);
    process.exit(2);
  }
  return v;
}

// pemFromEnvOrFile returns the PEM from <name>, or (when unset) the file at
// <name>_FILE. Exits when neither is set or the file is unreadable, so a
// mis-provisioned stack fails fast rather than starting with no verify key.
function pemFromEnvOrFile(name) {
  const direct = process.env[name];
  if (direct) return direct;
  const file = process.env[`${name}_FILE`];
  if (!file) {
    console.error(`missing env ${name} (and ${name}_FILE)`);
    process.exit(2);
  }
  try {
    const pem = readFileSync(file, 'utf8');
    console.log(`resolved ${name} from ${name}_FILE (${file})`);
    return pem;
  } catch (err) {
    console.error(`missing env ${name}: ${name}_FILE (${file}) unreadable: ${err}`);
    process.exit(2);
  }
}

function loadPublicKey() {
  publicKey = createPublicKey(CF_PUBLIC_PEM);
  console.log('loaded RSA public key');
}

function cfBase64Decode(s) {
  const std = s.replaceAll('-', '+').replaceAll('~', '/').replaceAll('_', '=');
  return Buffer.from(std, 'base64');
}

function verifyCannedPolicy(url) {
  const expires = url.searchParams.get('Expires');
  const kid = url.searchParams.get('Key-Pair-Id');
  const sigEnc = url.searchParams.get('Signature');
  if (!expires || !kid || !sigEnc) {
    return { valid: false, reason: 'missing-cloudfront-params' };
  }
  const now = Math.floor(Date.now() / 1000);
  if (Number.parseInt(expires, 10) < now) {
    return { valid: false, reason: 'expired' };
  }
  // Reconstruct the canonical resource URL by stripping CF params.
  const canonical = new URL(url.toString());
  canonical.searchParams.delete('Expires');
  canonical.searchParams.delete('Signature');
  canonical.searchParams.delete('Key-Pair-Id');
  const resource = canonical.toString();

  const policy = JSON.stringify({
    Statement: [
      {
        Resource: resource,
        Condition: { DateLessThan: { 'AWS:EpochTime': Number.parseInt(expires, 10) } },
      },
    ],
  });

  const sig = cfBase64Decode(sigEnc);
  const verifier = createVerify('RSA-SHA1');
  verifier.update(policy);
  verifier.end();
  const ok = verifier.verify(publicKey, sig);
  return ok ? { valid: true, resource } : { valid: false, reason: 'signature_mismatch' };
}

// The origin read for one request: `url` is the viewer URL handle derived and
// checked, so the path forwarded is the one the policy check saw.
async function proxyToOrigin(req, res, url) {
  const origin = new URL(ORIGIN_URL);
  origin.pathname = url.pathname;
  origin.search = '';
  const upstream = await fetch(origin.toString(), { method: req.method });
  res.writeHead(upstream.status, Object.fromEntries(upstream.headers));
  if (upstream.body) {
    const reader = upstream.body.getReader();
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      res.write(value);
    }
  }
  res.end();
}

function reply(res, status, body, headers = {}) {
  res.writeHead(status, { 'content-type': 'application/json', ...headers });
  res.end(typeof body === 'string' ? body : JSON.stringify(body));
}

// The URL the viewer requested. CloudFront terminates TLS itself, so the
// Resource of its canned policy names the https URL the viewer used. This shim is
// reached behind the stack's TLS-terminating proxy instead, which reports the
// viewer's scheme in X-Forwarded-Proto; the edges' scheme front decides whether
// to believe it (src/edge/scripts/scheme-front.mjs, copied beside this file):
// only from SCHEME_FRONT_TRUSTED_PEER, the proxy that forwards here. The URL is
// that scheme, the Host and the path: an absolute-form target (GET https://...)
// names a scheme and a host of the caller's choosing, so it is refused (null).
function viewerUrl(req) {
  const target = req.url ?? '/';
  if (!target.startsWith('/')) return null;
  return new URL(`${clientScheme(req, TRUSTED_PEER)}://${req.headers.host}${target}`);
}

async function handle(req, res) {
  const url = viewerUrl(req);
  if (url === null) {
    reply(res, 400, { error: 'request target must be a path' });
    return;
  }
  if (url.pathname === '/healthz') {
    res.writeHead(200, { 'content-type': 'text/plain' });
    res.end('ok');
    return;
  }
  if (PUBLISHER_DOCUMENT_PATHS.includes(url.pathname) && ['GET', 'HEAD'].includes(req.method)) {
    // The publisher's own documents live on its origin: forwarded whatever the
    // client, and the origin's status, headers and body come back unchanged.
    await forwardToOrigin(req, res, url);
    return;
  }
  if (url.pathname === WBA_PATH) {
    // The publisher's self key as a Web Bot Auth directory (no kid), so the Exchange learns it
    // via the well-known fetch. Absent when no self key is provisioned → 404.
    if (WBA_SIGNED) {
      res.writeHead(200, signedDirectoryHeaders(WBA_SIGNED));
      res.end(WBA_SIGNED.body);
      return;
    }
    if (!WBA_KEYS) {
      reply(res, 404, { error: 'not found' });
      return;
    }
    reply(res, 200, buildPublisherWba(WBA_KEYS, WBA_REVOCATION_URL), {
      'content-type': WBA_DIRECTORY_CONTENT_TYPE,
    });
    return;
  }
  if (req.method !== 'GET') {
    reply(res, 405, { error: 'method not allowed' });
    return;
  }
  const result = verifyCannedPolicy(url);
  if (!result.valid) {
    reply(res, 403, { error: 'Invalid signature', reason: result.reason });
    return;
  }
  await forwardToOrigin(req, res, url);
}

async function forwardToOrigin(req, res, url) {
  try {
    await proxyToOrigin(req, res, url);
  } catch (err) {
    reply(res, 502, { error: 'origin fetch failed', detail: String(err) });
  }
}

loadPublicKey();
const server = createServer((req, res) => {
  handle(req, res).catch((err) => {
    console.error('unhandled', err);
    try {
      reply(res, 500, { error: 'internal' });
    } catch {
      /* ignore */
    }
  });
});
server.listen(PORT, '0.0.0.0', () => {
  console.log(`aws-edge shim listening on :${PORT} proxying to ${ORIGIN_URL}`);
});

// Expose the SHA-256 of the loaded public key for smoke checks.
setTimeout(() => {
  try {
    const der = publicKey.export({ type: 'spki', format: 'der' });
    console.log('pubkey sha256:', createHash('sha256').update(der).digest('hex').slice(0, 16));
  } catch (err) {
    console.error('pubkey sha256 failed:', err);
  }
}, 0);
