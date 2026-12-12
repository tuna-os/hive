package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/convergence/mutation"
	"github.com/hivecommons/hive/pkg/convergence/proof"
)

type mockPRMutationServer struct {
	srv         *httptest.Server
	postHandler func(w http.ResponseWriter, r *http.Request)
	getHandler  func(w http.ResponseWriter, r *http.Request)
	posts       atomic.Int32
	gets        atomic.Int32
}

func newMockPRMutationServer(t *testing.T) *mockPRMutationServer {
	t.Helper()
	m := &mockPRMutationServer{}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/repos/o/r"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"name":"r","default_branch":"main"}`)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/compare/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"files":[]}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls"):
			m.gets.Add(1)
			if m.getHandler != nil {
				m.getHandler(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/issues/"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"number":1,"title":"issue","body":"implement fix","state":"open"}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pulls"):
			m.posts.Add(1)
			if m.postHandler != nil {
				m.postHandler(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"number":42,"html_url":"https://github.com/o/r/pull/42","user":{"login":"hive[bot]"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func newTestMutationClient(t *testing.T, srvURL, ledgerPath, journalPath, mode string) *Client {
	t.Helper()
	c := testClient(t, srvURL)
	c.appBotLogin = "hive[bot]"
	c.SetPRMutation(&PRMutationConfig{
		LedgerPath:  ledgerPath,
		JournalPath: journalPath,
		Mode:        func() string { return mode },
		Holder:      "hive:test",
	})
	return c
}

// Regression test for issue #91: a 502 on POST /pulls records StatusUnknown,
// and retrying the identical request in a new session (reopened journal/ledger)
// self-reconciles via Observe against GitHub's open-PR lookup and opens the PR.
func TestCreatePR_502SelfReconcilesAcrossSessions(t *testing.T) {
	dir := t.TempDir()
	reqDir := filepath.Join(dir, "requests")
	ledgerPath := filepath.Join(dir, "claims.json")
	journalPath := filepath.Join(dir, "journal.json")

	old := prRequestDirForTest
	prRequestDirForTest = reqDir
	defer func() { prRequestDirForTest = old }()

	mock := newMockPRMutationServer(t)
	var failPost atomic.Bool
	failPost.Store(true)
	mock.postHandler = func(w http.ResponseWriter, r *http.Request) {
		if failPost.Load() {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, `{"message":"502 Bad Gateway"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"number":42,"html_url":"https://github.com/o/r/pull/42","user":{"login":"hive[bot]"}}`)
	}

	req := PRRequest{
		Repo:  "o/r",
		Head:  "strategy/roadmap-attribution",
		Base:  "main",
		Title: "fix: remove agent attribution footer",
		Body:  "Fixes #1",
		Agent: "strategist",
	}
	reqPath1, err := WritePRRequest(reqDir, req)
	if err != nil {
		t.Fatal(err)
	}

	// Session 1: POST /pulls returns 502 -> journal latches Unknown.
	c1 := newTestMutationClient(t, mock.srv.URL, ledgerPath, journalPath, proof.ModeEnforce)
	c1.ProcessPRRequestsOnce(context.Background())

	if mock.posts.Load() != 1 {
		t.Fatalf("expected 1 POST in session 1, got %d", mock.posts.Load())
	}
	res1Bytes, err := os.ReadFile(strings.TrimSuffix(reqPath1, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("missing session 1 result: %v", err)
	}
	var res1 PRResponse
	if err := json.Unmarshal(res1Bytes, &res1); err != nil {
		t.Fatal(err)
	}
	if res1.OK {
		t.Fatalf("session 1 should fail on 502: %+v", res1)
	}

	// Confirm the durable journal on disk holds StatusUnknown.
	j, err := mutation.OpenJournal(journalPath)
	if err != nil {
		t.Fatalf("OpenJournal: %v", err)
	}
	eff := createPREffect("o/r", req.Head, req.Base, req.Title, AppendTrailer(req.Body, c1.attributionMeta(req.Agent)))
	op, ok := j.Get(eff.LogicalID())
	if !ok || op.Status != mutation.StatusUnknown {
		t.Fatalf("expected StatusUnknown in journal, got ok=%v op=%+v", ok, op)
	}

	// Remove session 1's queued request to simulate a brand new session dropping
	// an identical request file (same LogicalID).
	_ = os.Remove(reqPath1)
	failPost.Store(false)

	reqPath2, err := WritePRRequest(reqDir, req)
	if err != nil {
		t.Fatal(err)
	}

	// Session 2: fresh Client loading the persisted ledger/journal from disk.
	c2 := newTestMutationClient(t, mock.srv.URL, ledgerPath, journalPath, proof.ModeEnforce)
	c2.ProcessPRRequestsOnce(context.Background())

	if mock.posts.Load() != 2 {
		t.Fatalf("expected session 2 to self-reconcile and POST once (total 2), got %d", mock.posts.Load())
	}
	if _, err := os.Stat(reqPath2); !os.IsNotExist(err) {
		t.Errorf("session 2 request file should be consumed after success")
	}
	res2Bytes, err := os.ReadFile(strings.TrimSuffix(reqPath2, ".json") + ".result.json")
	if err != nil {
		t.Fatalf("missing session 2 result: %v", err)
	}
	var res2 PRResponse
	if err := json.Unmarshal(res2Bytes, &res2); err != nil {
		t.Fatal(err)
	}
	if !res2.OK || res2.Number != 42 || res2.URL != "https://github.com/o/r/pull/42" {
		t.Fatalf("unexpected session 2 result: %+v", res2)
	}

	j2, err := mutation.OpenJournal(journalPath)
	if err != nil {
		t.Fatalf("OpenJournal 2: %v", err)
	}
	op2, ok := j2.Get(eff.LogicalID())
	if !ok || op2.Status != mutation.StatusApplied || op2.Result != "https://github.com/o/r/pull/42" {
		t.Fatalf("expected StatusApplied in journal, got ok=%v op=%+v", ok, op2)
	}
}

// When a 502 happens AFTER GitHub created the PR, Executor.Observe finds the
// open PR and returns it without repeating POST /pulls.
func TestCreatePR_502AfterCreationReconcilesToAppliedWithoutDuplicate(t *testing.T) {
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "claims.json")
	journalPath := filepath.Join(dir, "journal.json")

	mock := newMockPRMutationServer(t)
	var prCreatedOnServer atomic.Bool
	mock.postHandler = func(w http.ResponseWriter, r *http.Request) {
		// Simulate GitHub creating the PR internally before returning 502.
		prCreatedOnServer.Store(true)
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"message":"502 after create"}`)
	}
	var precheckCalls atomic.Int32
	mock.getHandler = func(w http.ResponseWriter, r *http.Request) {
		if !prCreatedOnServer.Load() {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `[]`)
			return
		}
		// Make the pre-create lookup fail once on retry so execution reaches
		// Executor.Observe directly, proving Observe handles the applied case.
		if precheckCalls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"number":42,"html_url":"https://github.com/o/r/pull/42","head":{"ref":"fix/post-502"},"user":{"login":"hive[bot]"}}]`)
	}

	c := newTestMutationClient(t, mock.srv.URL, ledgerPath, journalPath, proof.ModeEnforce)
	if _, err := c.CreatePR(context.Background(), "o/r", "fix/post-502", "main", "title", "body"); err == nil {
		t.Fatal("first attempt must fail on 502")
	}

	res, err := c.CreatePR(context.Background(), "o/r", "fix/post-502", "main", "title", "body")
	if err != nil {
		t.Fatalf("retry must reconcile to existing PR: %v", err)
	}
	if mock.posts.Load() != 1 {
		t.Fatalf("must not duplicate POST /pulls when Observe finds PR, posts=%d", mock.posts.Load())
	}
	if !res.AlreadyExisted || res.Number != 42 || res.URL != "https://github.com/o/r/pull/42" {
		t.Fatalf("unexpected reconciled result: %+v", res)
	}
}

// When Observe itself fails (e.g., GitHub GET /pulls 502), the Unknown latch
// stays intact until a later retry can observe authoritative state.
func TestCreatePR_ObserverFailureKeepsUnknownLatch(t *testing.T) {
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "claims.json")
	journalPath := filepath.Join(dir, "journal.json")

	mock := newMockPRMutationServer(t)
	var failGets atomic.Bool
	var failPost atomic.Bool
	failPost.Store(true)
	mock.getHandler = func(w http.ResponseWriter, r *http.Request) {
		if failGets.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}
	mock.postHandler = func(w http.ResponseWriter, r *http.Request) {
		if failPost.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"number":42,"html_url":"https://github.com/o/r/pull/42","user":{"login":"hive[bot]"}}`)
	}

	c := newTestMutationClient(t, mock.srv.URL, ledgerPath, journalPath, proof.ModeEnforce)
	if _, err := c.CreatePR(context.Background(), "o/r", "fix/obs-err", "main", "title", "body"); err == nil {
		t.Fatal("first attempt must fail on 502")
	}

	// Next retry: GitHub GET fails during Observe -> latch holds, no POST.
	failGets.Store(true)
	failPost.Store(false)
	_, err := c.CreatePR(context.Background(), "o/r", "fix/obs-err", "main", "title", "body")
	if !errors.Is(err, mutation.ErrNeedsReconciliation) {
		t.Fatalf("expected ErrNeedsReconciliation while observer fails, got: %v", err)
	}
	if mock.posts.Load() != 1 {
		t.Fatalf("POST must not run while observer fails, posts=%d", mock.posts.Load())
	}

	// Once GitHub GET recovers, retry self-reconciles and opens the PR.
	failGets.Store(false)
	res, err := c.CreatePR(context.Background(), "o/r", "fix/obs-err", "main", "title", "body")
	if err != nil || res.Number != 42 {
		t.Fatalf("expected retry after observer recovery to succeed, got res=%+v err=%v", res, err)
	}
	if mock.posts.Load() != 2 {
		t.Fatalf("expected 2 total POSTs, got %d", mock.posts.Load())
	}
}

// Pre-create open-PR lookup finding an existing PR also settles any prior
// Unknown entry in the journal to StatusApplied.
func TestCreatePR_PreCheckExistingPRSettlesUnknownJournal(t *testing.T) {
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "claims.json")
	journalPath := filepath.Join(dir, "journal.json")

	mock := newMockPRMutationServer(t)
	var exists atomic.Bool
	mock.postHandler = func(w http.ResponseWriter, r *http.Request) {
		exists.Store(true)
		w.WriteHeader(http.StatusBadGateway)
	}
	mock.getHandler = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if exists.Load() {
			_, _ = io.WriteString(w, `[{"number":77,"html_url":"https://github.com/o/r/pull/77","head":{"ref":"fix/precheck"},"user":{"login":"hive[bot]"}}]`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}

	c := newTestMutationClient(t, mock.srv.URL, ledgerPath, journalPath, proof.ModeEnforce)
	if _, err := c.CreatePR(context.Background(), "o/r", "fix/precheck", "main", "title", "body"); err == nil {
		t.Fatal("first attempt must fail on 502")
	}

	res, err := c.CreatePR(context.Background(), "o/r", "fix/precheck", "main", "title", "body")
	if err != nil || !res.AlreadyExisted || res.Number != 77 {
		t.Fatalf("expected precheck reuse of PR #77, got res=%+v err=%v", res, err)
	}

	j, err := mutation.OpenJournal(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	eff := createPREffect("o/r", "fix/precheck", "main", "title", "body")
	op, ok := j.Get(eff.LogicalID())
	if !ok || op.Status != mutation.StatusApplied || op.Result != "https://github.com/o/r/pull/77" {
		t.Fatalf("expected StatusApplied after precheck reuse, got ok=%v op=%+v", ok, op)
	}
}

// When the journal already records StatusApplied and precheck lookup fails
// transiently, CreatePR recovers the recorded PR provenance instead of
// failing or duplicating.
func TestCreatePR_AlreadyAppliedReplaysRecordedProvenance(t *testing.T) {
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "claims.json")
	journalPath := filepath.Join(dir, "journal.json")

	mock := newMockPRMutationServer(t)
	var failGets atomic.Bool
	mock.getHandler = func(w http.ResponseWriter, r *http.Request) {
		if failGets.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	}

	c := newTestMutationClient(t, mock.srv.URL, ledgerPath, journalPath, proof.ModeEnforce)
	res1, err := c.CreatePR(context.Background(), "o/r", "fix/applied", "main", "title", "body")
	if err != nil || res1.Number != 42 {
		t.Fatalf("initial create failed: res=%+v err=%v", res1, err)
	}

	failGets.Store(true)
	res2, err := c.CreatePR(context.Background(), "o/r", "fix/applied", "main", "title", "body")
	if err != nil {
		t.Fatalf("replay of StatusApplied failed: %v", err)
	}
	if !res2.AlreadyExisted || res2.Number != 42 || res2.URL != "https://github.com/o/r/pull/42" {
		t.Fatalf("unexpected replay result: %+v", res2)
	}
	if mock.posts.Load() != 1 {
		t.Fatalf("expected only 1 POST, got %d", mock.posts.Load())
	}
}

func TestCreatePR_ModeOffInertAndShadowNeverWithholds(t *testing.T) {
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "off-claims.json")
	journalPath := filepath.Join(dir, "off-journal.json")

	mock := newMockPRMutationServer(t)
	cOff := newTestMutationClient(t, mock.srv.URL, ledgerPath, journalPath, proof.ModeOff)
	res, err := cOff.CreatePR(context.Background(), "o/r", "fix/off", "main", "title", "body")
	if err != nil || res.Number != 42 {
		t.Fatalf("off mode create failed: res=%+v err=%v", res, err)
	}
	if _, err := os.Stat(ledgerPath); !os.IsNotExist(err) {
		t.Errorf("off mode must not create ledger file")
	}
	if _, err := os.Stat(journalPath); !os.IsNotExist(err) {
		t.Errorf("off mode must not create journal file")
	}

	// Shadow mode with a corrupt ledger path must degrade and never withhold.
	corruptLedger := filepath.Join(dir, "corrupt-claims.json")
	if err := os.WriteFile(corruptLedger, []byte("{bad json"), 0o600); err != nil {
		t.Fatal(err)
	}
	cShadow := newTestMutationClient(t, mock.srv.URL, corruptLedger, filepath.Join(dir, "s-journal.json"), proof.ModeShadow)
	res, err = cShadow.CreatePR(context.Background(), "o/r", "fix/shadow-corrupt", "main", "title", "body")
	if err != nil || res.Number != 42 {
		t.Fatalf("shadow mode must never withhold on store error: res=%+v err=%v", res, err)
	}

	// Enforce mode with a corrupt ledger must fail closed.
	cEnforce := newTestMutationClient(t, mock.srv.URL, corruptLedger, filepath.Join(dir, "e-journal.json"), proof.ModeEnforce)
	if _, err := cEnforce.CreatePR(context.Background(), "o/r", "fix/enforce-corrupt", "main", "title", "body"); err == nil {
		t.Fatal("enforce mode must fail closed on corrupt ledger")
	}

	// Shadow mode when claim is actively held must still proceed without fencing.
	heldLedgerPath := filepath.Join(dir, "held-claims.json")
	l, err := mutation.OpenLedger(heldLedgerPath, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Acquire(mutation.RepoClaim("o/r"), "other", time.Minute, time.Now()); err != nil {
		t.Fatal(err)
	}
	j, err := mutation.OpenJournal(filepath.Join(dir, "held-journal.json"))
	if err != nil {
		t.Fatal(err)
	}
	cHeldShadow := testClient(t, mock.srv.URL)
	cHeldShadow.SetPRMutation(&PRMutationConfig{
		Ledger:  l,
		Journal: j,
		Mode:    func() string { return proof.ModeShadow },
	})
	res, err = cHeldShadow.CreatePR(context.Background(), "o/r", "fix/shadow-held", "main", "title", "body")
	if err != nil || res.Number != 42 {
		t.Fatalf("shadow mode must not withhold when claim is held: res=%+v err=%v", res, err)
	}

	// Enforce mode when claim is actively held must fence.
	cHeldShadow.SetPRMutation(&PRMutationConfig{
		Ledger:  l,
		Journal: j,
		Mode:    func() string { return proof.ModeEnforce },
	})
	if _, err := cHeldShadow.CreatePR(context.Background(), "o/r", "fix/enforce-held", "main", "title", "body"); !errors.Is(err, mutation.ErrClaimHeld) {
		t.Fatalf("enforce mode must fence active claim, got: %v", err)
	}
}

func TestCreatePR_422AlreadyExistsInMutationRecordsApplied(t *testing.T) {
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "claims.json")
	journalPath := filepath.Join(dir, "journal.json")

	mock := newMockPRMutationServer(t)
	var afterRace atomic.Bool
	mock.postHandler = func(w http.ResponseWriter, r *http.Request) {
		afterRace.Store(true)
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, `{"message":"Validation Failed","errors":[{"message":"A pull request already exists for o:fix/race."}]}`)
	}
	mock.getHandler = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if afterRace.Load() {
			_, _ = io.WriteString(w, `[{"number":55,"html_url":"https://github.com/o/r/pull/55","head":{"ref":"fix/race"},"user":{"login":"hive[bot]"}}]`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}

	c := newTestMutationClient(t, mock.srv.URL, ledgerPath, journalPath, proof.ModeEnforce)
	res, err := c.CreatePR(context.Background(), "o/r", "fix/race", "main", "title", "body")
	if err != nil || !res.AlreadyExisted || res.Number != 55 {
		t.Fatalf("expected 422 reuse of PR #55, got res=%+v err=%v", res, err)
	}
	j, err := mutation.OpenJournal(journalPath)
	if err != nil {
		t.Fatal(err)
	}
	eff := createPREffect("o/r", "fix/race", "main", "title", "body")
	op, ok := j.Get(eff.LogicalID())
	if !ok || op.Status != mutation.StatusApplied || op.Result != "https://github.com/o/r/pull/55" {
		t.Fatalf("expected StatusApplied in journal after 422 recovery, got ok=%v op=%+v", ok, op)
	}
}

func TestResultFromRecordedPR_AndConfigNilSafety(t *testing.T) {
	if res, ok := resultFromRecordedPR("https://github.com/o/r/pull/123", "hive[bot]"); !ok || res.Number != 123 || !res.AlreadyExisted || res.Author != "hive[bot]" {
		t.Fatalf("valid URL failed: ok=%v res=%+v", ok, res)
	}
	for _, bad := range []string{"", "not-a-url", "https://github.com/o/r/issues/12", "https://github.com/o/r/pull/abc", "https://github.com/o/r/pull/0"} {
		if _, ok := resultFromRecordedPR(bad, ""); ok {
			t.Errorf("expected %q to fail resultFromRecordedPR", bad)
		}
	}

	var nilCfg *PRMutationConfig
	if err := nilCfg.Preopen(); err == nil {
		t.Fatal("nil PRMutationConfig.Preopen must return error")
	}
	if err := (&PRMutationConfig{}).Preopen(); err == nil {
		t.Fatal("empty PRMutationConfig.Preopen must return error")
	}
	var nilClient *Client
	nilClient.SetPRMutation(nil) // must not panic
	if nilClient.getPRMutation() != nil {
		t.Fatal("nil Client.getPRMutation must return nil")
	}
	_ = slog.New(slog.NewTextHandler(io.Discard, nil))
}
