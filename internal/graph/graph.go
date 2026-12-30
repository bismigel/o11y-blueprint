package graph

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/probes"
)

// Build fuses the 3 parallel layer probes via a canonical service linker,
// builds User Journeys with backing Infra and Network hops (falling back to
// Infra host-to-host flows when journeys are absent), and detects all gaps.
func Build(raw *probes.RawDiscovery) *model.Blueprint {
	now := time.Now().UTC().Format(time.RFC3339)

	// Index infra nodes and apply Pod.spec.nodeName placements -> host runs_on.
	infraNodes := append([]model.Node(nil), raw.InfraNodes...)
	hostByName := map[string]string{}
	for _, n := range infraNodes {
		if n.RuntimeType == "host" {
			hostByName[n.Service] = n.ID
			hostByName[strings.ToLower(n.Label)] = n.ID
		}
	}
	for i := range infraNodes {
		n := &infraNodes[i]
		var hosts []string
		if n.HostPlacement != "" {
			hosts = append(hosts, n.HostPlacement)
		}
		for _, p := range raw.Placements {
			nsOK := p.Namespace == "" || n.Namespace == "" || p.Namespace == n.Namespace
			if !nsOK {
				continue
			}
			cnpgMatch := p.OwnerKind == "cluster" && n.RuntimeType == "datastore" &&
				(strings.Contains(p.OwnerName, "pg") || strings.Contains(p.OwnerName, "postgres")) &&
				(strings.Contains(n.Service, "pg") || strings.Contains(n.Service, "postgres"))
			if (p.OwnerKind == n.Kind && p.OwnerName == n.Service) || cnpgMatch {
				hosts = appendUnique(hosts, p.NodeName)
			}
		}
		if len(hosts) > 0 {
			sort.Strings(hosts)
			n.HostPlacement = strings.Join(hosts, ", ")
			for _, h := range hosts {
				if hid, ok := hostByName[probes.Slug(h)]; ok {
					n.RunsOn = appendUnique(n.RunsOn, hid)
				} else if hid, ok := hostByName[strings.ToLower(h)]; ok {
					n.RunsOn = appendUnique(n.RunsOn, hid)
				}
			}
		}
	}

	// Link App -> Infra (canonical service name, label, container image, or primary app deployment match).
	appNodes := append([]model.Node(nil), raw.AppNodes...)
	appByID := map[string]*model.Node{}
	projSlug := probes.Slug(raw.Project)
	for i := range appNodes {
		appByID[appNodes[i].ID] = &appNodes[i]
		for _, in := range infraNodes {
			if in.RuntimeType == "host" || in.RuntimeType == "external" {
				continue
			}
			imgMatch := false
			if in.Identity != nil {
				for _, img := range in.Identity.Images {
					low := strings.ToLower(img)
					if strings.Contains(low, appNodes[i].Service+"-app") || strings.Contains(low, "/"+appNodes[i].Service+":") || strings.Contains(low, "/"+appNodes[i].Service+"@") {
						imgMatch = true
						break
					}
				}
			}
			primaryAppFallback := appNodes[i].Service == projSlug && in.Service == "app"
			if !primaryAppFallback && appNodes[i].Service == "app" && (in.Service == "app" || in.Service == "backend" || in.Service == projSlug) &&
				in.RuntimeType != "datastore" && in.RuntimeType != "collector" && in.RuntimeType != "host" && in.RuntimeType != "external" {
				primaryAppFallback = true
			}
			if in.Service == appNodes[i].Service || imgMatch || primaryAppFallback || (in.Identity != nil && (in.Identity.Labels["app"] == appNodes[i].Service || in.Identity.Labels["app.kubernetes.io/name"] == appNodes[i].Service)) {
				appNodes[i].RunsOn = appendUnique(appNodes[i].RunsOn, in.ID)
			}
		}
	}

	// Index infra by canonical name for resolving app outbound calls.
	infraByName := map[string]model.Node{}
	for _, n := range infraNodes {
		infraByName[n.ID] = n
		infraByName[n.Service] = n
		isPg := n.RuntimeType == "datastore" && (strings.Contains(n.Service, "pg") || strings.Contains(n.Service, "postgres"))
		isRedis := strings.Contains(n.Service, "redis") || strings.Contains(n.Service, "valkey") || n.Service == "cache"
		for _, p := range n.Ports {
			if p == 6379 {
				isRedis = true
			}
		}
		if n.RuntimeType == "datastore" && n.Identity != nil {
			for _, img := range n.Identity.Images {
				low := strings.ToLower(img)
				if strings.Contains(low, "postgres") {
					isPg = true
				}
				if strings.Contains(low, "redis") || strings.Contains(low, "valkey") {
					isRedis = true
				}
			}
		}
		if isPg {
			if _, ok := infraByName["postgres"]; !ok {
				infraByName["postgres"] = n
			}
		}
		if isRedis {
			if _, ok := infraByName["redis"]; !ok {
				infraByName["redis"] = n
			}
			if _, ok := infraByName["redis-queue"]; !ok {
				infraByName["redis-queue"] = n
			}
		}
	}

	// Build edges across all 3 layers.
	var edges []model.Edge
	edgeSeen := map[string]bool{}
	addEdge := func(e model.Edge) {
		if e.From == "" || e.To == "" || e.From == e.To || edgeSeen[e.ID] {
			return
		}
		edgeSeen[e.ID] = true
		edges = append(edges, e)
	}

	// App calls (from static code + K8s Deployment env service links).
	allCalls := append(append([]probes.AppCall(nil), raw.AppCalls...), raw.InfraEnvCalls...)
	for _, c := range allCalls {
		fromID := c.From
		if _, ok := appByID[fromID]; !ok {
			if in, ok := infraByName[fromID]; ok {
				fromID = in.ID
			} else {
				continue
			}
		}
		targetID := ""
		if t, ok := appByID[probes.Slug(c.Dest)]; ok {
			targetID = t.ID
		} else if t, ok := infraByName[probes.Slug(c.Dest)]; ok {
			targetID = t.ID
		} else {
			extID := fmt.Sprintf("infra-%s-%s", c.Protocol, probes.Slug(c.Dest))
			if _, ok := infraByName[extID]; !ok {
				ext := model.Node{
					ID: extID, Layer: "infra", Label: c.Dest, Service: probes.Slug(c.Dest),
					Kind: c.Protocol, Platform: "external", RuntimeType: "external",
					Obs: model.Observability{Evidence: map[string]string{}},
				}
				infraNodes = append(infraNodes, ext)
				infraByName[extID] = ext
			}
			targetID = extID
		}
		addEdge(model.Edge{
			ID: fmt.Sprintf("edge-%s-%s-%s", probes.Slug(fromID), probes.Slug(targetID), probes.Slug(c.Protocol)),
			Layer: "app", From: fromID, To: targetID, Protocol: c.Protocol, Relation: "calls",
			TLS: c.TLS, TracePropagated: c.TracePropagated, TargetURL: c.TargetURL, Evidence: c.Evidence,
			Obs: model.Observability{Evidence: map[string]string{}},
		})
	}

	// App -> Infra and Infra -> Host runs_on edges
	for _, a := range appNodes {
		for _, target := range a.RunsOn {
			addEdge(model.Edge{
				ID: fmt.Sprintf("edge-%s-%s-runs-on", probes.Slug(a.ID), probes.Slug(target)),
				Layer: "infra", From: a.ID, To: target, Protocol: "runs_on", Relation: "runs_on",
				Obs: model.Observability{Evidence: map[string]string{}},
			})
		}
	}
	for _, in := range infraNodes {
		for _, target := range in.RunsOn {
			addEdge(model.Edge{
				ID: fmt.Sprintf("edge-%s-%s-runs-on", probes.Slug(in.ID), probes.Slug(target)),
				Layer: "infra", From: in.ID, To: target, Protocol: "runs_on", Relation: "runs_on",
				Obs: model.Observability{Evidence: map[string]string{}},
			})
		}
	}

	// Network edges
	for _, ne := range raw.NetworkEdges {
		addEdge(ne)
	}

	// Build User Journeys (from deep-pi or deterministically from entrypoints / app call graph).
	journeys := buildJourneys(raw, appNodes, infraNodes, raw.NetworkNodes, edges)

	// Network fallback: if no journeys were discovered, add host-to-host / pod-to-pod infra flows.
	if len(journeys) == 0 {
		var hosts []model.Node
		for _, n := range infraNodes {
			if n.RuntimeType == "host" || n.RuntimeType == "workload" {
				hosts = append(hosts, n)
			}
		}
		for i := 0; i < len(hosts)-1; i++ {
			addEdge(model.Edge{
				ID: fmt.Sprintf("edge-flow-%s-%s", probes.Slug(hosts[i].ID), probes.Slug(hosts[i+1].ID)),
				Layer: "network", From: hosts[i].ID, To: hosts[i+1].ID,
				Protocol: "tcp", Relation: "host_flow", TLS: "unknown",
				Obs: model.Observability{Evidence: map[string]string{}},
			})
		}
	}

	// Combine all nodes and sort deterministically.
	nodes := make([]model.Node, 0, len(appNodes)+len(infraNodes)+len(raw.NetworkNodes))
	nodes = append(nodes, appNodes...)
	nodes = append(nodes, infraNodes...)
	nodes = append(nodes, raw.NetworkNodes...)
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	sort.Slice(edges, func(i, j int) bool { return edges[i].ID < edges[j].ID })

	// Collect detected OTel collectors/agents.
	var otelCollectors []string
	for _, n := range infraNodes {
		if n.RuntimeType == "collector" {
			otelCollectors = appendUnique(otelCollectors, n.Label)
		}
	}
	sort.Strings(otelCollectors)

	// Detect observability gaps across App, Infra, and Network (with Priority & Quick Wins).
	gaps := detectGaps(nodes, edges, journeys, now)

	return &model.Blueprint{
		Project:        raw.Project,
		RepoPath:       raw.RepoPath,
		GeneratedAt:    now,
		OTelCollectors: otelCollectors,
		Journeys:       journeys,
		Nodes:          nodes,
		Edges:          edges,
		Gaps:           gaps,
	}
}

func buildJourneys(
	raw *probes.RawDiscovery,
	appNodes, infraNodes, netNodes []model.Node,
	edges []model.Edge,
) []model.Journey {
	adjApp := map[string][]model.Edge{}
	for _, e := range edges {
		if e.Layer == "app" {
			adjApp[e.From] = append(adjApp[e.From], e)
		}
	}

	// Map service -> backing infra (workloads + hosts) and network services/ingresses.
	infraByID := map[string]model.Node{}
	for _, n := range infraNodes {
		infraByID[n.ID] = n
	}
	backingFor := func(serviceID string) []string {
		var out []string
		for _, a := range appNodes {
			if a.ID == serviceID {
				for _, wid := range a.RunsOn {
					out = appendUnique(out, wid)
					if w, ok := infraByID[wid]; ok {
						for _, hid := range w.RunsOn {
							out = appendUnique(out, hid)
						}
					}
				}
			}
		}
		if len(out) == 0 {
			if _, ok := infraByID[serviceID]; ok {
				out = append(out, serviceID)
			}
		}
		return out
	}
	netFor := func(serviceID string) []string {
		var out []string
		for _, nn := range netNodes {
			if nn.Service == serviceID || (nn.Identity != nil && contains(nn.Identity.Backends, serviceID)) {
				out = appendUnique(out, nn.ID)
			}
		}
		return out
	}

	// Use deep-pi journeys if present; otherwise derive from root app services with outgoing calls.
	var seeds []model.Journey
	if len(raw.DeepJourneys) > 0 {
		seeds = raw.DeepJourneys
	} else {
		hasIncoming := map[string]bool{}
		for _, e := range edges {
			if e.Layer == "app" {
				hasIncoming[e.To] = true
			}
		}
		epBySvc := map[string]string{}
		for _, ep := range raw.Entrypoints {
			if epBySvc[ep.Service] == "" {
				epBySvc[ep.Service] = ep.Route
			}
		}
		for _, a := range appNodes {
			if !hasIncoming[a.ID] || epBySvc[a.ID] != "" {
				// BFS downstream steps from this entrypoint.
				var steps []string
				seen := map[string]bool{}
				queue := []string{a.ID}
				for len(queue) > 0 && len(steps) < 8 {
					cur := queue[0]
					queue = queue[1:]
					if seen[cur] {
						continue
					}
					seen[cur] = true
					steps = append(steps, cur)
					for _, e := range adjApp[cur] {
						if !seen[e.To] {
							queue = append(queue, e.To)
						}
					}
				}
				if len(steps) >= 2 {
					name := strings.ReplaceAll(a.Label, "-", " ")
					if epBySvc[a.ID] != "" {
						name = epBySvc[a.ID] + " (" + a.Label + ")"
					}
					seeds = append(seeds, model.Journey{
						ID:         "journey-" + a.ID,
						Name:       name,
						Entrypoint: epBySvc[a.ID],
						Steps:      steps,
					})
				}
			}
		}
	}

	// Populate concrete Hops for each journey.
	var out []model.Journey
	seenJ := map[string]bool{}
	for _, j := range seeds {
		if seenJ[j.ID] {
			continue
		}
		seenJ[j.ID] = true
		var hops []model.Hop
		idx := 1
		// Prepend Ingress -> Entrypoint network hop if present.
		if len(j.Steps) > 0 {
			for _, ne := range edges {
				if ne.Layer == "network" && ne.Relation == "routes_to" {
					if strings.HasSuffix(ne.To, "-"+j.Steps[0]) {
						hops = append(hops, model.Hop{
							Index: idx, From: ne.From, To: ne.To, Layer: "network",
							Protocol: ne.Protocol, Kind: "ingress", TLS: ne.TLS, Evidence: ne.Evidence,
						})
						idx++
					}
				}
			}
		}
		for i := 0; i < len(j.Steps)-1; i++ {
			from, to := j.Steps[i], j.Steps[i+1]
			proto, tls, tp, ev := "http", "unknown", false, ""
			for _, e := range adjApp[from] {
				if e.To == to {
					proto, tls, tp, ev = e.Protocol, e.TLS, e.TracePropagated, e.Evidence
					break
				}
			}
			hops = append(hops, model.Hop{
				Index: idx, From: from, To: to, Layer: "app", Protocol: proto, TLS: tls,
				TracePropagated: tp,
				BackingInfra:    backingFor(from),
				NetworkHops:     netFor(to),
				Evidence:        ev,
			})
			idx++
		}
		j.Hops = hops
		out = append(out, j)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func detectGaps(nodes []model.Node, edges []model.Edge, journeys []model.Journey, now string) []model.Gap {
	journeyForNode := map[string]string{}
	for _, j := range journeys {
		for _, s := range j.Steps {
			if journeyForNode[s] == "" {
				journeyForNode[s] = j.ID
			}
		}
	}
	hasK8s := false
	for _, n := range nodes {
		if n.Layer == "infra" && n.Platform == "kubernetes" {
			hasK8s = true
			break
		}
	}

	isQuickWin := func(rule string) bool {
		switch rule {
		case "readiness_probe", "resource_limits", "otel_wiring", "log_correlation", "trace_propagation", "red_metrics":
			return true
		default:
			return false
		}
	}

	var gaps []model.Gap
	add := func(layer, targetID, rule, sev, title, evFile, targetURL string, present bool) {
		status := model.StatusOpen
		if present {
			status = model.StatusImplemented
		}
		prio := "P2"
		if journeyForNode[targetID] != "" || sev == "critical" {
			prio = "P0"
		} else if layer == "app" || layer == "network" || sev == "high" {
			prio = "P1"
		}
		gaps = append(gaps, model.Gap{
			ID:           fmt.Sprintf("%s:%s:%s", layer, targetID, rule),
			Layer:        layer,
			TargetID:     targetID,
			JourneyID:    journeyForNode[targetID],
			RuleID:       rule,
			Priority:     prio,
			QuickWin:     isQuickWin(rule),
			Severity:     sev,
			Title:        title,
			Status:       status,
			EvidenceFile: evFile,
			TargetURL:    targetURL,
			UpdatedAt:    now,
		})
	}

	for _, n := range nodes {
		ev := ""
		if len(n.SourceFiles) > 0 {
			ev = n.SourceFiles[0]
		}
		switch n.Layer {
		case "app":
			// Skip batch/shell backup utilities from HTTP RED/tracing gap noise.
			if n.Kind == "service" && (n.Service == "backup" || strings.Contains(n.Service, "migrate")) {
				continue
			}
			add("app", n.ID, "red_metrics", "high", "Instrument RED metrics (rate, errors, duration)", ev, "", n.Obs.REDMetrics)
			add("app", n.ID, "trace_enabled", "high", "Enable OpenTelemetry distributed tracing", ev, "", n.Obs.TraceEnabled)
			add("app", n.ID, "log_correlation", "medium", "Emit structured logs with trace correlation", ev, "", n.Obs.LogCorrelation)
		case "infra":
			if n.RuntimeType == "external" || n.RuntimeType == "collector" {
				continue
			}
			// Skip local-dev compose services from gap noise when K8s manifests exist.
			if hasK8s && n.Platform == "compose" {
				continue
			}
			if n.RuntimeType == "host" {
				add("infra", n.ID, "infra_metrics", "high", "Collect host CPU, memory, and disk metrics (node_exporter)", ev, "", n.Obs.InfraMetrics)
				continue
			}
			if n.Kind == "job" || n.Kind == "cronjob" {
				add("infra", n.ID, "infra_metrics", "medium", "Monitor batch job completion & failure metrics", ev, "", n.Obs.InfraMetrics)
				continue
			}
			add("infra", n.ID, "readiness_probe", "high", "Configure container readinessProbe", ev, "", n.Obs.ReadinessProbe)
			add("infra", n.ID, "resource_limits", "medium", "Set CPU and memory resource limits", ev, "", n.Obs.ResourceLimits)
			add("infra", n.ID, "infra_metrics", "high", "Verify container CPU/memory/restart metrics scrape", ev, "", n.Obs.InfraMetrics)
			add("infra", n.ID, "otel_wiring", "high", "Wire OTLP endpoint or OTel auto-instrumentation annotation", ev, "", n.Obs.OTelWired)
		}
	}

	for _, e := range edges {
		switch e.Layer {
		case "app":
			add("app", e.ID, "trace_propagation", "high", "Propagate W3C traceparent across service hop", e.Evidence, e.TargetURL, e.TracePropagated)
		case "network":
			add("network", e.ID, "latency_metrics", "critical", "Measure network hop latency", e.Evidence, e.TargetURL, e.Obs.LatencyMetrics)
			add("network", e.ID, "error_metrics", "critical", "Monitor network hop errors and reachability", e.Evidence, e.TargetURL, e.Obs.ErrorMetrics)
			add("network", e.ID, "dns_visibility", "medium", "Monitor DNS resolution for network hop", e.Evidence, e.TargetURL, e.Obs.DNSVisibility)
			if e.TLS == "yes" {
				add("network", e.ID, "tls_visibility", "critical", "Monitor TLS certificate expiry on hop", e.Evidence, e.TargetURL, e.Obs.TLSVisibility)
			}
		}
	}

	sort.Slice(gaps, func(i, j int) bool {
		if gaps[i].Priority != gaps[j].Priority {
			return gaps[i].Priority < gaps[j].Priority
		}
		if gaps[i].QuickWin != gaps[j].QuickWin {
			return gaps[i].QuickWin
		}
		return gaps[i].ID < gaps[j].ID
	})
	return gaps
}

func appendUnique(slice []string, val string) []string {
	for _, s := range slice {
		if s == val {
			return slice
		}
	}
	return append(slice, val)
}

func contains(slice []string, val string) bool {
	for _, s := range slice {
		if s == val {
			return true
		}
	}
	return false
}
