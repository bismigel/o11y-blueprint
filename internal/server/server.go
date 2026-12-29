package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/bismigel/o11y-blueprint/internal/dispatch"
	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/policy"
	"github.com/bismigel/o11y-blueprint/internal/probes"
	"github.com/bismigel/o11y-blueprint/internal/store"
	"github.com/bismigel/o11y-blueprint/ui"
)

type Server struct {
	Store        store.GraphStore
	Policy       *policy.Policy
	RepoPath     string
	AgentCommand string
	PRCreator    func(ctx context.Context, wtDir, branch, gapKey, title string) (string, error)

	mu          sync.Mutex
	subscribers map[chan model.ProbeEvent]struct{}
}

func New(st store.GraphStore, pol *policy.Policy, repoPath, agentCmd string) *Server {
	return &Server{
		Store:        st,
		Policy:       pol,
		RepoPath:     repoPath,
		AgentCommand: agentCmd,
		subscribers:  make(map[chan model.ProbeEvent]struct{}),
	}
}

func (s *Server) Broadcast(ev model.ProbeEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for ch := range s.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/blueprint", s.handleBlueprint)
	mux.HandleFunc("GET /api/snapshots", s.handleSnapshots)
	mux.HandleFunc("GET /api/work-items", s.handleListWorkItems)
	mux.HandleFunc("PATCH /api/work-items/", s.handlePatchWorkItem)
	mux.HandleFunc("PATCH /api/nodes/", s.handlePatchNodePin)
	mux.HandleFunc("POST /api/verify", s.handleVerify)
	mux.HandleFunc("POST /api/dispatch", s.handleDispatch)
	mux.HandleFunc("GET /api/events", s.handleEvents)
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

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "ok",
		"mode":          string(s.Policy.Mode),
		"locked_by_env": s.Policy.LockedByEnv,
	})
}

func (s *Server) handleBlueprint(w http.ResponseWriter, r *http.Request) {
	bp, err := s.Store.LatestBlueprint(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	snaps, _ := s.Store.Snapshots(r.Context(), 30)
	if bp != nil {
		bp.Mode = string(s.Policy.Mode)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"blueprint":     bp,
		"snapshots":     snaps,
		"mode":          string(s.Policy.Mode),
		"locked_by_env": s.Policy.LockedByEnv,
		"server":        true,
	})
}

func (s *Server) handleSnapshots(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if q := r.URL.Query().Get("limit"); q != "" {
		if v, err := strconv.Atoi(q); err == nil && v > 0 {
			limit = v
		}
	}
	snaps, err := s.Store.Snapshots(r.Context(), limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": snaps})
}

func (s *Server) handleListWorkItems(w http.ResponseWriter, r *http.Request) {
	phase, _ := strconv.Atoi(r.URL.Query().Get("phase"))
	filter := store.WorkItemFilter{
		Status:   r.URL.Query().Get("status"),
		Phase:    phase,
		SPOFOnly: r.URL.Query().Get("spof") == "true",
	}
	items, err := s.Store.ListWorkItems(r.Context(), filter)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"work_items": items})
}

func (s *Server) handlePatchWorkItem(w http.ResponseWriter, r *http.Request) {
	rawKey := strings.TrimPrefix(r.URL.Path, "/api/work-items/")
	gapKey, err := url.PathUnescape(rawKey)
	if err != nil || gapKey == "" {
		writeErr(w, http.StatusBadRequest, "missing gap_key")
		return
	}
	var patch store.WorkItemPatch
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	wi, err := s.Store.UpdateWorkItem(r.Context(), gapKey, patch)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusNotFound, "work item not found")
		return
	}
	if errors.Is(err, store.ErrInvalidTransition) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"work_item": wi})
}

func (s *Server) handlePatchNodePin(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/nodes/")
	if !strings.HasSuffix(rest, "/pin") {
		http.NotFound(w, r)
		return
	}
	nodeID, err := url.PathUnescape(strings.TrimSuffix(rest, "/pin"))
	if err != nil || nodeID == "" {
		writeErr(w, http.StatusBadRequest, "missing node id")
		return
	}
	var body struct {
		Pos model.Position `json:"pos"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := s.Store.SavePin(r.Context(), nodeID, body.Pos); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "node_id": nodeID, "pos": body.Pos})
}

func (s *Server) handleVerify(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GapKey string `json:"gap_key"`
		Target string `json:"target"`
		Method string `json:"method"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	receipt, err := probes.VerifyLive(r.Context(), s.Policy, body.GapKey, body.Target, body.Method)
	if errors.Is(err, policy.ErrDisabledByPolicy) || errors.Is(err, policy.ErrNotAllowlisted) {
		writeErr(w, http.StatusForbidden, "Disabled by policy: "+err.Error())
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var wi *model.WorkItem
	if body.GapKey != "" {
		wi, _ = s.Store.RecordVerification(r.Context(), body.GapKey, receipt)
	}
	s.Broadcast(model.ProbeEvent{
		Type:      "verify_done",
		Worker:    "runtime",
		GapKey:    body.GapKey,
		Message:   fmt.Sprintf("Verify %s (%s): %s — %s", body.GapKey, receipt.Method, receipt.Status, receipt.EvidenceOutput),
		Timestamp: receipt.CheckedAt,
	})
	writeJSON(w, http.StatusOK, map[string]any{"receipt": receipt, "work_item": wi})
}

func (s *Server) handleDispatch(w http.ResponseWriter, r *http.Request) {
	if err := s.Policy.CheckDispatch(); err != nil {
		writeErr(w, http.StatusForbidden, "Disabled by policy: "+err.Error())
		return
	}
	var body struct {
		GapKey string `json:"gap_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	res, err := dispatch.Run(r.Context(), dispatch.Options{
		RepoPath:     s.RepoPath,
		GapKey:       body.GapKey,
		AgentCommand: s.AgentCommand,
		Policy:       s.Policy,
		Store:        s.Store,
		Emit:         s.Broadcast,
		PRCreator:    s.PRCreator,
	})
	if errors.Is(err, policy.ErrDisabledByPolicy) {
		writeErr(w, http.StatusForbidden, "Disabled by policy: "+err.Error())
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := make(chan model.ProbeEvent, 64)
	s.mu.Lock()
	s.subscribers[ch] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.subscribers, ch)
		s.mu.Unlock()
		close(ch)
	}()

	_, _ = fmt.Fprintf(w, "event: ready\ndata: {\"mode\":%q}\n\n", string(s.Policy.Mode))
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case ev := <-ch:
			b, _ := json.Marshal(ev)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, string(b))
			flusher.Flush()
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}
