package github

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	gh "github.com/google/go-github/v72/github"
)

func draftFirstWebhookPR(number int, author, body, headSHA string, draft bool, updatedAt time.Time, labels ...string) *gh.PullRequest {
	pr := &gh.PullRequest{
		Number:    gh.Ptr(number),
		Title:     gh.Ptr("fix: draft-first change"),
		State:     gh.Ptr("open"),
		Draft:     gh.Ptr(draft),
		Body:      gh.Ptr(body),
		User:      &gh.User{Login: gh.Ptr(author)},
		Head:      &gh.PullRequestBranch{SHA: gh.Ptr(headSHA), Ref: gh.Ptr("fix/draft-first")},
		Base:      &gh.PullRequestBranch{SHA: gh.Ptr("base000"), Ref: gh.Ptr("main")},
		CreatedAt: &gh.Timestamp{Time: updatedAt.Add(-time.Hour)},
		UpdatedAt: &gh.Timestamp{Time: updatedAt},
		HTMLURL:   gh.Ptr("https://github.com/acme/widget/pull/42"),
	}
	for _, label := range labels {
		pr.Labels = append(pr.Labels, &gh.Label{Name: gh.Ptr(label)})
	}
	return pr
}

func draftFirstSnapshot(c *Client, pr *gh.PullRequest, fetchedAt time.Time) WebhookItemSnapshot {
	labels := extractPRLabels(pr.Labels)
	return WebhookItemSnapshot{
		Repo:        "acme/widget",
		Number:      pr.GetNumber(),
		IsPR:        true,
		State:       pr.GetState(),
		Title:       pr.GetTitle(),
		Author:      safeGetLogin(pr.GetUser()),
		Labels:      labels,
		Draft:       pr.GetDraft(),
		HeadSHA:     prHeadSHA(pr),
		AppAuthored: c.appBotLogin != "" && safeGetLogin(pr.GetUser()) == c.appBotLogin,
		UpdatedAt:   pr.GetUpdatedAt().Time,
		FetchedAt:   fetchedAt,
		Patch:       c.classifyWebhookPR("acme/widget", pr, labels, fetchedAt),
	}
}

func TestClassifyWebhookPR_DraftFirstRow(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, "acme", []string{"widget"})
	c.SetAppBotLogin(testHiveAppBotLogin)
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

	markedBody := withDraftFirstMarker("Fixes #10")

	t.Run("app draft with marker carries DraftFirst row", func(t *testing.T) {
		pr := draftFirstWebhookPR(42, testHiveAppBotLogin, markedBody, "head111", true, now)
		p := c.classifyWebhookPR("acme/widget", pr, nil, now)
		if p.Bucket != WebhookBucketSidelined || p.WorkPR == nil || p.WorkPR.Bucket != workBucketPRDraft {
			t.Fatalf("patch = %+v, want sidelined draft WorkPR", p)
		}
		if p.DraftFirst == nil || p.DraftFirst.Number != 42 || !p.DraftFirst.AppAuthored || !p.DraftFirst.Draft || p.DraftFirst.HeadSHA != "head111" || p.DraftFirst.BaseRef != "main" {
			t.Fatalf("DraftFirst = %+v, want populated draft-first row", p.DraftFirst)
		}
	})

	t.Run("wip mirror label alone still keeps DraftFirst row", func(t *testing.T) {
		pr := draftFirstWebhookPR(42, testHiveAppBotLogin, markedBody, "head111", true, now, wipMirrorLabel)
		p := c.classifyWebhookPR("acme/widget", pr, extractPRLabels(pr.Labels), now)
		if p.Bucket != WebhookBucketSidelined || p.DraftFirst == nil || p.WorkPR == nil || p.WorkPR.Bucket != workBucketPRDraft {
			t.Fatalf("wip mirror draft should keep DraftFirst row, got %+v", p)
		}
	})

	t.Run("other exempt label drops DraftFirst row", func(t *testing.T) {
		pr := draftFirstWebhookPR(42, testHiveAppBotLogin, markedBody, "head111", true, now, "do-not-merge")
		p := c.classifyWebhookPR("acme/widget", pr, extractPRLabels(pr.Labels), now)
		if p.Bucket != WebhookBucketSidelined || p.DraftFirst != nil || p.WorkPR == nil || p.WorkPR.Bucket != workBucketPRFiltered {
			t.Fatalf("exempt PR should not carry DraftFirst row, got %+v", p)
		}
	})

	t.Run("held draft drops DraftFirst row", func(t *testing.T) {
		pr := draftFirstWebhookPR(42, testHiveAppBotLogin, markedBody, "head111", true, now, "hold")
		p := c.classifyWebhookPR("acme/widget", pr, extractPRLabels(pr.Labels), now)
		if p.Bucket != WebhookBucketHeld || p.DraftFirst != nil {
			t.Fatalf("held draft should not carry DraftFirst row, got %+v", p)
		}
	})

	t.Run("non-app author or missing marker drops DraftFirst row", func(t *testing.T) {
		human := draftFirstWebhookPR(43, "alice", markedBody, "head222", true, now)
		if p := c.classifyWebhookPR("acme/widget", human, nil, now); p.DraftFirst != nil {
			t.Fatalf("human draft must not carry DraftFirst row: %+v", p.DraftFirst)
		}
		noMarker := draftFirstWebhookPR(44, testHiveAppBotLogin, "Fixes #10", "head333", true, now)
		if p := c.classifyWebhookPR("acme/widget", noMarker, nil, now); p.DraftFirst != nil {
			t.Fatalf("unmarked app draft must not carry DraftFirst row: %+v", p.DraftFirst)
		}
	})

	t.Run("ready PR moves to actionable without DraftFirst row", func(t *testing.T) {
		pr := draftFirstWebhookPR(42, testHiveAppBotLogin, markedBody, "head111", false, now)
		p := c.classifyWebhookPR("acme/widget", pr, nil, now)
		if p.Bucket != WebhookBucketActionable || p.PR == nil || p.DraftFirst != nil {
			t.Fatalf("ready PR patch = %+v, want actionable PR without DraftFirst", p)
		}
	})
}

func TestApplyWebhookItem_KeepsDraftFirstRowAcrossEvents(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, "acme", []string{"widget"})
	c.SetAppBotLogin(testHiveAppBotLogin)

	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	markedBody := withDraftFirstMarker("Fixes #10")
	linked := []PRLinkedIssue{{Repo: "acme/widget", Number: 10, Title: "issue ten"}}

	r := &ActionableResult{
		GeneratedAt: t0,
		PRs: PRResult{
			DraftFirst: []PullRequest{{
				Repo:         "acme/widget",
				Number:       42,
				Title:        "fix: draft-first change",
				Author:       testHiveAppBotLogin,
				AppAuthored:  true,
				Draft:        true,
				State:        "open",
				HeadSHA:      "head111",
				BaseRef:      "main",
				UpdatedAt:    t0,
				LinkedIssues: linked,
			}},
		},
		TotalByRepo: map[string]RepoCounts{"acme/widget": {PRs: 1}},
		WorkDetailsByRepo: map[string]RepoWorkDetails{
			"acme/widget": {PRs: []RepoWorkPR{{
				Repo: "acme/widget", Number: 42, Draft: true, Bucket: workBucketPRDraft, Reason: "Draft", LinkedIssues: linked,
			}}},
		},
	}

	// A webhook re-read (e.g. check_run or push) must keep the PR in PRs.DraftFirst
	// with the updated HeadSHA and preserved LinkedIssues.
	prPush := draftFirstWebhookPR(42, testHiveAppBotLogin, markedBody, "head222", true, t0.Add(time.Minute))
	if !r.ApplyWebhookItem(draftFirstSnapshot(c, prPush, t0.Add(time.Minute+time.Second))) {
		t.Fatal("expected webhook re-read to apply")
	}
	if len(r.PRs.DraftFirst) != 1 {
		t.Fatalf("PRs.DraftFirst = %+v, want 1 row preserved across webhook", r.PRs.DraftFirst)
	}
	if got := r.PRs.DraftFirst[0]; got.HeadSHA != "head222" || len(got.LinkedIssues) != 1 || got.LinkedIssues[0].Number != 10 {
		t.Fatalf("updated DraftFirst row = %+v, want HeadSHA=head222 and preserved LinkedIssues", got)
	}
	if got := r.TotalByRepo["acme/widget"].PRs; got != 1 {
		t.Fatalf("TotalByRepo PRs = %d, want 1", got)
	}
	if r.PRs.Count != 0 {
		t.Fatalf("PRs.Count = %d, want 0 while still draft", r.PRs.Count)
	}

	// Adding hold moves it out of PRs.DraftFirst; removing hold while still a draft brings it back.
	prHeld := draftFirstWebhookPR(42, testHiveAppBotLogin, markedBody, "head222", true, t0.Add(2*time.Minute), "hold")
	if !r.ApplyWebhookItem(draftFirstSnapshot(c, prHeld, t0.Add(2*time.Minute+time.Second))) {
		t.Fatal("expected hold to apply")
	}
	if len(r.PRs.DraftFirst) != 0 || r.Hold.PRs != 1 {
		t.Fatalf("while held: DraftFirst=%d Hold.PRs=%d, want 0 and 1", len(r.PRs.DraftFirst), r.Hold.PRs)
	}
	prUnheld := draftFirstWebhookPR(42, testHiveAppBotLogin, markedBody, "head222", true, t0.Add(3*time.Minute))
	if !r.ApplyWebhookItem(draftFirstSnapshot(c, prUnheld, t0.Add(3*time.Minute+time.Second))) {
		t.Fatal("expected unhold to apply")
	}
	if len(r.PRs.DraftFirst) != 1 || r.Hold.PRs != 0 {
		t.Fatalf("after unhold: DraftFirst=%d Hold.PRs=%d, want 1 and 0", len(r.PRs.DraftFirst), r.Hold.PRs)
	}

	// Marking ready moves it out of PRs.DraftFirst into PRs.Items with LinkedIssues intact.
	prReady := draftFirstWebhookPR(42, testHiveAppBotLogin, markedBody, "head222", false, t0.Add(4*time.Minute))
	if !r.ApplyWebhookItem(draftFirstSnapshot(c, prReady, t0.Add(4*time.Minute+time.Second))) {
		t.Fatal("expected ready transition to apply")
	}
	if len(r.PRs.DraftFirst) != 0 || r.PRs.Count != 1 || len(r.PRs.Items[0].LinkedIssues) != 1 {
		t.Fatalf("after ready: DraftFirst=%d Items=%+v", len(r.PRs.DraftFirst), r.PRs.Items)
	}

	// An unlisted newly-opened draft-first PR inserts into PRs.DraftFirst and increments TotalByRepo,
	// and closing it removes it and decrements TotalByRepo.
	prOpened := draftFirstWebhookPR(43, testHiveAppBotLogin, markedBody, "head333", true, t0.Add(5*time.Minute))
	if !r.ApplyWebhookItem(draftFirstSnapshot(c, prOpened, t0.Add(5*time.Minute+time.Second))) {
		t.Fatal("expected opened draft-first PR to apply")
	}
	if len(r.PRs.DraftFirst) != 1 || r.PRs.DraftFirst[0].Number != 43 || r.TotalByRepo["acme/widget"].PRs != 2 {
		t.Fatalf("after open: DraftFirst=%+v TotalByRepo=%+v", r.PRs.DraftFirst, r.TotalByRepo["acme/widget"])
	}
	if !r.ApplyWebhookItem(WebhookItemSnapshot{Repo: "acme/widget", Number: 43, IsPR: true, State: "closed", UpdatedAt: t0.Add(6 * time.Minute)}) {
		t.Fatal("expected close to apply")
	}
	if len(r.PRs.DraftFirst) != 0 || r.TotalByRepo["acme/widget"].PRs != 1 {
		t.Fatalf("after close: DraftFirst=%+v TotalByRepo=%+v", r.PRs.DraftFirst, r.TotalByRepo["acme/widget"])
	}
}

func TestApplyWebhookItem_DraftFirstUnknownAndReplay(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv, "acme", []string{"widget"})
	c.SetAppBotLogin(testHiveAppBotLogin)

	started := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	listedAt := started.Add(-10 * time.Minute)
	linked := []PRLinkedIssue{{Repo: "acme/widget", Number: 10, Title: "issue ten"}}

	fresh := &ActionableResult{
		GeneratedAt: started,
		PRs: PRResult{
			DraftFirst: []PullRequest{{
				Repo:         "acme/widget",
				Number:       42,
				Title:        "fix: draft-first change",
				Author:       testHiveAppBotLogin,
				AppAuthored:  true,
				Draft:        true,
				State:        "open",
				HeadSHA:      "head111",
				BaseRef:      "main",
				UpdatedAt:    listedAt,
				LinkedIssues: linked,
			}},
		},
		TotalByRepo: map[string]RepoCounts{"acme/widget": {PRs: 1}},
		WorkDetailsByRepo: map[string]RepoWorkDetails{
			"acme/widget": {PRs: []RepoWorkPR{{
				Repo: "acme/widget", Number: 42, Draft: true, Bucket: workBucketPRDraft, Reason: "Draft", LinkedIssues: linked,
			}}},
		},
	}

	// Unknown-bucket update on a listed draft-first PR must keep it in PRs.DraftFirst.
	unknownCopy := fresh.Clone()
	if !unknownCopy.ApplyWebhookItem(WebhookItemSnapshot{
		Repo: "acme/widget", Number: 42, IsPR: true, State: "open", Draft: true,
		Title: "fix: renamed", HeadSHA: "head112", Labels: []string{"kind/bug"}, UpdatedAt: started,
	}) {
		t.Fatal("unknown-bucket patch on listed draft-first PR should apply")
	}
	if len(unknownCopy.PRs.DraftFirst) != 1 || unknownCopy.PRs.DraftFirst[0].Title != "fix: renamed" || unknownCopy.PRs.DraftFirst[0].HeadSHA != "head112" {
		t.Fatalf("unknown-bucket restore dropped or failed to refresh DraftFirst: %+v", unknownCopy.PRs.DraftFirst)
	}

	// ReplayWebhookPatches with a newer re-read keeps the row in PRs.DraftFirst.
	prev := fresh.Clone()
	prev.GeneratedAt = started.Add(-time.Hour)
	prEvent := draftFirstWebhookPR(42, testHiveAppBotLogin, withDraftFirstMarker("Fixes #10"), "head222", true, started.Add(time.Minute))
	if !prev.ApplyWebhookItem(draftFirstSnapshot(c, prEvent, started.Add(2*time.Minute))) {
		t.Fatal("expected re-read on prev to apply")
	}
	if n := fresh.ReplayWebhookPatches(prev); n != 1 {
		t.Fatalf("ReplayWebhookPatches = %d, want 1", n)
	}
	if len(fresh.PRs.DraftFirst) != 1 || fresh.PRs.DraftFirst[0].HeadSHA != "head222" || len(fresh.PRs.DraftFirst[0].LinkedIssues) != 1 {
		t.Fatalf("after replay: PRs.DraftFirst = %+v", fresh.PRs.DraftFirst)
	}
}
