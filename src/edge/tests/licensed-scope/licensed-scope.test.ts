// A publisher that licenses part of its site: LICENSED_PATHS_JSON names
// /article/ (vitest.config.ts), and nothing else is for sale. This project runs
// the real Workers runtime through SELF, so the answers come from the route.
//
// Three properties, each a way the scope could go wrong. An AI bot reading
// outside the scope reaches the origin, because that content is not licensed
// and refusing it would block the publisher's public pages. The same bot inside
// the scope is sent to negotiate. And the publisher's documents, which a denied
// bot is sent to read, pass through to the origin wherever the scope lies.
//
// A request that carries sig is not held to the scope. The bot rule in the
// zone-security instructions lets every request with sig past the CDN's bot
// protection on the publisher's host, so the Worker checks each one, on any
// path and whoever sends it. The upper-case SIG is no signature at all, the
// way the instructions say, and the check they print gets exactly the answer
// they promise.
import { SELF } from 'cloudflare:test';
import { beforeAll, beforeEach, describe, expect, it } from 'vitest';

import { PUBLISHER_DOCUMENT_PATHS } from '../../src/types.js';
import { fetchMock } from '../helpers/fetch-mock.js';
import { PUB_ORIGIN, setupE2ETest } from '../helpers/test-setup.js';
import {
  BROWSER,
  CHECK_AGENT,
  SIGNED_FORMS,
  ZONE_SECURITY_CHECK,
} from '../helpers/zone-security-check.js';

const ORIGIN_BODY = 'public page';
const BOT = { 'user-agent': 'GPTBot/1.0' };

beforeAll(async () => {
  await setupE2ETest();
});

beforeEach(() => {
  fetchMock.reset();
  fetchMock
    .get('https://origin.pub.test')
    .intercept({ path: /.*/, method: 'GET' })
    .reply(200, ORIGIN_BODY)
    .persist();
});

describe('an AI bot on a site that licenses /article/', () => {
  it('reaches the origin outside the licensed paths', async () => {
    const res = await SELF.fetch(`${PUB_ORIGIN}/about/team`, { headers: BOT });
    expect(res.status).toBe(200);
    expect(await res.text()).toBe(ORIGIN_BODY);
  });

  it('is sent to negotiate inside them', async () => {
    const res = await SELF.fetch(`${PUB_ORIGIN}/article/42`, { headers: BOT });
    expect(res.status).toBe(403);
    expect(((await res.json()) as { reason: string }).reason).toBe('ai_bot');
  });

  it('is sent to negotiate when the licensed path is spelled another way', async () => {
    const res = await SELF.fetch(`${PUB_ORIGIN}/%61rticle/42`, { headers: BOT });
    expect(res.status).toBe(403);
  });

  it.each(PUBLISHER_DOCUMENT_PATHS)('reads %s from the origin', async (path) => {
    // Outside the licensed paths, like the rest of the public site; the
    // whole-site project (tests/workers) covers the same addresses inside them.
    const res = await SELF.fetch(`${PUB_ORIGIN}${path}`, { headers: BOT });
    expect(res.status).toBe(200);
    expect(await res.text()).toBe(ORIGIN_BODY);
  });
});

describe('a request that carries sig on a site that licenses /article/', () => {
  // A pass-through would answer with the origin's 200 and its page.
  it.each(SIGNED_FORMS)(
    'with ?%s is refused outside the licensed paths, even from a browser',
    async (query, reason) => {
      const res = await SELF.fetch(`${PUB_ORIGIN}/about/team?${query}`, { headers: BROWSER });
      expect(res.status).toBe(403);
      expect(await res.json()).toEqual({ error: 'Invalid signature', reason });
    },
  );

  it('gets the answer the zone-security instructions print for their check', async () => {
    const res = await SELF.fetch(`${PUB_ORIGIN}/article/42?${ZONE_SECURITY_CHECK.query}`, {
      headers: CHECK_AGENT,
    });
    expect(res.status).toBe(ZONE_SECURITY_CHECK.status);
    expect(res.headers.get('content-type')).toBe(ZONE_SECURITY_CHECK.contentType);
    expect(await res.text()).toBe(ZONE_SECURITY_CHECK.body);
  });

  it('is unsigned when the parameter is spelled SIG', async () => {
    const bot = await SELF.fetch(`${PUB_ORIGIN}/article/42?SIG=x`, { headers: CHECK_AGENT });
    expect(bot.status).toBe(403);
    expect(bot.headers.get('x-content-rules')).toBe(`${PUB_ORIGIN}/.well-known/fora.json`);
    expect(((await bot.json()) as { reason: string }).reason).toBe('ai_bot');

    const person = await SELF.fetch(`${PUB_ORIGIN}/about/team?SIG=x`, { headers: BROWSER });
    expect(person.status).toBe(200);
    expect(await person.text()).toBe(ORIGIN_BODY);
  });
});
