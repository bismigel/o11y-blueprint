package scorer_test

import (
	"testing"

	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/scorer"
)

func TestCalculateStrictlyCountsResolvedOnly(t *testing.T) {
	pass := &model.Receipt{Status: "pass", Method: "prom-live"}
	bp := &model.Blueprint{
		Gaps: []model.Gap{
			{ID: "app:1", Layer: "app", Status: model.StatusResolved, Receipt: pass},
			{ID: "app:2", Layer: "app", Status: model.StatusImplemented}, // must NOT count toward score!
			{ID: "infra:1", Layer: "infra", Status: model.StatusResolved, Receipt: pass},
			{ID: "infra:2", Layer: "infra", Status: model.StatusNeedsHuman},
			{ID: "net:1", Layer: "network", Status: model.StatusResolved}, // resolved WITHOUT passing receipt must NOT count!
			{ID: "net:2", Layer: "network", Status: model.StatusRegression},
		},
	}
	sc := scorer.Calculate(bp)
	if sc.TotalChecks != 6 || sc.ResolvedChecks != 2 || sc.ImplementedChecks != 1 || sc.NeedsHumanGaps != 1 {
		t.Fatalf("unexpected counts: %+v", sc)
	}
	if sc.App != 50 || sc.Infra != 50 || sc.Network != 0 || sc.Overall != 33 {
		t.Fatalf("unexpected percentages: %+v", sc)
	}
}
