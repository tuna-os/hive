package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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

func TestMarkDraftFirstReadyUsesFilteredTimeline(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	for _, tc := range []struct {
		name       string
		nodes      string
		expectHead string
		want       string
	}{
		{"unrelated timeline events", `[]`, head, DraftFirstReadied},
		{"previous ready event", `[{"__typename":"ReadyForReviewEvent"}]`, head, DraftFirstPersonToggle},
		{"previous convert-to-draft event", `[{"__typename":"ConvertToDraftEvent"}]`, head, DraftFirstPersonToggle},
		{"head moved", `[]`, "abcdef0", DraftFirstHeadMoved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mutations atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Query     string         `json:"query"`
					Variables map[string]any `json:"variables"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if strings.Contains(req.Query, "markPullRequestReadyForReview") {
					mutations.Add(1)
					if req.Variables["id"] != "PR_node_1" {
						t.Errorf("ready mutation targets %v, want PR_node_1", req.Variables["id"])
					}
					fmt.Fprint(w, `{"data":{"markPullRequestReadyForReview":{"pullRequest":{"isDraft":false}}}}`)
					return
				}
				if !strings.Contains(req.Query, "nodes") ||
					!strings.Contains(req.Query, "READY_FOR_REVIEW_EVENT") ||
					!strings.Contains(req.Query, "CONVERT_TO_DRAFT_EVENT") {
					t.Errorf("query does not select filtered draft/ready events: %s", req.Query)
				}
				// GitHub reports a nonzero count even with an empty filtered page.
				fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{
					"id":"PR_node_1","state":"OPEN","isDraft":true,"headRefOid":%q,
					"timelineItems":{"totalCount":17,"nodes":%s}
				}}}}`, head, tc.nodes)
			}))
			defer srv.Close()

			c := testClient(t, srv.URL)
			got, err := c.MarkDraftFirstReady(context.Background(), "acme/widget", 7, tc.expectHead)
			if err != nil || got != tc.want {
				t.Fatalf("MarkDraftFirstReady = (%q, %v), want (%q, nil)", got, err, tc.want)
			}
			var wantMutations int32
			if tc.want == DraftFirstReadied {
				wantMutations = 1
			}
			if got := mutations.Load(); got != wantMutations {
				t.Errorf("ready mutations = %d, want %d", got, wantMutations)
			}
		})
	}
}
