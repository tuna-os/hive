package dashboard

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Matrix line source bounds (#15934). Every buffer is fixed so a burst of
// pushes can cost memory and CPU only up to these limits. The tuna pilot
// block bounds (4096-rune lines, whole-region admission) are separate
// constants so the upstream added-line projection keeps its tighter limits.
const (
	matrixIngestCap         = 64
	matrixMaxLineRunes      = 160
	matrixMaxBlockLineRunes = 4096
	matrixMaxBlockBytes     = 16 << 10
	matrixBacklogBytes      = 512 << 10
	matrixMaxLinesPerHead   = 200
	matrixBacklogCap        = 2000
	matrixMaxTrackedPRs     = 500
	matrixDedupTTL          = 24 * time.Hour
	matrixRateWindow        = time.Minute
	matrixMaxLinesPerRate   = 600
	matrixMaxFilesPerObs    = 300
	matrixMaxPatchBytes     = 512 << 10
	matrixDefaultSinceMax   = 200
)

// matrixMaxDedupHashes caps dedup hashes across every tracked PR; a var so
// tests can exercise the bound without 100k lines.
var matrixMaxDedupHashes = 100000

// matrixLine is one scrub-clean changed line in an atomically admitted block.
type matrixLine struct {
	Seq    uint64    `json:"seq"`
	Block  uint64    `json:"block"`
	Change string    `json:"change"`
	Stage  string    `json:"stage"`
	Agent  string    `json:"agent,omitempty"`
	Repo   string    `json:"repo"`
	PR     int       `json:"pr"`
	Head   string    `json:"head"`
	Path   string    `json:"path"`
	Lang   string    `json:"lang,omitempty"`
	Line   string    `json:"line"`
	At     time.Time `json:"at"`
}

type matrixPatchKey struct {
	path string
	hash [sha256.Size]byte
}

type matrixPRState struct {
	head      string
	headCount int
	hashes    map[matrixPatchKey]time.Time
	touched   time.Time
}

type matrixFile struct {
	Path  string
	Patch string
}

// matrixObservation is the dashboard's source-independent diff snapshot.
// Workspace identity is internal, never a host path sent to the browser.
type matrixObservation struct {
	Repo           string
	Number         int
	HeadSHA        string
	Author         string
	HiveIdentified bool
	Private        bool
	Files          []matrixFile
	At             time.Time
	stage          string
	agent          string
	workspace      string
	revision       string
	epoch          uint64
}

type matrixQueuedObservation struct {
	observation github.SentinelPatchObservation
	epoch       string
}

// matrixSource turns sentinel patch observations, checkpoint regions and
// managed-workspace snapshots into a bounded, scrubbed, de-duplicated
// in-memory backlog. It owns the shared observer queues and their legacy
// line projection. Observe never blocks; one goroutine does all the
// parsing. Nothing is written to disk.
type matrixSource struct {
	checkpoints *checkpointSource
	// policyMu is held exclusively by setConfig and shared by observers, so
	// concurrent Observe calls never contend with each other; only a policy
	// update in flight makes an observer back off.
	policyMu    sync.RWMutex
	queuedEpoch atomic.Pointer[string]
	cfg         atomic.Pointer[config.DashboardMatrixConfig]
	in          chan matrixQueuedObservation
	workspaceIn chan matrixObservation
	dropped     atomic.Uint64
	generation  atomic.Uint64
	logger      *slog.Logger
	now         func() time.Time

	startOnce     sync.Once
	stopOnce      sync.Once
	workspaceOnce sync.Once
	stop          chan struct{}
	done          chan struct{}

	mu          sync.Mutex
	ring        []matrixLine
	next        int
	count       int
	bytes       int
	seq         uint64
	epoch       uint64
	prs         map[string]*matrixPRState
	totalHashes int
	rateStart   time.Time
	rateCount   int
	rateDropped uint64
	notify      func(seq uint64)

	// ingestAt is when a sentinel pass that feeds this source last finished
	// (unix nanoseconds; 0 until the first), and ingestEvery the cadence the
	// composition root promised for the next one. Both are reported on
	// /api/matrix/lines so the kiosk can tell "no pushes" from "no ingest".
	ingestAt    atomic.Int64
	ingestEvery atomic.Int64
}

func newMatrixSource(cfg config.DashboardMatrixConfig, logger *slog.Logger) *matrixSource {
	if logger == nil {
		logger = slog.Default()
	}
	m := &matrixSource{
		in:          make(chan matrixQueuedObservation, matrixIngestCap),
		workspaceIn: make(chan matrixObservation, matrixIngestCap),
		logger:      logger,
		now:         time.Now,
		stop:        make(chan struct{}),
		done:        make(chan struct{}),
		ring:        make([]matrixLine, matrixBacklogCap),
		epoch:       1,
		prs:         make(map[string]*matrixPRState),
	}
	m.generation.Store(m.epoch)
	m.checkpoints = newCheckpointSource(cfg)
	m.setConfig(cfg)
	return m
}

// samePolicy reports whether cfg matches the policy already in force. The
// reader poll refreshes the policy on every GET, so an unchanged policy must
// not take the exclusive lock that makes observers back off.
func (m *matrixSource) samePolicy(cfg config.DashboardMatrixConfig) bool {
	cur := m.cfg.Load()
	return cur != nil && m.queuedEpoch.Load() != nil && cur.Enabled == cfg.Enabled && cur.Workspaces == cfg.Workspaces &&
		slices.Equal(cur.Repos, cfg.Repos) && slices.Equal(cur.ExcludePaths, cfg.ExcludePaths)
}

func (m *matrixSource) setConfig(cfg config.DashboardMatrixConfig) {
	if m.samePolicy(cfg) {
		return
	}
	m.policyMu.Lock()
	defer m.policyMu.Unlock()
	if m.samePolicy(cfg) {
		return
	}
	old := m.cfg.Load()
	c := cfg
	c.Repos = append([]string(nil), cfg.Repos...)
	c.ExcludePaths = append([]string(nil), cfg.ExcludePaths...)
	m.cfg.Store(&c)
	if m.checkpoints != nil {
		epoch := m.checkpoints.policyEpoch()
		m.checkpoints.configure(c)
		nextEpoch := m.checkpoints.policyEpoch()
		m.queuedEpoch.Store(&nextEpoch)
		// The checkpoint epoch does not cover `workspaces` (it has no
		// workspace projection); a toggle there must still forget the
		// legacy backlog and advance the pilot epoch so queued workspace
		// snapshots can never resurrect revoked code.
		if epoch != nextEpoch || (old != nil && old.Workspaces != c.Workspaces) {
			m.reset()
			// Drop queued code as well as admitted code on policy changes.
			for {
				select {
				case <-m.in:
				default:
					return
				}
			}
		}
	}
}

// admits applies the observation-level gates: Matrix active, hive-identified
// author, public repo on the explicit allowlist. There is no way to widen it.
func (m *matrixSource) admits(obs github.SentinelPatchObservation) bool {
	cfg := m.cfg.Load()
	return cfg != nil && cfg.Active() && obs.HiveIdentified && !obs.Private && cfg.RepoAllowed(obs.Repo)
}

// Observe is the sentinel PatchObserver. It gates the observation, then hands
// it off without blocking: when a policy update is in flight or the ingest
// channel is full the observation is dropped and counted. Observers hold the
// policy read lock, so sweeps running many observers at once do not drop
// each other.

// admits applies the observation-level gates: Matrix active, hive-identified
// author, public repo on the explicit allowlist. There is no way to widen it.
func (m *matrixSource) admitsObservation(obs matrixObservation) bool {
	cfg := m.cfg.Load()
	return cfg != nil && cfg.Active() && obs.HiveIdentified && !obs.Private && cfg.RepoAllowed(obs.Repo) &&
		(obs.stage != "in-progress" || cfg.Workspaces)
}

// Observe is the sentinel PatchObserver. It gates the observation, then hands
// it off without blocking: when the ingest channel is full the observation
// is dropped and counted.

// Observe is the sentinel PatchObserver. It gates the observation, then hands
// it off without blocking: when a policy update is in flight or the ingest
// channel is full the observation is dropped and counted. Observers hold the
// policy read lock, so sweeps running many observers at once do not drop
// each other.
func (m *matrixSource) Observe(obs github.SentinelPatchObservation) {
	if !m.policyMu.TryRLock() {
		m.dropped.Add(1)
		return
	}
	defer m.policyMu.RUnlock()
	if !m.admits(obs) {
		return
	}
	select {
	case m.in <- matrixQueuedObservation{observation: obs, epoch: *m.queuedEpoch.Load()}:
	default:
		m.dropped.Add(1)
	}
}

// Dropped counts observations Observe discarded because the channel was full.

func (m *matrixSource) enqueue(obs matrixObservation) {
	obs.epoch = m.generation.Load()
	if !m.admitsObservation(obs) {
		return
	}
	select {
	case m.workspaceIn <- obs:
	default:
		m.dropped.Add(1)
	}
}

// Dropped counts observations Observe discarded because the channel was full.

// Dropped counts observations Observe discarded because the channel was full.
func (m *matrixSource) Dropped() uint64 { return m.dropped.Load() }

func (m *matrixSource) start() {
	m.startOnce.Do(func() { go m.run() })
}

func (m *matrixSource) close() {
	m.stopOnce.Do(func() { close(m.stop) })
}

func (m *matrixSource) run() {
	defer close(m.done)
	for {
		select {
		case <-m.stop:
			return
		case queued := <-m.in:
			if queued.epoch != m.checkpoints.policyEpoch() {
				// Queued under a policy that no longer applies: neither
				// projection ingests it. setConfig already reset the
				// legacy backlog for the same change, so admitting the
				// stale observation there would leak code the new policy
				// never saw.
				continue
			}
			before := m.Latest()
			added := m.checkpoints.ingest(queued.observation, queued.epoch, m.now())
			m.safeIngest(queued.observation)
			if added > 0 && m.Latest() == before {
				// Deletion-only checkpoints also wake the reader. The frame
				// contains only the legacy sequence hint, never code.
				m.nudgeCheckpoint()
			}
		case obs := <-m.workspaceIn:
			m.safeIngestObservation(obs)
		}
	}
}

func (m *matrixSource) nudgeCheckpoint() {
	defer func() {
		if recover() != nil {
			m.logger.Warn("checkpoint notification failed")
		}
	}()
	m.mu.Lock()
	seq, notify := m.seq, m.notify
	m.mu.Unlock()
	if notify != nil {
		notify(seq)
	}
}

func (m *matrixSource) safeIngest(obs github.SentinelPatchObservation) (added int) {
	defer func() {
		if r := recover(); r != nil {
			added = 0
			m.logger.Warn("matrix line source dropped an observation after a panic", "repo", obs.Repo, "number", obs.Number)
		}
	}()
	return m.ingest(obs)
}

// ingest filters one observation into the backlog and returns how many lines
// it added.

// ingest filters one sentinel observation into the backlog through the
// whole-region block projection and returns how many lines it added.
func (m *matrixSource) ingest(obs github.SentinelPatchObservation) int {
	if !m.admits(obs) {
		return 0
	}
	packet := matrixObservation{Repo: obs.Repo, Number: obs.Number, HeadSHA: obs.HeadSHA, Author: obs.Author,
		HiveIdentified: obs.HiveIdentified, Private: obs.Private, At: obs.At, stage: "pushed"}
	files := obs.Files[:min(len(obs.Files), matrixMaxFilesPerObs)]
	packet.Files = make([]matrixFile, 0, len(files))
	bytes := 0
	for _, file := range files {
		if bytes+len(file.Patch) > matrixMaxPatchBytes {
			continue
		}
		bytes += len(file.Patch)
		packet.Files = append(packet.Files, matrixFile{Path: file.Path, Patch: file.Patch})
	}
	return m.ingestObservation(packet)
}

func (m *matrixSource) safeIngestObservation(obs matrixObservation) {
	defer func() {
		if r := recover(); r != nil {
			m.logger.Warn("matrix line source dropped an observation after a panic", "repo", obs.Repo, "number", obs.Number, "panic", fmt.Sprint(r))
		}
	}()
	m.ingestObservation(obs)
}

// ingestObservation filters one snapshot observation into the backlog and
// returns how many lines it added.
func (m *matrixSource) ingestObservation(obs matrixObservation) int {
	if !m.admitsObservation(obs) {
		return 0
	}
	now := m.now()
	at := obs.At
	if at.IsZero() {
		at = now
	}
	key := obs.Repo + "#" + strconv.Itoa(obs.Number) + ":" + obs.workspace
	revision := obs.HeadSHA
	if obs.stage == "in-progress" {
		revision = obs.revision
	}

	m.mu.Lock()
	if !m.admitsObservation(obs) || (obs.epoch != 0 && obs.epoch != m.epoch) {
		m.mu.Unlock()
		return 0
	}
	excludes := m.cfg.Load().ExcludePaths
	m.pruneLocked(now)
	st := m.prs[key]
	if st == nil {
		st = &matrixPRState{hashes: make(map[matrixPatchKey]time.Time)}
		m.prs[key] = st
	}
	st.touched = now
	if st.head != revision {
		if obs.stage == "in-progress" {
			m.totalHashes -= len(st.hashes)
			clear(st.hashes)
		}
		st.head = revision
		st.headCount = 0
	}
	added := 0
	files := obs.Files
	if len(files) > matrixMaxFilesPerObs {
		files = files[:matrixMaxFilesPerObs]
	}
	for _, f := range files {
		if matrixPathDenied(f.Path, excludes) || len(f.Patch) > matrixMaxPatchBytes {
			continue
		}
		lang := matrixLang(f.Path)
		for _, block := range matrixDiffBlocks(f.Patch) {
			if st.headCount+len(block.lines) > matrixMaxLinesPerHead {
				continue
			}
			key := matrixPatchKey{path: f.Path, hash: sha256.Sum256([]byte(block.raw))}
			if seen, dup := st.hashes[key]; dup && now.Sub(seen) < matrixDedupTTL {
				continue
			}
			if !m.rateAllowLocked(now, len(block.lines)) {
				continue
			}
			if _, dup := st.hashes[key]; !dup {
				m.totalHashes++
			}
			st.hashes[key] = now
			st.headCount += len(block.lines)
			m.reserveBlockLocked(len(block.lines), block.bytes)
			id := m.seq + 1
			for _, line := range block.lines {
				m.seq++
				// Do not retain the complete, possibly sensitive raw patch
				// through a substring of a small accepted line.
				m.appendLocked(matrixLine{Seq: m.seq, Block: id, Change: line.change, Stage: obs.stage, Agent: obs.agent,
					Repo: obs.Repo, PR: obs.Number, Head: obs.HeadSHA, Path: f.Path, Lang: lang, Line: strings.Clone(line.text), At: at})
				added++
			}
		}
	}
	m.evictLocked(key)
	seq, notify := m.seq, m.notify
	m.mu.Unlock()

	if added > 0 && notify != nil {
		notify(seq)
	}
	return added
}

// reserveBlockLocked evicts whole old blocks, never half a paragraph.

// reserveBlockLocked evicts whole old blocks, never half a paragraph.
func (m *matrixSource) reserveBlockLocked(lines, bytes int) {
	for m.count > 0 && (m.count+lines > matrixBacklogCap || m.bytes+bytes > matrixBacklogBytes) {
		block := m.ring[m.next].Block
		for m.count > 0 && m.ring[m.next].Block == block {
			m.bytes -= len(m.ring[m.next].Line) + 1
			m.ring[m.next] = matrixLine{}
			m.next = (m.next + 1) % matrixBacklogCap
			m.count--
		}
	}
}

func (m *matrixSource) appendLocked(l matrixLine) {
	m.ring[(m.next+m.count)%matrixBacklogCap] = l
	m.count++
	m.bytes += len(l.Line) + 1
}

// rateAllowLocked admits a complete block only when it fits this window.

// rateAllowLocked admits a complete block only when it fits this window.
func (m *matrixSource) rateAllowLocked(now time.Time, lines int) bool {
	if now.Sub(m.rateStart) >= matrixRateWindow || now.Before(m.rateStart) {
		m.rateStart = now
		m.rateCount = 0
	}
	if m.rateCount+lines > matrixMaxLinesPerRate {
		m.rateDropped++
		return false
	}
	m.rateCount += lines
	return true
}

// pruneLocked forgets PR sets untouched for a full dedup TTL.

// pruneLocked forgets PR sets untouched for a full dedup TTL.
func (m *matrixSource) pruneLocked(now time.Time) {
	for key, st := range m.prs {
		if now.Sub(st.touched) >= matrixDedupTTL {
			m.removeLocked(key)
		}
	}
}

// evictLocked drops the least recently touched PR sets until both the PR
// count and the global hash count are within bounds. keep is the PR just
// ingested; it goes last.

// evictLocked drops the least recently touched PR sets until both the PR
// count and the global hash count are within bounds. keep is the PR just
// ingested; it goes last.
func (m *matrixSource) evictLocked(keep string) {
	for len(m.prs) > matrixMaxTrackedPRs || m.totalHashes > matrixMaxDedupHashes {
		oldest := ""
		var oldestAt time.Time
		for key, st := range m.prs {
			if key == keep && len(m.prs) > 1 {
				continue
			}
			if oldest == "" || st.touched.Before(oldestAt) {
				oldest, oldestAt = key, st.touched
			}
		}
		if oldest == "" {
			return
		}
		m.removeLocked(oldest)
	}
}

func (m *matrixSource) removeLocked(key string) {
	if st, ok := m.prs[key]; ok {
		m.totalHashes -= len(st.hashes)
		delete(m.prs, key)
	}
}

// Since returns complete blocks newer than the cursor, oldest first, followed
// by the next cursor and latest sequence. Filtering precedes the page limit.
// A small limit still returns one whole block so a reader can make progress.

// Since returns up to limit backlog lines with Seq > seq, oldest first, and the
// latest sequence number. limit <= 0 means a default page.
func (m *matrixSource) Since(seq uint64, limit int) ([]matrixLine, uint64) {
	lines, latest, _ := m.SinceMatching(seq, limit, nil)
	return lines, latest
}

// SinceMatching is Since restricted to lines keep accepts (nil keeps all).
// limit counts only kept lines, so a page is never emptied by lines the caller
// may not see while kept lines remain past it (hivecommons/hive#15979).
// The final result reports whether another kept line remains after this page.
func (m *matrixSource) SinceMatching(seq uint64, limit int, keep func(matrixLine) bool) ([]matrixLine, uint64, bool) {
	if limit <= 0 {
		limit = matrixDefaultSinceMax
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]matrixLine, 0, min(limit, m.count))
	for i := 0; i < m.count; i++ {
		l := m.ring[(m.next+i)%matrixBacklogCap]
		if l.Seq > seq && (keep == nil || keep(l)) {
			if len(out) == limit {
				return out, m.seq, true
			}
			out = append(out, l)
		}
	}
	return out, m.seq, false
}

// SinceFiltered returns complete blocks newer than the cursor, oldest first, followed
// by the next cursor and latest sequence. Filtering precedes the page limit.
// A small limit still returns one whole block so a reader can make progress.
func (m *matrixSource) SinceFiltered(seq uint64, limit int, allowed *config.DashboardMatrixConfig) ([]matrixLine, uint64, uint64, uint64) {
	if limit <= 0 {
		limit = matrixDefaultSinceMax
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if seq > m.seq {
		seq = 0
	}
	out := make([]matrixLine, 0, min(limit, m.count))
	cursor := seq
	for i := 0; i < m.count; {
		first := m.ring[(m.next+i)%matrixBacklogCap]
		end := i + 1
		for end < m.count && m.ring[(m.next+end)%matrixBacklogCap].Block == first.Block {
			end++
		}
		last := m.ring[(m.next+end-1)%matrixBacklogCap].Seq
		denied := allowed != nil && (!allowed.RepoAllowed(first.Repo) ||
			(first.Stage == "in-progress" && !allowed.Workspaces) || matrixPathDenied(first.Path, allowed.ExcludePaths))
		if last <= seq || first.Seq <= seq || denied {
			cursor = max(cursor, last)
			i = end
			continue
		}
		if len(out) > 0 && len(out)+end-i > limit {
			return out, cursor, m.seq, m.epoch
		}
		for ; i < end; i++ {
			out = append(out, m.ring[(m.next+i)%matrixBacklogCap])
		}
		cursor = last
		if len(out) >= limit {
			return out, cursor, m.seq, m.epoch
		}
	}
	return out, max(cursor, m.seq), m.seq, m.epoch
}

// Latest is the sequence number of the newest accepted line; 0 when none.

// Latest is the sequence number of the newest accepted line; 0 when none.
func (m *matrixSource) Latest() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.seq
}

// reset forgets the backlog and dedup state; Seq keeps counting so a reader
// never sees a sequence number reused.

// reset forgets the backlog and dedup state; Seq keeps counting so a reader
// never sees a sequence number reused.
func (m *matrixSource) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resetLocked()
}

func (m *matrixSource) resetLocked() {
	clear(m.ring)
	m.count, m.bytes = 0, 0
	m.next = 0
	m.prs = make(map[string]*matrixPRState)
	m.totalHashes = 0
	m.epoch++
	m.generation.Store(m.epoch)
}

// recordIngest notes that an ingest pass finished at `at` and the next one
// is expected after `every` (0 when unknown).
func (m *matrixSource) recordIngest(at time.Time, every time.Duration) {
	m.ingestAt.Store(at.UnixNano())
	m.ingestEvery.Store(int64(every))
}

// ingestStatus returns the last ingest time (zero when none) and the whole
// seconds until the next is due, floored at zero; nextS is 0 when no cadence
// has been recorded.

// ingestStatus returns the last ingest time (zero when none) and the whole
// seconds until the next is due, floored at zero; nextS is 0 when no cadence
// has been recorded.
func (m *matrixSource) ingestStatus(now time.Time) (last time.Time, nextS int) {
	if ns := m.ingestAt.Load(); ns != 0 {
		last = time.Unix(0, ns)
	}
	every := time.Duration(m.ingestEvery.Load())
	if every <= 0 || last.IsZero() {
		return last, 0
	}
	remaining := last.Add(every).Sub(now)
	if remaining < 0 {
		remaining = 0
	}
	return last, int(remaining.Round(time.Second) / time.Second)
}

func (m *matrixSource) setNotify(fn func(seq uint64)) {
	m.mu.Lock()
	m.notify = fn
	m.mu.Unlock()
}

// MatrixObserver returns the sentinel PatchObserver feeding the Matrix line
// source, or nil when dashboard.matrix is not active — then nothing is
// created, and a source left over from an earlier
// active config stops admitting and forgets its backlog. The source is built on first use and
// later calls refresh its allowlist and exclude globs.

// MatrixObserver returns the sentinel PatchObserver feeding the Matrix line
// source, or nil when dashboard.matrix is not active — then nothing is
// created, and a source left over from an earlier
// active config stops admitting and forgets its backlog. The source is built on first use and
// later calls refresh its allowlist and exclude globs.
func (s *Server) MatrixObserver(cfg config.DashboardMatrixConfig) func(github.SentinelPatchObservation) {
	if s == nil {
		return nil
	}
	s.matrixMu.Lock()
	defer s.matrixMu.Unlock()
	if !cfg.Active() {
		if s.matrix != nil {
			s.matrix.setConfig(cfg)
			s.matrix.reset()
		}
		return nil
	}
	if s.matrix == nil {
		s.matrix = newMatrixSource(cfg, s.logger)
		s.matrix.setNotify(s.nudgeMatrixLines)
		s.matrix.start()
	} else {
		s.matrix.setConfig(cfg)
		s.matrix.setNotify(s.nudgeMatrixLines)
	}
	return s.matrix.Observe
}

// RecordMatrixIngest is called by whatever pass feeds the Matrix source
// (the incremental head pass or the full sentinel sweep) when it finishes,
// with the cadence it will run at next. A nil Server or an inactive source
// is a no-op.

// RecordMatrixIngest is called by whatever pass feeds the Matrix source
// (the incremental head pass or the full sentinel sweep) when it finishes,
// with the cadence it will run at next. A nil Server or an inactive source
// is a no-op.
func (s *Server) RecordMatrixIngest(at time.Time, every time.Duration) {
	if s == nil {
		return
	}
	s.matrixMu.Lock()
	m := s.matrix
	s.matrixMu.Unlock()
	if m == nil {
		return
	}
	m.recordIngest(at, every)
}
