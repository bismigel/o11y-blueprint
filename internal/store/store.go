package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/bismigel/o11y-blueprint/internal/model"
)

var (
	ErrNotFound          = errors.New("not found")
	ErrInvalidTransition = errors.New("invalid status transition")
)

type WorkItemFilter struct {
	Status   string
	Phase    int
	SPOFOnly bool
}

type WorkItemPatch struct {
	Status      *string `json:"status,omitempty"`
	Owner       *string `json:"owner,omitempty"`
	Milestone   *string `json:"milestone,omitempty"`
	ExternalRef *string `json:"external_ref,omitempty"`
}

type IngestResult struct {
	SnapshotID      int64    `json:"snapshot_id"`
	VerifiedScore   int      `json:"verified_score"`
	ConfiguredScore int      `json:"configured_score"`
	Implemented     []string `json:"implemented,omitempty"`
	Resolved        []string `json:"resolved,omitempty"`
	Regressed       []string `json:"regressed,omitempty"`
}

type GraphStore interface {
	Ingest(ctx context.Context, repoKey string, bp *model.Blueprint, receipts map[string]model.VerificationReceipt) (*IngestResult, error)
	LatestBlueprint(ctx context.Context) (*model.Blueprint, error)
	Snapshots(ctx context.Context, limit int) ([]model.Snapshot, error)
	ListWorkItems(ctx context.Context, filter WorkItemFilter) ([]model.WorkItem, error)
	GetWorkItem(ctx context.Context, gapKey string) (*model.WorkItem, error)
	UpdateWorkItem(ctx context.Context, gapKey string, patch WorkItemPatch) (*model.WorkItem, error)
	RecordVerification(ctx context.Context, gapKey string, receipt model.VerificationReceipt) (*model.WorkItem, error)
	SavePin(ctx context.Context, nodeID string, pos model.Position) error
	Pins(ctx context.Context) (map[string]model.Position, error)
	Close() error
}

// ReconcileWorkItems implements the strict lifecycle:
//   - open -> in_progress -> implemented (static scan sees fix, amber "Needs Runtime Proof")
//   - implemented -> resolved (ONLY when a runtime receipt passes)
//   - resolved -> regression (auto-reopens if a later scan sees gap return or check fails)
func ReconcileWorkItems(
	existing map[string]model.WorkItem,
	gaps []model.Gap,
	receipts map[string]model.VerificationReceipt,
	now string,
) (items []model.WorkItem, implemented, resolved, regressed []string) {
	if now == "" {
		now = time.Now().UTC().Format(time.RFC3339)
	}
	activeGaps := make(map[string]model.Gap, len(gaps))
	for _, g := range gaps {
		if g.Dismissed {
			continue
		}
		activeGaps[g.ID] = g
	}

	next := make(map[string]model.WorkItem, len(existing)+len(activeGaps))

	// 1. Reconcile active gaps from the current static scan.
	for id, g := range activeGaps {
		prev, ok := existing[id]
		wi := model.WorkItem{
			GapKey:          g.ID,
			Layer:           g.Layer,
			TargetID:        g.TargetID,
			RuleID:          g.RuleID,
			Severity:        g.Severity,
			Phase:           g.Phase,
			Title:           g.Title,
			Status:          model.StatusOpen,
			BlastRadius:     g.BlastRadius,
			PointsGain:      g.PointsGain,
			EvidenceFile:    g.EvidenceFile,
			FixSnippet:      g.FixSnippet,
			AcceptanceCheck: g.AcceptanceCheck,
			AgentPrompt:     g.AgentPrompt,
			UpdatedAt:       now,
		}
		if ok {
			wi.Owner = prev.Owner
			wi.Milestone = prev.Milestone
			wi.ExternalRef = prev.ExternalRef
			wi.VerificationReceiptJSON = prev.VerificationReceiptJSON
			wi.VerificationReceipt = prev.VerificationReceipt
			switch prev.Status {
			case model.StatusResolved, model.StatusImplemented:
				wi.Status = model.StatusRegression
				regressed = append(regressed, id)
			case model.StatusInProgress, model.StatusRegression:
				wi.Status = prev.Status
			default:
				wi.Status = model.StatusOpen
			}
		}
		if r, hasR := receipts[id]; hasR {
			applyReceipt(&wi, r, now)
			if r.Status == "pass" && wi.Status == model.StatusResolved {
				resolved = append(resolved, id)
			} else if r.Status == "fail" && ok && prev.Status == model.StatusResolved {
				wi.Status = model.StatusRegression
				regressed = append(regressed, id)
			}
		}
		next[id] = wi
	}

	// 2. Reconcile previously tracked items that disappeared from the static scan.
	for id, prev := range existing {
		if _, stillActive := activeGaps[id]; stillActive {
			continue
		}
		wi := prev
		wi.UpdatedAt = now
		if r, hasR := receipts[id]; hasR {
			applyReceipt(&wi, r, now)
			if r.Status == "pass" {
				if prev.Status != model.StatusResolved {
					resolved = append(resolved, id)
				}
			} else if r.Status == "fail" {
				wi.Status = model.StatusRegression
				regressed = append(regressed, id)
			}
		} else {
			// Static scan no longer reports the gap, but no passing runtime proof exists yet:
			// strictly transition to `implemented` (amber "Needs Runtime Proof"), NOT `resolved`.
			if prev.Status != model.StatusResolved {
				if prev.Status != model.StatusImplemented {
					implemented = append(implemented, id)
				}
				wi.Status = model.StatusImplemented
			}
		}
		next[id] = wi
	}

	items = make([]model.WorkItem, 0, len(next))
	for _, wi := range next {
		items = append(items, wi)
	}
	return items, implemented, resolved, regressed
}

func applyReceipt(wi *model.WorkItem, r model.VerificationReceipt, now string) {
	if r.CheckedAt == "" {
		r.CheckedAt = now
	}
	r.GapKey = wi.GapKey
	b, _ := json.Marshal(r)
	wi.VerificationReceiptJSON = string(b)
	rc := r
	wi.VerificationReceipt = &rc
	wi.UpdatedAt = now
	switch r.Status {
	case "pass":
		wi.Status = model.StatusResolved
	case "fail":
		if wi.Status == model.StatusResolved || wi.Status == model.StatusImplemented {
			wi.Status = model.StatusRegression
		}
	}
}

func ValidateManualStatus(status string) error {
	switch status {
	case model.StatusOpen, model.StatusInProgress, model.StatusImplemented, model.StatusRegression:
		return nil
	case model.StatusResolved:
		return fmt.Errorf("%w: resolved status requires a passing runtime verification receipt", ErrInvalidTransition)
	default:
		return fmt.Errorf("%w: unknown status %q", ErrInvalidTransition, status)
	}
}
