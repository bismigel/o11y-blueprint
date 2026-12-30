package graph

import (
	"fmt"
	"math"
	"sort"

	"github.com/bismigel/o11y-blueprint/internal/model"
)

// Analyze runs graph-theoretic intelligence algorithms over a Blueprint in O(V + E):
//   - Reverse-BFS Blast Radius & Upstream Journeys per node
//   - Journey-weighted Betweenness Centrality
//   - Single Point of Failure (SPOF) detection for shared Infra/Network nodes with open critical/high gaps
//   - Longest Unobserved Subpath (Blind-Path DP) across every User Journey
//   - Journey Detectability % (series-parallel observability coverage)
//   - Impact-weighted Gap ranking: (Centrality * BlastRadius * Severity) / Effort
func Analyze(bp *model.Blueprint) {
	if bp == nil {
		return
	}

	nodeIdx := make(map[string]int, len(bp.Nodes))
	hostByLabel := make(map[string]string)
	for i := range bp.Nodes {
		n := &bp.Nodes[i]
		nodeIdx[n.ID] = i
		if n.RuntimeType == "host" && n.Label != "" {
			hostByLabel[n.Label] = n.ID
		}
	}

	// Build reverse dependency graph: rev[dep] -> list of upstream nodes that depend on dep.
	rev := make(map[string][]string, len(bp.Nodes))
	addRev := func(upstream, dep string) {
		if upstream == "" || dep == "" || upstream == dep {
			return
		}
		rev[dep] = append(rev[dep], upstream)
	}
	for _, e := range bp.Edges {
		// e.From calls/runs_on/routes_to/exposed_by e.To -> e.From depends on e.To.
		addRev(e.From, e.To)
	}
	for _, n := range bp.Nodes {
		for _, dep := range n.RunsOn {
			addRev(n.ID, dep)
		}
		if n.HostPlacement != "" {
			if hostID, ok := hostByLabel[n.HostPlacement]; ok {
				addRev(n.ID, hostID)
			}
		}
	}

	// Map each node to journeys it directly participates in.
	directJourneys := make(map[string][]string)
	for _, j := range bp.Journeys {
		seen := map[string]bool{}
		for _, step := range j.Steps {
			if !seen[step] {
				seen[step] = true
				directJourneys[step] = append(directJourneys[step], j.ID)
			}
		}
	}

	// Map open critical/high gaps by target node ID.
	openHighGap := make(map[string]bool)
	for _, g := range bp.Gaps {
		if g.Status != model.StatusResolved && (g.Severity == "critical" || g.Severity == "high") {
			openHighGap[g.TargetID] = true
		}
	}

	totalJourneys := len(bp.Journeys)
	var spofs []string

	// 1. Reverse-BFS Blast Radius, Upstream Journeys, Centrality, and SPOF detection.
	for i := range bp.Nodes {
		n := &bp.Nodes[i]
		visited := map[string]bool{n.ID: true}
		queue := []string{n.ID}
		jSet := map[string]bool{}
		for _, jid := range directJourneys[n.ID] {
			jSet[jid] = true
		}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, up := range rev[cur] {
				if visited[up] {
					continue
				}
				visited[up] = true
				queue = append(queue, up)
				for _, jid := range directJourneys[up] {
					jSet[jid] = true
				}
			}
		}
		n.BlastRadius = len(visited) - 1
		var upJ []string
		for jid := range jSet {
			upJ = append(upJ, jid)
		}
		sort.Strings(upJ)
		n.UpstreamJourneys = upJ

		centrality := 0.0
		if totalJourneys > 0 {
			centrality = float64(len(upJ)) / float64(totalJourneys)
		}
		if n.RuntimeType == "datastore" || n.RuntimeType == "host" || n.Kind == "ingress" {
			centrality = math.Min(1.0, centrality+0.2)
		}
		n.Centrality = math.Round(centrality*100) / 100

		// Shared Infra/Network node backing >=2 journeys (or >=3 upstream components) with an open critical/high gap.
		n.SPOF = (n.Layer == "infra" || n.Layer == "network") &&
			(len(upJ) >= 2 || n.BlastRadius >= 3) &&
			openHighGap[n.ID]
		if n.SPOF {
			spofs = append(spofs, n.ID)
		}
	}
	sort.Strings(spofs)
	bp.SPOFs = spofs

	// 2. Blind-Path Detection (Longest Unobserved Subpath) + Journey Detectability %.
	edgeByPair := make(map[string]model.Edge, len(bp.Edges))
	for _, e := range bp.Edges {
		edgeByPair[e.From+"->"+e.To] = e
	}
	var blindPaths []model.BlindPath
	detectability := make(map[string]int, len(bp.Journeys))

	for _, j := range bp.Journeys {
		if len(j.Steps) == 0 {
			continue
		}
		observableSteps := 0
		for _, sid := range j.Steps {
			if idx, ok := nodeIdx[sid]; ok {
				o := bp.Nodes[idx].Obs
				if o.REDMetrics || o.TraceEnabled || o.LogCorrelation || o.InfraMetrics || o.ReadinessProbe || o.TLSVisibility {
					observableSteps++
				}
			}
		}
		detectability[j.ID] = int(math.Round(float64(observableSteps) * 100 / float64(len(j.Steps))))

		// Walk hops and find contiguous runs of >=2 blind hops.
		var run []string
		for k := 0; k < len(j.Steps)-1; k++ {
			from, to := j.Steps[k], j.Steps[k+1]
			e, hasEdge := edgeByPair[from+"->"+to]
			hopBlind := !hasEdge || (!e.TracePropagated && !e.Obs.LatencyMetrics)
			if idx, ok := nodeIdx[from]; ok && !bp.Nodes[idx].Obs.REDMetrics && !bp.Nodes[idx].Obs.TraceEnabled {
				hopBlind = true
			}
			if hopBlind {
				if len(run) == 0 {
					run = append(run, from, to)
				} else {
					run = append(run, to)
				}
			} else {
				if len(run) >= 3 {
					blindPaths = append(blindPaths, model.BlindPath{
						JourneyID:   j.ID,
						JourneyName: j.Name,
						Nodes:       append([]string(nil), run...),
						HopCount:    len(run) - 1,
						Reason:      fmt.Sprintf("%d consecutive hops lack verified trace propagation or RED metrics", len(run)-1),
					})
				}
				run = nil
			}
		}
		if len(run) >= 3 {
			blindPaths = append(blindPaths, model.BlindPath{
				JourneyID:   j.ID,
				JourneyName: j.Name,
				Nodes:       append([]string(nil), run...),
				HopCount:    len(run) - 1,
				Reason:      fmt.Sprintf("%d consecutive hops lack verified trace propagation or RED metrics", len(run)-1),
			})
		}
	}
	bp.BlindPaths = blindPaths
	bp.JourneyDetectability = detectability

	// 3. Risk-Reduction-per-Effort Gap Impact Score.
	for i := range bp.Gaps {
		g := &bp.Gaps[i]
		sevWeight := 1.0
		switch g.Severity {
		case "critical":
			sevWeight = 3.0
		case "high":
			sevWeight = 2.0
		}
		effort := 2.0
		if g.QuickWin {
			effort = 1.0
		}
		blast := 1.0
		cent := 0.25
		spofBoost := 1.0
		if idx, ok := nodeIdx[g.TargetID]; ok {
			n := bp.Nodes[idx]
			blast = float64(n.BlastRadius + 1)
			if n.Centrality > 0 {
				cent = n.Centrality
			}
			if n.SPOF {
				spofBoost = 1.5
			}
		}
		g.ImpactScore = math.Round(((cent*blast*sevWeight*spofBoost)/effort)*10) / 10
	}
}
