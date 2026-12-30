package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bismigel/o11y-blueprint/internal/chat"
	"github.com/bismigel/o11y-blueprint/internal/generate"
	"github.com/bismigel/o11y-blueprint/internal/graph"
	"github.com/bismigel/o11y-blueprint/internal/integrations"
	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/probes"
	"github.com/bismigel/o11y-blueprint/internal/remediate"
	"github.com/bismigel/o11y-blueprint/internal/scorer"
	"github.com/bismigel/o11y-blueprint/internal/store"
	"github.com/bismigel/o11y-blueprint/internal/verify"
	"github.com/bismigel/o11y-blueprint/ui"
)

type Server struct {
	Store        *store.Store
	RepoPath     string
	ReadOnly     bool
	PiRunner     func(ctx context.Context, wtDir string, gap model.Gap) (string, error)
	PRCreator    func(ctx context.Context, wtDir, branch string, gap model.Gap) (string, error)
	ChatPiRunner func(ctx context.Context, dir, prompt string) (string, error)
	RuntimeExec  func(ctx context.Context, bin string, args ...string) ([]byte, error)
	telemetryMu  sync.Mutex
	telemetryKey string
	telemetryAt  time.Time
	telemetryVal *verify.TelemetrySnapshot
}

func New(st *store.Store, repoPath string) *Server {
	ro := os.Getenv("O11Y_BLUEPRINT_READONLY")
	return &Server{
		Store:    st,
		RepoPath: repoPath,
		ReadOnly: ro == "1" || strings.EqualFold(ro, "true"),
	}
}

// guardWrite blocks mutating endpoints when the server runs in read-only mode.
func (s *Server) guardWrite(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.ReadOnly {
			writeErr(w, http.StatusForbidden, "server is running in read-only mode")
			return
		}
		next(w, r)
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/blueprint", s.handleBlueprint)
	mux.HandleFunc("GET /api/gaps", s.handleGaps)
	mux.HandleFunc("GET /api/gaps/diff", s.handleGapDiff)
	mux.HandleFunc("GET /api/export/markdown", s.handleExportMarkdown)
	mux.HandleFunc("GET /api/generate", s.handleGenerate)
	mux.HandleFunc("POST /api/fix", s.guardWrite(s.handleFix))
	mux.HandleFunc("POST /api/fix/stream", s.guardWrite(s.handleFixStream))
	mux.HandleFunc("POST /api/gaps/open-pr", s.guardWrite(s.handleOpenPR))
	mux.HandleFunc("POST /api/gaps/open-pr/stream", s.guardWrite(s.handleOpenPRStream))
	mux.HandleFunc("POST /api/gaps/discard-branch", s.guardWrite(s.handleDiscardBranch))
	mux.HandleFunc("POST /api/verify", s.guardWrite(s.handleVerify))
	mux.HandleFunc("GET /api/runtime/config", s.handleGetRuntimeConfig)
	mux.HandleFunc("POST /api/runtime/config", s.guardWrite(s.handleSaveRuntimeConfig))
	mux.HandleFunc("POST /api/runtime/sync", s.guardWrite(s.handleSyncRuntime))
	mux.HandleFunc("GET /api/telemetry/live", s.handleLiveTelemetry)
	mux.HandleFunc("GET /api/projects", s.handleListProjects)
	mux.HandleFunc("POST /api/projects", s.guardWrite(s.handleCreateProject))
	mux.HandleFunc("POST /api/projects/wizard", s.guardWrite(s.handleProjectWizard))
	mux.HandleFunc("POST /api/projects/switch", s.guardWrite(s.handleSwitchProject))
	mux.HandleFunc("DELETE /api/projects", s.guardWrite(s.handleDeleteProject))
	mux.HandleFunc("GET /api/integrations/status", s.handleIntegrationsStatus)
	mux.HandleFunc("POST /api/integrations/test-runtime", s.handleTestRuntimeIntegration)
	mux.HandleFunc("POST /api/projects/sources", s.guardWrite(s.handleAddSource))
	mux.HandleFunc("DELETE /api/projects/sources", s.guardWrite(s.handleRemoveSource))
	mux.HandleFunc("POST /api/projects/notes", s.guardWrite(s.handleUpdateNotes))
	mux.HandleFunc("POST /api/projects/probe", s.guardWrite(s.handleProbeProject))
	mux.HandleFunc("GET /api/chat", s.handleListChat)
	mux.HandleFunc("DELETE /api/chat", s.guardWrite(s.handleClearChat))
	mux.HandleFunc("POST /api/chat", s.guardWrite(s.handleSendChat))
	mux.HandleFunc("POST /api/chat/stream", s.guardWrite(s.handleSendChatStream))
	mux.HandleFunc("GET /api/models", s.handleListModels)
	mux.HandleFunc("POST /api/models", s.guardWrite(s.handleSetModel))
	return mux
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/index.html" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(ui.IndexHTML))
}

func (s *Server) handleBlueprint(w http.ResponseWriter, r *http.Request) {
	bp, err := s.Store.LoadBlueprint(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	bp.Score = scorer.Calculate(bp)
	graph.Analyze(bp)
	snaps, _ := s.Store.Snapshots(r.Context(), 30)
	proj, _ := s.Store.ActiveProject(r.Context())
	projects, _ := s.Store.ListProjects(r.Context())
	var msgs []model.ChatMessage
	if proj != nil {
		msgs, _ = s.Store.ListChatMessages(r.Context(), proj.ID, 50)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"blueprint": bp,
		"snapshots": snaps,
		"readonly":  s.ReadOnly,
		"project":   proj,
		"projects":  projects,
		"messages":  msgs,
	})
}

func (s *Server) handleGaps(w http.ResponseWriter, r *http.Request) {
	layer := r.URL.Query().Get("layer")
	status := r.URL.Query().Get("status")
	gaps, err := s.Store.ListGaps(r.Context(), layer, status)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"gaps": gaps})
}

// meltPillar maps a gap rule to its MELT pillar (Metrics, Events, Logs, Traces).
func meltPillar(ruleID string) string {
	switch ruleID {
	case "red_metrics", "infra_metrics", "latency_metrics", "reachability_metrics", "error_metrics":
		return "M"
	case "log_correlation":
		return "L"
	case "trace_propagation", "otel_wiring":
		return "T"
	default:
		return "E"
	}
}

func pillarLabel(p string) string {
	switch p {
	case "M":
		return "Metrics"
	case "E":
		return "Events / Probes"
	case "L":
		return "Logs"
	case "T":
		return "Traces / OTel"
	default:
		return p
	}
}

// handleExportMarkdown renders a plain-English Observability Overview as Markdown.
func (s *Server) handleExportMarkdown(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	bp, err := s.Store.LoadBlueprint(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	bp.Score = scorer.Calculate(bp)
	proj, _ := s.Store.ActiveProject(ctx)

	type pillarCount struct {
		total, verified, configured int
	}
	pillars := map[string]*pillarCount{"M": {}, "E": {}, "L": {}, "T": {}}
	for _, g := range bp.Gaps {
		p := pillars[meltPillar(g.RuleID)]
		p.total++
		if g.Status == "resolved" {
			p.verified++
		} else if g.Status == "implemented" {
			p.configured++
		}
	}

	prioRank := map[string]int{"P0": 0, "P1": 1, "P2": 2}
	open := make([]model.Gap, 0, len(bp.Gaps))
	for _, g := range bp.Gaps {
		if g.Status != "resolved" {
			open = append(open, g)
		}
	}
	sort.SliceStable(open, func(i, j int) bool {
		a, b := prioRank[open[i].Priority], prioRank[open[j].Priority]
		if a != b {
			return a < b
		}
		if open[i].QuickWin != open[j].QuickWin {
			return open[i].QuickWin
		}
		return open[i].Title < open[j].Title
	})
	if len(open) > 10 {
		open = open[:10]
	}

	var b strings.Builder
	name := bp.Project
	if proj != nil && proj.Name != "" {
		name = proj.Name
	}
	fmt.Fprintf(&b, "# Observability Overview — %s\n\n", name)
	sc := bp.Score
	fmt.Fprintf(&b, "## Validated Score\n\n")
	fmt.Fprintf(&b, "- Overall: **%d%%** (proven live by runtime verification)\n", sc.Overall)
	fmt.Fprintf(&b, "- App layer: %d%% · Infra layer: %d%% · Network layer: %d%%\n", sc.App, sc.Infra, sc.Network)
	fmt.Fprintf(&b, "- Checks: %d resolved live, %d configured awaiting proof, %d open gaps (%d need a human)\n\n",
		sc.ResolvedChecks, sc.ImplementedChecks, sc.OpenGaps, sc.NeedsHumanGaps)

	b.WriteString("## MELT Coverage\n\n")
	b.WriteString("| Pillar | Question | Verified live | Configured | Total |\n")
	b.WriteString("| --- | --- | --- | --- | --- |\n")
	questions := map[string]string{
		"M": "Can we measure speed, traffic & error rates?",
		"E": "Do we catch crashes, bad deploys & cert expiry?",
		"L": "Can we search structured logs when things break?",
		"T": "Can we follow a user request end-to-end?",
	}
	for _, k := range []string{"M", "E", "L", "T"} {
		p := pillars[k]
		fmt.Fprintf(&b, "| %s · %s | %s | %d | %d | %d |\n", k, pillarLabel(k), questions[k], p.verified, p.configured, p.total)
	}
	b.WriteString("\n")

	b.WriteString("## Key User Journeys\n\n")
	if len(bp.Journeys) == 0 {
		b.WriteString("No user journeys mapped yet.\n\n")
	} else {
		for _, j := range bp.Journeys {
			fmt.Fprintf(&b, "- **%s**: %s\n", j.Name, strings.Join(j.Steps, " → "))
		}
		b.WriteString("\n")
	}

	b.WriteString("## Top Open Gaps\n\n")
	if len(open) == 0 {
		b.WriteString("No open gaps — all checks resolved.\n")
	} else {
		for i, g := range open {
			prio := g.Priority
			if prio == "" {
				prio = "P2"
			}
			fmt.Fprintf(&b, "%d. **[%s/%s]** %s (on `%s`, status: %s)\n", i+1, prio, g.Layer, g.Title, g.TargetID, g.Status)
		}
	}

	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(b.String()))
}

func (s *Server) handleGenerate(w http.ResponseWriter, r *http.Request) {
	target := strings.TrimSpace(r.URL.Query().Get("target"))
	if target == "" {
		target = "prom"
	}
	bp, err := s.Store.LoadBlueprint(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	bp.Score = scorer.Calculate(bp)
	art, err := generate.Generate(bp, target)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, art)
}

func (s *Server) activeRepoPath(ctx context.Context) string {
	if proj, err := s.Store.ActiveProject(ctx); err == nil && proj != nil {
		for _, src := range proj.Sources {
			if src.Role == "app" && src.Path != "" {
				return src.Path
			}
		}
	}
	if rp, _ := s.Store.GetMeta(ctx, "repo_path"); rp != "" {
		return rp
	}
	return s.RepoPath
}

func (s *Server) handleFix(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GapID    string `json:"gap_id"`
		Model    string `json:"model"`
		RepoPath string `json:"repo_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.GapID == "" {
		writeErr(w, http.StatusBadRequest, "gap_id is required")
		return
	}
	if body.Model == "" {
		body.Model, _ = s.Store.GetMeta(r.Context(), "pi_model")
	}
	log.Printf("[fix] start gap=%s model=%s repo=%s", body.GapID, body.Model, s.RepoPath)
	runOpts := remediate.Options{
		GapID:     body.GapID,
		Model:     body.Model,
		Store:     s.Store,
		PiRunner:  s.PiRunner,
		PRCreator: s.PRCreator,
	}
	if rp := strings.TrimSpace(body.RepoPath); rp != "" {
		runOpts.RepoPath = rp
		runOpts.ForceRepo = true
	} else {
		runOpts.RepoPath = s.activeRepoPath(r.Context())
	}
	res, err := remediate.Run(r.Context(), runOpts)
	if errors.Is(err, store.ErrNotFound) {
		log.Printf("[fix] not found gap=%s", body.GapID)
		writeErr(w, http.StatusNotFound, "gap not found")
		return
	}
	if err != nil {
		log.Printf("[fix] error gap=%s err=%v", body.GapID, err)
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Printf("[fix] done gap=%s status=%s pr=%s", body.GapID, res.Status, res.PRURL)
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

func (s *Server) handleOpenPR(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GapID string `json:"gap_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.GapID == "" {
		writeErr(w, http.StatusBadRequest, "gap_id is required")
		return
	}
	ctx := r.Context()
	gap, err := s.Store.GetGap(ctx, body.GapID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "gap not found: "+body.GapID)
		return
	}
	var repoDirs []string
	if proj, err := s.Store.ActiveProject(ctx); err == nil && proj != nil {
		for _, src := range proj.Sources {
			if src.Role == "app" || src.Role == "gitops" || src.Role == "infra" {
				repoDirs = append(repoDirs, src.Path)
			}
		}
	}
	if active := s.activeRepoPath(ctx); active != "" {
		repoDirs = append(repoDirs, active)
	}
	log.Printf("[open-pr] starting gap=%s pr_url=%s", gap.ID, gap.PRURL)
	prURL, out, err := remediate.PushAndOpenPR(ctx, repoDirs, *gap)
	if err != nil {
		log.Printf("[open-pr] error gap=%s err=%v", gap.ID, err)
		msg := err.Error()
		if out != "" {
			if len(out) > 600 {
				out = out[len(out)-600:]
			}
			msg = msg + "\n" + out
		}
		writeErr(w, http.StatusInternalServerError, msg)
		return
	}
	updated, err := s.Store.SetAgentInProgress(ctx, gap.ID, prURL)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Printf("[open-pr] done gap=%s pr=%s", gap.ID, prURL)
	writeJSON(w, http.StatusOK, map[string]any{
		"pr_url": prURL,
		"output": out,
		"gap":    updated,
	})
}

func (s *Server) collectProjectRepoDirs(ctx context.Context) []string {
	var repoDirs []string
	if proj, err := s.Store.ActiveProject(ctx); err == nil && proj != nil {
		for _, src := range proj.Sources {
			if src.Role == "app" || src.Role == "gitops" || src.Role == "infra" {
				repoDirs = append(repoDirs, src.Path)
			}
		}
	}
	if active := s.activeRepoPath(ctx); active != "" {
		repoDirs = append(repoDirs, active)
	}
	return repoDirs
}

func (s *Server) handleOpenPRStream(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GapID string `json:"gap_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.GapID == "" {
		writeErr(w, http.StatusBadRequest, "gap_id is required")
		return
	}
	ctx := r.Context()
	gap, err := s.Store.GetGap(ctx, body.GapID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "gap not found: "+body.GapID)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	var mu sync.Mutex
	sendEvent := func(ev string, payload any) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, string(b))
		flusher.Flush()
	}

	repoDirs := s.collectProjectRepoDirs(ctx)
	prURL, _, err := remediate.PushAndOpenPRStream(ctx, repoDirs, *gap, func(line string) {
		sendEvent("log", map[string]string{"line": line})
	})
	if err != nil {
		sendEvent("error", map[string]string{"error": err.Error()})
		return
	}
	updated, err := s.Store.SetAgentInProgress(ctx, gap.ID, prURL)
	if err != nil {
		sendEvent("error", map[string]string{"error": err.Error()})
		return
	}
	sendEvent("done", map[string]any{"pr_url": prURL, "gap": updated})
}

func (s *Server) handleDiscardBranch(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GapID string `json:"gap_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.GapID == "" {
		writeErr(w, http.StatusBadRequest, "gap_id is required")
		return
	}
	ctx := r.Context()
	gap, err := s.Store.GetGap(ctx, body.GapID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "gap not found: "+body.GapID)
		return
	}
	branch, err := remediate.DiscardBranch(ctx, s.collectProjectRepoDirs(ctx), *gap)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	updated, err := s.Store.ResetGapToOpen(ctx, gap.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Printf("[discard-branch] gap=%s branch=%s", gap.ID, branch)
	writeJSON(w, http.StatusOK, map[string]any{"branch": branch, "gap": updated})
}

func (s *Server) handleGapDiff(w http.ResponseWriter, r *http.Request) {
	gapID := strings.TrimSpace(r.URL.Query().Get("gap_id"))
	if gapID == "" {
		writeErr(w, http.StatusBadRequest, "gap_id is required")
		return
	}
	ctx := r.Context()
	gap, err := s.Store.GetGap(ctx, gapID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "gap not found: "+gapID)
		return
	}
	var repoDirs []string
	if proj, err := s.Store.ActiveProject(ctx); err == nil && proj != nil {
		for _, src := range proj.Sources {
			if src.Role == "app" || src.Role == "gitops" || src.Role == "infra" {
				repoDirs = append(repoDirs, src.Path)
			}
		}
	}
	if active := s.activeRepoPath(ctx); active != "" {
		repoDirs = append(repoDirs, active)
	}
	diff, err := remediate.GetGapDiff(ctx, repoDirs, *gap)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, diff)
}

func (s *Server) handleFixStream(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GapID    string `json:"gap_id"`
		Model    string `json:"model"`
		RepoPath string `json:"repo_path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.GapID == "" {
		writeErr(w, http.StatusBadRequest, "gap_id is required")
		return
	}
	if body.Model == "" {
		body.Model, _ = s.Store.GetMeta(r.Context(), "pi_model")
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	var mu sync.Mutex
	sendEvent := func(event string, payload any) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, string(b))
		flusher.Flush()
	}

	log.Printf("[fix-stream] start gap=%s model=%q", body.GapID, body.Model)
	sendEvent("log", map[string]string{"line": "Starting agent fix for " + body.GapID + "..."})
	runOpts := remediate.Options{
		GapID:     body.GapID,
		Model:     body.Model,
		Store:     s.Store,
		PiRunner:  s.PiRunner,
		PRCreator: s.PRCreator,
		OnLog: func(line string) {
			sendEvent("log", map[string]string{"line": line})
		},
	}
	if rp := strings.TrimSpace(body.RepoPath); rp != "" {
		runOpts.RepoPath = rp
		runOpts.ForceRepo = true
	} else {
		runOpts.RepoPath = s.activeRepoPath(r.Context())
	}
	res, err := remediate.Run(r.Context(), runOpts)
	if err != nil {
		log.Printf("[fix-stream] error gap=%s err=%v", body.GapID, err)
		sendEvent("error", map[string]string{"error": err.Error()})
		return
	}
	log.Printf("[fix-stream] done gap=%s status=%s pr=%s", body.GapID, res.Status, res.PRURL)
	sendEvent("done", map[string]any{"result": res})
}

func (s *Server) handleVerify(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GapID       string   `json:"gap_id"`
		All         bool     `json:"all"`
		K8sDump     string   `json:"k8s_dump"`
		PromTargets []string `json:"prom_targets"`
		PromURL     string   `json:"prom_url"`
		LogsURL     string   `json:"logs_url"`
		TracesURL   string   `json:"traces_url"`
		LiveTarget  string   `json:"target"`
		Method      string   `json:"method"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.K8sDump == "" {
		body.K8sDump, _ = s.Store.GetMeta(r.Context(), "k8s_dump")
	}
	if len(body.PromTargets) == 0 {
		if raw, _ := s.Store.GetMeta(r.Context(), "prom_targets"); raw != "" {
			_ = json.Unmarshal([]byte(raw), &body.PromTargets)
		}
	}
	if body.PromURL == "" {
		body.PromURL, _ = s.Store.GetMeta(r.Context(), "prom_url")
	}
	if body.LogsURL == "" {
		body.LogsURL, _ = s.Store.GetMeta(r.Context(), "logs_url")
	}
	if body.TracesURL == "" {
		body.TracesURL, _ = s.Store.GetMeta(r.Context(), "traces_url")
	}
	res, err := verify.Run(r.Context(), verify.Options{
		Store:       s.Store,
		GapID:       body.GapID,
		All:         body.All || body.GapID == "",
		K8sDump:     body.K8sDump,
		PromTargets: body.PromTargets,
		PromURL:     body.PromURL,
		LogsURL:     body.LogsURL,
		TracesURL:   body.TracesURL,
		LiveTarget:  body.LiveTarget,
		Method:      body.Method,
	})
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "gap not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	bp, _ := s.Store.LoadBlueprint(r.Context())
	score := scorer.Calculate(bp)
	_ = s.Store.SaveSnapshot(r.Context(), score)
	writeJSON(w, http.StatusOK, map[string]any{"result": res, "score": score})
}

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	active, _ := s.Store.ActiveProject(r.Context())
	list, err := s.Store.ListProjects(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": list, "active_project": active})
}

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		ContextNotes string `json:"context_notes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || (body.ID == "" && body.Name == "") {
		writeErr(w, http.StatusBadRequest, "name is required")
		return
	}
	id := body.ID
	if id == "" {
		id = probes.Slug(body.Name)
	}
	p, err := s.Store.EnsureProject(r.Context(), id, body.Name, body.ContextNotes)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.Store.SwitchProject(r.Context(), p.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"project": p})
}

func (s *Server) handleIntegrationsStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st := integrations.Detect(ctx, s.activeRepoPath(ctx))
	targetStack, _ := s.Store.GetMeta(ctx, "target_stack")
	enabledMCPsRaw, _ := s.Store.GetMeta(ctx, "enabled_mcps")
	var enabledMCPs []string
	if enabledMCPsRaw != "" {
		_ = json.Unmarshal([]byte(enabledMCPsRaw), &enabledMCPs)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       st,
		"target_stack": targetStack,
		"enabled_mcps": enabledMCPs,
	})
}

func (s *Server) handleTestRuntimeIntegration(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Kind      string `json:"kind"` // k8s | prom | logs | traces
		URL       string `json:"url"`
		Namespace string `json:"namespace"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	tctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	if body.Kind == "k8s" {
		args := []string{"get", "ns"}
		if strings.TrimSpace(body.Namespace) != "" {
			args = append(args, strings.TrimSpace(body.Namespace))
		}
		args = append(args, "-o", "name")
		out, err := exec.CommandContext(tctx, "kubectl", args...).CombinedOutput()
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "detail": strings.TrimSpace(string(out))})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "detail": "kubectl read-only access confirmed"})
		return
	}

	u := strings.TrimSpace(body.URL)
	if u == "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "detail": "URL is empty"})
		return
	}
	if strings.HasPrefix(u, "k8s://") {
		trimmed := strings.TrimPrefix(u, "k8s://")
		parts := strings.SplitN(trimmed, "/", 2)
		if len(parts) != 2 {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "detail": "Expected k8s://<namespace>/<service>:<port>"})
			return
		}
		proxyPath := fmt.Sprintf("/api/v1/namespaces/%s/services/%s/proxy/", parts[0], parts[1])
		out, err := exec.CommandContext(tctx, "kubectl", "get", "--raw", proxyPath).CombinedOutput()
		if err != nil && !strings.Contains(string(out), "404") {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "detail": strings.TrimSpace(string(out))})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "detail": "Kubernetes service proxy reachable (" + trimmed + ")"})
		return
	}

	req, err := http.NewRequestWithContext(tctx, http.MethodGet, u, nil)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "detail": err.Error()})
		return
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "detail": err.Error()})
		return
	}
	defer resp.Body.Close()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     resp.StatusCode < 500,
		"detail": fmt.Sprintf("HTTP %d from %s", resp.StatusCode, u),
	})
}

func (s *Server) handleProjectWizard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var body struct {
		Name        string `json:"name"`
		TargetStack string `json:"target_stack"`
		Sources     []struct {
			Role string `json:"role"`
			Path string `json:"path"`
		} `json:"sources"`
		ContextNotes string   `json:"context_notes"`
		EnabledMCPs  []string `json:"enabled_mcps"`
		K8sNamespace string   `json:"k8s_namespace"`
		PromURL      string   `json:"prom_url"`
		LogsURL      string   `json:"logs_url"`
		TracesURL    string   `json:"traces_url"`
		AlertsURL    string   `json:"alerts_url"`
		GrafanaURL   string   `json:"grafana_url"`
		DatadogSite  string   `json:"datadog_site"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || strings.TrimSpace(body.Name) == "" {
		writeErr(w, http.StatusBadRequest, "project name is required")
		return
	}
	id := probes.Slug(body.Name)
	p, err := s.Store.EnsureProject(ctx, id, strings.TrimSpace(body.Name), body.ContextNotes)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.Store.SwitchProject(ctx, p.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	_ = s.Store.UpdateProjectNotes(ctx, p.ID, body.ContextNotes)
	if body.TargetStack != "" {
		_ = s.Store.SetMeta(ctx, "target_stack", body.TargetStack)
	}
	if len(body.EnabledMCPs) > 0 {
		if b, err := json.Marshal(body.EnabledMCPs); err == nil {
			_ = s.Store.SetMeta(ctx, "enabled_mcps", string(b))
		}
	}
	if body.K8sNamespace != "" {
		_ = s.Store.SetMeta(ctx, "k8s_namespace", strings.TrimSpace(body.K8sNamespace))
	}
	if body.PromURL != "" {
		_ = s.Store.SetMeta(ctx, "prom_url", strings.TrimSpace(body.PromURL))
	}
	if body.LogsURL != "" {
		_ = s.Store.SetMeta(ctx, "logs_url", strings.TrimSpace(body.LogsURL))
	}
	if body.TracesURL != "" {
		_ = s.Store.SetMeta(ctx, "traces_url", strings.TrimSpace(body.TracesURL))
	}
	if body.AlertsURL != "" {
		_ = s.Store.SetMeta(ctx, "alerts_url", strings.TrimSpace(body.AlertsURL))
	}
	if body.GrafanaURL != "" {
		_ = s.Store.SetMeta(ctx, "grafana_url", strings.TrimSpace(body.GrafanaURL))
	}
	if body.DatadogSite != "" {
		_ = s.Store.SetMeta(ctx, "datadog_site", strings.TrimSpace(body.DatadogSite))
	}

	cloneRoot := filepath.Join(os.TempDir(), "o11y-blueprint-repos", p.ID)
	var attached int
	for _, src := range body.Sources {
		rawPath := strings.TrimSpace(src.Path)
		if rawPath == "" {
			continue
		}
		role := strings.TrimSpace(src.Role)
		if role == "" {
			role = "app"
		}
		resolvedPath := rawPath
		if integrations.IsGitURL(rawPath) {
			cloned, cerr := integrations.CloneRepo(ctx, rawPath, cloneRoot)
			if cerr != nil {
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("clone %s: %v", rawPath, cerr))
				return
			}
			resolvedPath = cloned
		}
		if _, err := s.Store.AddSource(ctx, p.ID, role, resolvedPath); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		attached++
	}

	var bp *model.Blueprint
	if attached > 0 {
		bp, err = chat.ProbeProject(ctx, s.Store, p.ID, false)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "probe failed: "+err.Error())
			return
		}
		_ = s.Store.SaveProjectState(ctx, p.ID)
	} else {
		bp, _ = s.Store.LoadBlueprint(ctx)
	}
	proj, _ := s.Store.ActiveProject(ctx)
	projs, _ := s.Store.ListProjects(ctx)
	writeJSON(w, http.StatusOK, map[string]any{
		"project":   proj,
		"projects":  projs,
		"blueprint": bp,
	})
}

func (s *Server) handleSwitchProject(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var body struct {
		ProjectID string `json:"project_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ProjectID == "" {
		writeErr(w, http.StatusBadRequest, "project_id is required")
		return
	}
	if err := s.Store.SwitchProject(ctx, body.ProjectID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "project not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	bp, _ := s.Store.LoadBlueprint(ctx)
	bp.Score = scorer.Calculate(bp)
	proj, _ := s.Store.GetProject(ctx, body.ProjectID)
	projects, _ := s.Store.ListProjects(ctx)
	msgs, _ := s.Store.ListChatMessages(ctx, body.ProjectID, 50)
	writeJSON(w, http.StatusOK, map[string]any{
		"project":   proj,
		"projects":  projects,
		"blueprint": bp,
		"messages":  msgs,
	})
}

func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var body struct {
		ProjectID string `json:"project_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ProjectID == "" {
		writeErr(w, http.StatusBadRequest, "project_id is required")
		return
	}
	if err := s.Store.DeleteProject(ctx, body.ProjectID); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	active, _ := s.Store.ActiveProject(ctx)
	projects, _ := s.Store.ListProjects(ctx)
	bp, _ := s.Store.LoadBlueprint(ctx)
	bp.Score = scorer.Calculate(bp)
	writeJSON(w, http.StatusOK, map[string]any{
		"project":   active,
		"projects":  projects,
		"blueprint": bp,
	})
}

func (s *Server) handleAddSource(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID string `json:"project_id"`
		Role      string `json:"role"`
		Path      string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.ProjectID == "" {
		if active, err := s.Store.ActiveProject(r.Context()); err == nil && active != nil {
			body.ProjectID = active.ID
		}
	}
	src, err := s.Store.AddSource(r.Context(), body.ProjectID, body.Role, body.Path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	proj, _ := s.Store.GetProject(r.Context(), body.ProjectID)
	writeJSON(w, http.StatusOK, map[string]any{"source": src, "project": proj})
}

func (s *Server) handleRemoveSource(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID string `json:"project_id"`
		ID        int64  `json:"id"`
		Path      string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.ProjectID == "" {
		if active, err := s.Store.ActiveProject(r.Context()); err == nil && active != nil {
			body.ProjectID = active.ID
		}
	}
	var err error
	if body.ID > 0 {
		err = s.Store.RemoveSourceByID(r.Context(), body.ProjectID, body.ID)
	} else {
		err = s.Store.RemoveSource(r.Context(), body.ProjectID, body.Path)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	proj, _ := s.Store.GetProject(r.Context(), body.ProjectID)
	writeJSON(w, http.StatusOK, map[string]any{"project": proj})
}

func (s *Server) handleUpdateNotes(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID string `json:"project_id"`
		Notes     string `json:"notes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.ProjectID == "" {
		if active, err := s.Store.ActiveProject(r.Context()); err == nil && active != nil {
			body.ProjectID = active.ID
		}
	}
	if err := s.Store.UpdateProjectNotes(r.Context(), body.ProjectID, body.Notes); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	proj, _ := s.Store.GetProject(r.Context(), body.ProjectID)
	writeJSON(w, http.StatusOK, map[string]any{"project": proj})
}

func (s *Server) handleProbeProject(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID string `json:"project_id"`
		DeepPi    bool   `json:"deep_pi"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	if body.ProjectID == "" {
		if active, err := s.Store.ActiveProject(r.Context()); err == nil && active != nil {
			body.ProjectID = active.ID
		}
	}
	bp, err := chat.ProbeProject(r.Context(), s.Store, body.ProjectID, body.DeepPi)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	_ = s.Store.SaveProjectState(r.Context(), body.ProjectID)
	writeJSON(w, http.StatusOK, map[string]any{"blueprint": bp})
}

func (s *Server) handleListChat(w http.ResponseWriter, r *http.Request) {
	pid := r.URL.Query().Get("project_id")
	if pid == "" {
		if active, err := s.Store.ActiveProject(r.Context()); err == nil && active != nil {
			pid = active.ID
		}
	}
	msgs, err := s.Store.ListChatMessages(r.Context(), pid, 50)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs})
}

func (s *Server) handleClearChat(w http.ResponseWriter, r *http.Request) {
	pid := r.URL.Query().Get("project_id")
	if pid == "" {
		if active, err := s.Store.ActiveProject(r.Context()); err == nil && active != nil {
			pid = active.ID
		}
	}
	if err := s.Store.ClearChatMessages(r.Context(), pid); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "messages": []model.ChatMessage{}})
}

func (s *Server) handleSendChat(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID string `json:"project_id"`
		Message   string `json:"message"`
		Model     string `json:"model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Message == "" {
		writeErr(w, http.StatusBadRequest, "message is required")
		return
	}
	if body.ProjectID == "" {
		if active, err := s.Store.ActiveProject(r.Context()); err == nil && active != nil {
			body.ProjectID = active.ID
		}
	}
	if body.Model == "" {
		body.Model, _ = s.Store.GetMeta(r.Context(), "pi_model")
	}
	res, err := chat.Send(r.Context(), chat.Options{
		Store:     s.Store,
		ProjectID: body.ProjectID,
		Message:   body.Message,
		Model:     body.Model,
		PiRunner:  s.ChatPiRunner,
		PRCreator: s.PRCreator,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSendChatStream(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID string `json:"project_id"`
		Message   string `json:"message"`
		Model     string `json:"model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Message == "" {
		writeErr(w, http.StatusBadRequest, "message is required")
		return
	}
	if body.ProjectID == "" {
		if active, err := s.Store.ActiveProject(r.Context()); err == nil && active != nil {
			body.ProjectID = active.ID
		}
	}
	if body.Model == "" {
		body.Model, _ = s.Store.GetMeta(r.Context(), "pi_model")
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	var mu sync.Mutex
	sendEvent := func(event string, payload any) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := json.Marshal(payload)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, string(b))
		flusher.Flush()
	}

	activeModel := body.Model
	if activeModel == "" {
		activeModel = chat.DefaultPiModel()
	}
	sendEvent("status", map[string]string{"message": "Running pi (" + activeModel + ") with o11y-chat..."})

	res, err := chat.Send(r.Context(), chat.Options{
		Store:     s.Store,
		ProjectID: body.ProjectID,
		Message:   body.Message,
		Model:     body.Model,
		PiRunner:  s.ChatPiRunner,
		PRCreator: s.PRCreator,
		OnLog: func(line string) {
			sendEvent("log", map[string]string{"line": line})
		},
	})
	if err != nil {
		sendEvent("error", map[string]string{"error": err.Error()})
		return
	}
	sendEvent("done", res)
}

func (s *Server) handleListModels(w http.ResponseWriter, r *http.Request) {
	models, defModel, err := chat.ListPiModels(r.Context(), "")
	selected, _ := s.Store.GetMeta(r.Context(), "pi_model")
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"models":         []chat.PiModel{},
			"default_model":  defModel,
			"selected_model": selected,
			"error":          err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"models":         models,
		"default_model":  defModel,
		"selected_model": selected,
	})
}

func (s *Server) handleSetModel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Model string `json:"model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := s.Store.SetMeta(r.Context(), "pi_model", body.Model); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"selected_model": body.Model})
}

func (s *Server) handleGetRuntimeConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ns, _ := s.Store.GetMeta(ctx, "k8s_namespace")
	promURL, _ := s.Store.GetMeta(ctx, "prom_url")
	logsURL, _ := s.Store.GetMeta(ctx, "logs_url")
	tracesURL, _ := s.Store.GetMeta(ctx, "traces_url")
	alertsURL, _ := s.Store.GetMeta(ctx, "alerts_url")
	grafanaURL, _ := s.Store.GetMeta(ctx, "grafana_url")
	grafanaDashRaw, _ := s.Store.GetMeta(ctx, "grafana_dashboards")
	datadogSite, _ := s.Store.GetMeta(ctx, "datadog_site")
	k8sCtx, _ := s.Store.GetMeta(ctx, "k8s_context")
	k8sDump, _ := s.Store.GetMeta(ctx, "k8s_dump")
	promTargets, _ := s.Store.GetMeta(ctx, "prom_targets")
	var grafanaDash map[string]string
	if grafanaDashRaw != "" {
		_ = json.Unmarshal([]byte(grafanaDashRaw), &grafanaDash)
	}
	if ns == "" {
		if bp, err := s.Store.LoadBlueprint(ctx); err == nil {
			for _, n := range bp.Nodes {
				if n.Layer == "infra" && n.Namespace != "" && n.Namespace != "observability" && n.Namespace != "monitoring" && n.Namespace != "kube-system" {
					ns = n.Namespace
					break
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"k8s_namespace":      ns,
		"prom_url":           promURL,
		"logs_url":           logsURL,
		"traces_url":         tracesURL,
		"alerts_url":         alertsURL,
		"grafana_url":        grafanaURL,
		"grafana_dashboards": grafanaDash,
		"datadog_site":       datadogSite,
		"k8s_context":        k8sCtx,
		"k8s_dump":           k8sDump,
		"prom_targets":       promTargets,
	})
}

func (s *Server) handleSaveRuntimeConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var body struct {
		Namespace         *string           `json:"k8s_namespace"`
		PromURL           *string           `json:"prom_url"`
		LogsURL           *string           `json:"logs_url"`
		TracesURL         *string           `json:"traces_url"`
		AlertsURL         *string           `json:"alerts_url"`
		GrafanaURL        *string           `json:"grafana_url"`
		GrafanaDashboards map[string]string `json:"grafana_dashboards"`
		DatadogSite       *string           `json:"datadog_site"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.Namespace != nil {
		_ = s.Store.SetMeta(ctx, "k8s_namespace", strings.TrimSpace(*body.Namespace))
	}
	if body.PromURL != nil {
		_ = s.Store.SetMeta(ctx, "prom_url", strings.TrimSpace(*body.PromURL))
	}
	if body.LogsURL != nil {
		_ = s.Store.SetMeta(ctx, "logs_url", strings.TrimSpace(*body.LogsURL))
	}
	if body.TracesURL != nil {
		_ = s.Store.SetMeta(ctx, "traces_url", strings.TrimSpace(*body.TracesURL))
	}
	if body.AlertsURL != nil {
		_ = s.Store.SetMeta(ctx, "alerts_url", strings.TrimSpace(*body.AlertsURL))
	}
	if body.GrafanaURL != nil {
		_ = s.Store.SetMeta(ctx, "grafana_url", strings.TrimSpace(*body.GrafanaURL))
	}
	if body.GrafanaDashboards != nil {
		if b, err := json.Marshal(body.GrafanaDashboards); err == nil {
			_ = s.Store.SetMeta(ctx, "grafana_dashboards", string(b))
		}
	}
	if body.DatadogSite != nil {
		_ = s.Store.SetMeta(ctx, "datadog_site", strings.TrimSpace(*body.DatadogSite))
	}
	if active, err := s.Store.ActiveProject(ctx); err == nil && active != nil {
		_ = s.Store.SaveProjectState(ctx, active.ID)
	}
	s.invalidateTelemetryCache()
	s.handleGetRuntimeConfig(w, r)
}

func (s *Server) invalidateTelemetryCache() {
	s.telemetryMu.Lock()
	s.telemetryVal = nil
	s.telemetryKey = ""
	s.telemetryMu.Unlock()
}

func (s *Server) handleLiveTelemetry(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	bp, err := s.Store.LoadBlueprint(ctx)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	forceRefresh := r.URL.Query().Get("refresh") == "1"
	cacheKey := bp.Project + "|" + bp.GeneratedAt
	if !forceRefresh {
		s.telemetryMu.Lock()
		if s.telemetryVal != nil && s.telemetryKey == cacheKey && time.Since(s.telemetryAt) < 15*time.Second {
			cached := s.telemetryVal
			s.telemetryMu.Unlock()
			writeJSON(w, http.StatusOK, cached)
			return
		}
		s.telemetryMu.Unlock()
	}

	promURL, _ := s.Store.GetMeta(ctx, "prom_url")
	alertsURL, _ := s.Store.GetMeta(ctx, "alerts_url")
	grafanaURL, _ := s.Store.GetMeta(ctx, "grafana_url")
	grafanaDashRaw, _ := s.Store.GetMeta(ctx, "grafana_dashboards")
	datadogSite, _ := s.Store.GetMeta(ctx, "datadog_site")
	ns, _ := s.Store.GetMeta(ctx, "k8s_namespace")
	var grafanaDash map[string]string
	if grafanaDashRaw != "" {
		_ = json.Unmarshal([]byte(grafanaDashRaw), &grafanaDash)
	}
	snap := verify.FetchLiveTelemetry(ctx, bp, verify.TelemetryOptions{
		PromURL:           promURL,
		AlertsURL:         alertsURL,
		GrafanaURL:        grafanaURL,
		GrafanaDashboards: grafanaDash,
		DatadogSite:       datadogSite,
		Namespace:         ns,
	})
	s.telemetryMu.Lock()
	s.telemetryKey = cacheKey
	s.telemetryAt = time.Now()
	s.telemetryVal = snap
	s.telemetryMu.Unlock()
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleSyncRuntime(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var body struct {
		ProjectID  string `json:"project_id"`
		Namespace  string `json:"k8s_namespace"`
		PromURL    string `json:"prom_url"`
		LogsURL    string `json:"logs_url"`
		TracesURL  string `json:"traces_url"`
		K8sContext string `json:"k8s_context"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.ProjectID == "" {
		if active, err := s.Store.ActiveProject(ctx); err == nil && active != nil {
			body.ProjectID = active.ID
		}
	}
	if body.Namespace == "" {
		body.Namespace, _ = s.Store.GetMeta(ctx, "k8s_namespace")
	}
	if body.Namespace == "" {
		if bp, err := s.Store.LoadBlueprint(ctx); err == nil {
			for _, n := range bp.Nodes {
				if n.Layer == "infra" && n.Namespace != "" && n.Namespace != "observability" && n.Namespace != "monitoring" && n.Namespace != "kube-system" {
					body.Namespace = n.Namespace
					break
				}
			}
		}
	}
	if body.PromURL == "" {
		body.PromURL, _ = s.Store.GetMeta(ctx, "prom_url")
	}
	if body.LogsURL == "" {
		body.LogsURL, _ = s.Store.GetMeta(ctx, "logs_url")
	}
	if body.TracesURL == "" {
		body.TracesURL, _ = s.Store.GetMeta(ctx, "traces_url")
	}
	if body.K8sContext == "" {
		body.K8sContext, _ = s.Store.GetMeta(ctx, "k8s_context")
	}
	if body.Namespace == "" && body.PromURL == "" && body.LogsURL == "" && body.TracesURL == "" {
		writeErr(w, http.StatusBadRequest, "provide k8s_namespace, prom_url, logs_url, or traces_url to sync live runtime state")
		return
	}

	_ = s.Store.SetMeta(ctx, "k8s_namespace", body.Namespace)
	_ = s.Store.SetMeta(ctx, "prom_url", body.PromURL)
	_ = s.Store.SetMeta(ctx, "logs_url", body.LogsURL)
	_ = s.Store.SetMeta(ctx, "traces_url", body.TracesURL)
	_ = s.Store.SetMeta(ctx, "k8s_context", body.K8sContext)

	log.Printf("[runtime] sync start ns=%q prom=%q logs=%q traces=%q", body.Namespace, body.PromURL, body.LogsURL, body.TracesURL)
	syncRes, err := verify.SyncRuntime(ctx, verify.SyncOptions{
		OutDir:     s.Store.Dir(),
		Namespace:  body.Namespace,
		K8sContext: body.K8sContext,
		PromURL:    body.PromURL,
		LogsURL:    body.LogsURL,
		TracesURL:  body.TracesURL,
		ExecRunner: s.RuntimeExec,
	})
	if err != nil {
		log.Printf("[runtime] sync error: %v", err)
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	if body.ProjectID != "" {
		if syncRes.K8sDumpPath != "" {
			_, _ = s.Store.AddSource(ctx, body.ProjectID, "k8s_dump", syncRes.K8sDumpPath)
			_ = s.Store.SetMeta(ctx, "k8s_dump", syncRes.K8sDumpPath)
		}
		if syncRes.PromTargetsPath != "" {
			_, _ = s.Store.AddSource(ctx, body.ProjectID, "prom_targets", syncRes.PromTargetsPath)
			b, _ := json.Marshal([]string{syncRes.PromTargetsPath})
			_ = s.Store.SetMeta(ctx, "prom_targets", string(b))
		}
		if _, err := chat.ProbeProject(ctx, s.Store, body.ProjectID, false); err != nil {
			log.Printf("[runtime] re-probe warning: %v", err)
		}
	}

	var promTargets []string
	if syncRes.PromTargetsPath != "" {
		promTargets = []string{syncRes.PromTargetsPath}
	} else if raw, _ := s.Store.GetMeta(ctx, "prom_targets"); raw != "" {
		_ = json.Unmarshal([]byte(raw), &promTargets)
	}
	k8sDump := syncRes.K8sDumpPath
	if k8sDump == "" {
		k8sDump, _ = s.Store.GetMeta(ctx, "k8s_dump")
	}

	verifyRes, err := verify.Run(ctx, verify.Options{
		Store:       s.Store,
		All:         true,
		K8sDump:     k8sDump,
		PromTargets: promTargets,
		PromURL:     body.PromURL,
		LogsURL:     body.LogsURL,
		TracesURL:   body.TracesURL,
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	bp, _ := s.Store.LoadBlueprint(ctx)
	score := scorer.Calculate(bp)
	bp.Score = score
	_ = s.Store.SaveSnapshot(ctx, score)
	if body.ProjectID != "" {
		_ = s.Store.SaveProjectState(ctx, body.ProjectID)
	}
	proj, _ := s.Store.ActiveProject(ctx)
	log.Printf("[runtime] sync done k8s_items=%d prom_targets=%d verified=%d resolved=%d score=%d%%",
		syncRes.K8sItemCount, syncRes.PromTargetCount, verifyRes.Checked, len(verifyRes.Resolved), score.Overall)
	writeJSON(w, http.StatusOK, map[string]any{
		"sync":      syncRes,
		"verify":    verifyRes,
		"blueprint": bp,
		"project":   proj,
		"score":     score,
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}
