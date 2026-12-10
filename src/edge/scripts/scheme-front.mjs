// The listener in front of a local edge runtime: hands each request to the
// runtime with the URL the client used, https included.
//
// A CDN terminates TLS at the same edge that runs the worker, so the worker sees
// the https URL the client requested, and a signed delivery URL covers that
// scheme. A local runtime is reached behind a TLS-terminating proxy instead, over
// plain http, and would see an http URL: every signed https URL would fail. The
// proxy says which scheme the client used in X-Forwarded-Proto, and this front
// passes it on in the form the runtime reads:
//
//   - 'original-url': Miniflare reads the URL from its MF-Original-URL header,
//     the header its own development proxy sets for the same reason. workerd
//     refuses an absolute request target, so the header is the only way in.
//   - 'absolute-form': Viceroy keeps the scheme of an absolute request target
//     (RFC 9112 section 3.2.2) and builds an http URL from any other.
//
// The header is taken from one peer only, the trusted peer the front is given:
// the proxy that forwards to it, which itself takes the header from the TLS
// endpoint alone. Any other caller can reach the runtime over plain http, and
// its request is handed on as http whatever header it sends, so no caller can
// claim TLS it did not use.
//
// Only the target changes. The method, the header lines exactly as they arrived
// (repeats and order kept) and the body bytes reach the runtime, and its answer
// reaches the client as given. In 'original-url' style every MF-* line the client
// sent is dropped, and the front's own MF-Original-URL is added: Miniflare reads
// its MF-* headers as the proxy's word (MF-CF-Blob sets request.cf, where the
// worker reads Cloudflare's verified-bot signal), so a client may set none. When either connection
// fails, the other is closed, so the client sees a failure as soon as it happens.
import http from 'node:http';
import { isIP } from 'node:net';
import process from 'node:process';
import { pipeline } from 'node:stream';

const STYLES = new Set(['original-url', 'absolute-form']);
const ORIGINAL_URL_HEADER = 'mf-original-url';
const MINIFLARE_PREFIX = 'mf-';

/**
 * The address a connection came from, without the IPv4-mapped IPv6 prefix, as
 * every trusted-peer check in the stack reads it. The cases are
 * testdata/trusted-peer-vectors.json.
 * @param {string | undefined} address
 */
export function peerAddress(address) {
  return (address ?? '').replace(/^::ffff:/, '');
}

/**
 * The trusted peer's address, as configured: trimmed, and refused unless it is an
 * address written in its canonical form, not starting with ::ffff: (a mapped or
 * an IPv4-translated address) and with no zone. clientScheme
 * compares a caller's address with it as text, so a peer written any other way
 * could match no caller, and every request would be read as http. The refused
 * forms are testdata/trusted-peer-vectors.json's refused_at_start.
 * @param {string | undefined} raw
 * @returns {string}
 */
export function trustedPeerAddress(raw) {
  const peer = (raw ?? '').trim();
  const family = peer.includes('%') ? 0 : isIP(peer);
  const canonical =
    family === 4
      ? new URL(`http://${peer}/`).hostname
      : family === 6
        ? new URL(`http://[${peer}]/`).hostname.slice(1, -1)
        : '';
  if (!canonical || canonical !== peer || peer.startsWith('::ffff:')) {
    throw new Error(
      `scheme-front: trusted peer ${JSON.stringify(raw)} would match no caller; write its canonical, unmapped address`,
    );
  }
  return peer;
}

/**
 * The scheme the client used: https only when the trusted peer forwarded the
 * request and reports https in X-Forwarded-Proto; http otherwise. The header is
 * read as the platform reads it: the first comma-separated entry, trimmed and
 * lowercased (Node joins repeated lines with ", ", so that is the first line's).
 * The cases are testdata/forwarded-proto-vectors.json.
 * @param {http.IncomingMessage} req
 * @param {string} trustedPeer
 * @returns {'http' | 'https'}
 */
export function clientScheme(req, trustedPeer) {
  const fromPeer = peerAddress(req.socket.remoteAddress) === trustedPeer;
  const first = (req.headers['x-forwarded-proto'] ?? '').split(',')[0]?.trim().toLowerCase();
  return fromPeer && first === 'https' ? 'https' : 'http';
}

/**
 * The header lines of `req` as they arrived, as a flat name, value array.
 * @param {http.IncomingMessage} req
 * @param {(name: string) => boolean} keep
 */
function rawHeaderLines(req, keep) {
  const lines = [];
  for (let i = 0; i < req.rawHeaders.length; i += 2) {
    const name = req.rawHeaders[i] ?? '';
    if (keep(name)) lines.push(name, req.rawHeaders[i + 1] ?? '');
  }
  return lines;
}

/**
 * The path and query of `req`'s target, or null when the target is not a path:
 * `OPTIONS *`, a malformed target, or an absolute-form one (RFC 9112 section
 * 3.2.2), whose scheme and authority are the caller's claim. The front refuses
 * those with 400, as the AWS shim (tests/e2e/aws-edge/server.mjs) and the
 * platform (runhttp.NormalizeToOriginForm) refuse an absolute-form target.
 * @param {http.IncomingMessage} req
 * @returns {string | null}
 */
function pathAndQuery(req) {
  const target = req.url ?? '/';
  return target.startsWith('/') ? target : null;
}

/**
 * The request line target and header lines to send the runtime for one request,
 * or null when the request's target has no path to send.
 * @param {http.IncomingMessage} req
 * @param {string} style
 * @param {string} trustedPeer
 */
function runtimeTarget(req, style, trustedPeer) {
  const scheme = clientScheme(req, trustedPeer);
  const path = pathAndQuery(req);
  if (path === null) return null;
  const url = `${scheme}://${req.headers.host}${path}`;
  if (style === 'original-url') {
    const headers = rawHeaderLines(req, (name) => !name.toLowerCase().startsWith(MINIFLARE_PREFIX));
    return { path, headers: [...headers, ORIGINAL_URL_HEADER, url] };
  }
  const headers = rawHeaderLines(req, () => true);
  return { path: scheme === 'https' ? url : path, headers };
}

/**
 * Listen on `port` and pass every request to the runtime on loopback
 * `runtimePort`, taking X-Forwarded-Proto from `trustedPeer` alone.
 * @param {{ port: number, runtimePort: number, style: string, trustedPeer: string }} options
 * @returns {http.Server}
 */
export function startSchemeFront({ port, runtimePort, style, trustedPeer }) {
  if (!STYLES.has(style)) throw new Error(`scheme-front: unknown style ${style}`);
  trustedPeer = trustedPeerAddress(trustedPeer);
  const agent = new http.Agent({ keepAlive: true });
  const server = http.createServer((req, res) => {
    const target = runtimeTarget(req, style, trustedPeer);
    if (target === null) {
      // A target the front cannot pass on is refused on that request alone; the
      // front goes on serving every other connection.
      res.writeHead(400, { 'content-type': 'text/plain', connection: 'close' });
      res.end('bad request target\n');
      return;
    }
    const { path, headers } = target;
    const upstream = http.request(
      { host: '127.0.0.1', port: runtimePort, method: req.method, path, headers, agent },
      (answer) => {
        res.writeHead(answer.statusCode ?? 502, answer.rawHeaders);
        pipeline(answer, res, (err) => {
          if (err) upstream.destroy(err);
        });
      },
    );
    // A runtime that cannot be reached, or that fails mid-answer, closes the
    // client's connection: the client sees what it would see from that runtime.
    upstream.on('error', () => res.destroy());
    pipeline(req, upstream, (err) => {
      if (err) res.destroy(err);
    });
  });
  server.listen(port, '0.0.0.0');
  return server;
}

// Run on its own: `node scheme-front.mjs <port> <runtime-port> <style> <trusted-peer>`.
// As a container's first process it has no default signal action, so it stops
// on SIGTERM and SIGINT itself. It prints one line once it listens, by which time
// both handlers are in place.
if (import.meta.url === `file://${process.argv[1]}`) {
  const [port, runtimePort, style, trustedPeer] = process.argv.slice(2);
  const server = startSchemeFront({
    port: Number.parseInt(port ?? '', 10),
    runtimePort: Number.parseInt(runtimePort ?? '', 10),
    style: style ?? '',
    trustedPeer: trustedPeer ?? '',
  });
  const stop = () => {
    server.close();
    process.exit(0);
  };
  process.on('SIGTERM', stop);
  process.on('SIGINT', stop);
  server.on('listening', () => {
    const address = server.address();
    const listening = typeof address === 'object' && address ? address.port : port;
    console.log(`scheme-front: listening on ${listening}`);
  });
}
