package graph_test

import (
	"testing"

	"github.com/bismigel/o11y-blueprint/internal/graph"
	"github.com/bismigel/o11y-blueprint/internal/model"
)

func TestAnalyzeBlastRadiusSPOFBlindPathsAndImpact(t *testing.T) {
	bp := &model.Blueprint{
		Project: "shop",
		Journeys: []model.Journey{
			{ID: "checkout", Name: "Checkout", Steps: []string{"web", "api", "db"}},
			{ID: "login", Name: "Login", Steps: []string{"web", "auth", "db"}},
		},
		Nodes: []model.Node{
			{ID: "web", Layer: "app", Service: "web", Obs: model.Observability{REDMetrics: true}},
			{ID: "api", Layer: "app", Service: "api"},
			{ID: "auth", Layer: "app", Service: "auth"},
			{ID: "db", Layer: "infra", RuntimeType: "datastore", Service: "postgres"},
			{ID: "host-1", Layer: "infra", RuntimeType: "host", Label: "worker-01"},
		},
		Edges: []model.Edge{
			{ID: "e1", Layer: "app", From: "web", To: "api", Relation: "calls", TracePropagated: false},
			{ID: "e2", Layer: "app", From: "api", To: "db", Relation: "calls", TracePropagated: false},
			{ID: "e3", Layer: "app", From: "web", To: "auth", Relation: "calls", TracePropagated: true},
			{ID: "e4", Layer: "app", From: "auth", To: "db", Relation: "calls", TracePropagated: true},
			{ID: "e5", Layer: "infra", From: "db", To: "host-1", Relation: "runs_on"},
		},
		Gaps: []model.Gap{
			{ID: "infra:db:infra_metrics", Layer: "infra", TargetID: "db", RuleID: "infra_metrics", Severity: "critical", QuickWin: true, Status: model.StatusOpen},
			{ID: "app:api:red_metrics", Layer: "app", TargetID: "api", RuleID: "red_metrics", Severity: "medium", Status: model.StatusOpen},
		},
	}

	graph.Analyze(bp)

	// db is shared by both checkout & login journeys and has an open critical gap -> must be flagged as SPOF.
	if len(bp.SPOFs) != 1 || bp.SPOFs[0] != "db" {
		t.Fatalf("expected SPOFs=[db], got %v", bp.SPOFs)
	}
	// host-1 backs db -> api/auth -> web => blast radius >= 4
	var hostBlast int
	for _, n := range bp.Nodes {
		if n.ID == "host-1" {
			hostBlast = n.BlastRadius
		}
	}
	if hostBlast < 4 {
		t.Fatalf("expected host-1 blast radius >= 4, got %d", hostBlast)
	}
	// Checkout journey has 2 consecutive blind hops (web->api->db) -> BlindPaths must catch it.
	if len(bp.BlindPaths) == 0 || bp.BlindPaths[0].JourneyID != "checkout" {
		t.Fatalf("expected blind path on checkout journey, got %+v", bp.BlindPaths)
	}
	// SPOF critical quick-win gap on db must outrank medium gap on api.
	if bp.Gaps[0].ImpactScore <= bp.Gaps[1].ImpactScore {
		t.Fatalf("expected db SPOF gap impact (%.1f) > api gap impact (%.1f)", bp.Gaps[0].ImpactScore, bp.Gaps[1].ImpactScore)
	}
}
