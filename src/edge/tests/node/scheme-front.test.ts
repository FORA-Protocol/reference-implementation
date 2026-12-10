// The scheme front (scripts/scheme-front.mjs), driven through its HTTP surface:
// a stub runtime on loopback records what reaches it, and each case sends the
// front one request, raw where the bytes matter.
//
// What a case claims is what the e2e stack depends on: the runtime sees the https
// URL a client used only when the trusted proxy says so, the header lines arrive
// as sent, a target it cannot pass on is refused on that request alone, a failure
// on either connection reaches the other side at once, and the process stops on
// SIGTERM.

import { spawn } from 'node:child_process';
import { readFileSync } from 'node:fs';
import http from 'node:http';
import net from 'node:net';
import { URL, fileURLToPath } from 'node:url';

import { afterEach, describe, expect, it } from 'vitest';

import { peerAddress } from '../../scripts/scheme-front.mjs';
import { closeStarted, front, listening } from '../helpers/started-servers.ts';
import { TRUSTED_PEER_VECTORS } from './trusted-peer-vectors.ts';

const SCRIPT = fileURLToPath(new URL('../../scripts/scheme-front.mjs', import.meta.url));
// An address no test connects from: a front given it believes no caller.
const ELSEWHERE = '192.0.2.1';

interface Seen {
  url: string;
  rawHeaders: string[];
}

afterEach(closeStarted);

// A runtime that records each request and answers 200, or runs `answer` instead.
async function stubRuntime(
  answer?: (req: http.IncomingMessage, res: http.ServerResponse) => void,
): Promise<{ port: number; seen: Seen[] }> {
  const seen: Seen[] = [];
  const server = http.createServer((req, res) => {
    seen.push({ url: req.url ?? '', rawHeaders: req.rawHeaders });
    if (answer) answer(req, res);
    else res.end('ok');
  });
  server.listen(0, '127.0.0.1');
  return { port: await listening(server), seen };
}

// Send `request` (a whole HTTP/1.1 message) and return what came back when the
// connection closed, or "timeout" when it did not close within `ms`.
function exchange(port: number, request: string, ms = 2000): Promise<string> {
  return new Promise((resolve) => {
    const socket = net.connect(port, '127.0.0.1', () => socket.write(request));
    let answer = '';
    const timer = setTimeout(() => {
      socket.destroy();
      resolve('timeout');
    }, ms);
    socket.on('data', (chunk) => {
      answer += chunk.toString();
    });
    socket.on('close', () => {
      clearTimeout(timer);
      resolve(answer);
    });
    socket.on('error', () => undefined);
  });
}

function get(target: string, headers: string[]): string {
  return [
    `GET ${target} HTTP/1.1`,
    'Host: demo.fora-protocol.org',
    ...headers,
    'Connection: close',
    '',
    '',
  ].join('\r\n');
}

function header(seen: Seen, name: string): string[] {
  const values: string[] = [];
  for (let i = 0; i < seen.rawHeaders.length; i += 2) {
    if (seen.rawHeaders[i]?.toLowerCase() === name) values.push(seen.rawHeaders[i + 1] ?? '');
  }
  return values;
}

describe('the scheme a runtime sees', () => {
  it('is https when the trusted peer reports https (MF-Original-URL)', async () => {
    const runtime = await stubRuntime();
    const port = await front('original-url', runtime.port, '127.0.0.1');
    await exchange(port, get('/a?sig=x', ['X-Forwarded-Proto: https']));
    expect(header(runtime.seen[0] as Seen, 'mf-original-url')).toEqual([
      'https://demo.fora-protocol.org/a?sig=x',
    ]);
  });

  it('is https when the trusted peer, configured with spaces around it, reports https', async () => {
    // The front reads its configured peer trimmed: written as given, it would
    // match no caller and every request would be read as http.
    const runtime = await stubRuntime();
    const port = await front('absolute-form', runtime.port, ' 127.0.0.1 ');
    await exchange(port, get('/a?sig=x', ['X-Forwarded-Proto: https']));
    expect(runtime.seen[0]?.url).toBe('https://demo.fora-protocol.org/a?sig=x');
  });

  it('is https when the trusted peer reports https (absolute form)', async () => {
    const runtime = await stubRuntime();
    const port = await front('absolute-form', runtime.port, '127.0.0.1');
    await exchange(port, get('/a?sig=x', ['X-Forwarded-Proto: https']));
    expect(runtime.seen[0]?.url).toBe('https://demo.fora-protocol.org/a?sig=x');
  });

  it('is http when any other caller claims https', async () => {
    const runtime = await stubRuntime();
    const mf = await front('original-url', runtime.port, ELSEWHERE);
    const viceroy = await front('absolute-form', runtime.port, ELSEWHERE);
    await exchange(mf, get('/a', ['X-Forwarded-Proto: https']));
    await exchange(viceroy, get('/a', ['X-Forwarded-Proto: https']));
    expect(header(runtime.seen[0] as Seen, 'mf-original-url')).toEqual([
      'http://demo.fora-protocol.org/a',
    ]);
    expect(runtime.seen.slice(1).map((s) => s.url)).toEqual(['/a']);
  });
});

// The one statement of how a service reads X-Forwarded-Proto, shared with the
// platform's own reader and the stack's sites service.
interface ForwardedProtoCase {
  name: string;
  lines: string[];
  https: boolean;
}
const FORWARDED_PROTO: ForwardedProtoCase[] = JSON.parse(
  readFileSync(
    new URL('../../../../testdata/forwarded-proto-vectors.json', import.meta.url),
    'utf8',
  ),
).cases;

describe('the forwarded scheme', () => {
  it('is read from the trusted peer as the shared vectors say', async () => {
    const runtime = await stubRuntime();
    const port = await front('absolute-form', runtime.port, '127.0.0.1');
    expect(FORWARDED_PROTO.length).toBeGreaterThan(0);
    for (const vector of FORWARDED_PROTO) {
      await exchange(
        port,
        get(
          '/a',
          vector.lines.map((line) => `X-Forwarded-Proto: ${line}`),
        ),
      );
    }
    const read = runtime.seen.map((s) => s.url.startsWith('https://'));
    expect(read).toEqual(FORWARDED_PROTO.map((v) => v.https));
  });
});

const TRUSTED_PEER = TRUSTED_PEER_VECTORS.cases;

describe('the trusted peer', () => {
  it('is matched as the shared vectors say', () => {
    expect(TRUSTED_PEER.length).toBeGreaterThan(0);
    const wrong = TRUSTED_PEER.filter((v) => (peerAddress(v.address) === v.trusted) !== v.match);
    expect(wrong.map((v) => v.name)).toEqual([]);
  });
});

describe('the header lines a runtime sees', () => {
  it('are the lines the client sent, repeats and order kept', async () => {
    const runtime = await stubRuntime();
    const port = await front('absolute-form', runtime.port, '127.0.0.1');
    await exchange(port, get('/a', ['User-Agent: first', 'X-Probe: 1', 'User-Agent: second']));
    expect(header(runtime.seen[0] as Seen, 'user-agent')).toEqual(['first', 'second']);
  });

  it('carry no MF-* line the client sent (MF-CF-Blob would set request.cf)', async () => {
    const runtime = await stubRuntime();
    const port = await front('original-url', runtime.port, '127.0.0.1');
    const blob = 'MF-CF-Blob: {"verifiedBotCategory":"Search Engine Crawler"}';
    await exchange(port, get('/a', [blob, 'mf-custom: x', 'X-Probe: 1']));
    const names = (runtime.seen[0] as Seen).rawHeaders.filter((_, i) => i % 2 === 0);
    expect(names.filter((n) => n.toLowerCase().startsWith('mf-'))).toEqual(['mf-original-url']);
    expect(header(runtime.seen[0] as Seen, 'x-probe')).toEqual(['1']);
  });

  it('carry the front MF-Original-URL alone, never a client one', async () => {
    const runtime = await stubRuntime();
    const port = await front('original-url', runtime.port, '127.0.0.1');
    await exchange(port, get('/a', ['MF-Original-URL: https://elsewhere.example/b']));
    expect(header(runtime.seen[0] as Seen, 'mf-original-url')).toEqual([
      'http://demo.fora-protocol.org/a',
    ]);
  });
});

describe('a target the front cannot pass on', () => {
  it('is refused with 400, and the front goes on serving', async () => {
    const runtime = await stubRuntime();
    const port = await front('absolute-form', runtime.port, '127.0.0.1');
    const asterisk = await exchange(
      port,
      'OPTIONS * HTTP/1.1\r\nHost: demo.fora-protocol.org\r\nConnection: close\r\n\r\n',
    );
    const malformed = await exchange(port, get('http://[', []));
    // An absolute https target is the caller's claim of a scheme: refused too.
    const absolute = await exchange(port, get('https://demo.fora-protocol.org/a', []));
    expect(asterisk).toMatch(/^HTTP\/1\.1 400 /);
    expect(malformed).toMatch(/^HTTP\/1\.1 400 /);
    expect(absolute).toMatch(/^HTTP\/1\.1 400 /);
    expect(runtime.seen).toEqual([]);
    await exchange(port, get('/a', []));
    expect(runtime.seen.map((s) => s.url)).toEqual(['/a']);
  });
});

describe('a failure on one connection', () => {
  it('closes the client connection when the runtime fails mid-answer', async () => {
    const runtime = await stubRuntime((_req, res) => {
      res.writeHead(200, { 'content-length': '1000' });
      res.write('partial');
      setTimeout(() => res.socket?.destroy(), 50);
    });
    const port = await front('absolute-form', runtime.port, '127.0.0.1');
    const answer = await exchange(port, get('/a', []));
    expect(answer).not.toBe('timeout');
    expect(answer).toContain('partial');
  });
});

describe('a failure on the client connection', () => {
  it('closes the runtime connection when the client fails mid-request', async () => {
    let cut: () => void = () => undefined;
    const runtimeSawTheCut = new Promise<boolean>((resolve) => {
      cut = () => resolve(true);
      setTimeout(() => resolve(false), 2000);
    });
    const runtime = await stubRuntime((req) => {
      req.on('close', () => {
        if (!req.complete) cut();
      });
      req.resume();
    });
    const port = await front('absolute-form', runtime.port, '127.0.0.1');
    const socket = net.connect(port, '127.0.0.1', () => {
      socket.write(
        'POST /a HTTP/1.1\r\nHost: demo.fora-protocol.org\r\nContent-Length: 1000\r\n\r\npartial',
      );
      setTimeout(() => socket.destroy(), 100);
    });
    socket.on('error', () => undefined);
    expect(await runtimeSawTheCut).toBe(true);
  });
});

describe('the standalone front', () => {
  it('stops on SIGTERM', async () => {
    const runtime = await stubRuntime();
    const child = spawn(process.execPath, [
      SCRIPT,
      '0',
      String(runtime.port),
      'absolute-form',
      '127.0.0.1',
    ]);
    // The front prints its listening line once its signal handlers are in place.
    // A front that never starts fails here, with what it wrote to stderr, and is
    // stopped rather than left running after the suite.
    let errors = '';
    child.stderr.on('data', (chunk: Buffer) => {
      errors += chunk.toString();
    });
    const started = await Promise.race([
      new Promise<boolean>((resolve) => {
        let printed = '';
        child.stdout.on('data', (chunk: Buffer) => {
          printed += chunk.toString();
          if (printed.includes('scheme-front: listening')) resolve(true);
        });
      }),
      new Promise<boolean>((resolve) => setTimeout(() => resolve(false), 2000)),
    ]);
    if (!started) child.kill('SIGKILL');
    expect(started, `the front did not start: ${errors}`).toBe(true);
    const exited = new Promise<number | null>((resolve) =>
      child.on('exit', (code) => resolve(code)),
    );
    child.kill('SIGTERM');
    const code = await Promise.race([
      exited,
      new Promise((resolve) => setTimeout(() => resolve('timeout'), 2000)),
    ]);
    expect(code).toBe(0);
  });
});
