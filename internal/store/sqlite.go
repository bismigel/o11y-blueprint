package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/bismigel/o11y-blueprint/internal/model"
	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("not found")

type Store struct {
	db   *sql.DB
	path string
}

func (s *Store) Dir() string {
	if s.path == "" || s.path == ":memory:" {
		return "."
	}
	return filepath.Dir(s.path)
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS nodes (
	id TEXT PRIMARY KEY,
	layer TEXT NOT NULL,
	node_json TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS edges (
	id TEXT PRIMARY KEY,
	layer TEXT NOT NULL,
	edge_json TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS journeys (
	id TEXT PRIMARY KEY,
	journey_json TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS gaps (
	id TEXT PRIMARY KEY,
	layer TEXT NOT NULL,
	target_id TEXT NOT NULL,
	journey_id TEXT NOT NULL DEFAULT '',
	rule_id TEXT NOT NULL,
	severity TEXT NOT NULL,
	title TEXT NOT NULL,
	status TEXT NOT NULL,
	pr_url TEXT NOT NULL DEFAULT '',
	evidence_file TEXT NOT NULL DEFAULT '',
	target_url TEXT NOT NULL DEFAULT '',
	recommendation_json TEXT NOT NULL DEFAULT '',
	verification_receipt_json TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS snapshots (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	created_at TEXT NOT NULL,
	overall INTEGER NOT NULL,
	app INTEGER NOT NULL,
	infra INTEGER NOT NULL,
	network INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS projects (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	context_notes TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS project_sources (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id TEXT NOT NULL,
	role TEXT NOT NULL,
	path TEXT NOT NULL,
	created_at TEXT NOT NULL,
	UNIQUE(project_id, role, path)
);

CREATE TABLE IF NOT EXISTS chat_messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	project_id TEXT NOT NULL,
	role TEXT NOT NULL,
	content TEXT NOT NULL,
	actions_json TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS project_states (
	project_id TEXT PRIMARY KEY,
	blueprint_json TEXT NOT NULL,
	runtime_json TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
`

func Open(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("mkdir db dir: %w", err)
	}
	db, err := sql.Open("sqlite", dbPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init schema: %w", err)
	}
	// Lightweight additive migrations for existing DBs.
	_, _ = db.Exec(`ALTER TABLE gaps ADD COLUMN priority TEXT NOT NULL DEFAULT 'P2'`)
	_, _ = db.Exec(`ALTER TABLE gaps ADD COLUMN quick_win INTEGER NOT NULL DEFAULT 0`)
	return &Store{db: db, path: dbPath}, nil
}

func (s *Store) Close() error {
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func (s *Store) GetMeta(ctx context.Context, key string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

// SaveDiscovery persists the discovered topology and reconciles gaps using the strict state machine:
//   - Newly detected gap -> open
//   - Previously resolved gap reappearing -> regression
//   - Previously open/agent_in_progress/needs_human gap disappearing from static scan -> implemented (NOT resolved!)
func (s *Store) SaveDiscovery(ctx context.Context, bp *model.Blueprint) error {
	now := time.Now().UTC().Format(time.RFC3339)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES('project', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, bp.Project); err != nil {
		return err
	}
	if bp.RepoPath != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES('repo_path', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, bp.RepoPath); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES('generated_at', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, now); err != nil {
		return err
	}
	otelJSON, _ := json.Marshal(bp.OTelCollectors)
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES('otel_collectors', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(otelJSON)); err != nil {
		return err
	}

	// Replace topology tables (nodes, edges, journeys).
	for _, tbl := range []string{"nodes", "edges", "journeys"} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+tbl); err != nil {
			return err
		}
	}
	for _, n := range bp.Nodes {
		b, _ := json.Marshal(n)
		if _, err := tx.ExecContext(ctx, `INSERT INTO nodes(id, layer, node_json) VALUES(?, ?, ?)`, n.ID, n.Layer, string(b)); err != nil {
			return err
		}
	}
	for _, e := range bp.Edges {
		b, _ := json.Marshal(e)
		if _, err := tx.ExecContext(ctx, `INSERT INTO edges(id, layer, edge_json) VALUES(?, ?, ?)`, e.ID, e.Layer, string(b)); err != nil {
			return err
		}
	}
	for _, j := range bp.Journeys {
		b, _ := json.Marshal(j)
		if _, err := tx.ExecContext(ctx, `INSERT INTO journeys(id, journey_json) VALUES(?, ?)`, j.ID, string(b)); err != nil {
			return err
		}
	}

	// Load existing gaps for reconciliation.
	existing, err := loadGapsTx(ctx, tx)
	if err != nil {
		return err
	}

	detected := make(map[string]model.Gap, len(bp.Gaps))
	for _, g := range bp.Gaps {
		detected[g.ID] = g
	}

	reconciled := make(map[string]model.Gap, len(existing)+len(detected))

	// 1. Reconcile checks from current static discovery.
	for id, g := range detected {
		g.UpdatedAt = now
		if prev, ok := existing[id]; ok {
			g.PRURL = prev.PRURL
			g.Recommendation = prev.Recommendation
			g.Receipt = prev.Receipt
			if g.Status == model.StatusImplemented {
				// Statically present: keep resolved if already proven live, otherwise implemented.
				if prev.Status == model.StatusResolved {
					g.Status = model.StatusResolved
				} else {
					g.Status = model.StatusImplemented
				}
			} else {
				// Statically missing: reopen resolved as regression, preserve agent/human workflow states.
				switch prev.Status {
				case model.StatusResolved:
					g.Status = model.StatusRegression
				case model.StatusAgentInProgress, model.StatusNeedsHuman, model.StatusRegression:
					g.Status = prev.Status
				default:
					g.Status = model.StatusOpen
				}
			}
		} else if g.Status == "" {
			g.Status = model.StatusOpen
		}
		reconciled[id] = g
	}

	// Track valid target IDs from the current topology so removed/out-of-scope targets don't leave ghost gaps.
	hasK8s := false
	for _, n := range bp.Nodes {
		if n.Layer == "infra" && n.Platform == "kubernetes" && n.RuntimeType != "collector" {
			hasK8s = true
			break
		}
	}
	validTargets := make(map[string]bool, len(bp.Nodes)+len(bp.Edges))
	for _, n := range bp.Nodes {
		if hasK8s && n.Platform == "compose" {
			continue
		}
		if n.RuntimeType == "collector" {
			continue
		}
		validTargets[n.ID] = true
	}
	for _, e := range bp.Edges {
		validTargets[e.ID] = true
	}

	// 2. Previously tracked gaps no longer missing in static discovery (only for targets still in topology).
	for id, prev := range existing {
		if _, stillMissing := detected[id]; stillMissing {
			continue
		}
		if !validTargets[prev.TargetID] {
			continue
		}
		g := prev
		g.UpdatedAt = now
		if prev.Status != model.StatusResolved {
			// Fix seen in code/IaC, NOT yet proven live -> strictly `implemented`.
			g.Status = model.StatusImplemented
		}
		reconciled[id] = g
	}

	// Replace gaps cleanly for removed/out-of-scope targets while preserving tracked statuses.
	if _, err := tx.ExecContext(ctx, `DELETE FROM gaps`); err != nil {
		return err
	}
	for _, g := range reconciled {
		if err := upsertGapTx(ctx, tx, g); err != nil {
			return err
		}
	}

	return tx.Commit()
}

func (s *Store) SetAgentInProgress(ctx context.Context, gapID, prURL string) (*model.Gap, error) {
	g, err := s.GetGap(ctx, gapID)
	if err != nil {
		return nil, err
	}
	g.Status = model.StatusAgentInProgress
	g.PRURL = prURL
	g.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := s.upsertGap(ctx, *g); err != nil {
		return nil, err
	}
	return g, nil
}

func (s *Store) ResetGapToOpen(ctx context.Context, gapID string) (*model.Gap, error) {
	g, err := s.GetGap(ctx, gapID)
	if err != nil {
		return nil, err
	}
	g.Status = model.StatusOpen
	g.PRURL = ""
	g.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := s.upsertGap(ctx, *g); err != nil {
		return nil, err
	}
	return g, nil
}

func (s *Store) SetNeedsHuman(ctx context.Context, gapID string, rec model.Recommendation) (*model.Gap, error) {
	g, err := s.GetGap(ctx, gapID)
	if err != nil {
		return nil, err
	}
	g.Status = model.StatusNeedsHuman
	g.Recommendation = &rec
	g.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := s.upsertGap(ctx, *g); err != nil {
		return nil, err
	}
	return g, nil
}

func (s *Store) SetImplemented(ctx context.Context, gapID string) (*model.Gap, error) {
	g, err := s.GetGap(ctx, gapID)
	if err != nil {
		return nil, err
	}
	if g.Status != model.StatusResolved {
		g.Status = model.StatusImplemented
		g.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		if err := s.upsertGap(ctx, *g); err != nil {
			return nil, err
		}
	}
	return g, nil
}

// RecordReceipt saves runtime validation output and strictly transitions:
//   - pass -> resolved
//   - fail on previously resolved -> regression
func (s *Store) RecordReceipt(ctx context.Context, gapID string, receipt model.Receipt) (*model.Gap, error) {
	g, err := s.GetGap(ctx, gapID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if receipt.CheckedAt == "" {
		receipt.CheckedAt = now
	}
	receipt.GapID = gapID
	g.Receipt = &receipt
	g.UpdatedAt = now

	switch receipt.Status {
	case "pass":
		g.Status = model.StatusResolved
	case "fail":
		if g.Status == model.StatusResolved || g.Status == model.StatusImplemented {
			g.Status = model.StatusRegression
		}
	}
	if err := s.upsertGap(ctx, *g); err != nil {
		return nil, err
	}
	return g, nil
}

func (s *Store) GetGap(ctx context.Context, gapID string) (*model.Gap, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, layer, target_id, journey_id, rule_id, severity, title, status,
		       pr_url, evidence_file, target_url, recommendation_json, verification_receipt_json, updated_at,
		       priority, quick_win
		FROM gaps WHERE id = ?
	`, gapID)
	g, err := scanGap(row)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &g, nil
}

func (s *Store) ListGaps(ctx context.Context, layer, status string) ([]model.Gap, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	m, err := loadGapsTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	out := make([]model.Gap, 0, len(m))
	for _, g := range m {
		if layer != "" && g.Layer != layer {
			continue
		}
		if status != "" && g.Status != status {
			continue
		}
		out = append(out, g)
	}
	// Preserve priority & quick_win in memory by computing on load if missing.
	sort.Slice(out, func(i, j int) bool {
		pi, pj := prioRank(out[i].Priority), prioRank(out[j].Priority)
		if pi != pj {
			return pi < pj
		}
		if out[i].QuickWin != out[j].QuickWin {
			return out[i].QuickWin
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func prioRank(p string) int {
	switch p {
	case "P0":
		return 0
	case "P1":
		return 1
	default:
		return 2
	}
}

func (s *Store) LoadBlueprint(ctx context.Context) (*model.Blueprint, error) {
	proj, _ := s.GetMeta(ctx, "project")
	repo, _ := s.GetMeta(ctx, "repo_path")
	genAt, _ := s.GetMeta(ctx, "generated_at")
	var otelCols []string
	if raw, _ := s.GetMeta(ctx, "otel_collectors"); raw != "" {
		_ = json.Unmarshal([]byte(raw), &otelCols)
	}

	bp := &model.Blueprint{
		Project:        proj,
		RepoPath:       repo,
		GeneratedAt:    genAt,
		OTelCollectors: otelCols,
		Journeys:       []model.Journey{},
		Nodes:          []model.Node{},
		Edges:          []model.Edge{},
		Gaps:           []model.Gap{},
	}

	if rows, err := s.db.QueryContext(ctx, `SELECT node_json FROM nodes ORDER BY id`); err == nil {
		defer rows.Close()
		for rows.Next() {
			var raw string
			if rows.Scan(&raw) == nil {
				var n model.Node
				if json.Unmarshal([]byte(raw), &n) == nil {
					bp.Nodes = append(bp.Nodes, n)
				}
			}
		}
	}
	if rows, err := s.db.QueryContext(ctx, `SELECT edge_json FROM edges ORDER BY id`); err == nil {
		defer rows.Close()
		for rows.Next() {
			var raw string
			if rows.Scan(&raw) == nil {
				var e model.Edge
				if json.Unmarshal([]byte(raw), &e) == nil {
					bp.Edges = append(bp.Edges, e)
				}
			}
		}
	}
	if rows, err := s.db.QueryContext(ctx, `SELECT journey_json FROM journeys ORDER BY id`); err == nil {
		defer rows.Close()
		for rows.Next() {
			var raw string
			if rows.Scan(&raw) == nil {
				var j model.Journey
				if json.Unmarshal([]byte(raw), &j) == nil {
					bp.Journeys = append(bp.Journeys, j)
				}
			}
		}
	}
	gaps, err := s.ListGaps(ctx, "", "")
	if err != nil {
		return nil, err
	}
	bp.Gaps = gaps
	return bp, nil
}

func (s *Store) SaveSnapshot(ctx context.Context, sc model.ScoreSummary) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO snapshots(created_at, overall, app, infra, network) VALUES(?, ?, ?, ?, ?)
	`, now, sc.Overall, sc.App, sc.Infra, sc.Network)
	return err
}

func (s *Store) Snapshots(ctx context.Context, limit int) ([]model.Snapshot, error) {
	if limit <= 0 {
		limit = 30
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, created_at, overall, app, infra, network FROM snapshots ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Snapshot
	for rows.Next() {
		var sn model.Snapshot
		if err := rows.Scan(&sn.ID, &sn.CreatedAt, &sn.Overall, &sn.App, &sn.Infra, &sn.Network); err != nil {
			return nil, err
		}
		out = append(out, sn)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

func (s *Store) upsertGap(ctx context.Context, g model.Gap) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := upsertGapTx(ctx, tx, g); err != nil {
		return err
	}
	return tx.Commit()
}

func upsertGapTx(ctx context.Context, tx *sql.Tx, g model.Gap) error {
	recJSON, receiptJSON := "", ""
	if g.Recommendation != nil {
		b, _ := json.Marshal(g.Recommendation)
		recJSON = string(b)
	}
	if g.Receipt != nil {
		b, _ := json.Marshal(g.Receipt)
		receiptJSON = string(b)
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO gaps(
			id, layer, target_id, journey_id, rule_id, severity, title, status,
			pr_url, evidence_file, target_url, recommendation_json, verification_receipt_json, updated_at,
			priority, quick_win
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			layer=excluded.layer, target_id=excluded.target_id, journey_id=excluded.journey_id,
			rule_id=excluded.rule_id, severity=excluded.severity, title=excluded.title,
			status=excluded.status, pr_url=excluded.pr_url, evidence_file=excluded.evidence_file,
			target_url=excluded.target_url, recommendation_json=excluded.recommendation_json,
			verification_receipt_json=excluded.verification_receipt_json, updated_at=excluded.updated_at,
			priority=excluded.priority, quick_win=excluded.quick_win
	`, g.ID, g.Layer, g.TargetID, g.JourneyID, g.RuleID, g.Severity, g.Title, g.Status,
		g.PRURL, g.EvidenceFile, g.TargetURL, recJSON, receiptJSON, g.UpdatedAt,
		g.Priority, boolToInt(g.QuickWin))
	return err
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func loadGapsTx(ctx context.Context, tx *sql.Tx) (map[string]model.Gap, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, layer, target_id, journey_id, rule_id, severity, title, status,
		       pr_url, evidence_file, target_url, recommendation_json, verification_receipt_json, updated_at,
		       priority, quick_win
		FROM gaps
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]model.Gap{}
	for rows.Next() {
		g, err := scanGap(rows)
		if err != nil {
			return nil, err
		}
		out[g.ID] = g
	}
	return out, rows.Err()
}

type scanner interface {
	Scan(dest ...any) error
}

func scanGap(r scanner) (model.Gap, error) {
	var g model.Gap
	var recJSON, receiptJSON string
	var qw int
	if err := r.Scan(
		&g.ID, &g.Layer, &g.TargetID, &g.JourneyID, &g.RuleID, &g.Severity, &g.Title, &g.Status,
		&g.PRURL, &g.EvidenceFile, &g.TargetURL, &recJSON, &receiptJSON, &g.UpdatedAt,
		&g.Priority, &qw,
	); err != nil {
		return g, err
	}
	g.QuickWin = qw != 0
	if recJSON != "" {
		var rec model.Recommendation
		if json.Unmarshal([]byte(recJSON), &rec) == nil {
			g.Recommendation = &rec
		}
	}
	if receiptJSON != "" {
		var rec model.Receipt
		if json.Unmarshal([]byte(receiptJSON), &rec) == nil {
			g.Receipt = &rec
		}
	}
	return g, nil
}
