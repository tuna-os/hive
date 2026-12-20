package mergelane

import "testing"

func frontAt(h *harness, n int, head string, labels ...string) {
	p := h.f.addPR(n, head)
	p.Labels = labels
	h.f.pass(head)
	h.acquire(n)
}

// A labelled PR is skipped (waits, is not merged) until e2e-proof-gate passes.
func TestNeedsE2ELabelWaitsForProofGate(t *testing.T) {
	for _, label := range []string{"needs-e2e", "e2e-proof-required"} {
		h := newHarness(t)
		frontAt(h, 1, "h1", label)
		if d := h.advance(1); d.Outcome != OutcomeWaiting || len(h.f.merges) != 0 {
			t.Fatalf("%s: missing gate: outcome %s merges %v, want waiting and no merge", label, d.Outcome, h.f.merges)
		}
		h.f.setRun("h1", E2EProofGateCheck, "completed", "failure")
		if d := h.advance(1); d.Outcome != OutcomeWaiting || len(h.f.merges) != 0 {
			t.Fatalf("%s: failed gate: outcome %s, want waiting and no merge", label, d.Outcome)
		}
		h.f.setRun("h1", E2EProofGateCheck, "completed", "success")
		if d := h.advance(1); d.Outcome != OutcomeMerged {
			t.Fatalf("%s: passing gate: outcome %s (%s), want merged", label, d.Outcome, d.Reason)
		}
	}
}

// No merge while any check on the head, the proof gate included, is queued,
// in progress or failed, even when branch rules do not require it.
func TestNoMergeWhileAnyCheckOnHeadIsNotGreen(t *testing.T) {
	h := newHarness(t)
	frontAt(h, 1, "h1")
	h.f.setRun("h1", E2EProofGateCheck, "queued", "")
	if d := h.advance(1); d.Outcome != OutcomeWaiting || len(h.f.merges) != 0 {
		t.Fatalf("queued gate: outcome %s, want waiting", d.Outcome)
	}
	h.f.setRun("h1", E2EProofGateCheck, "in_progress", "")
	if d := h.advance(1); d.Outcome != OutcomeWaiting || len(h.f.merges) != 0 {
		t.Fatalf("running gate: outcome %s, want waiting", d.Outcome)
	}
	h.f.setRun("h1", E2EProofGateCheck, "completed", "failure")
	if d := h.advance(1); d.Outcome == OutcomeMerged || len(h.f.merges) != 0 {
		t.Fatalf("failed gate: outcome %s, want no merge", d.Outcome)
	}
}
