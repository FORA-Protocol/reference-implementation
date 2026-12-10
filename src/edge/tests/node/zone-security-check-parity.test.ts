// Doc-parity guard for the zone-security check.
//
// The zone-security instructions tell a publisher which request shows that
// their bot rule lets signed requests through, and which answer the package
// gives it. They are text, in two places: the zone-security check of the setup
// steps (internal/setupsteps/steps.json), which the console shows and every
// package's README prints, and section 7 of DEPLOYMENT.md. The licensed-scope
// tests check ZONE_SECURITY_CHECK against the Workers runtime and the
// Lambda@Edge entry. This guard holds both texts to it, so an answer that
// changes in the package fails here until the instructions say it too.

import { readFileSync } from 'node:fs';
import { URL, fileURLToPath } from 'node:url';

import { describe, expect, it } from 'vitest';

import { ZONE_SECURITY_CHECK } from '../helpers/zone-security-check.js';

interface Check {
  run: string;
  expect: string;
}

// repoFile reads a file by its path from the repository root.
function repoFile(path: string): string {
  return readFileSync(fileURLToPath(new URL(`../../../../${path}`, import.meta.url)), 'utf8');
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function isCheck(value: unknown): value is Check {
  return isRecord(value) && typeof value.run === 'string' && typeof value.expect === 'string';
}

// zoneSecurityChecks is the check of every network whose edge step hands over a
// package: the last command of its zone-security part. A package network with
// no part, or a part that does not end with a check, fails the read.
function zoneSecurityChecks(): Array<readonly [network: string, check: Check]> {
  const data: unknown = JSON.parse(repoFile('internal/setupsteps/steps.json'));
  const integrations = isRecord(data) ? data.integrations : undefined;
  if (!isRecord(integrations)) throw new Error('steps.json has no integrations');
  const checks: Array<readonly [string, Check]> = [];
  for (const [network, step] of Object.entries(integrations)) {
    if (!isRecord(step) || step.integration !== 'edge_package') continue;
    const part = step.zone_security;
    const commands: unknown[] = isRecord(part) && Array.isArray(part.commands) ? part.commands : [];
    const check = commands.at(-1);
    if (!isCheck(check))
      throw new Error(`${network} hands over a package but has no zone-security check`);
    checks.push([network, check]);
  }
  return checks;
}

describe('the zone-security instructions print the answer the package gives', () => {
  const checks = zoneSecurityChecks();
  const { userAgent, query, status, contentType, body } = ZONE_SECURITY_CHECK;

  it('cover at least one network that hands over a package', () => {
    expect(checks.length).toBeGreaterThan(0);
  });

  it.each(checks)("%s's check sends the request and expects the answer", (_network, check) => {
    expect(check.run).toContain(`-A "${userAgent}"`);
    expect(check.run).toContain(`?${query}"`);
    expect(check.expect).toContain(`Expect ${status} with content-type: ${contentType}`);
    expect(check.expect).toContain(body);
  });

  it('section 7 of DEPLOYMENT.md expects the same answer', () => {
    const doc = repoFile('src/edge/DEPLOYMENT.md');
    const start = doc.indexOf('\n## 7. ');
    const end = doc.indexOf('\n## 8. ');
    expect(start, 'DEPLOYMENT.md has no section 7').toBeGreaterThan(-1);
    expect(end, 'DEPLOYMENT.md has no section 8 after section 7').toBeGreaterThan(start);
    const section = doc.slice(start, end);
    expect(section).toContain(`-A "${userAgent}"`);
    expect(section).toContain(`?${query}"`);
    expect(section).toContain(`HTTP/2 ${status}`);
    expect(section).toContain(`content-type: ${contentType}`);
    expect(section).toContain(body);
  });
});
