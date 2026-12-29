package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/bismigel/o11y-blueprint/internal/model"
	_ "modernc.org/sqlite"
)

type SqliteStore struct {
	db *sql.DB
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS snapshots (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	repo_key TEXT NOT NULL,
	created_at TEXT NOT NULL,
	verified_score INTEGER NOT NULL,
	configured_score INTEGER NOT NULL,
	app_score INTEGER NOT NULL,
	infra_score INTEGER NOT NULL,
	network_score INTEGER NOT NULL,
	open_gaps INTEGER NOT NULL,
	blueprint_json TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS nodes (
	id TEXT PRIMARY KEY,
	repo_key TEXT NOT NULL,
	layer TEXT NOT NULL,
	label TEXT NOT NULL,
	kind TEXT NOT NULL,
	pinned INTEGER NOT NULL DEFAULT 0,
	pos_json TEXT NOT NULL,
	node_json TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS edges (
	id TEXT PRIMARY KEY,
	repo_key TEXT NOT NULL,
	layer TEXT NOT NULL,
	from_id TEXT NOT NULL,
	to_id TEXT NOT NULL,
	relation TEXT NOT NULL,
	edge_json TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS work_items (
	gap_key TEXT PRIMARY KEY,
	layer TEXT NOT NULL,
	target_id TEXT NOT NULL,
	rule_id TEXT NOT NULL,
	severity TEXT NOT NULL,
	phase INTEGER NOT NULL,
	title TEXT NOT NULL,
	status TEXT NOT NULL,
	owner TEXT NOT NULL DEFAULT '',
	milestone TEXT NOT NULL DEFAULT '',
	external_ref TEXT NOT NULL DEFAULT '',
	blast_radius INTEGER NOT NULL DEFAULT 0,
	points_gain INTEGER NOT NULL DEFAULT 0,
	evidence_file TEXT NOT NULL DEFAULT '',
	fix_snippet TEXT NOT NULL DEFAULT '',
	acceptance_check TEXT NOT NULL DEFAULT '',
	agent_prompt TEXT NOT NULL DEFAULT '',
	verification_receipt_json TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS pins (
	node_id TEXT PRIMARY KEY,
	pos_json TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
`

func OpenSqlite(dbPath string) (*SqliteStore, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("create db directory: %w", err)
	}
	db, err := sql.Open("sqlite", dbPath+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init sqlite schema: %w", err)
	}
	return &SqliteStore{db: db}, nil
}

func (s *SqliteStore) Close() error {
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

func (s *SqliteStore) Ingest(ctx context.Context, repoKey string, bp *model.Blueprint, receipts map[string]model.VerificationReceipt) (*IngestResult, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := loadWorkItemsTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	pins, err := loadPinsTx(ctx, tx)
	if err != nil {
		return nil, err
	}

	items, impl, res, reg := ReconcileWorkItems(existing, bp.Gaps, receipts, now)
	itemMap := make(map[string]model.WorkItem, len(items))
	for _, it := range items {
		itemMap[it.GapKey] = it
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO work_items (
				gap_key, layer, target_id, rule_id, severity, phase, title, status,
				owner, milestone, external_ref, blast_radius, points_gain,
				evidence_file, fix_snippet, acceptance_check, agent_prompt,
				verification_receipt_json, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(gap_key) DO UPDATE SET
				layer=excluded.layer, target_id=excluded.target_id, rule_id=excluded.rule_id,
				severity=excluded.severity, phase=excluded.phase, title=excluded.title,
				status=excluded.status, owner=excluded.owner, milestone=excluded.milestone,
				external_ref=excluded.external_ref, blast_radius=excluded.blast_radius,
				points_gain=excluded.points_gain, evidence_file=excluded.evidence_file,
				fix_snippet=excluded.fix_snippet, acceptance_check=excluded.acceptance_check,
				agent_prompt=excluded.agent_prompt,
				verification_receipt_json=excluded.verification_receipt_json,
				updated_at=excluded.updated_at
		`, it.GapKey, it.Layer, it.TargetID, it.RuleID, it.Severity, it.Phase, it.Title, it.Status,
			it.Owner, it.Milestone, it.ExternalRef, it.BlastRadius, it.PointsGain,
			it.EvidenceFile, it.FixSnippet, it.AcceptanceCheck, it.AgentPrompt,
			it.VerificationReceiptJSON, it.UpdatedAt); err != nil {
			return nil, err
		}
	}

	// Replace nodes and edges for this repoKey.
	if _, err := tx.ExecContext(ctx, `DELETE FROM nodes WHERE repo_key = ?`, repoKey); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM edges WHERE repo_key = ?`, repoKey); err != nil {
		return nil, err
	}

	cp := cloneBlueprint(bp)
	applyPinsToBlueprint(cp, pins)
	cp.WorkItems = sortedWorkItems(itemMap)

	for layerName, layer := range cp.Layers {
		for _, n := range layer.Nodes {
			posJSON, _ := json.Marshal(n.Pos)
			nodeJSON, _ := json.Marshal(n)
			pinnedInt := 0
			if n.Pinned {
				pinnedInt = 1
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT OR REPLACE INTO nodes (id, repo_key, layer, label, kind, pinned, pos_json, node_json, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, n.ID, repoKey, layerName, n.Label, n.Kind, pinnedInt, string(posJSON), string(nodeJSON), now); err != nil {
				return nil, err
			}
		}
		for _, e := range layer.Edges {
			edgeJSON, _ := json.Marshal(e)
			if _, err := tx.ExecContext(ctx, `
				INSERT OR REPLACE INTO edges (id, repo_key, layer, from_id, to_id, relation, edge_json, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			`, e.ID, repoKey, layerName, e.From, e.To, e.Relation, string(edgeJSON), now); err != nil {
				return nil, err
			}
		}
	}

	bpJSON, err := json.Marshal(cp)
	if err != nil {
		return nil, err
	}
	vScore, cScore, appS, infraS, netS := extractScores(cp)
	r, err := tx.ExecContext(ctx, `
		INSERT INTO snapshots (repo_key, created_at, verified_score, configured_score, app_score, infra_score, network_score, open_gaps, blueprint_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, repoKey, now, vScore, cScore, appS, infraS, netS, countOpen(items), string(bpJSON))
	if err != nil {
		return nil, err
	}
	snapID, _ := r.LastInsertId()

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &IngestResult{
		SnapshotID:      snapID,
		VerifiedScore:   vScore,
		ConfiguredScore: cScore,
		Implemented:     impl,
		Resolved:        res,
		Regressed:       reg,
	}, nil
}

func (s *SqliteStore) LatestBlueprint(ctx context.Context) (*model.Blueprint, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT blueprint_json FROM snapshots ORDER BY id DESC LIMIT 1`).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var bp model.Blueprint
	if err := json.Unmarshal([]byte(raw), &bp); err != nil {
		return nil, err
	}
	items, err := s.ListWorkItems(ctx, WorkItemFilter{})
	if err != nil {
		return nil, err
	}
	bp.WorkItems = items
	pins, err := s.Pins(ctx)
	if err != nil {
		return nil, err
	}
	applyPinsToBlueprint(&bp, pins)
	return &bp, nil
}

func (s *SqliteStore) Snapshots(ctx context.Context, limit int) ([]model.Snapshot, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, repo_key, created_at, verified_score, configured_score, app_score, infra_score, network_score, open_gaps
		FROM snapshots ORDER BY id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Snapshot
	for rows.Next() {
		var sn model.Snapshot
		if err := rows.Scan(&sn.ID, &sn.RepoKey, &sn.CreatedAt, &sn.VerifiedScore, &sn.ConfiguredScore, &sn.AppScore, &sn.InfraScore, &sn.NetworkScore, &sn.OpenGaps); err != nil {
			return nil, err
		}
		out = append(out, sn)
	}
	// Reverse to chronological order for sparklines.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, rows.Err()
}

func (s *SqliteStore) ListWorkItems(ctx context.Context, filter WorkItemFilter) ([]model.WorkItem, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	m, err := loadWorkItemsTx(ctx, tx)
	if err != nil {
		return nil, err
	}
	var bp *model.Blueprint
	if filter.SPOFOnly {
		var raw string
		if err := tx.QueryRowContext(ctx, `SELECT blueprint_json FROM snapshots ORDER BY id DESC LIMIT 1`).Scan(&raw); err == nil {
			var parsed model.Blueprint
			if json.Unmarshal([]byte(raw), &parsed) == nil {
				bp = &parsed
			}
		}
	}
	return filterWorkItems(sortedWorkItems(m), filter, bp), nil
}

func (s *SqliteStore) GetWorkItem(ctx context.Context, gapKey string) (*model.WorkItem, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT gap_key, layer, target_id, rule_id, severity, phase, title, status,
		       owner, milestone, external_ref, blast_radius, points_gain,
		       evidence_file, fix_snippet, acceptance_check, agent_prompt,
		       verification_receipt_json, updated_at
		FROM work_items WHERE gap_key = ?
	`, gapKey)
	wi, err := scanWorkItem(row)
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &wi, nil
}

func (s *SqliteStore) UpdateWorkItem(ctx context.Context, gapKey string, patch WorkItemPatch) (*model.WorkItem, error) {
	wi, err := s.GetWorkItem(ctx, gapKey)
	if err != nil {
		return nil, err
	}
	if patch.Status != nil {
		if err := ValidateManualStatus(*patch.Status); err != nil {
			return nil, err
		}
		wi.Status = *patch.Status
	}
	if patch.Owner != nil {
		wi.Owner = *patch.Owner
	}
	if patch.Milestone != nil {
		wi.Milestone = *patch.Milestone
	}
	if patch.ExternalRef != nil {
		wi.ExternalRef = *patch.ExternalRef
	}
	wi.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if _, err := s.db.ExecContext(ctx, `
		UPDATE work_items SET status=?, owner=?, milestone=?, external_ref=?, updated_at=? WHERE gap_key=?
	`, wi.Status, wi.Owner, wi.Milestone, wi.ExternalRef, wi.UpdatedAt, wi.GapKey); err != nil {
		return nil, err
	}
	return wi, nil
}

func (s *SqliteStore) RecordVerification(ctx context.Context, gapKey string, receipt model.VerificationReceipt) (*model.WorkItem, error) {
	wi, err := s.GetWorkItem(ctx, gapKey)
	if err != nil {
		return nil, err
	}
	applyReceipt(wi, receipt, time.Now().UTC().Format(time.RFC3339))
	if _, err := s.db.ExecContext(ctx, `
		UPDATE work_items SET status=?, verification_receipt_json=?, updated_at=? WHERE gap_key=?
	`, wi.Status, wi.VerificationReceiptJSON, wi.UpdatedAt, wi.GapKey); err != nil {
		return nil, err
	}
	return wi, nil
}

func (s *SqliteStore) SavePin(ctx context.Context, nodeID string, pos model.Position) error {
	now := time.Now().UTC().Format(time.RFC3339)
	b, err := json.Marshal(pos)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO pins (node_id, pos_json, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(node_id) DO UPDATE SET pos_json=excluded.pos_json, updated_at=excluded.updated_at
	`, nodeID, string(b), now)
	return err
}

func (s *SqliteStore) Pins(ctx context.Context) (map[string]model.Position, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	return loadPinsTx(ctx, tx)
}

func loadPinsTx(ctx context.Context, tx *sql.Tx) (map[string]model.Position, error) {
	rows, err := tx.QueryContext(ctx, `SELECT node_id, pos_json FROM pins`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]model.Position)
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var pos model.Position
		if err := json.Unmarshal([]byte(raw), &pos); err == nil {
			out[id] = pos
		}
	}
	return out, rows.Err()
}

func loadWorkItemsTx(ctx context.Context, tx *sql.Tx) (map[string]model.WorkItem, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT gap_key, layer, target_id, rule_id, severity, phase, title, status,
		       owner, milestone, external_ref, blast_radius, points_gain,
		       evidence_file, fix_snippet, acceptance_check, agent_prompt,
		       verification_receipt_json, updated_at
		FROM work_items
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]model.WorkItem)
	for rows.Next() {
		wi, err := scanWorkItem(rows)
		if err != nil {
			return nil, err
		}
		out[wi.GapKey] = wi
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanWorkItem(r rowScanner) (model.WorkItem, error) {
	var wi model.WorkItem
	if err := r.Scan(
		&wi.GapKey, &wi.Layer, &wi.TargetID, &wi.RuleID, &wi.Severity, &wi.Phase, &wi.Title, &wi.Status,
		&wi.Owner, &wi.Milestone, &wi.ExternalRef, &wi.BlastRadius, &wi.PointsGain,
		&wi.EvidenceFile, &wi.FixSnippet, &wi.AcceptanceCheck, &wi.AgentPrompt,
		&wi.VerificationReceiptJSON, &wi.UpdatedAt,
	); err != nil {
		return wi, err
	}
	if wi.VerificationReceiptJSON != "" {
		var rec model.VerificationReceipt
		if json.Unmarshal([]byte(wi.VerificationReceiptJSON), &rec) == nil {
			wi.VerificationReceipt = &rec
		}
	}
	return wi, nil
}
