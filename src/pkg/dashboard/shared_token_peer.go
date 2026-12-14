package dashboard

import (
	"net/netip"

	"github.com/hivecommons/hive/crux/agent"
	cruxproxy "github.com/hivecommons/hive/crux/proxy"
)

// Agents run in the hive's container under their own UIDs and can reach this
// API on loopback. The shared dashboard token makes a request the verified
// owner (X-Hive-Internal, Authorization: Bearer, and the hub's
// X-Hive-Proxy-Auth proof), so a token that reaches an agent by any route
// would let it kick, pause or rewrite any agent and change governor settings.
// The UID owning the client socket is looked up in /proc/net/tcp{,6}, as the
// egress proxy attributes agents, and the token is refused when that UID is
// an agent's.
//
// Every peer is looked up, not only a loopback one: this API listens on all
// addresses, and a process in the container reaches it through the pod's own
// address as well, where its peer address is not loopback. A peer on another
// machine has no socket in this table and is not refused.
//
// Requests the Node proxy forwards arrive from the proxy's own (hive) UID, so
// proxy/peer_uid.js makes the same check on the browser-facing side.
//
// This fails open when the owner cannot be determined (no UID map, no
// matching socket). It is a second layer behind keeping the token out of
// agents' environment (crux/agent agentExecEnv) and off ttyd's command line
// (deploy/entrypoint.sh), and failing closed would lock the owner's tooling
// out on hives without per-agent UIDs.

// peerUIDsForAddr resolves the UIDs owning the local socket with the peer's
// address and port. More than one is possible (see cruxproxy.LookupUIDsByPeer).
var peerUIDsForAddr = cruxproxy.LookupUIDsByPeer

// agentUIDMapPaths are tried in order; the first readable map wins.
var agentUIDMapPaths = func() []string {
	return []string{agent.UIDMapPath, agent.PersistedUIDMapPath}
}

// sharedTokenFromAgentUser reports whether remoteAddr is a peer whose socket
// is owned by one of the hive's agent users. When sockets of several owners
// share the peer's address and port, one agent among them is enough.
func sharedTokenFromAgentUser(remoteAddr string) bool {
	peer, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return false
	}
	uids, err := peerUIDsForAddr(peer)
	if err != nil {
		return false
	}
	for _, path := range agentUIDMapPaths() {
		m, err := agent.LoadUIDMap(path)
		if err != nil {
			continue
		}
		for _, uid := range uids {
			if m.LookupByUID(uid) != "" {
				return true
			}
		}
		return false
	}
	return false
}
