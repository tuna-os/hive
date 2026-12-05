// An HTTP Upgrade request must never be able to end the proxy.
//
// Node hands an upgraded socket to the 'upgrade' listener with no 'error'
// listener on it. The proxy owns two websocket prefixes, /api/contribute/ws
// and /terminal. A socket it neither passes on nor closes has no owner: it
// stays open, and a connection reset on it is an unhandled 'error' event,
// which ends the process. The entrypoint starts the proxy once and does not
// restart it, so the dashboard then stays down until the container restarts.
//
// Each case sends one upgrade request without credentials, resets the
// connection, and then requires the same proxy process to answer
// /api/health. The first case also requires the proxy to close an upgrade it
// does not own instead of holding it open.

import { createServer, request as httpRequest } from 'http';
import { strict as assert } from 'assert';
import { spawn } from 'child_process';
import { connect } from 'net';
import { fileURLToPath } from 'url';
import path from 'path';

const __dirname = path.dirname(fileURLToPath(import.meta.url));

const PROXY_PORT = 19161;
const GO_PORT = 19162;
const TTYD_PORT = 19163;
const TOKEN = 'upgrade-unowned-socket-test-token';

const SETTLE_MS = 300;
const CLOSE_WAIT_MS = 2000;

let goServer = null;
let proxy = null;

function startMockGoApi() {
  const server = createServer((req, res) => {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end('{"status":"ok"}');
  });
  // An upgrade that reaches the Go API is refused at once, as the real API
  // refuses a websocket it does not know. A URL that carries `hold` gets no
  // answer, so the client's reset arrives while the proxied leg is open.
  server.on('upgrade', (req, socket) => {
    socket.on('error', () => {});
    if (req.url.includes('hold')) return;
    socket.end('HTTP/1.1 404 Not Found\r\n\r\n');
  });
  return new Promise((resolve) => server.listen(GO_PORT, () => resolve(server)));
}

function startProxy() {
  return new Promise((resolve, reject) => {
    const proc = spawn('node', ['server.js'], {
      cwd: __dirname,
      env: {
        ...process.env,
        HIVE_PROXY_PORT: String(PROXY_PORT),
        HIVE_API_PORT: String(GO_PORT),
        HIVE_TTYD_PORT: String(TTYD_PORT),
        HIVE_DASHBOARD_TOKEN: TOKEN,
        HIVE_STATIC_DIR: __dirname,
        NODE_ENV: 'test',
      },
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    let started = false;
    proc.stdout.on('data', (d) => {
      if (!started && d.toString().includes('hive-proxy')) {
        started = true;
        resolve(proc);
      }
    });
    proc.stderr.on('data', (d) => { if (!started) console.error('proxy stderr:', d.toString()); });
    proc.on('error', reject);
    setTimeout(() => { if (!started) reject(new Error('proxy start timeout')); }, 10000);
  });
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function health() {
  return new Promise((resolve) => {
    const r = httpRequest(
      { host: '127.0.0.1', port: PROXY_PORT, path: '/api/health', method: 'GET' },
      (res) => {
        res.resume();
        res.on('end', () => resolve(res.statusCode));
      },
    );
    r.on('error', (err) => resolve(`connect: ${err.code}`));
    r.end();
  });
}

// Sends one upgrade request with no credentials. Resolves with whether the
// proxy closed the connection by itself within CLOSE_WAIT_MS; if it did not,
// the client resets the connection (resetAndDestroy sends a TCP RST).
function upgradeThenReset(urlPath) {
  return new Promise((resolve, reject) => {
    const sock = connect({ host: '127.0.0.1', port: PROXY_PORT }, () => {
      sock.write(
        `GET ${urlPath} HTTP/1.1\r\n`
        + 'Host: 127.0.0.1\r\n'
        + 'Connection: Upgrade\r\n'
        + 'Upgrade: websocket\r\n'
        + 'Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n'
        + 'Sec-WebSocket-Version: 13\r\n\r\n',
      );
    });
    let closedByProxy = false;
    let done = false;
    const finish = () => {
      if (done) return;
      done = true;
      resolve(closedByProxy);
    };
    sock.on('data', () => {});
    sock.on('error', () => {});
    sock.on('end', () => { closedByProxy = true; });
    sock.on('close', finish);
    sock.on('connect', () => {
      setTimeout(() => {
        if (done) return;
        sock.resetAndDestroy();
      }, CLOSE_WAIT_MS);
    });
    setTimeout(() => { if (!done) reject(new Error(`no close for ${urlPath}`)); }, CLOSE_WAIT_MS * 3);
  });
}

async function run() {
  goServer = await startMockGoApi();
  proxy = await startProxy();
  let exited = null;
  proxy.on('exit', (code, signal) => { exited = { code, signal }; });

  assert.equal(await health(), 200, 'the proxy answers /api/health before any upgrade');

  // 1. A path that is not a websocket endpoint: the proxy must close it.
  const closed = await upgradeThenReset('/not-a-websocket-endpoint');
  await sleep(SETTLE_MS);
  assert.equal(exited, null, `the proxy ended after an upgrade to a path it does not own: ${JSON.stringify(exited)}`);
  assert.equal(closed, true, 'the proxy closes an upgrade to a path it does not own');
  assert.equal(await health(), 200, 'the proxy still answers after an upgrade to a path it does not own');

  // 2. The two prefixes it does own, without credentials, then a reset.
  //    `?code=` on /terminal and /api/contribute/ws both reach the Go API
  //    with no credential check in the proxy; `hold` keeps that leg open.
  const owned = [
    '/terminal/ws',
    '/api/contribute/ws',
    '/api/contribute/ws?hold=1',
    '/terminal?code=hold',
  ];
  for (const urlPath of owned) {
    await upgradeThenReset(urlPath);
    await sleep(SETTLE_MS);
    assert.equal(exited, null, `the proxy ended after a reset on ${urlPath}: ${JSON.stringify(exited)}`);
    assert.equal(await health(), 200, `the proxy still answers after a reset on ${urlPath}`);
  }

  console.log('upgrade_unowned_socket.test.js: ok');
}

run()
  .catch((err) => {
    console.error(err);
    process.exitCode = 1;
  })
  .finally(() => {
    if (proxy && proxy.exitCode === null) proxy.kill('SIGKILL');
    if (goServer) goServer.close();
  });
