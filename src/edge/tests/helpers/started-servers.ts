// The servers a node test starts on loopback (the scheme front, the stub runtime
// behind it), each waited for until it listens and closed after the test. A test
// file that starts one registers `afterEach(closeStarted)`.

import type { Server } from 'node:http';
import type { AddressInfo } from 'node:net';

import { startSchemeFront } from '../../scripts/scheme-front.mjs';

const started: Server[] = [];

// Keeps `server` for closeStarted, and resolves with its port once it listens.
export function listening(server: Server): Promise<number> {
  started.push(server);
  return new Promise((resolve) => {
    const ready = () => resolve((server.address() as AddressInfo).port);
    if (server.listening) ready();
    else server.once('listening', ready);
  });
}

// A scheme front on a port the system picks, in front of the runtime at
// `runtimePort`; resolves with the front's port once it listens.
export function front(style: string, runtimePort: number, trustedPeer: string): Promise<number> {
  return listening(startSchemeFront({ port: 0, runtimePort, style, trustedPeer }));
}

// Closes every server started since the last call.
export async function closeStarted(): Promise<void> {
  await Promise.all(started.splice(0).map((s) => new Promise((done) => s.close(done))));
}
