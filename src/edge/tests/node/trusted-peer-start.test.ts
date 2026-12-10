// The trusted peer a front is started with, checked where each front starts.
//
// The scheme front (scripts/scheme-front.mjs, run as the local runtimes run it)
// and the AWS edge shim (tests/e2e/aws-edge/server.mjs, assembled as its image
// assembles it) compare a caller's address with the configured peer as text. A
// peer that no caller could match would read every request as http, and every
// signed https URL would then fail with nothing saying why. So each front refuses
// such a peer when it starts. These cases start the scheme front with every value
// in testdata/trusted-peer-vectors.json's refused_at_start and accepted_at_start,
// and the shim with every non-empty one; the shim with no peer at all stops on
// the missing variable instead.

import { spawnSync } from 'node:child_process';
import { copyFileSync, mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { URL, fileURLToPath } from 'node:url';

import { afterAll, afterEach, describe, expect, it } from 'vitest';

import { closeStarted, front } from '../helpers/started-servers.ts';

import { TRUSTED_PEER_VECTORS } from './trusted-peer-vectors.ts';

const SCHEME_FRONT = fileURLToPath(new URL('../../scripts/scheme-front.mjs', import.meta.url));
const AWS_EDGE = fileURLToPath(
  new URL('../../../../tests/e2e/aws-edge/server.mjs', import.meta.url),
);
const WELL_KNOWN = fileURLToPath(new URL('../../src/well-known.mjs', import.meta.url));
const REFUSAL = 'would match no caller';

const REFUSED = TRUSTED_PEER_VECTORS.refused_at_start;
const ACCEPTED = TRUSTED_PEER_VECTORS.accepted_at_start;

// The environment the fronts are started in: this process's, without a trusted
// peer or an Exchange key of its own, so a variable set in the shell running the
// tests cannot stand in for one a case sets or leaves out.
const NOT_INHERITED = new Set([
  'SCHEME_FRONT_TRUSTED_PEER',
  'FORA_CF_PUBLIC_PEM',
  'FORA_CF_PUBLIC_PEM_FILE',
]);
const INHERITED = Object.fromEntries(
  Object.entries(process.env).filter(([name]) => !NOT_INHERITED.has(name)),
);

// The shim's image copies server.mjs beside the two modules it imports.
const shim = mkdtempSync(join(tmpdir(), 'aws-edge-'));
copyFileSync(AWS_EDGE, join(shim, 'server.mjs'));
copyFileSync(WELL_KNOWN, join(shim, 'well-known.mjs'));
copyFileSync(SCHEME_FRONT, join(shim, 'scheme-front.mjs'));
afterAll(() => rmSync(shim, { recursive: true, force: true }));
afterEach(closeStarted);

function start(args: string[], env: Record<string, string> = {}) {
  return spawnSync(process.execPath, args, {
    env: { ...INHERITED, ...env },
    encoding: 'utf8',
    timeout: 10_000,
  });
}

describe('a front started with a trusted peer no caller could match', () => {
  it('has refused values to start with', () => {
    expect(REFUSED.length).toBeGreaterThan(0);
  });

  it.each(REFUSED)('stops the scheme front at start: $name', ({ trusted }) => {
    const done = start([SCHEME_FRONT, '0', '1', 'absolute-form', trusted]);
    expect(done.status).not.toBe(0);
    expect(done.stderr).toContain(REFUSAL);
  });

  it.each(REFUSED.filter((v) => v.trusted !== ''))(
    'stops the AWS edge shim at start: $name',
    ({ trusted }) => {
      const done = start([join(shim, 'server.mjs')], {
        ORIGIN_URL: 'http://origin.invalid',
        SCHEME_FRONT_TRUSTED_PEER: trusted,
      });
      expect(done.status).toBe(2);
      expect(done.stderr).toContain(REFUSAL);
    },
  );

  it('stops the AWS edge shim at start with no trusted peer', () => {
    const done = start([join(shim, 'server.mjs')], { ORIGIN_URL: 'http://origin.invalid' });
    expect(done.status).toBe(2);
    expect(done.stderr).toContain('missing env SCHEME_FRONT_TRUSTED_PEER');
  });
});

describe('a front started with a trusted peer a caller can match', () => {
  it('has accepted values to start with', () => {
    expect(ACCEPTED.length).toBeGreaterThan(0);
  });

  it.each(ACCEPTED)('starts the scheme front: $name', async ({ trusted }) => {
    expect(await front('absolute-form', 1, trusted)).toBeGreaterThan(0);
  });

  it.each(ACCEPTED)('lets the AWS edge shim past its trusted peer: $name', ({ trusted }) => {
    // The shim then stops on the next setting it reads, the Exchange's key, which
    // this case does not give it: it got past the peer.
    const done = start([join(shim, 'server.mjs')], {
      ORIGIN_URL: 'http://origin.invalid',
      SCHEME_FRONT_TRUSTED_PEER: trusted,
    });
    expect(done.status).toBe(2);
    expect(done.stderr).not.toContain(REFUSAL);
    expect(done.stderr).toContain('missing env FORA_CF_PUBLIC_PEM');
  });
});
