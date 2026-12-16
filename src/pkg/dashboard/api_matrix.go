package dashboard

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// matrixLinesNudgeInterval is the minimum spacing between `code-lines` SSE frames.
const matrixLinesNudgeInterval = time.Second

const (
	matrixMinSinceMax = 1
	matrixMaxSinceMax = 500
)

func matrixCodeLinesSSEFrame(seq uint64) string {
	return "event: code-lines\ndata: {\"seq\":" + strconv.FormatUint(seq, 10) + "}\n\n"
}

// nudgeMatrixLines broadcasts the coalesced `code-lines` SSE frame.
func (s *Server) nudgeMatrixLines(seq uint64) {
	if s == nil {
		return
	}
	cfg := s.currentMatrixConfig()
	if !cfg.Active() {
		return
	}
	s.matrixNudge.nudge(seq, func(seq uint64) {
		if s.currentMatrixConfig().Active() {
			s.broadcastFrame(matrixCodeLinesSSEFrame(seq))
		}
	})
}

// currentMatrixConfig returns the effective DashboardMatrixConfig.
func (s *Server) currentMatrixConfig() config.DashboardMatrixConfig {
	if s == nil {
		return config.DashboardMatrixConfig{}
	}
	if s.deps != nil && s.deps.Config != nil {
		return s.deps.Config.Dashboard.Matrix
	}
	s.matrixMu.Lock()
	defer s.matrixMu.Unlock()
	if s.matrix != nil {
		if cfg := s.matrix.cfg.Load(); cfg != nil {
			return *cfg
		}
	}
	return config.DashboardMatrixConfig{}
}

// matrixActiveSource returns the active matrix line source and its active config,
// or (nil, nil) if the source is nil or the flag is off/inactive. It starts
// an enabled source independently of sentinel sweeps, so workspace edits do
// not wait for a PR push or a GitHub polling cycle (tuna pilot).
func (s *Server) matrixActiveSource() (*matrixSource, *config.DashboardMatrixConfig) {
	if s == nil {
		return nil, nil
	}
	cfg := s.currentMatrixConfig()
	if !cfg.Active() {
		return nil, nil
	}
	s.MatrixObserver(cfg)
	s.matrixMu.Lock()
	m := s.matrix
	s.matrixMu.Unlock()
	if m == nil {
		return nil, nil
	}
	mCfg := m.cfg.Load()
	if mCfg == nil || !mCfg.Active() {
		return nil, nil
	}
	if s.deps != nil && s.deps.AgentMgr != nil {
		m.workspaceOnce.Do(func() { go s.watchMatrixWorkspaces(m) })
	}
	return m, &cfg
}

type matrixLinesResponse struct {
	// Seq is the continuation cursor: pass it back as `since` for the next
	// page. Latest is the newest sequence in the backlog; Epoch identifies
	// the current capture policy (browsers forget content on change).
	Seq        uint64       `json:"seq"`
	Latest     uint64       `json:"latest"`
	Epoch      uint64       `json:"epoch"`
	Source     string       `json:"source"`
	Workspaces bool         `json:"workspaces"`
	Lines      []matrixLine `json:"lines"`
	// More is true only when another line this caller may see remains.
	More bool `json:"more"`
	// LastIngestAt is when the pass that feeds this source last finished
	// (RFC 3339), or null before the first; NextIngestInS is the whole
	// seconds until the next pass is due, 0 when unknown. Together they let
	// the kiosk distinguish "nothing was pushed" from "nothing was ingested".
	LastIngestAt  *time.Time `json:"last_ingest_at"`
	NextIngestInS int        `json:"next_ingest_in_s"`
}

// handleMatrixLines serves GET /api/matrix/lines?since=<seq>&max=<n>
func (s *Server) handleMatrixLines(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !config.RoleAtLeast(r.Header.Get("X-Hive-Role"), config.RoleRead) {
		jsonError(w, "read access required", http.StatusForbidden)
		return
	}

	if r.URL.Query().Get("format") == "regions" {
		s.handleCheckpointRegions(w, r)
		return
	}

	src, cfg := s.matrixActiveSource()
	if src == nil || cfg == nil || !cfg.Active() {
		jsonError(w, "matrix mode disabled", http.StatusNotFound)
		return
	}

	var since uint64
	if sinceStr := r.URL.Query().Get("since"); sinceStr != "" {
		if val, err := strconv.ParseUint(sinceStr, 10, 64); err == nil {
			since = val
		}
	}

	limit := matrixDefaultSinceMax // 200
	if r.URL.Query().Has("max") {
		n, err := strconv.Atoi(r.URL.Query().Get("max"))
		if err != nil || n < matrixMinSinceMax {
			limit = matrixMinSinceMax
		} else if n > matrixMaxSinceMax {
			limit = matrixMaxSinceMax
		} else {
			limit = n
		}
	} else if since == 0 {
		limit = matrixBacklogCap // 2000
	}

	// Filter inside the scan so max counts only lines this caller may see.
	// Whole blocks are paged: a page never splits a block, so a small max
	// can return one whole block.
	lines, cursor, latest, epoch := src.SinceFiltered(since, limit, cfg)
	rest, _, _ := src.SinceMatching(cursor, 1, func(l matrixLine) bool {
		return cfg.RepoAllowed(l.Repo) && !(l.Stage == "in-progress" && !cfg.Workspaces) &&
			!matrixPathDenied(l.Path, cfg.ExcludePaths)
	})
	more := len(rest) > 0

	w.Header().Set("Content-Type", "application/json")
	resp := matrixLinesResponse{
		Seq:        cursor,
		Latest:     latest,
		Epoch:      epoch,
		Source:     "pushed-lines",
		Workspaces: cfg.Workspaces,
		Lines:      lines,
		More:       more,
	}
	if last, nextS := src.ingestStatus(src.now()); !last.IsZero() {
		resp.LastIngestAt = &last
		resp.NextIngestInS = nextS
	}
	_ = json.NewEncoder(w).Encode(resp)
}
