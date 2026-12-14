package github

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWithDraftFirstMarker(t *testing.T) {
	body := withDraftFirstMarker("Fixes #1\n")
	if !HasDraftFirstMarker(body) || !strings.HasPrefix(body, "Fixes #1\n\n") {
		t.Fatalf("marker not appended after the body: %q", body)
	}
	if again := withDraftFirstMarker(body); again != body {
		t.Fatalf("marker appended twice: %q", again)
	}
	if got := withDraftFirstMarker(""); got != DraftFirstMarker {
		t.Fatalf("empty body = %q", got)
	}
}

func TestDraftFirstCreateOffLeavesBodyUnchanged(t *testing.T) {
	c := &Client{org: "acme"}
	if _, body := c.draftFirstCreate("widget", "Fixes #1"); body != "Fixes #1" {
		t.Fatalf("draft-first unset changed the body: %q", body)
	}
	c.SetDraftFirst(func(repo string) bool { return repo == "acme/widget" })
	if _, body := c.draftFirstCreate("gadget", "Fixes #1"); body != "Fixes #1" {
		t.Fatalf("draft-first off for the repo changed the body: %q", body)
	}
	if _, body := c.draftFirstCreate("widget", "Fixes #1"); !HasDraftFirstMarker(body) {
		t.Fatalf("draft-first repo body lacks the marker: %q", body)
	}
}

func TestSameCommit(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"abc123", "ABC123", true},
		{"abc123def", "abc123", true},
		{"abc123", "abd", false},
		{"", "abc", false},
	} {
		if got := SameCommit(tc.a, tc.b); got != tc.want {
			t.Errorf("SameCommit(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestNoteAndTakeDraftFirstRows(t *testing.T) {
	c := &Client{}
	c.noteDraftFirstRow("acme/widget", PullRequest{Number: 1})
	c.noteDraftFirstRow("acme/widget", PullRequest{Number: 2})
	if rows := c.takeDraftFirstRows("acme/widget"); len(rows) != 2 {
		t.Fatalf("rows = %+v, want 2", rows)
	}
	if rows := c.takeDraftFirstRows("acme/widget"); len(rows) != 0 {
		t.Fatalf("rows taken twice: %+v", rows)
	}
}

// draftFirstReadyResponse renders the GraphQL reply MarkDraftFirstReady reads.
// timelineNodes is what the FILTERED timelineItems connection actually returns
// on GitHub: nodes honours itemTypes, while totalCount does not (it counts the
// whole timeline). Every draft-first PR has at least one timeline item, so the
// old totalCount check read every draft as person-toggled.
func draftFirstReadyResponse(nodeIDs []string) string {
	nodes := make([]string, 0, len(nodeIDs))
	for _, typ := range nodeIDs {
		nodes = append(nodes, fmt.Sprintf(`{"__typename":%q}`, typ))
	}
	return `{"data":{"repository":{"pullRequest":{
		"id":"PR_node_1","state":"OPEN","isDraft":true,
		"headRefOid":"0123456789abcdef0123456789abcdef01234567",
		"timelineItems":{"totalCount":17,"nodes":[` + strings.Join(nodes, ",") + `]}
	}}}}`
}

func draftFirstReadyClient(t *testing.T, response string, request *string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/graphql") {
			if request != nil && *request == "" {
				body, _ := io.ReadAll(r.Body)
				*request = string(body)
			}
			_, _ = io.WriteString(w, response)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return NewClientForTest(srv.URL, "acme", []string{"widget"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestMarkDraftFirstReadyReadsFilteredTimelineNodes(t *testing.T) {
	var request string
	c := draftFirstReadyClient(t, draftFirstReadyResponse(nil), &request)

	outcome, err := c.MarkDraftFirstReady(context.Background(), "acme/widget", 7, "0123456789abcdef0123456789abcdef01234567")
	if err != nil {
		t.Fatalf("MarkDraftFirstReady: %v", err)
	}
	if outcome != DraftFirstReadied {
		t.Fatalf("outcome = %q, want %q — a draft whose timeline only carries commits/labels must be marked ready", outcome, DraftFirstReadied)
	}
	// The bug: a non-empty timelineItems totalCount must not be treated as a
	// person toggle, and the query must ask for nodes so the filter applies.
	if !strings.Contains(request, "nodes") {
		t.Fatalf("query does not read filtered timeline nodes: %s", request)
	}
}

func TestMarkDraftFirstReadyHonoursRealPersonToggle(t *testing.T) {
	c := draftFirstReadyClient(t, draftFirstReadyResponse([]string{"ReadyForReviewEvent"}), nil)
	outcome, err := c.MarkDraftFirstReady(context.Background(), "acme/widget", 7, "")
	if err != nil {
		t.Fatalf("MarkDraftFirstReady: %v", err)
	}
	if outcome != DraftFirstPersonToggle {
		t.Fatalf("outcome = %q, want %q", outcome, DraftFirstPersonToggle)
	}
}
