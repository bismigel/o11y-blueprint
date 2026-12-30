package scorer

import (
	"math"

	"github.com/bismigel/o11y-blueprint/internal/model"
)

// Calculate computes the 0-100% Validated Score strictly from `resolved`
// (runtime-validated) gaps/checks across App, Infra, and Network layers.
// Gaps in `implemented`, `agent_in_progress`, `needs_human`, `open`, or `regression`
// do NOT increase the validated score.
func Calculate(bp *model.Blueprint) model.ScoreSummary {
	if bp == nil {
		return model.ScoreSummary{}
	}

	layerTotal := map[string]int{"app": 0, "infra": 0, "network": 0}
	layerResolved := map[string]int{"app": 0, "infra": 0, "network": 0}

	totalChecks := 0
	resolvedChecks := 0
	implementedChecks := 0
	openGaps := 0
	needsHuman := 0

	for _, g := range bp.Gaps {
		layerTotal[g.Layer]++
		totalChecks++
		switch g.Status {
		case model.StatusResolved:
			if g.Receipt != nil && g.Receipt.Status == "pass" {
				layerResolved[g.Layer]++
				resolvedChecks++
			} else {
				openGaps++
			}
		case model.StatusImplemented:
			implementedChecks++
			openGaps++
		case model.StatusNeedsHuman:
			needsHuman++
			openGaps++
		default:
			openGaps++
		}
	}

	pct := func(num, den int) int {
		if den == 0 {
			return 100
		}
		return int(math.Round(float64(num) * 100.0 / float64(den)))
	}

	return model.ScoreSummary{
		Overall:           pct(resolvedChecks, totalChecks),
		App:               pct(layerResolved["app"], layerTotal["app"]),
		Infra:             pct(layerResolved["infra"], layerTotal["infra"]),
		Network:           pct(layerResolved["network"], layerTotal["network"]),
		TotalChecks:       totalChecks,
		ResolvedChecks:    resolvedChecks,
		ImplementedChecks: implementedChecks,
		OpenGaps:          openGaps,
		NeedsHumanGaps:    needsHuman,
	}
}
