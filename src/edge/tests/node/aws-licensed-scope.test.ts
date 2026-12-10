// The demo-on-AWS edge with a licensed scope: the real Lambda@Edge entry, no
// origin mode (CloudFront fetches the origin), and LICENSED_PATHS_JSON naming
// the four prefixes the demo publishers sell. The demo stack renders the same
// list into the bundle (licensed_paths in deploy/terraform/stacks/demo-aws).
//
// Three properties. An AI bot reading a license document, which sits outside
// the scope, reaches the origin, so an agent can read the terms before it
// buys. The publisher's own discovery document and RSL file reach the origin
// too: they are never the edge's to answer. The same bot under each prefix that
// is for sale is still sent to negotiate. Each is checked for a declared AI
// User-Agent and for a request with no User-Agent, which the edge also treats
// as a bot.
//
// A request that carries sig is not held to the scope: the bot rule in the
// zone-security instructions lets it past Bot Control, so the function checks
// it on any path and whoever sends it. The upper-case SIG is no signature, and
// the check the instructions print gets exactly the answer they promise.
//
// The entry runs here in Node, not under the Lambda runtime emulator: the
// emulator containers of the end-to-end stack serve no licensed scope.
import type { CloudFrontRequest } from 'hono/lambda-edge';
import { afterAll, beforeAll, describe, expect, it, vi } from 'vitest';

import type { handler as awsHandler } from '../../src/entries/aws-lambda.js';
import { PUBLISHER_DOCUMENT_PATHS } from '../../src/types.js';
import { makeViewerRequestEvent as makeEvent } from '../helpers/cloudfront.js';
import { PUB_ORIGIN } from '../helpers/test-setup.js';
import {
  BROWSER,
  CHECK_AGENT,
  SIGNED_FORMS,
  ZONE_SECURITY_CHECK,
} from '../helpers/zone-security-check.js';

const SCOPE = ['/articles/', '/lyrics/', '/tracks/', '/sfx/'];
const LICENSE_PATH = '/licensing/harmonia/music-v0.1.txt';
const BOTS: Record<string, Record<string, string>> = {
  'Claude-User': { 'user-agent': 'Mozilla/5.0 (compatible; Claude-User/1.0)' },
  'no User-Agent': {},
};

let handler: typeof awsHandler;

function isRequest(result: Awaited<ReturnType<typeof awsHandler>>): result is CloudFrontRequest {
  return 'uri' in result;
}

beforeAll(async () => {
  vi.stubEnv('EXCHANGE_URL', 'https://exchange.test');
  vi.stubEnv(
    'EXCHANGE_WBA_URL',
    'https://exchange.test/.well-known/http-message-signatures-directory',
  );
  vi.stubEnv('LICENSED_PATHS_JSON', JSON.stringify(SCOPE));
  ({ handler } = await import('../../src/entries/aws-lambda.js'));
});

afterAll(() => {
  vi.unstubAllEnvs();
});

describe.each(Object.entries(BOTS))('AWS entry with the demo scope, bot with %s', (_, headers) => {
  it('passes a license document read to the origin', async () => {
    const result = await handler(makeEvent(`${PUB_ORIGIN}${LICENSE_PATH}`, headers));
    expect(isRequest(result)).toBe(true);
    if (!isRequest(result)) return;
    expect(result.uri).toBe(LICENSE_PATH);
  });

  it.each(PUBLISHER_DOCUMENT_PATHS)('passes a read of %s to the origin', async (path) => {
    const result = await handler(makeEvent(`${PUB_ORIGIN}${path}`, headers));
    expect(isRequest(result)).toBe(true);
    if (!isRequest(result)) return;
    expect(result.uri).toBe(path);
  });

  it.each(SCOPE)('sends a read under %s to negotiate', async (prefix) => {
    const result = await handler(makeEvent(`${PUB_ORIGIN}${prefix}item`, headers));
    expect(isRequest(result)).toBe(false);
    if (isRequest(result)) return;
    expect(result.status).toBe('403');
    expect((JSON.parse(result.body ?? '{}') as { reason?: string }).reason).toBe('ai_bot');
  });
});

describe('AWS entry with the demo scope, a request that carries sig', () => {
  // A pass-through would hand the request back to CloudFront instead.
  it.each(SIGNED_FORMS)(
    'with ?%s is refused outside the licensed paths, even from a browser',
    async (query, reason) => {
      const result = await handler(makeEvent(`${PUB_ORIGIN}/about/team?${query}`, BROWSER));
      expect(isRequest(result)).toBe(false);
      if (isRequest(result)) return;
      expect(result.status).toBe('403');
      expect(JSON.parse(result.body ?? '{}')).toEqual({ error: 'Invalid signature', reason });
    },
  );

  it('gets the answer the zone-security instructions print for their check', async () => {
    const url = `${PUB_ORIGIN}/articles/42?${ZONE_SECURITY_CHECK.query}`;
    const result = await handler(makeEvent(url, CHECK_AGENT));
    expect(isRequest(result)).toBe(false);
    if (isRequest(result)) return;
    expect(result.status).toBe(String(ZONE_SECURITY_CHECK.status));
    expect(result.headers?.['content-type']?.[0]?.value).toBe(ZONE_SECURITY_CHECK.contentType);
    expect(result.body).toBe(ZONE_SECURITY_CHECK.body);
  });

  it('is unsigned when the parameter is spelled SIG', async () => {
    const bot = await handler(makeEvent(`${PUB_ORIGIN}/articles/42?SIG=x`, CHECK_AGENT));
    expect(isRequest(bot)).toBe(false);
    if (isRequest(bot)) return;
    expect(bot.status).toBe('403');
    expect(bot.headers?.['x-content-rules']?.[0]?.value).toBe(
      `${PUB_ORIGIN}/.well-known/fora.json`,
    );
    expect((JSON.parse(bot.body ?? '{}') as { reason?: string }).reason).toBe('ai_bot');

    const person = await handler(makeEvent(`${PUB_ORIGIN}/about/team?SIG=x`, BROWSER));
    expect(isRequest(person)).toBe(true);
    if (!isRequest(person)) return;
    expect(person.querystring).toBe('SIG=x');
  });
});
