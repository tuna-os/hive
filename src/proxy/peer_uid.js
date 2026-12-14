// peer_uid.js — refuse the shared dashboard token from an agent's user.
//
// Agents run in this container under their own UIDs and reach loopback. The
// dashboard token makes a request the verified owner, so a token that reaches
// an agent by any route would let it act as the owner through this proxy.
// Look up the UID that owns the client socket in /proc/net/tcp{,6} and refuse
// the token when that UID is an agent's (the hive's UID map, the same file the
// Go egress proxy attributes agents with).
// pkg/dashboard/shared_token_peer.go makes the same check on the Go API.
//
// The socket is the one whose local address AND port are the peer's. Every
// peer is looked up, not only a loopback one: this proxy listens on all
// addresses, so a process in the container reaches it through the pod's own
// address too, and there its peer address is not loopback. A peer on another
// machine has no socket in this table and is not refused. The port alone names
// the wrong owner: a client chooses its source address and port, and a client
// on 127.0.0.2 with port P shares that number with a listener on 127.0.0.1:P,
// which comes first in the table.
//
// Fails open when the owner cannot be determined (no /proc, no UID map, no
// matching socket): this is a second layer behind keeping the token out of
// agents' environment and off ttyd's command line, and failing closed would
// lock the owner's own tooling out on hives without per-agent UIDs.
import fs from 'fs';
import os from 'os';

export const PROC_NET_TABLES = ['/proc/net/tcp', '/proc/net/tcp6'];
export const UID_MAP_PATHS = ['/var/run/hive/uid-map.json', '/data/.hive/uid-map.json'];

// socketOwnerUID returns the UID owning the first local socket with this
// port, or -1. It does not say who a peer is: use peerSocketUIDs for that.
export function socketOwnerUID(port, tables = PROC_NET_TABLES) {
  const hexPort = Number(port).toString(16).toUpperCase().padStart(4, '0');
  for (const table of tables) {
    let text;
    try {
      text = fs.readFileSync(table, 'utf8');
    } catch {
      continue;
    }
    for (const line of text.split('\n').slice(1)) {
      const fields = line.trim().split(/\s+/);
      if (fields.length < 8) continue;
      const local = fields[1];
      const port = local.slice(local.lastIndexOf(':') + 1).toUpperCase();
      if (port !== hexPort) continue;
      const uid = Number.parseInt(fields[7], 10);
      if (Number.isInteger(uid)) return uid;
    }
  }
  return -1;
}

const LISTEN_STATE = '0A';

// addressKey returns an IP address in text form as the hex of its bytes, an
// IPv4-mapped IPv6 address as its IPv4 part, or '' when it is not an address.
export function addressKey(text) {
  let addr = String(text || '');
  const zone = addr.indexOf('%');
  if (zone >= 0) addr = addr.slice(0, zone);
  const quad = (s) => {
    const parts = s.split('.');
    if (parts.length !== 4 || !parts.every(p => /^\d{1,3}$/.test(p) && Number(p) <= 255)) return '';
    return parts.map(p => Number(p).toString(16).padStart(2, '0')).join('');
  };
  if (!addr.includes(':')) return quad(addr);
  let tail = '';
  const lastColon = addr.lastIndexOf(':');
  if (addr.includes('.')) {
    tail = quad(addr.slice(lastColon + 1));
    if (!tail) return '';
    addr = addr.slice(0, lastColon + 1) + tail.slice(0, 4) + ':' + tail.slice(4);
  }
  const halves = addr.split('::');
  if (halves.length > 2) return '';
  const groups = (s) => (s === '' ? [] : s.split(':'));
  const head = groups(halves[0]);
  const rest = halves.length === 2 ? groups(halves[1]) : [];
  const missing = 8 - head.length - rest.length;
  if (halves.length === 2 ? missing < 1 : missing !== 0) return '';
  const all = [...head, ...Array(halves.length === 2 ? missing : 0).fill('0'), ...rest];
  if (!all.every(g => /^[0-9a-fA-F]{1,4}$/.test(g))) return '';
  const hex = all.map(g => g.toLowerCase().padStart(4, '0')).join('');
  return hex.startsWith('00000000000000000000ffff') ? hex.slice(24) : hex;
}

// tableAddressKey is addressKey for the address column of /proc/net/tcp{,6}.
// The kernel prints the address as 32-bit words in host byte order, one for
// IPv4 and four for IPv6.
export function tableAddressKey(hex, endianness = os.endianness()) {
  if (!/^([0-9a-fA-F]{8}|[0-9a-fA-F]{32})$/.test(hex)) return '';
  let out = '';
  for (let i = 0; i < hex.length; i += 8) {
    const word = hex.slice(i, i + 8).toLowerCase();
    out += endianness === 'LE' ? word.match(/../g).reverse().join('') : word;
  }
  return out.startsWith('00000000000000000000ffff') ? out.slice(24) : out;
}

// peerSocketUIDs returns the distinct UIDs owning a connected local socket
// whose local address and port are the given ones. One is the normal answer.
// The kernel lets connected sockets share an address and port while their
// destinations differ, so there can be more.
export function peerSocketUIDs(address, port, tables = PROC_NET_TABLES) {
  const want = addressKey(address);
  const hexPort = Number(port).toString(16).toUpperCase().padStart(4, '0');
  const uids = new Set();
  if (!want) return uids;
  for (const table of tables) {
    let text;
    try {
      text = fs.readFileSync(table, 'utf8');
    } catch {
      continue;
    }
    for (const line of text.split('\n').slice(1)) {
      const fields = line.trim().split(/\s+/);
      if (fields.length < 8 || fields[3] === LISTEN_STATE) continue;
      const local = fields[1];
      const colon = local.lastIndexOf(':');
      if (local.slice(colon + 1).toUpperCase() !== hexPort) continue;
      if (tableAddressKey(local.slice(0, colon)) !== want) continue;
      const uid = Number.parseInt(fields[7], 10);
      if (Number.isInteger(uid)) uids.add(uid);
    }
  }
  return uids;
}

// agentUIDs returns the set of agent UIDs from the first readable UID map.
export function agentUIDs(paths = UID_MAP_PATHS) {
  for (const p of paths) {
    try {
      const m = JSON.parse(fs.readFileSync(p, 'utf8'));
      return new Set(Object.values((m && m.agents) || {}).filter(Number.isInteger));
    } catch {
      // next path
    }
  }
  return new Set();
}

// peerIsAgentUser reports whether socket's peer is a local process running as
// one of the hive's agent users. When sockets of several owners share the
// peer's address and port, one agent among them is enough.
export function peerIsAgentUser(socket, { tables = PROC_NET_TABLES, maps = UID_MAP_PATHS } = {}) {
  if (!socket || !socket.remoteAddress || !socket.remotePort) return false;
  const owners = peerSocketUIDs(socket.remoteAddress, socket.remotePort, tables);
  if (owners.size === 0) return false;
  const agents = agentUIDs(maps);
  for (const uid of owners) {
    if (agents.has(uid)) return true;
  }
  return false;
}
