package mergelane

import (
	"strings"
	"testing"
)

// addLabelled opens a PR whose build check is green and which carries labels.
func addLabelled(h *harness, n int, head string, labels ...string) {
	h.f.addPR(n, head).Labels = labels
}

// A needs-e2e / e2e-proof-required PR waits while the gate is missing, leaves
// the lane when the gate fails (so the next PR becomes the front), and merges
// once the gate passes.
func TestE2EProofGateLabelledPR(t *testing.T) {
	for _, label := range []string{"needs-e2e", "e2e-proof-required"} {
		t.Run(label+"/missing waits", func(t *testing.T) {
			h := newHarness(t)
			addLabelled(h, 1, "h1", label)
			h.acquire(1)
			d := h.advance(1)
			expectOutcome(t, d, OutcomeWaiting, E2EProofGateCheck+" (missing)")
			if len(h.f.merges) != 0 {
				t.Fatalf("merged %v with the gate missing", h.f.merges)
			}
		})
		t.Run(label+"/failed leaves", func(t *testing.T) {
			h := newHarness(t)
			addLabelled(h, 1, "h1", label)
			addLabelled(h, 2, "h2")
			h.acquire(1)
			h.acquire(2)
			h.f.setRun("h1", E2EProofGateCheck, "completed", "failure")
			d := h.advance(1)
			expectOutcome(t, d, OutcomeLeft, E2EProofGateCheck)
			if !strings.Contains(d.Reason, label) {
				t.Fatalf("reason %q must name the label", d.Reason)
			}
			if len(h.f.merges) != 0 {
				t.Fatalf("merged %v with the gate failed", h.f.merges)
			}
			if h.frontPR() != 2 {
				t.Fatalf("front = #%d, want #2", h.frontPR())
			}
		})
		t.Run(label+"/passing merges", func(t *testing.T) {
			h := newHarness(t)
			addLabelled(h, 1, "h1", label)
			h.acquire(1)
			h.f.setRun("h1", E2EProofGateCheck, "completed", "failure")
			expectOutcome(t, h.advance(1), OutcomeLeft, E2EProofGateCheck)
			h.f.setRun("h1", E2EProofGateCheck, "completed", "success")
			h.acquire(1)
			expectOutcome(t, h.advance(1), OutcomeMerged, "")
			if len(h.f.merges) != 1 {
				t.Fatalf("merges = %v, want one", h.f.merges)
			}
		})
	}
}

// An unlabelled PR never merges over a queued or running non-required check,
// and leaves once that check fails.
func TestNonRequiredCheckBlocksMerge(t *testing.T) {
	h := newHarness(t)
	addLabelled(h, 1, "h1")
	h.acquire(1)
	h.f.setRun("h1", "lint", "queued", "")
	expectOutcome(t, h.advance(1), OutcomeWaiting, "lint (queued)")
	h.f.setRun("h1", "lint", "in_progress", "")
	expectOutcome(t, h.advance(1), OutcomeWaiting, "lint (in_progress)")
	if len(h.f.merges) != 0 {
		t.Fatalf("merged %v over an unfinished check", h.f.merges)
	}
	h.f.setRun("h1", "lint", "completed", "failure")
	expectOutcome(t, h.advance(1), OutcomeLeft, "lint")
	if len(h.f.merges) != 0 {
		t.Fatalf("merged %v over a failed check", h.f.merges)
	}
}

func TestE2EProofLabel(t *testing.T) {
	for _, c := range []struct {
		name   string
		labels []string
		want   string
	}{
		{"nil", nil, ""},
		{"unrelated", []string{"bug", "docs"}, ""},
		{"case and space", []string{"bug", " Needs-E2E "}, " Needs-E2E "},
		{"proof required", []string{"e2e-proof-required"}, "e2e-proof-required"},
	} {
		if got := e2eProofLabel(c.labels); got != c.want {
			t.Errorf("%s: e2eProofLabel(%q) = %q, want %q", c.name, c.labels, got, c.want)
		}
	}
}
