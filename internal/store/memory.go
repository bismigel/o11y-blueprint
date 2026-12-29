package store

import (
	"context"
	"encoding/json"
	"sort"
	"sync"
	"time"

	"github.com/bismigel/o11y-blueprint/internal/model"
)

type MemoryStore struct {
	mu        sync.RWMutex
	blueprint *model.Blueprint
	snapshots []model.Snapshot
	workItems map[string]model.WorkItem
	pins      map[string]model.Position
	nextSnap  int64
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		workItems: make(map[string]model.WorkItem),
		pins:      make(map[string]model.Position),
		nextSnap:  1,
	}
}

func (m *MemoryStore) Ingest(_ context.Context, repoKey string, bp *model.Blueprint, receipts map[string]model.VerificationReceipt) (*IngestResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339)

	items, impl, res, reg := ReconcileWorkItems(m.workItems, bp.Gaps, receipts, now)
	m.workItems = make(map[string]model.WorkItem, len(items))
	for _, it := range items {
		m.workItems[it.GapKey] = it
	}

	cp := cloneBlueprint(bp)
	cp.WorkItems = sortedWorkItems(m.workItems)
	applyPinsToBlueprint(cp, m.pins)
	m.blueprint = cp

	vScore, cScore, appS, infraS, netS := extractScores(cp)
	snap := model.Snapshot{
		ID:              m.nextSnap,
		RepoKey:         repoKey,
		CreatedAt:       now,
		VerifiedScore:   vScore,
		ConfiguredScore: cScore,
		AppScore:        appS,
		InfraScore:      infraS,
		NetworkScore:    netS,
		OpenGaps:        countOpen(items),
	}
	m.nextSnap++
	m.snapshots = append(m.snapshots, snap)

	return &IngestResult{
		SnapshotID:      snap.ID,
		VerifiedScore:   vScore,
		ConfiguredScore: cScore,
		Implemented:     impl,
		Resolved:        res,
		Regressed:       reg,
	}, nil
}

func (m *MemoryStore) LatestBlueprint(_ context.Context) (*model.Blueprint, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.blueprint == nil {
		return nil, nil
	}
	cp := cloneBlueprint(m.blueprint)
	cp.WorkItems = sortedWorkItems(m.workItems)
	applyPinsToBlueprint(cp, m.pins)
	return cp, nil
}

func (m *MemoryStore) Snapshots(_ context.Context, limit int) ([]model.Snapshot, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := append([]model.Snapshot(nil), m.snapshots...)
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out, nil
}

func (m *MemoryStore) ListWorkItems(_ context.Context, filter WorkItemFilter) ([]model.WorkItem, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return filterWorkItems(sortedWorkItems(m.workItems), filter, m.blueprint), nil
}

func (m *MemoryStore) GetWorkItem(_ context.Context, gapKey string) (*model.WorkItem, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	wi, ok := m.workItems[gapKey]
	if !ok {
		return nil, ErrNotFound
	}
	return &wi, nil
}

func (m *MemoryStore) UpdateWorkItem(_ context.Context, gapKey string, patch WorkItemPatch) (*model.WorkItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	wi, ok := m.workItems[gapKey]
	if !ok {
		return nil, ErrNotFound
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
	m.workItems[gapKey] = wi
	return &wi, nil
}

func (m *MemoryStore) RecordVerification(_ context.Context, gapKey string, receipt model.VerificationReceipt) (*model.WorkItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	wi, ok := m.workItems[gapKey]
	if !ok {
		return nil, ErrNotFound
	}
	applyReceipt(&wi, receipt, time.Now().UTC().Format(time.RFC3339))
	m.workItems[gapKey] = wi
	return &wi, nil
}

func (m *MemoryStore) SavePin(_ context.Context, nodeID string, pos model.Position) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pins[nodeID] = pos
	return nil
}

func (m *MemoryStore) Pins(_ context.Context) (map[string]model.Position, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]model.Position, len(m.pins))
	for k, v := range m.pins {
		out[k] = v
	}
	return out, nil
}

func (m *MemoryStore) Close() error { return nil }

func cloneBlueprint(bp *model.Blueprint) *model.Blueprint {
	b, _ := json.Marshal(bp)
	var cp model.Blueprint
	_ = json.Unmarshal(b, &cp)
	return &cp
}

func sortedWorkItems(items map[string]model.WorkItem) []model.WorkItem {
	out := make([]model.WorkItem, 0, len(items))
	for _, it := range items {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Phase != out[j].Phase {
			return out[i].Phase < out[j].Phase
		}
		if out[i].BlastRadius != out[j].BlastRadius {
			return out[i].BlastRadius > out[j].BlastRadius
		}
		return out[i].GapKey < out[j].GapKey
	})
	return out
}

func filterWorkItems(items []model.WorkItem, f WorkItemFilter, bp *model.Blueprint) []model.WorkItem {
	spofSet := map[string]bool{}
	if bp != nil && bp.GraphMetrics != nil {
		for _, id := range bp.GraphMetrics.SPOFs {
			spofSet[id] = true
		}
	}
	out := make([]model.WorkItem, 0, len(items))
	for _, it := range items {
		if f.Status != "" && it.Status != f.Status {
			continue
		}
		if f.Phase > 0 && it.Phase != f.Phase {
			continue
		}
		if f.SPOFOnly && !spofSet[it.TargetID] {
			continue
		}
		out = append(out, it)
	}
	return out
}

func applyPinsToBlueprint(bp *model.Blueprint, pins map[string]model.Position) {
	if bp == nil || len(pins) == 0 {
		return
	}
	for _, layer := range bp.Layers {
		for _, n := range layer.Nodes {
			if pos, ok := pins[n.ID]; ok {
				n.Pos = pos
				n.Pinned = true
			}
		}
	}
}

func extractScores(bp *model.Blueprint) (verified, configured, app, infra, net int) {
	if bp == nil || bp.Scores == nil {
		return 0, 0, 0, 0, 0
	}
	return bp.Scores.VerifiedScore, bp.Scores.ConfiguredScore, bp.Scores.Layers.App, bp.Scores.Layers.Infra, bp.Scores.Layers.Network
}

func countOpen(items []model.WorkItem) int {
	n := 0
	for _, it := range items {
		if it.Status != model.StatusResolved {
			n++
		}
	}
	return n
}
