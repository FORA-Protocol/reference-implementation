// testdata/trusted-peer-vectors.json, read once for the node tests: how a
// caller's address is matched with the trusted peer, and the peers a front
// accepts and refuses at start.

import { readFileSync } from 'node:fs';
import { URL } from 'node:url';

export interface TrustedPeerCase {
  name: string;
  address: string;
  trusted: string;
  match: boolean;
}

export interface StartPeer {
  name: string;
  trusted: string;
}

interface TrustedPeerVectors {
  cases: TrustedPeerCase[];
  accepted_at_start: StartPeer[];
  refused_at_start: StartPeer[];
}

export const TRUSTED_PEER_VECTORS: TrustedPeerVectors = JSON.parse(
  readFileSync(new URL('../../../../testdata/trusted-peer-vectors.json', import.meta.url), 'utf8'),
);
