// The dashboard token is the owner credential. peer_uid.js refuses it from a
// loopback peer whose socket is owned by one of the hive's agent users.
import { strict as assert } from 'assert';
import fs from 'fs';
import net from 'net';
import os from 'os';
import path from 'path';
import { socketOwnerUID, agentUIDs, peerIsAgentUser, peerSocketUIDs, addressKey, tableAddressKey } from './peer_uid.js';

const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'peer-uid-'));
const header = '  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n';
const tcp = path.join(dir, 'tcp');
// 0100007F:C350 is 127.0.0.1:50000, owned by uid 2005.
fs.writeFileSync(tcp, header +
  '   0: 0100007F:0BB9 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1001        0 1 1 0 100 0 0 10 0\n' +
  '   1: 0100007F:C350 0100007F:0BB9 01 00000000:00000000 00:00000000 00000000  2005        0 2 1 0 100 0 0 10 0\n');
const map = path.join(dir, 'uid-map.json');
fs.writeFileSync(map, JSON.stringify({ agents: { guide: 2005, scanner: 2006 }, proxy_uid: 1001, base_uid: 2001 }));

assert.equal(socketOwnerUID(50000, [tcp]), 2005);
assert.equal(socketOwnerUID(3001, [tcp]), 1001);
assert.equal(socketOwnerUID(40000, [tcp]), -1);
assert.deepEqual([...agentUIDs([path.join(dir, 'missing'), map])].sort(), [2005, 2006]);
assert.equal(agentUIDs([path.join(dir, 'missing')]).size, 0);

const opts = { tables: [tcp], maps: [map] };
assert.equal(peerIsAgentUser({ remoteAddress: '127.0.0.1', remotePort: 50000 }, opts), true, 'agent uid on loopback is refused');
assert.equal(peerIsAgentUser({ remoteAddress: '::ffff:127.0.0.1', remotePort: 50000 }, opts), true, 'IPv4-mapped loopback too');
assert.equal(peerIsAgentUser({ remoteAddress: '10.0.0.5', remotePort: 50000 }, opts), false, 'a peer with no socket here is not refused');
assert.equal(peerIsAgentUser({ remoteAddress: '127.0.0.1', remotePort: 40000 }, opts), false, 'unknown owner fails open');
assert.equal(peerIsAgentUser({ remoteAddress: '127.0.0.1', remotePort: 50000 }, { tables: [tcp], maps: [path.join(dir, 'missing')] }), false, 'no UID map fails open');

// The socket is matched on the peer's address and port together. This table
// is in the kernel's order, listening sockets first:
//   127.0.0.1:6060   listening, the hive (1001)
//   127.0.0.2:6060   connected, agent 2005: the same port number, another address
//   10.89.0.220:C351 connected, agent 2006: through the pod's own address
//   ::1:C352         connected, agent 2005, in the IPv6 table
//   ::ffff:127.0.0.1:C353 connected, agent 2006: an IPv6 socket to an IPv4 address
//   127.0.0.1:C354   connected twice, the hive (1001) and agent 2005
const tcp4 = path.join(dir, 'tcp-exact');
fs.writeFileSync(tcp4, header +
  '   0: 0100007F:17AC 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1001        0 1 1 0 100 0 0 10 0\n' +
  '   1: 0200007F:17AC 0100007F:0BB9 01 00000000:00000000 00:00000000 00000000  2005        0 2 1 0 100 0 0 10 0\n' +
  '   2: DC00590A:C351 DC00590A:0BB9 01 00000000:00000000 00:00000000 00000000  2006        0 3 1 0 100 0 0 10 0\n' +
  '   3: 0100007F:C354 0100007F:17AC 01 00000000:00000000 00:00000000 00000000  1001        0 4 1 0 100 0 0 10 0\n' +
  '   4: 0100007F:C354 0100007F:0BB9 01 00000000:00000000 00:00000000 00000000  2005        0 5 1 0 100 0 0 10 0\n');
const tcp6 = path.join(dir, 'tcp6-exact');
fs.writeFileSync(tcp6, header +
  '   0: 00000000000000000000000001000000:C352 00000000000000000000000001000000:0BB9 01 00000000:00000000 00:00000000 00000000  2005        0 6 1 0 100 0 0 10 0\n' +
  '   1: 0000000000000000FFFF00000100007F:C353 0000000000000000FFFF00000100007F:0BB9 01 00000000:00000000 00:00000000 00000000  2006        0 7 1 0 100 0 0 10 0\n');
const exact = { tables: [tcp4, tcp6], maps: [map] };

assert.equal(addressKey('127.0.0.1'), '7f000001');
assert.equal(addressKey('::ffff:127.0.0.1'), '7f000001');
assert.equal(addressKey('::ffff:7f00:1'), '7f000001');
assert.equal(addressKey('::1'), '00000000000000000000000000000001');
assert.equal(addressKey('fe80::1%eth0'), 'fe800000000000000000000000000001');
assert.equal(addressKey('not an address'), '');
assert.equal(addressKey('1::2::3'), '');
assert.equal(tableAddressKey('0100007F', 'LE'), '7f000001');
assert.equal(tableAddressKey('7F000001', 'BE'), '7f000001');
assert.equal(tableAddressKey('00000000000000000000000001000000', 'LE'), '00000000000000000000000000000001');
assert.equal(tableAddressKey('0000000000000000FFFF00000100007F', 'LE'), '7f000001');
assert.equal(tableAddressKey('xyz'), '');

if (os.endianness() === 'LE') {
  assert.equal(socketOwnerUID(6060, [tcp4]), 1001, 'the port alone names the listener');
  assert.deepEqual([...peerSocketUIDs('127.0.0.2', 6060, [tcp4, tcp6])], [2005], 'address and port name the caller');
  assert.equal(peerIsAgentUser({ remoteAddress: '127.0.0.2', remotePort: 6060 }, exact), true, 'an agent with the port of the hive listener is refused');
  assert.equal(peerIsAgentUser({ remoteAddress: '127.0.0.1', remotePort: 6060 }, exact), false, 'a listening socket is nobody\'s peer');
  assert.equal(peerIsAgentUser({ remoteAddress: '10.89.0.220', remotePort: 0xC351 }, exact), true, 'an agent through the pod address is refused');
  assert.equal(peerIsAgentUser({ remoteAddress: '::ffff:10.89.0.220', remotePort: 0xC351 }, exact), true, 'the same peer as a dual-stack listener reports it');
  assert.equal(peerIsAgentUser({ remoteAddress: '::1', remotePort: 0xC352 }, exact), true, 'IPv6 loopback');
  assert.equal(peerIsAgentUser({ remoteAddress: '::ffff:127.0.0.1', remotePort: 0xC353 }, exact), true, 'an IPv4-mapped socket in the IPv6 table');
  assert.deepEqual([...peerSocketUIDs('127.0.0.1', 0xC354, [tcp4, tcp6])].sort(), [1001, 2005]);
  assert.equal(peerIsAgentUser({ remoteAddress: '127.0.0.1', remotePort: 0xC354 }, exact), true, 'an agent among several owners is refused');
  assert.equal(peerIsAgentUser({ remoteAddress: '203.0.113.9', remotePort: 0xC351 }, exact), false, 'another machine has no socket here');
}

// Against the real kernel table where there is one: our own connection is
// attributed to our own uid.
if (fs.existsSync('/proc/net/tcp') && typeof process.getuid === 'function') {
  const self = path.join(dir, 'self-map.json');
  fs.writeFileSync(self, JSON.stringify({ agents: { me: process.getuid() } }));
  const server = net.createServer();
  await new Promise(r => server.listen(0, '127.0.0.1', r));
  const seen = new Promise(r => server.once('connection', r));
  const client = net.connect(server.address().port, '127.0.0.1');
  const sock = await seen;
  assert.equal(peerIsAgentUser(sock, { maps: [self] }), true, 'a real loopback peer is attributed to its uid');
  assert.equal(peerIsAgentUser(sock, { maps: [map] }), false, 'a uid outside the map is not refused');
  client.destroy();
  server.close();
}

fs.rmSync(dir, { recursive: true, force: true });
console.log('peer_uid: all assertions passed');
