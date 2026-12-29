package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/bismigel/o11y-blueprint/internal/model"
)

func TestStrictLifecycleMemoryAndSqlite(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "workspace.db")
	sq, err := OpenSqlite(dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer sq.Close()

	stores := []struct {
		name string
		st   GraphStore
	}{
		{"memory", NewMemoryStore()},
		{"sqlite", sq},
	}

	gap := model.Gap{
		ID: "app:checkout-api:errors", Layer: "app", TargetID: "checkout-api",
		RuleID: "errors", Severity: "critical", Phase: 2, Title: "Instrument error counter",
		BlastRadius: 3, PointsGain: 5,
	}

	for _, tc := range stores {
		t.Run(tc.name, func(t *testing.T) {
			bp1 := &model.Blueprint{
				Version: "2.0", Project: "demo",
				Layers: map[string]*model.Layer{
					"app":     {Nodes: []*model.Node{{ID: "checkout-api", Layer: "app", Label: "checkout-api"}}},
					"infra":   {Nodes: []*model.Node{}},
					"network": {Nodes: []*model.Node{}},
				},
				Gaps:   []model.Gap{gap},
				Scores: &model.Scores{VerifiedScore: 40, ConfiguredScore: 40},
			}

			// 1. Initial ingest -> open
			if _, err := tc.st.Ingest(ctx, "demo", bp1, nil); err != nil {
				t.Fatalf("ingest 1: %v", err)
			}
			wi, err := tc.st.GetWorkItem(ctx, gap.ID)
			if err != nil || wi.Status != model.StatusOpen {
				t.Fatalf("expected open, got %+v err=%v", wi, err)
			}

			// Manual transition to resolved must be rejected without a runtime receipt.
			resStr := model.StatusResolved
			if _, err := tc.st.UpdateWorkItem(ctx, gap.ID, WorkItemPatch{Status: &resStr}); !errors.Is(err, ErrInvalidTransition) {
				t.Fatalf("expected ErrInvalidTransition for manual resolved, got %v", err)
			}

			// 2. Static scan no longer reports gap, no runtime receipt -> implemented (NOT resolved!)
			bpFixed := &model.Blueprint{
				Version: "2.0", Project: "demo",
				Layers: bp1.Layers,
				Gaps:   []model.Gap{},
				Scores: &model.Scores{VerifiedScore: 40, ConfiguredScore: 60},
			}
			r2, err := tc.st.Ingest(ctx, "demo", bpFixed, nil)
			if err != nil {
				t.Fatalf("ingest 2: %v", err)
			}
			if len(r2.Implemented) != 1 || len(r2.Resolved) != 0 {
				t.Fatalf("expected implemented=1 resolved=0, got %+v", r2)
			}
			wi, _ = tc.st.GetWorkItem(ctx, gap.ID)
			if wi.Status != model.StatusImplemented {
				t.Fatalf("expected implemented, got %s", wi.Status)
			}

			// 3. Passing runtime receipt -> resolved
			wi, err = tc.st.RecordVerification(ctx, gap.ID, model.VerificationReceipt{
				Method: "prom-live", Target: "checkout-api", Status: "pass", EvidenceOutput: "errors_total=12",
			})
			if err != nil || wi.Status != model.StatusResolved || wi.VerificationReceiptJSON == "" {
				t.Fatalf("expected resolved with receipt, got %+v err=%v", wi, err)
			}

			// 4. Gap reappears on later ingest -> regression
			r3, err := tc.st.Ingest(ctx, "demo", bp1, nil)
			if err != nil {
				t.Fatalf("ingest 3: %v", err)
			}
			if len(r3.Regressed) != 1 {
				t.Fatalf("expected regression, got %+v", r3)
			}
			wi, _ = tc.st.GetWorkItem(ctx, gap.ID)
			if wi.Status != model.StatusRegression {
				t.Fatalf("expected regression, got %s", wi.Status)
			}

			// Pin persistence
			pos := model.Position{X: 333, Y: 444, W: 210, H: 88}
			if err := tc.st.SavePin(ctx, "checkout-api", pos); err != nil {
				t.Fatalf("save pin: %v", err)
			}
			latest, err := tc.st.LatestBlueprint(ctx)
			if err != nil || !latest.Layers["app"].Nodes[0].Pinned || latest.Layers["app"].Nodes[0].Pos.X != 333 {
				t.Fatalf("expected persisted pin on latest blueprint, got %+v", latest.Layers["app"].Nodes[0])
			}
		})
	}
}
