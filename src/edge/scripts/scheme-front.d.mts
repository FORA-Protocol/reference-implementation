import type { IncomingMessage, Server } from 'node:http';

export declare function peerAddress(address: string | undefined): string;

export declare function trustedPeerAddress(raw: string | undefined): string;

export declare function clientScheme(req: IncomingMessage, trustedPeer: string): 'http' | 'https';

export declare function startSchemeFront(options: {
  port: number;
  runtimePort: number;
  style: string;
  trustedPeer: string;
}): Server;
