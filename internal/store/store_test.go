package store_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/store"
)

func TestStoreMultiProjectGraphCRUDAndLifecycle(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "workspace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Create Project A with nodes, edges, and gaps
	if _, err := st.EnsureProject(ctx, "proj-a", "Project A", "Notes A"); err != nil {
		t.Fatal(err)
	}
	if err := st.SwitchProject(ctx, "proj-a"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertNode(ctx, model.Node{ID: "n1", Layer: "app", Label: "API"}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertNode(ctx, model.Node{ID: "n2", Layer: "infra", Label: "DB"}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertEdge(ctx, model.Edge{ID: "e1", Layer: "app", From: "n1", To: "n2", Relation: "calls"}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertGap(ctx, model.Gap{ID: "g1", Layer: "app", TargetID: "n1", RuleID: "red_metrics", Severity: "high", Title: "RED"}); err != nil {
		t.Fatal(err)
	}

	// Test gap lifecycle: open -> agent_in_progress -> reset to open -> resolved -> regression
	if _, err := st.SetAgentInProgress(ctx, "g1", "branch:o11y/fix-g1"); err != nil {
		t.Fatal(err)
	}
	if g, err := st.ResetGapToOpen(ctx, "g1"); err != nil || g.Status != model.StatusOpen || g.PRURL != "" {
		t.Fatalf("ResetGapToOpen failed: %+v err=%v", g, err)
	}
	if g, err := st.RecordReceipt(ctx, "g1", model.Receipt{Status: "pass", Method: "prom-live"}); err != nil || g.Status != model.StatusResolved {
		t.Fatalf("expected resolved, got %+v err=%v", g, err)
	}
	if g, err := st.RecordReceipt(ctx, "g1", model.Receipt{Status: "fail", Method: "prom-live"}); err != nil || g.Status != model.StatusRegression {
		t.Fatalf("expected regression, got %+v err=%v", g, err)
	}

	// Switch to Project B and verify state isolation
	if _, err := st.EnsureProject(ctx, "proj-b", "Project B", "Notes B"); err != nil {
		t.Fatal(err)
	}
	if err := st.SwitchProject(ctx, "proj-b"); err != nil {
		t.Fatal(err)
	}
	bpB, _ := st.LoadBlueprint(ctx)
	if len(bpB.Nodes) != 0 {
		t.Fatalf("expected isolated empty proj-b, got %d nodes", len(bpB.Nodes))
	}

	// Switch back to Project A and verify nodes/edges/gaps restored + DeleteNode cleans edges
	if err := st.SwitchProject(ctx, "proj-a"); err != nil {
		t.Fatal(err)
	}
	bpA, _ := st.LoadBlueprint(ctx)
	if len(bpA.Nodes) != 2 || len(bpA.Edges) != 1 {
		t.Fatalf("expected proj-a restored (2 nodes, 1 edge), got %d/%d", len(bpA.Nodes), len(bpA.Edges))
	}
	if err := st.DeleteNode(ctx, "n2"); err != nil {
		t.Fatal(err)
	}
	bpA2, _ := st.LoadBlueprint(ctx)
	if len(bpA2.Nodes) != 1 || len(bpA2.Edges) != 0 {
		t.Fatalf("expected DeleteNode to clean dangling edges, got %d nodes / %d edges", len(bpA2.Nodes), len(bpA2.Edges))
	}
}
