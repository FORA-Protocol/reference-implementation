// What the zone-security instructions tell a publisher to send through their
// CDN's bot protection, and the answer they say proves the rule works. The
// instructions are text, in two places: the zone-security check of the setup
// steps (internal/setupsteps/steps.json), which the console shows and every
// package's README prints, and section 7 of DEPLOYMENT.md. The licensed-scope
// tests check this answer against the Workers runtime and the Lambda@Edge
// entry, and tests/node/zone-security-check-parity.test.ts holds both texts to
// it, so the answer a publisher is told to expect is the one the package gives.

/**
 * The check: an AI agent's read that carries a sig parameter and nothing else.
 * The package treats any request that carries sig as a signed address, and it
 * refuses this one for its missing expiry before it looks up any key.
 */
export const ZONE_SECURITY_CHECK = {
  userAgent: 'GPTBot/1.0',
  query: 'sig=check',
  status: 403,
  contentType: 'application/json',
  body: '{"error":"Invalid signature","reason":"missing_exp"}',
} as const;

/**
 * Every form of a sig parameter, with the reason the package refuses it for. A
 * bot rule that lets signed requests through matches the parameter's name,
 * whatever its value, so a sig with an empty value, or with no "=" at all, has
 * to be checked as well.
 */
export const SIGNED_FORMS: ReadonlyArray<readonly [query: string, reason: string]> = [
  ['sig=check', 'missing_exp'],
  ['sig=', 'missing_sig'],
  ['sig', 'missing_sig'],
];

/** A browser's User-Agent: the one section 8 of DEPLOYMENT.md checks people with. */
export const BROWSER = { 'user-agent': 'Mozilla/5.0 (Windows NT 10.0; Win64; x64)' } as const;

/** The User-Agent the zone-security check sends. */
export const CHECK_AGENT = { 'user-agent': ZONE_SECURITY_CHECK.userAgent } as const;
