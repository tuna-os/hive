package main

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

// Stages of the fixed state machine (spec §6).
const (
	StActionable = "010-actionable"
	StClaimed    = "020-claimed"
	StPROpen     = "030-pr-open"
	StFixing     = "040-fixing"
	StNeedsHuman = "045-needs-human"
	StMergeReady = "050-merge-ready"
	StMerged     = "060-merged"
)

// The spec schema, plus the internal tracking columns that keep hive-lite's
// bookkeeping off the forge (no claim labels, markers or status comments).
const schema = `
PRAGMA journal_mode = WAL;
PRAGMA foreign_keys = ON;
PRAGMA busy_timeout = 5000;

CREATE TABLE IF NOT EXISTS beads (
    id TEXT PRIMARY KEY,
    external_ref TEXT NOT NULL UNIQUE,
    title TEXT NOT NULL,
    stage TEXT NOT NULL CHECK(stage IN (
        '010-actionable', '020-claimed', '030-pr-open',
        '040-fixing', '045-needs-human', '050-merge-ready', '060-merged'
    )),
    owner_role TEXT CHECK(owner_role IN ('worker', 'reviewer') OR owner_role IS NULL),
    lease_expires_at INTEGER,
    pr_number INTEGER,
    retries INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL,
    -- internal tracking (hive-lite additions)
    repo TEXT NOT NULL,
    issue INTEGER NOT NULL,
    head_sha TEXT NOT NULL DEFAULT '',
    review_sha TEXT NOT NULL DEFAULT '',
    verdict TEXT NOT NULL DEFAULT '',
    verdict_body TEXT NOT NULL DEFAULT '',
    ci_handled_sha TEXT NOT NULL DEFAULT '',
    human_review_id INTEGER NOT NULL DEFAULT 0,
    author_agent TEXT NOT NULL DEFAULT '',
    backoff_until INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    escalated INTEGER NOT NULL DEFAULT 0,
    posted_review_sha TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS runs (
    id TEXT PRIMARY KEY,
    bead_id TEXT NOT NULL REFERENCES beads(id) ON DELETE CASCADE,
    role TEXT NOT NULL CHECK(role IN ('worker', 'reviewer')),
    agent_cli TEXT NOT NULL,
    started_at INTEGER NOT NULL,
    finished_at INTEGER,
    exit_code INTEGER,
    est_cost_usd REAL DEFAULT 0.0,
    status TEXT NOT NULL DEFAULT '',
    detail TEXT NOT NULL DEFAULT '',
    tokens_in INTEGER NOT NULL DEFAULT 0,
    tokens_out INTEGER NOT NULL DEFAULT 0,
    tokens_cache_read INTEGER NOT NULL DEFAULT 0,
    tokens_cache_write INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS audit_log (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    ts INTEGER NOT NULL,
    run_id TEXT REFERENCES runs(id),
    method TEXT NOT NULL,
    path TEXT NOT NULL,
    repo TEXT NOT NULL,
    decision TEXT NOT NULL CHECK(decision IN ('ALLOW', 'DENY')),
    reason TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_beads_stage ON beads(stage);
CREATE INDEX IF NOT EXISTS idx_runs_bead ON runs(bead_id);
CREATE INDEX IF NOT EXISTS idx_audit_ts ON audit_log(ts);
`

type Store struct{ db *sql.DB }

type Bead struct {
	ID, Ref, Title, Stage, OwnerRole string
	Lease                            int64
	PR                               int
	Retries                          int
	Updated                          int64
	Repo                             string
	Issue                            int
	HeadSHA, ReviewSHA               string
	Verdict, VerdictBody             string
	CIHandledSHA                     string
	HumanReviewID                    int64
	AuthorAgent                      string
	BackoffUntil                     int64
	LastError                        string
	Escalated                        bool
	PostedReviewSHA                  string
}

func openStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer; WAL lets `hive-lite status` read alongside
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	// additive migrations for databases created by an earlier build
	for _, col := range []string{"tokens_in", "tokens_out", "tokens_cache_read", "tokens_cache_write"} {
		_, _ = db.Exec(`ALTER TABLE runs ADD COLUMN ` + col + ` INTEGER NOT NULL DEFAULT 0`)
	}
	return &Store{db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

const beadCols = `id, external_ref, title, stage, COALESCE(owner_role,''), COALESCE(lease_expires_at,0), COALESCE(pr_number,0), retries, updated_at,
 repo, issue, head_sha, review_sha, verdict, verdict_body, ci_handled_sha, human_review_id, author_agent, backoff_until, last_error, escalated, posted_review_sha`

func scanBead(r interface{ Scan(...any) error }) (*Bead, error) {
	b := &Bead{}
	err := r.Scan(&b.ID, &b.Ref, &b.Title, &b.Stage, &b.OwnerRole, &b.Lease, &b.PR, &b.Retries, &b.Updated,
		&b.Repo, &b.Issue, &b.HeadSHA, &b.ReviewSHA, &b.Verdict, &b.VerdictBody, &b.CIHandledSHA, &b.HumanReviewID,
		&b.AuthorAgent, &b.BackoffUntil, &b.LastError, &b.Escalated, &b.PostedReviewSHA)
	return b, err
}

func beadID(repo string, issue int) string { return fmt.Sprintf("%s#%d", repo, issue) }

// Bead returns the bead or nil.
func (s *Store) Bead(id string) (*Bead, error) {
	b, err := scanBead(s.db.QueryRow(`SELECT `+beadCols+` FROM beads WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return b, err
}

func (s *Store) Beads(where string, args ...any) ([]*Bead, error) {
	q := `SELECT ` + beadCols + ` FROM beads`
	if where != "" {
		q += " WHERE " + where
	}
	rows, err := s.db.Query(q+" ORDER BY updated_at", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Bead
	for rows.Next() {
		b, err := scanBead(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// Ensure inserts a bead for an actionable issue (idempotent).
func (s *Store) Ensure(repo string, issue int, title, ref string) (*Bead, error) {
	id := beadID(repo, issue)
	if ref == "" {
		ref = id
	}
	_, err := s.db.Exec(`INSERT INTO beads (id, external_ref, title, stage, updated_at, repo, issue)
		VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET title = excluded.title`,
		id, ref, title, StActionable, time.Now().Unix(), repo, issue)
	if err != nil {
		return nil, err
	}
	return s.Bead(id)
}

// Save writes every mutable field of b.
func (s *Store) Save(b *Bead) error {
	b.Updated = time.Now().Unix()
	var role any
	if b.OwnerRole != "" {
		role = b.OwnerRole
	}
	_, err := s.db.Exec(`UPDATE beads SET title=?, stage=?, owner_role=?, lease_expires_at=?, pr_number=?, retries=?, updated_at=?,
		head_sha=?, review_sha=?, verdict=?, verdict_body=?, ci_handled_sha=?, human_review_id=?, author_agent=?, backoff_until=?,
		last_error=?, escalated=?, posted_review_sha=? WHERE id=?`,
		b.Title, b.Stage, role, nullZero(b.Lease), nullZero(int64(b.PR)), b.Retries, b.Updated,
		b.HeadSHA, b.ReviewSHA, b.Verdict, b.VerdictBody, b.CIHandledSHA, b.HumanReviewID, b.AuthorAgent, b.BackoffUntil,
		b.LastError, b.Escalated, b.PostedReviewSHA, b.ID)
	return err
}

func nullZero(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

// ClearLeases releases every claim: on start, nothing can be running.
func (s *Store) ClearLeases() error {
	_, err := s.db.Exec(`UPDATE beads SET owner_role = NULL, lease_expires_at = NULL,
		stage = CASE WHEN stage = ? THEN ? ELSE stage END WHERE owner_role IS NOT NULL OR stage = ?`, StClaimed, StActionable, StClaimed)
	return err
}

type Run struct {
	ID, Bead, Role, Agent string
	Started, Finished     int64
	Exit                  int
	Cost                  float64
	Status, Detail        string
	TokIn, TokOut         int64
	TokCacheR, TokCacheW  int64
}

func (s *Store) StartRun(r *Run) error {
	r.Started = time.Now().Unix()
	_, err := s.db.Exec(`INSERT INTO runs (id, bead_id, role, agent_cli, started_at) VALUES (?, ?, ?, ?, ?)`,
		r.ID, r.Bead, r.Role, r.Agent, r.Started)
	return err
}

func (s *Store) FinishRun(r *Run) error {
	r.Finished = time.Now().Unix()
	_, err := s.db.Exec(`UPDATE runs SET finished_at=?, exit_code=?, est_cost_usd=?, status=?, detail=?,
		tokens_in=?, tokens_out=?, tokens_cache_read=?, tokens_cache_write=? WHERE id=?`,
		r.Finished, r.Exit, r.Cost, r.Status, trunc(r.Detail, 2000), r.TokIn, r.TokOut, r.TokCacheR, r.TokCacheW, r.ID)
	return err
}

func (s *Store) Runs(limit int) ([]Run, error) {
	rows, err := s.db.Query(`SELECT id, bead_id, role, agent_cli, started_at, COALESCE(finished_at,0), COALESCE(exit_code,0),
		COALESCE(est_cost_usd,0), status, detail FROM runs ORDER BY started_at DESC, rowid DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		var r Run
		if err := rows.Scan(&r.ID, &r.Bead, &r.Role, &r.Agent, &r.Started, &r.Finished, &r.Exit, &r.Cost, &r.Status, &r.Detail); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SpendSince sums estimated cost of runs started since t.
func (s *Store) SpendSince(t time.Time) (float64, error) {
	var v float64
	err := s.db.QueryRow(`SELECT COALESCE(SUM(est_cost_usd),0) FROM runs WHERE started_at >= ?`, t.Unix()).Scan(&v)
	return v, err
}

func (s *Store) Audit(runID, method, path, repo, decision, reason string) {
	var rid any
	if runID != "" {
		rid = runID
	}
	_, _ = s.db.Exec(`INSERT INTO audit_log (ts, run_id, method, path, repo, decision, reason) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		time.Now().Unix(), rid, method, path, repo, decision, trunc(reason, 500))
}

type AuditRow struct {
	TS                                        int64
	Run, Method, Path, Repo, Decision, Reason string
}

func (s *Store) AuditTail(n int) ([]AuditRow, error) {
	rows, err := s.db.Query(`SELECT ts, COALESCE(run_id,''), method, path, repo, decision, reason FROM
		(SELECT * FROM audit_log ORDER BY id DESC LIMIT ?) ORDER BY id`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditRow
	for rows.Next() {
		var a AuditRow
		if err := rows.Scan(&a.TS, &a.Run, &a.Method, &a.Path, &a.Repo, &a.Decision, &a.Reason); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func startOfDayUTC(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}
