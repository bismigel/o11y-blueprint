package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"

	"github.com/bismigel/o11y-blueprint/internal/chat"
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
	PiRunner     func(ctx context.Context, wtDir string, gap model.Gap) (string, error)
	PRCreator    func(ctx context.Context, wtDir, branch string, gap model.Gap) (string, error)
	ChatPiRunner func(ctx context.Context, dir, prompt string) (string, error)
	RuntimeExec  func(ctx context.Context, bin string, args ...string) ([]byte, error)
}

func New(st *store.Store, repoPath string) *Server {
	return &Server{Store: st, RepoPath: repoPath}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/blueprint", s.handleBlueprint)
	mux.HandleFunc("GET /api/gaps", s.handleGaps)
	mux.HandleFunc("POST /api/fix", s.handleFix)
	mux.HandleFunc("POST /api/fix/stream", s.handleFixStream)
	mux.HandleFunc("POST /api/verify", s.handleVerify)
	mux.HandleFunc("GET /api/runtime/config", s.handleGetRuntimeConfig)
	mux.HandleFunc("POST /api/runtime/sync", s.handleSyncRuntime)
	mux.HandleFunc("GET /api/projects", s.handleListProjects)
	mux.HandleFunc("POST /api/projects", s.handleCreateProject)
	mux.HandleFunc("POST /api/projects/switch", s.handleSwitchProject)
	mux.HandleFunc("DELETE /api/projects", s.handleDeleteProject)
	mux.HandleFunc("POST /api/projects/sources", s.handleAddSource)
	mux.HandleFunc("DELETE /api/projects/sources", s.handleRemoveSource)
	mux.HandleFunc("POST /api/projects/notes", s.handleUpdateNotes)
	mux.HandleFunc("POST /api/projects/probe", s.handleProbeProject)
	mux.HandleFunc("GET /api/chat", s.handleListChat)
	mux.HandleFunc("DELETE /api/chat", s.handleClearChat)
	mux.HandleFunc("POST /api/chat", s.handleSendChat)
	mux.HandleFunc("POST /api/chat/stream", s.handleSendChatStream)
	mux.HandleFunc("GET /api/models", s.handleListModels)
	mux.HandleFunc("POST /api/models", s.handleSetModel)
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

func (s *Server) handleFix(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GapID string `json:"gap_id"`
		Model string `json:"model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.GapID == "" {
		writeErr(w, http.StatusBadRequest, "gap_id is required")
		return
	}
	if body.Model == "" {
		body.Model, _ = s.Store.GetMeta(r.Context(), "pi_model")
	}
	log.Printf("[fix] start gap=%s model=%s repo=%s", body.GapID, body.Model, s.RepoPath)
	res, err := remediate.Run(r.Context(), remediate.Options{
		RepoPath:  s.RepoPath,
		GapID:     body.GapID,
		Model:     body.Model,
		Store:     s.Store,
		PiRunner:  s.PiRunner,
		PRCreator: s.PRCreator,
	})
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

func (s *Server) handleFixStream(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GapID string `json:"gap_id"`
		Model string `json:"model"`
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
	res, err := remediate.Run(r.Context(), remediate.Options{
		RepoPath:  s.RepoPath,
		GapID:     body.GapID,
		Model:     body.Model,
		Store:     s.Store,
		PiRunner:  s.PiRunner,
		PRCreator: s.PRCreator,
		OnLog: func(line string) {
			sendEvent("log", map[string]string{"line": line})
		},
	})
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
	k8sCtx, _ := s.Store.GetMeta(ctx, "k8s_context")
	k8sDump, _ := s.Store.GetMeta(ctx, "k8s_dump")
	promTargets, _ := s.Store.GetMeta(ctx, "prom_targets")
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
		"k8s_namespace": ns,
		"prom_url":      promURL,
		"logs_url":      logsURL,
		"traces_url":    tracesURL,
		"k8s_context":   k8sCtx,
		"k8s_dump":      k8sDump,
		"prom_targets":  promTargets,
	})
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
