package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bismigel/o11y-blueprint/internal/model"
)

func (s *Store) EnsureProject(ctx context.Context, id, name, notes string) (*model.Project, error) {
	if id == "" {
		id = "default"
	}
	if name == "" {
		name = id
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO projects(id, name, context_notes, updated_at) VALUES(?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name=CASE WHEN excluded.name != '' THEN excluded.name ELSE projects.name END,
			context_notes=CASE WHEN excluded.context_notes != '' THEN excluded.context_notes ELSE projects.context_notes END,
			updated_at=excluded.updated_at
	`, id, name, notes, now)
	if err != nil {
		return nil, err
	}
	return s.GetProject(ctx, id)
}

func (s *Store) GetProject(ctx context.Context, id string) (*model.Project, error) {
	var p model.Project
	err := s.db.QueryRowContext(ctx, `SELECT id, name, context_notes, updated_at FROM projects WHERE id = ?`, id).
		Scan(&p.ID, &p.Name, &p.ContextNotes, &p.UpdatedAt)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	srcs, err := s.ListSources(ctx, id)
	if err != nil {
		return nil, err
	}
	p.Sources = srcs
	return &p, nil
}

func (s *Store) ActiveProject(ctx context.Context) (*model.Project, error) {
	id, _ := s.GetMeta(ctx, "active_project")
	if id == "" {
		id, _ = s.GetMeta(ctx, "project")
	}
	if id == "" {
		id = "default"
	}
	p, err := s.GetProject(ctx, id)
	if err == ErrNotFound {
		repoPath, _ := s.GetMeta(ctx, "repo_path")
		p, err = s.EnsureProject(ctx, id, id, "")
		if err != nil {
			return nil, err
		}
		if repoPath != "" {
			_, _ = s.AddSource(ctx, id, "app", repoPath)
			p, _ = s.GetProject(ctx, id)
		}
	}
	return p, err
}

func (s *Store) ListProjects(ctx context.Context) ([]model.Project, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, context_notes, updated_at FROM projects ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Project
	for rows.Next() {
		var p model.Project
		if err := rows.Scan(&p.ID, &p.Name, &p.ContextNotes, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	for i := range out {
		out[i].Sources, _ = s.ListSources(ctx, out[i].ID)
	}
	return out, rows.Err()
}

func (s *Store) UpdateProjectNotes(ctx context.Context, id, notes string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `UPDATE projects SET context_notes = ?, updated_at = ? WHERE id = ?`, notes, now, id)
	return err
}

func (s *Store) AddSource(ctx context.Context, projectID, role, path string) (*model.ProjectSource, error) {
	role = strings.ToLower(strings.TrimSpace(role))
	path = strings.TrimSpace(path)
	switch role {
	case "app", "gitops", "infra", "k8s_dump", "prom_targets":
	default:
		return nil, fmt.Errorf("invalid source role %q (expected app, gitops, infra, k8s_dump, or prom_targets)", role)
	}
	if path == "" {
		return nil, fmt.Errorf("source path is required")
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO project_sources(project_id, role, path, created_at) VALUES(?, ?, ?, ?)
		ON CONFLICT(project_id, role, path) DO NOTHING
	`, projectID, role, path, now)
	if err != nil {
		return nil, err
	}
	var src model.ProjectSource
	err = s.db.QueryRowContext(ctx, `SELECT id, project_id, role, path, created_at FROM project_sources WHERE project_id=? AND role=? AND path=?`, projectID, role, path).
		Scan(&src.ID, &src.ProjectID, &src.Role, &src.Path, &src.CreatedAt)
	return &src, err
}

func (s *Store) RemoveSource(ctx context.Context, projectID, path string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM project_sources WHERE project_id = ? AND path = ?`, projectID, path)
	return err
}

func (s *Store) RemoveSourceByID(ctx context.Context, projectID string, sourceID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM project_sources WHERE project_id = ? AND id = ?`, projectID, sourceID)
	return err
}

func (s *Store) ListSources(ctx context.Context, projectID string) ([]model.ProjectSource, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, project_id, role, path, created_at FROM project_sources WHERE project_id = ? ORDER BY id ASC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.ProjectSource{}
	for rows.Next() {
		var src model.ProjectSource
		if err := rows.Scan(&src.ID, &src.ProjectID, &src.Role, &src.Path, &src.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

func (s *Store) AddChatMessage(ctx context.Context, projectID, role, content string, actions []model.ChatAction) (*model.ChatMessage, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	actJSON := ""
	if len(actions) > 0 {
		b, _ := json.Marshal(actions)
		actJSON = string(b)
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO chat_messages(project_id, role, content, actions_json, created_at) VALUES(?, ?, ?, ?, ?)
	`, projectID, role, content, actJSON, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &model.ChatMessage{
		ID: id, ProjectID: projectID, Role: role, Content: content, Actions: actions, CreatedAt: now,
	}, nil
}

func (s *Store) ListChatMessages(ctx context.Context, projectID string, limit int) ([]model.ChatMessage, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, project_id, role, content, actions_json, created_at
		FROM chat_messages WHERE project_id = ? ORDER BY id DESC LIMIT ?
	`, projectID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.ChatMessage{}
	for rows.Next() {
		var m model.ChatMessage
		var actJSON string
		if err := rows.Scan(&m.ID, &m.ProjectID, &m.Role, &m.Content, &actJSON, &m.CreatedAt); err != nil {
			return nil, err
		}
		if actJSON != "" {
			_ = json.Unmarshal([]byte(actJSON), &m.Actions)
		}
		out = append(out, m)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

func (s *Store) ClearChatMessages(ctx context.Context, projectID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM chat_messages WHERE project_id = ?`, projectID)
	return err
}

// UpsertJourney persists a User Journey directly into SQLite (used by chat mutations).
func (s *Store) UpsertJourney(ctx context.Context, j model.Journey) error {
	if j.ID == "" {
		return fmt.Errorf("journey id is required")
	}
	if len(j.Hops) == 0 && len(j.Steps) >= 2 {
		for i := 0; i < len(j.Steps)-1; i++ {
			j.Hops = append(j.Hops, model.Hop{
				Index: i + 1, From: j.Steps[i], To: j.Steps[i+1], Layer: "app", Protocol: "http",
			})
		}
	}
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO journeys(id, journey_json) VALUES(?, ?) ON CONFLICT(id) DO UPDATE SET journey_json=excluded.journey_json`, j.ID, string(b))
	return err
}

func (s *Store) DeleteJourney(ctx context.Context, journeyID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM journeys WHERE id = ?`, journeyID)
	return err
}

// SetNodePlacement updates a node's host_placement and runs_on link in SQLite.
func (s *Store) SetNodePlacement(ctx context.Context, nodeID, hostLabel string) error {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT node_json FROM nodes WHERE id = ?`, nodeID).Scan(&raw)
	if err == sql.ErrNoRows {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	var n model.Node
	if err := json.Unmarshal([]byte(raw), &n); err != nil {
		return err
	}
	n.HostPlacement = hostLabel
	b, _ := json.Marshal(n)
	_, err = s.db.ExecContext(ctx, `UPDATE nodes SET node_json = ? WHERE id = ?`, string(b), nodeID)
	return err
}

func (s *Store) UpsertNode(ctx context.Context, n model.Node) error {
	if strings.TrimSpace(n.ID) == "" {
		return fmt.Errorf("node id is required")
	}
	if n.Layer == "" {
		n.Layer = "app"
	}
	if n.Label == "" {
		n.Label = n.ID
	}
	b, err := json.Marshal(n)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO nodes(id, layer, node_json) VALUES(?, ?, ?) ON CONFLICT(id) DO UPDATE SET layer=excluded.layer, node_json=excluded.node_json`,
		n.ID, n.Layer, string(b),
	)
	return err
}

func (s *Store) DeleteNode(ctx context.Context, nodeID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM nodes WHERE id = ?`, nodeID); err != nil {
		return err
	}
	// Remove any edges referencing the deleted node.
	rows, err := s.db.QueryContext(ctx, `SELECT id, edge_json FROM edges`)
	if err != nil {
		return err
	}
	var dropIDs []string
	for rows.Next() {
		var id, raw string
		if rows.Scan(&id, &raw) == nil {
			var e model.Edge
			if json.Unmarshal([]byte(raw), &e) == nil && (e.From == nodeID || e.To == nodeID) {
				dropIDs = append(dropIDs, id)
			}
		}
	}
	_ = rows.Close()
	for _, id := range dropIDs {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM edges WHERE id = ?`, id)
	}
	return nil
}

func (s *Store) UpsertEdge(ctx context.Context, e model.Edge) error {
	if strings.TrimSpace(e.From) == "" || strings.TrimSpace(e.To) == "" {
		return fmt.Errorf("edge from and to are required")
	}
	if e.ID == "" {
		e.ID = fmt.Sprintf("edge-%s-%s-%s", e.From, e.To, nonEmptyStr(e.Relation, "calls"))
	}
	if e.Layer == "" {
		e.Layer = "app"
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO edges(id, layer, edge_json) VALUES(?, ?, ?) ON CONFLICT(id) DO UPDATE SET layer=excluded.layer, edge_json=excluded.edge_json`,
		e.ID, e.Layer, string(b),
	)
	return err
}

func (s *Store) DeleteEdge(ctx context.Context, edgeID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM edges WHERE id = ?`, edgeID)
	return err
}

func (s *Store) UpsertGap(ctx context.Context, g model.Gap) error {
	if strings.TrimSpace(g.ID) == "" {
		return fmt.Errorf("gap id is required")
	}
	if g.Status == "" {
		g.Status = model.StatusOpen
	}
	if g.Severity == "" {
		g.Severity = "medium"
	}
	if g.Layer == "" {
		g.Layer = "app"
	}
	g.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	return s.upsertGap(ctx, g)
}

func nonEmptyStr(v, fb string) string {
	if strings.TrimSpace(v) != "" {
		return v
	}
	return fb
}

var projectRuntimeMetaKeys = []string{
	"project", "repo_path", "generated_at", "otel_collectors",
	"target_stack", "enabled_mcps",
	"alerts_url", "grafana_url", "grafana_dashboards", "datadog_site",
	"k8s_namespace", "prom_url", "logs_url", "traces_url",
	"k8s_context", "k8s_dump", "prom_targets",
}

// SaveProjectState snapshots the currently active blueprint + runtime config for projectID.
func (s *Store) SaveProjectState(ctx context.Context, projectID string) error {
	if projectID == "" {
		return nil
	}
	bp, err := s.LoadBlueprint(ctx)
	if err != nil {
		return err
	}
	bpJSON, err := json.Marshal(bp)
	if err != nil {
		return err
	}
	rt := map[string]string{}
	for _, k := range projectRuntimeMetaKeys {
		if v, _ := s.GetMeta(ctx, k); v != "" {
			rt[k] = v
		}
	}
	rtJSON, _ := json.Marshal(rt)
	now := time.Now().UTC().Format(time.RFC3339)
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO project_states(project_id, blueprint_json, runtime_json, updated_at) VALUES(?, ?, ?, ?)
		ON CONFLICT(project_id) DO UPDATE SET blueprint_json=excluded.blueprint_json, runtime_json=excluded.runtime_json, updated_at=excluded.updated_at
	`, projectID, string(bpJSON), string(rtJSON), now)
	return err
}

// SwitchProject saves the currently active project's state and loads targetID's
// isolated blueprint + runtime metadata into the active workspace tables.
func (s *Store) SwitchProject(ctx context.Context, targetID string) error {
	targetProj, err := s.GetProject(ctx, targetID)
	if err != nil {
		return err
	}
	prevID, _ := s.GetMeta(ctx, "active_project")
	if prevID == targetID {
		return nil
	}
	if prevID != "" {
		_ = s.SaveProjectState(ctx, prevID)
	}

	var bpRaw, rtRaw string
	err = s.db.QueryRowContext(ctx, `SELECT blueprint_json, runtime_json FROM project_states WHERE project_id = ?`, targetID).
		Scan(&bpRaw, &rtRaw)
	hasSaved := err == nil
	if err != nil && err != sql.ErrNoRows {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, tbl := range []string{"nodes", "edges", "journeys", "gaps"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+tbl); err != nil {
			return err
		}
	}
	for _, k := range projectRuntimeMetaKeys {
		_, _ = tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, k)
	}
	_, _ = tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES('active_project', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, targetID)

	if hasSaved {
		var bp model.Blueprint
		if json.Unmarshal([]byte(bpRaw), &bp) == nil {
			for _, n := range bp.Nodes {
				b, _ := json.Marshal(n)
				_, _ = tx.ExecContext(ctx, `INSERT INTO nodes(id, layer, node_json) VALUES(?, ?, ?)`, n.ID, n.Layer, string(b))
			}
			for _, e := range bp.Edges {
				b, _ := json.Marshal(e)
				_, _ = tx.ExecContext(ctx, `INSERT INTO edges(id, layer, edge_json) VALUES(?, ?, ?)`, e.ID, e.Layer, string(b))
			}
			for _, j := range bp.Journeys {
				b, _ := json.Marshal(j)
				_, _ = tx.ExecContext(ctx, `INSERT INTO journeys(id, journey_json) VALUES(?, ?)`, j.ID, string(b))
			}
			for _, g := range bp.Gaps {
				_ = upsertGapTx(ctx, tx, g)
			}
		}
		var rt map[string]string
		if json.Unmarshal([]byte(rtRaw), &rt) == nil {
			for k, v := range rt {
				_, _ = tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v)
			}
		}
	} else {
		name := targetID
		if targetProj != nil && targetProj.Name != "" {
			name = targetProj.Name
		}
		_, _ = tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES('project', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, name)
	}
	return tx.Commit()
}

// DeleteProject removes a project and all its sources, chat messages, and saved state.
func (s *Store) DeleteProject(ctx context.Context, projectID string) error {
	list, err := s.ListProjects(ctx)
	if err != nil {
		return err
	}
	if len(list) <= 1 {
		return fmt.Errorf("cannot delete the only remaining project")
	}
	activeID, _ := s.GetMeta(ctx, "active_project")
	if activeID == projectID {
		for _, p := range list {
			if p.ID != projectID {
				if err := s.SwitchProject(ctx, p.ID); err != nil {
					return err
				}
				break
			}
		}
	}
	_, _ = s.db.ExecContext(ctx, `DELETE FROM project_sources WHERE project_id = ?`, projectID)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM chat_messages WHERE project_id = ?`, projectID)
	_, _ = s.db.ExecContext(ctx, `DELETE FROM project_states WHERE project_id = ?`, projectID)
	_, err = s.db.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, projectID)
	return err
}
