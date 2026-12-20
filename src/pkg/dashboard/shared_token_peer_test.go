package dashboard

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// withPeerUIDs points the peer lookup at a fixed table and the agent UID map at
// a temp file listing agentUID. A port in ports is a socket on a loopback
// address; a peer at any other address has no socket there.
func withPeerUIDs(t *testing.T, ports map[int]int, agentUID int) {
	t.Helper()
	sockets := map[netip.AddrPort][]int{}
	for port, uid := range ports {
		for _, addr := range []string{"127.0.0.1", "::1"} {
			sockets[netip.AddrPortFrom(netip.MustParseAddr(addr), uint16(port))] = []int{uid}
		}
	}
	withPeerSockets(t, sockets, agentUID)
}

// withPeerSockets is withPeerUIDs with the table keyed by address and port,
// each with the owners of the sockets there.
func withPeerSockets(t *testing.T, sockets map[netip.AddrPort][]int, agentUID int) {
	t.Helper()
	oldLookup, oldPaths := peerUIDsForAddr, agentUIDMapPaths
	t.Cleanup(func() { peerUIDsForAddr, agentUIDMapPaths = oldLookup, oldPaths })
	peerUIDsForAddr = func(peer netip.AddrPort) ([]int, error) {
		if uids, ok := sockets[peer]; ok {
			return uids, nil
		}
		return nil, errors.New("no socket")
	}
	path := filepath.Join(t.TempDir(), "uid-map.json")
	body := `{"agents":{"guide":` + strconv.Itoa(agentUID) + `},"proxy_uid":1001,"base_uid":2001}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	agentUIDMapPaths = func() []string { return []string{filepath.Join(t.TempDir(), "missing.json"), path} }
}

// The shared dashboard token makes a request the verified owner. From a
// loopback peer whose socket an agent's user owns, it must not: an agent that
// obtains the token by any route would otherwise control every other agent.
// The same request from the hive's own user (the Node proxy, the operator's
// exec) keeps the owner role.
func TestSharedTokenRefusedFromAgentUser(t *testing.T) {
	const token = "dash-secret"
	withPeerUIDs(t, map[int]int{50000: 2005, 50001: 1001}, 2005)

	s := NewServerWithAuth(0, token, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var gotRole string
	h := s.authenticate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRole = r.Header.Get("X-Hive-Role")
		w.WriteHeader(http.StatusOK)
	}))

	for _, tc := range []struct {
		name   string
		remote string
		header string
		value  string
		owner  bool
	}{
		{"X-Hive-Internal from an agent", "127.0.0.1:50000", "X-Hive-Internal", token, false},
		{"Bearer from an agent", "127.0.0.1:50000", "Authorization", "Bearer " + token, false},
		{"X-Hive-Internal from an agent over IPv6 loopback", "[::1]:50000", "X-Hive-Internal", token, false},
		{"X-Hive-Internal from the hive user", "127.0.0.1:50001", "X-Hive-Internal", token, true},
		{"Bearer from the hive user", "127.0.0.1:50001", "Authorization", "Bearer " + token, true},
		{"owner unknown fails open", "127.0.0.1:50002", "X-Hive-Internal", token, true},
		{"a peer with no socket here is not refused", "10.1.2.3:50000", "X-Hive-Internal", token, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotRole = ""
			req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
			req.RemoteAddr = tc.remote
			req.Header.Set(tc.header, tc.value)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			isOwner := rec.Code == http.StatusOK && gotRole == "owner"
			if isOwner != tc.owner {
				t.Fatalf("status %d role %q: owner=%v, want %v", rec.Code, gotRole, isOwner, tc.owner)
			}
		})
	}
}

// The API listens on every address, so an agent reaches it through the pod's
// own address too, and there its peer address is not loopback. The owner of
// that socket is an agent all the same. And a socket's port alone says nothing:
// an agent that connects from 127.0.0.2 with the port of the hive's own
// socket on 127.0.0.1 is still the agent.
func TestSharedTokenRefusedFromAgentUserOnAnyLocalAddress(t *testing.T) {
	const (
		token    = "dash-secret"
		agentUID = 2005
		hiveUID  = 1001
	)
	at := netip.MustParseAddrPort
	withPeerSockets(t, map[netip.AddrPort][]int{
		at("10.89.0.220:50000"): {agentUID},
		at("127.0.0.1:6060"):    {hiveUID},
		at("127.0.0.2:6060"):    {agentUID},
		at("127.0.0.1:50003"):   {hiveUID, agentUID},
	}, agentUID)

	s := NewServerWithAuth(0, token, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var gotRole string
	h := s.authenticate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRole = r.Header.Get("X-Hive-Role")
		w.WriteHeader(http.StatusOK)
	}))

	for _, tc := range []struct {
		name   string
		remote string
		owner  bool
	}{
		{"an agent through the pod address", "10.89.0.220:50000", false},
		{"an agent with the port of the hive's socket", "127.0.0.2:6060", false},
		{"the hive's socket itself", "127.0.0.1:6060", true},
		{"an agent among several owners", "127.0.0.1:50003", false},
		{"another machine", "203.0.113.9:50000", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotRole = ""
			req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
			req.RemoteAddr = tc.remote
			req.Header.Set("X-Hive-Internal", token)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			isOwner := rec.Code == http.StatusOK && gotRole == "owner"
			if isOwner != tc.owner {
				t.Fatalf("status %d role %q: owner=%v, want %v", rec.Code, gotRole, isOwner, tc.owner)
			}
		})
	}
}

// The hub's X-Hive-Proxy-Auth proof is the same token; an agent must not be
// able to forge hub identity headers with it either.
func TestProxyProofRefusedFromAgentUser(t *testing.T) {
	const token = "dash-secret"
	withPeerUIDs(t, map[int]int{50000: 2005}, 2005)
	s := NewServerWithAuth(0, token, slog.New(slog.NewTextHandler(io.Discard, nil)))
	var gotUser string
	h := s.authenticate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser = r.Header.Get("X-Hive-User")
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	req.RemoteAddr = "127.0.0.1:50000"
	req.Header.Set("X-Hive-User", "forged-owner")
	req.Header.Set("X-Hive-Role", "owner")
	req.Header.Set(proxyAuthHeader, token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK && gotUser == "forged-owner" {
		t.Fatal("an agent user forged hub identity with the dashboard token as proxy proof")
	}
}
