package graph

import (
	"fmt"
	"sort"
	"strings"

	"github.com/bismigel/o11y-blueprint/internal/model"
)

// Link builds cross-layer arcs (app->runs_on->infra, infra->runs_on->host,
// app_edge->routes_via->network, infra->exposed_by->network) into bp.Graph.Arcs.
func Link(bp *model.Blueprint) {
	if bp == nil || bp.Layers == nil {
		return
	}
	byID := map[string]*model.Node{}
	for _, layerName := range []string{"app", "infra", "network"} {
		layer := bp.Layers[layerName]
		if layer == nil {
			continue
		}
		for _, n := range layer.Nodes {
			byID[n.ID] = n
		}
	}

	var arcs []model.Arc
	seen := map[string]bool{}
	addArc := func(from, to, rel, layer, edgeID string, ev map[string]string) {
		if from == "" || to == "" || from == to {
			return
		}
		if byID[from] == nil || byID[to] == nil {
			return
		}
		id := fmt.Sprintf("arc:%s:%s:%s:%s", from, to, rel, edgeID)
		if seen[id] {
			return
		}
		seen[id] = true
		arcs = append(arcs, model.Arc{
			ID:           id,
			From:         from,
			To:           to,
			RelationType: rel,
			Layer:        layer,
			EdgeID:       edgeID,
			Evidence:     ev,
		})
	}

	netNodes := []*model.Node{}
	if nl := bp.Layers["network"]; nl != nil {
		netNodes = nl.Nodes
	}

	// Infer network_via on app edges if not already populated.
	if al := bp.Layers["app"]; al != nil {
		for _, e := range al.Edges {
			if len(e.NetworkVia) == 0 {
				target := byID[e.To]
				for _, nn := range netNodes {
					if nn.Kind == "service" && target != nil && matchesNode(nn, target) {
						e.NetworkVia = append(e.NetworkVia, nn.ID)
					}
				}
			}
		}
	}

	// Layer edges -> arcs
	for _, layerName := range []string{"app", "infra", "network"} {
		layer := bp.Layers[layerName]
		if layer == nil {
			continue
		}
		for _, e := range layer.Edges {
			if e.Relation == "policy_support" {
				continue
			}
			rel := e.Relation
			if rel == "" {
				switch layerName {
				case "app":
					rel = "calls"
				case "network":
					rel = "routes_to"
				default:
					rel = "depends_on"
				}
			}
			addArc(e.From, e.To, rel, layerName, e.ID, e.Evidence)
			if layerName == "app" {
				for _, via := range e.NetworkVia {
					addArc(e.From, via, "routes_via", "app", e.ID, e.Evidence)
				}
			}
		}
	}

	// app -> runs_on -> infra and infra -> runs_on -> host
	if al := bp.Layers["app"]; al != nil {
		for _, n := range al.Nodes {
			for _, t := range n.RunsOn {
				addArc(n.ID, t, "runs_on", "app", "", nil)
			}
		}
	}
	if il := bp.Layers["infra"]; il != nil {
		for _, n := range il.Nodes {
			for _, t := range n.RunsOn {
				addArc(n.ID, t, "runs_on", "infra", "", nil)
			}
			// infra -> exposed_by -> network
			for _, nn := range netNodes {
				if (nn.Kind == "service" && matchesNode(nn, n)) || (nn.Kind == "ingress" && hasBackend(nn, n)) {
					addArc(n.ID, nn.ID, "exposed_by", "infra", "", nil)
				}
			}
		}
	}

	sort.Slice(arcs, func(i, j int) bool { return arcs[i].ID < arcs[j].ID })
	bp.Graph = model.GraphData{Arcs: arcs}
}

// Analyze computes blast_radius, upstream_journeys, spof, and blind_paths.
func Analyze(bp *model.Blueprint) {
	if bp == nil || bp.Layers == nil {
		return
	}
	nodeLayer := map[string]string{}
	byID := map[string]*model.Node{}
	for _, layerName := range []string{"app", "infra", "network"} {
		layer := bp.Layers[layerName]
		if layer == nil {
			continue
		}
		for _, n := range layer.Nodes {
			nodeLayer[n.ID] = layerName
			byID[n.ID] = n
		}
	}

	adj := map[string][]model.Arc{}
	rev := map[string][]string{}
	for _, a := range bp.Graph.Arcs {
		adj[a.From] = append(adj[a.From], a)
		rev[a.To] = append(rev[a.To], a.From)
	}

	// Build journey reachability.
	journeys := bp.Journeys
	if len(journeys) == 0 {
		// Synthesize virtual journeys from app entrypoints (nodes with no incoming app calls)
		// so blast_radius and blind_paths still work on raw scans.
		if al := bp.Layers["app"]; al != nil {
			hasInApp := map[string]bool{}
			for _, e := range al.Edges {
				hasInApp[e.To] = true
			}
			for _, n := range al.Nodes {
				if !hasInApp[n.ID] {
					journeys = append(journeys, model.Journey{ID: "entry-" + n.ID, Name: n.Label, Tier: 1, Steps: []string{n.ID}})
				}
			}
		}
	}

	journeyReach := map[string]map[string]bool{}
	for _, j := range journeys {
		seen := map[string]bool{}
		stack := append([]string(nil), j.Steps...)
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if seen[cur] || byID[cur] == nil {
				continue
			}
			seen[cur] = true
			for _, a := range adj[cur] {
				stack = append(stack, a.To)
			}
		}
		journeyReach[j.ID] = seen
	}

	// Index active gaps by target.
	gapsByTarget := map[string][]model.Gap{}
	for _, g := range bp.Gaps {
		if g.Dismissed || g.Verified {
			continue
		}
		gapsByTarget[g.TargetID] = append(gapsByTarget[g.TargetID], g)
	}

	metrics := &model.GraphMetrics{
		Nodes:      map[string]model.NodeMetrics{},
		SPOFs:      []string{},
		BlindPaths: []model.BlindPath{},
	}

	for id, layerName := range nodeLayer {
		// Upstream nodes via reverse BFS.
		anc := map[string]bool{}
		stack := append([]string(nil), rev[id]...)
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if anc[cur] || cur == id {
				continue
			}
			anc[cur] = true
			for _, p := range rev[cur] {
				stack = append(stack, p)
			}
		}
		upNodes := make([]string, 0, len(anc))
		for u := range anc {
			upNodes = append(upNodes, u)
		}
		sort.Strings(upNodes)

		var upJourneys []string
		for _, j := range journeys {
			if journeyReach[j.ID][id] {
				upJourneys = append(upJourneys, j.ID)
			}
		}
		sort.Strings(upJourneys)

		// Direct fan-in count.
		fanInSet := map[string]bool{}
		for _, p := range rev[id] {
			fanInSet[p] = true
		}

		// SPOF: shared infra or network node with >= 2 upstream journeys (or >= 2 upstream app callers)
		// AND at least one critical gap on itself or an attached edge.
		isSPOF := false
		if layerName == "infra" || layerName == "network" {
			shared := len(upJourneys) >= 2 || len(fanInSet) >= 2
			hasCrit := false
			for _, g := range gapsByTarget[id] {
				if g.Severity == "critical" {
					hasCrit = true
					break
				}
			}
			if !hasCrit {
				// Also check attached network/app edges targeting or leaving this node.
				for _, a := range bp.Graph.Arcs {
					if a.EdgeID != "" && (a.From == id || a.To == id) {
						for _, g := range gapsByTarget[a.EdgeID] {
							if g.Severity == "critical" {
								hasCrit = true
								break
							}
						}
					}
					if hasCrit {
						break
					}
				}
			}
			if shared && hasCrit {
				isSPOF = true
				metrics.SPOFs = append(metrics.SPOFs, id)
			}
		}

		blast := len(upNodes) + len(upJourneys)
		if blast == 0 {
			blast = 1
		}
		metrics.Nodes[id] = model.NodeMetrics{
			BlastRadius:      blast,
			DirectFanIn:      len(fanInSet),
			UpstreamJourneys: upJourneys,
			UpstreamNodes:    upNodes,
			SPOF:             isSPOF,
		}
	}
	sort.Strings(metrics.SPOFs)

	// Bounded blind paths: paths from each journey entrypoint with >= 2 consecutive observability breaks.
	nodeHasBreak := func(id string) (model.BlindPathBreak, bool) {
		gs := gapsByTarget[id]
		if len(gs) == 0 {
			return model.BlindPathBreak{}, false
		}
		best := gs[0]
		for _, g := range gs[1:] {
			if sevRank(g.Severity) > sevRank(best.Severity) {
				best = g
			}
		}
		return model.BlindPathBreak{TargetID: id, RuleID: best.RuleID, Title: best.Title}, true
	}

	for _, j := range journeys {
		if len(j.Steps) == 0 {
			continue
		}
		start := j.Steps[0]
		if byID[start] == nil {
			continue
		}
		var found *model.BlindPath
		var dfs func(cur string, path []string, breaks []model.BlindPathBreak, consec int, visited map[string]bool)
		dfs = func(cur string, path []string, breaks []model.BlindPathBreak, consec int, visited map[string]bool) {
			if found != nil || len(path) > 6 {
				return
			}
			b, hasB := nodeHasBreak(cur)
			nextBreaks := breaks
			nextConsec := 0
			if hasB {
				nextBreaks = append(append([]model.BlindPathBreak(nil), breaks...), b)
				nextConsec = consec + 1
			}
			if nextConsec >= 2 && len(path) >= 2 {
				found = &model.BlindPath{
					JourneyID: j.ID,
					Nodes:     append([]string(nil), path...),
					Breaks:    nextBreaks,
				}
				return
			}
			for _, a := range adj[cur] {
				if visited[a.To] {
					continue
				}
				visited[a.To] = true
				dfs(a.To, append(path, a.To), nextBreaks, nextConsec, visited)
				delete(visited, a.To)
				if found != nil {
					return
				}
			}
		}
		vis := map[string]bool{start: true}
		dfs(start, []string{start}, nil, 0, vis)
		if found != nil {
			metrics.BlindPaths = append(metrics.BlindPaths, *found)
		}
	}

	bp.GraphMetrics = metrics
}

func matchesNode(netNode, target *model.Node) bool {
	if netNode.Identity != nil && target.Identity != nil {
		if netNode.Identity.Namespace != "" && target.Identity.Namespace != "" && netNode.Identity.Namespace != target.Identity.Namespace {
			return false
		}
		if len(netNode.Identity.Selectors) > 0 && len(target.Identity.Labels) > 0 {
			allMatch := true
			for k, v := range netNode.Identity.Selectors {
				if target.Identity.Labels[k] != v {
					allMatch = false
					break
				}
			}
			if allMatch {
				return true
			}
		}
	}
	return strings.EqualFold(netNode.Service, target.Service)
}

func hasBackend(netNode, target *model.Node) bool {
	if netNode.Identity == nil {
		return false
	}
	for _, b := range netNode.Identity.Backends {
		if strings.EqualFold(b, target.Service) {
			return true
		}
	}
	return false
}

func sevRank(s string) int {
	switch s {
	case "critical":
		return 4
	case "high":
		return 3
	case "medium":
		return 2
	default:
		return 1
	}
}
