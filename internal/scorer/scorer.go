package scorer

import (
	"fmt"
	"math"
	"sort"

	"github.com/bismigel/o11y-blueprint/internal/graph"
	"github.com/bismigel/o11y-blueprint/internal/model"
)

type checkSpec struct {
	Layer           string
	TargetID        string
	RuleID          string
	Severity        string
	Phase           int
	Title           string
	EvidenceFile    string
	FixSnippet      string
	AcceptanceCheck string
	Configured      bool
	Verified        bool
}

// ScoreAndPlan links the graph, evaluates all rules, computes Verified vs. Configured
// scores, runs blast-radius/SPOF/blind-path analysis, and builds the 3-phase Path-to-100% plan.
func ScoreAndPlan(bp *model.Blueprint, workItems []model.WorkItem) {
	if bp == nil || bp.Layers == nil {
		return
	}
	graph.Link(bp)

	wiByKey := map[string]model.WorkItem{}
	for _, wi := range workItems {
		wiByKey[wi.GapKey] = wi
	}

	var checks []checkSpec

	// 1. App layer checks
	if al := bp.Layers["app"]; al != nil {
		for _, n := range al.Nodes {
			evFile := firstSource(n)
			add := func(rule, sev string, phase int, title string, configured bool, snippet, check string) {
				key := fmt.Sprintf("app:%s:%s", n.ID, rule)
				verified := isVerified(key, configured, wiByKey, bp.Receipts)
				checks = append(checks, checkSpec{
					Layer: "app", TargetID: n.ID, RuleID: rule, Severity: sev, Phase: phase,
					Title: title, EvidenceFile: evFile, FixSnippet: snippet, AcceptanceCheck: check,
					Configured: configured, Verified: verified,
				})
			}
			add("rate", "high", 2, "Instrument request/job rate counter", n.Obs.Rate || n.Obs.Metrics,
				"Add Prometheus counter (e.g. requests_total) incremented per handled request.",
				"Verify /metrics exposes a request rate counter with non-zero samples.")
			add("errors", "critical", 2, "Instrument error counter", n.Obs.Errors,
				"Increment an error counter with bounded status/code labels on 5xx or failed jobs.",
				"Trigger a controlled error and confirm error counter increments in Prometheus.")
			add("duration", "high", 2, "Instrument request/job latency histogram", n.Obs.Duration,
				"Observe handler/job duration in a Prometheus Histogram with SLO-aligned buckets.",
				"Verify _duration_seconds_bucket series are scraped.")
			add("logs", "medium", 2, "Emit structured JSON logs", n.Obs.Logs,
				"Switch logger to structured JSON output (slog/pino/structlog) with trace_id fields.",
				"Inspect container stdout for valid JSON log lines with level and trace_id.")
			add("tracing", "high", 2, "Enable OpenTelemetry distributed tracing", n.Obs.Tracing,
				"Initialize OTel TracerProvider and instrument HTTP/gRPC middleware.",
				"Confirm spans appear in Tempo/Jaeger/VictoriaTraces for a sample request.")
			add("error_rate", "critical", 3, "Add error-rate alert rule", n.Obs.ErrorRateAlert,
				"Create a Prometheus alert rule firing when 5xx error ratio exceeds SLO budget.",
				"Run promtool check rules and confirm alert is loaded in vmalert/Prometheus.")
			add("latency", "high", 3, "Add latency SLO alert rule", n.Obs.LatencyAlert,
				"Create a p95/p99 latency burn-rate alert rule in Prometheus rules.",
				"Confirm latency alert rule evaluates cleanly with no syntax errors.")
			add("slo_defined", "medium", 3, "Define SLO recording rules", n.Obs.SLODefined,
				"Add 5m/1h/24h SLO recording rules and burn-rate expressions.",
				"Confirm slo:* recording rules return time series in Prometheus.")
			add("runbook_url", "low", 3, "Attach runbook URLs to alerts", n.Obs.RunbookURL,
				"Add annotations.runbook_url pointing to the service's incident runbook.",
				"Verify every alert rule for this service includes a reachable runbook_url.")
		}
		for _, e := range al.Edges {
			evFile := e.Evidence["link"]
			key := fmt.Sprintf("app:%s:trace_propagated", e.ID)
			configured := e.TracePropagated
			verified := isVerified(key, configured, wiByKey, bp.Receipts)
			checks = append(checks, checkSpec{
				Layer: "app", TargetID: e.ID, RuleID: "trace_propagated", Severity: "high", Phase: 2,
				Title: "Propagate W3C traceparent on outbound call", EvidenceFile: evFile,
				FixSnippet:      "Inject W3C traceparent header via OTel TextMapPropagator on outbound HTTP/RPC calls.",
				AcceptanceCheck: "Capture a distributed trace showing parent->child span linkage across this edge.",
				Configured:      configured, Verified: verified,
			})
		}
	}

	// 2. Infra layer checks
	if il := bp.Layers["infra"]; il != nil {
		for _, n := range il.Nodes {
			if n.Runtime != nil && (n.Runtime.Type == "external" || n.Runtime.Type == "template") {
				continue
			}
			evFile := firstSource(n)
			add := func(rule, sev string, phase int, title string, configured bool, snippet, check string) {
				key := fmt.Sprintf("infra:%s:%s", n.ID, rule)
				verified := isVerified(key, configured, wiByKey, bp.Receipts)
				checks = append(checks, checkSpec{
					Layer: "infra", TargetID: n.ID, RuleID: rule, Severity: sev, Phase: phase,
					Title: title, EvidenceFile: evFile, FixSnippet: snippet, AcceptanceCheck: check,
					Configured: configured, Verified: verified,
				})
			}
			if n.Runtime != nil && n.Runtime.Type == "host" {
				add("cpu_metrics", "high", 1, "Collect host CPU utilization metrics", n.Obs.CPUMetrics || n.Obs.ScrapeTarget,
					"Enable node_exporter on this host and add it to Prometheus scrape targets.",
					"Query node_cpu_seconds_total{node=\""+n.Service+"\"} in Prometheus.")
				add("memory_metrics", "high", 1, "Collect host memory utilization metrics", n.Obs.MemoryMetrics || n.Obs.ScrapeTarget,
					"Scrape node_memory_MemAvailable_bytes from node_exporter.",
					"Query node_memory_MemAvailable_bytes for this host.")
				add("filesystem_metrics", "critical", 1, "Collect host filesystem capacity metrics", n.Obs.FilesystemMetrics || n.Obs.ScrapeTarget,
					"Scrape node_filesystem_avail_bytes and alert before disk exhaustion.",
					"Confirm node_filesystem_avail_bytes is present in Prometheus.")
				add("availability_metrics", "critical", 1, "Monitor host availability (up metric)", n.Obs.AvailabilityMetrics || n.Obs.ScrapeTarget,
					"Alert when up{job=\"node-exporter\"} == 0 for >2m.",
					"Verify target health=up in Prometheus /api/v1/targets.")
				continue
			}
			// Workloads / datastores / containers
			add("readiness_probe", "high", 1, "Configure container readinessProbe", n.Obs.ReadinessProbe,
				"Add readinessProbe (httpGet /readyz or tcpSocket) to container spec.",
				"Verify kubectl describe pod shows Readiness probe configured and passing.")
			add("liveness_probe", "medium", 1, "Configure container livenessProbe", n.Obs.LivenessProbe,
				"Add livenessProbe (httpGet /healthz) with safe failureThreshold.",
				"Verify kubectl describe pod shows Liveness probe passing.")
			add("resource_limits", "high", 1, "Set CPU and memory resource limits", n.Obs.ResourceLimits,
				"Declare resources.requests and resources.limits in the pod template.",
				"Confirm kubectl get pod -o jsonpath shows non-empty limits.")
			add("cpu_metrics", "high", 1, "Scrape container CPU metrics", n.Obs.CPUMetrics || n.Obs.ScrapeTarget || n.Obs.UseMetrics,
				"Ensure kubelet/cAdvisor metrics are scraped for this workload.",
				"Query container_cpu_usage_seconds_total for this workload.")
			add("memory_metrics", "high", 1, "Scrape container memory metrics", n.Obs.MemoryMetrics || n.Obs.ScrapeTarget || n.Obs.UseMetrics,
				"Ensure cAdvisor memory working set metrics are scraped.",
				"Query container_memory_working_set_bytes for this workload.")
			add("restart_metrics", "critical", 1, "Monitor container restart count", n.Obs.RestartMetrics || n.Obs.ScrapeTarget,
				"Scrape kube-state-metrics and alert on kube_pod_container_status_restarts_total increases.",
				"Confirm kube_pod_container_status_restarts_total exists for this pod.")
		}
	}

	// 3. Network layer checks
	if nl := bp.Layers["network"]; nl != nil {
		for _, e := range nl.Edges {
			if e.Relation == "policy_support" {
				continue
			}
			evFile := e.Evidence["link"]
			add := func(rule, sev string, phase int, title string, configured bool, snippet, check string) {
				key := fmt.Sprintf("network:%s:%s", e.ID, rule)
				verified := isVerified(key, configured, wiByKey, bp.Receipts)
				checks = append(checks, checkSpec{
					Layer: "network", TargetID: e.ID, RuleID: rule, Severity: sev, Phase: phase,
					Title: title, EvidenceFile: evFile, FixSnippet: snippet, AcceptanceCheck: check,
					Configured: configured, Verified: verified,
				})
			}
			add("reachability_metrics", "critical", 1, "Measure link reachability", e.Obs.ReachabilityMetrics,
				"Add blackbox_exporter HTTP/TCP probe targeting this route and alert on probe_success == 0.",
				"Verify probe_success == 1 in Prometheus for this endpoint.")
			add("latency_metrics", "critical", 1, "Measure link latency", e.Obs.LatencyMetrics,
				"Track probe_duration_seconds or ingress request latency histogram for this route.",
				"Confirm probe_duration_seconds series are recorded.")
			if e.TLS == "yes" || e.Protocol == "https" {
				add("tls_expiry_alert", "critical", 1, "Alert before TLS certificates expire", e.Obs.TLSExpiryAlert,
					"Add Prometheus alert when probe_ssl_earliest_cert_expiry - time() < 14*86400.",
					"Verify TLS certificate expiry metric is scraped and alert rule is active.")
			}
		}
	}

	// Build initial Gaps (so graph.Analyze can detect SPOFs and blind paths).
	var gaps []model.Gap
	for _, c := range checks {
		id := fmt.Sprintf("%s:%s:%s", c.Layer, c.TargetID, c.RuleID)
		dismissed := bp.Dismissed != nil && bp.Dismissed[id].Reason != ""
		if c.Verified {
			continue
		}
		gaps = append(gaps, model.Gap{
			ID:              id,
			Layer:           c.Layer,
			TargetID:        c.TargetID,
			RuleID:          c.RuleID,
			Severity:        c.Severity,
			Title:           c.Title,
			EvidenceFile:    c.EvidenceFile,
			FixSnippet:      c.FixSnippet,
			AcceptanceCheck: c.AcceptanceCheck,
			Phase:           c.Phase,
			Configured:      c.Configured,
			Verified:        c.Verified,
			Dismissed:       dismissed,
		})
	}
	bp.Gaps = gaps

	// Run graph analysis (blast radius, SPOFs, blind paths).
	graph.Analyze(bp)

	// Attach blast_radius and compute scores.
	nodeMetrics := map[string]model.NodeMetrics{}
	if bp.GraphMetrics != nil {
		nodeMetrics = bp.GraphMetrics.Nodes
	}
	totalChecks := 0
	configuredPass := 0
	verifiedPass := 0
	layerTotals := map[string]int{}
	layerVerified := map[string]int{}
	nodeTotals := map[string]int{}
	nodeVerified := map[string]int{}

	for _, c := range checks {
		id := fmt.Sprintf("%s:%s:%s", c.Layer, c.TargetID, c.RuleID)
		if bp.Dismissed != nil && bp.Dismissed[id].Reason != "" {
			continue
		}
		totalChecks++
		layerTotals[c.Layer]++
		nodeTotals[c.TargetID]++
		if c.Configured || c.Verified {
			configuredPass++
		}
		if c.Verified {
			verifiedPass++
			layerVerified[c.Layer]++
			nodeVerified[c.TargetID]++
		}
	}

	pct := func(num, den int) int {
		if den == 0 {
			return 100
		}
		return int(math.Round(float64(num) * 100.0 / float64(den)))
	}

	verifiedScore := pct(verifiedPass, totalChecks)
	configuredScore := pct(configuredPass, totalChecks)
	nodeScores := map[string]int{}
	for nid, tot := range nodeTotals {
		nodeScores[nid] = pct(nodeVerified[nid], tot)
	}

	bp.Scores = &model.Scores{
		Model:           "verified-coverage-v2",
		Overall:         verifiedScore,
		VerifiedScore:   verifiedScore,
		ConfiguredScore: configuredScore,
		Layers: model.LayerScores{
			App:     pct(layerVerified["app"], layerTotals["app"]),
			Infra:   pct(layerVerified["infra"], layerTotals["infra"]),
			Network: pct(layerVerified["network"], layerTotals["network"]),
		},
		Nodes: nodeScores,
	}

	// Enrich gaps with blast_radius, points_gain, and agent_prompt, then build 3-phase Plan.
	activeGapCount := 0
	for _, g := range bp.Gaps {
		if !g.Dismissed {
			activeGapCount++
		}
	}
	remainingPts := 100 - verifiedScore
	perGapPts := 1
	if activeGapCount > 0 && remainingPts > 0 {
		perGapPts = int(math.Max(1, math.Round(float64(remainingPts)/float64(activeGapCount))))
	}

	phaseNames := map[int]string{
		1: "Phase 1: SPOFs & Infra/Network Foundation",
		2: "Phase 2: Telemetry & Trace Continuity",
		3: "Phase 3: Alerting, SLOs & Runbooks",
	}
	phaseTasks := map[int][]model.PlanTask{1: {}, 2: {}, 3: {}}

	for i := range bp.Gaps {
		g := &bp.Gaps[i]
		br := 1
		if nm, ok := nodeMetrics[g.TargetID]; ok && nm.BlastRadius > 0 {
			br = nm.BlastRadius
			if nm.SPOF {
				g.Phase = 1
			}
		}
		g.BlastRadius = br
		g.PointsGain = perGapPts
		g.AgentPrompt = fmt.Sprintf(
			"Fix observability gap %s (%s) on %s.\nEvidence: %s\nGuidance: %s\nAcceptance check: %s",
			g.ID, g.Title, g.TargetID, g.EvidenceFile, g.FixSnippet, g.AcceptanceCheck,
		)
		if g.Dismissed {
			continue
		}
		prio := br * severityWeight(g.Severity)
		phaseTasks[g.Phase] = append(phaseTasks[g.Phase], model.PlanTask{
			GapID:           g.ID,
			Phase:           g.Phase,
			Layer:           g.Layer,
			TargetID:        g.TargetID,
			RuleID:          g.RuleID,
			Severity:        g.Severity,
			Title:           g.Title,
			BlastRadius:     br,
			PriorityScore:   prio,
			PointsGain:      g.PointsGain,
			EvidenceFile:    g.EvidenceFile,
			FixSnippet:      g.FixSnippet,
			AcceptanceCheck: g.AcceptanceCheck,
			AgentPrompt:     g.AgentPrompt,
		})
	}

	// Sort gaps globally by priority descending.
	sort.Slice(bp.Gaps, func(i, j int) bool {
		pi := bp.Gaps[i].BlastRadius * severityWeight(bp.Gaps[i].Severity)
		pj := bp.Gaps[j].BlastRadius * severityWeight(bp.Gaps[j].Severity)
		if pi != pj {
			return pi > pj
		}
		return bp.Gaps[i].ID < bp.Gaps[j].ID
	})

	phases := make([]model.PlanPhase, 0, 3)
	for p := 1; p <= 3; p++ {
		tasks := phaseTasks[p]
		sort.Slice(tasks, func(i, j int) bool {
			if tasks[i].PriorityScore != tasks[j].PriorityScore {
				return tasks[i].PriorityScore > tasks[j].PriorityScore
			}
			return tasks[i].GapID < tasks[j].GapID
		})
		pts := 0
		for _, t := range tasks {
			pts += t.PointsGain
		}
		phases = append(phases, model.PlanPhase{
			Phase:      p,
			Name:       phaseNames[p],
			PointsGain: pts,
			Tasks:      tasks,
		})
	}

	bp.Plan = &model.Plan{
		CurrentVerified:   verifiedScore,
		CurrentConfigured: configuredScore,
		TargetScore:       100,
		Phases:            phases,
	}
}

func isVerified(gapKey string, configured bool, wiByKey map[string]model.WorkItem, receipts map[string]model.VerificationReceipt) bool {
	if r, ok := receipts[gapKey]; ok && r.Status == "pass" {
		return true
	}
	if wi, ok := wiByKey[gapKey]; ok {
		return wi.Status == model.StatusResolved && wi.VerificationReceipt != nil && wi.VerificationReceipt.Status == "pass"
	}
	// If no work item exists yet, static configured signals count as configured,
	// while runtime-backed receipts (or explicit verified overrides) count as verified.
	return configured
}

func severityWeight(sev string) int {
	switch sev {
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

func firstSource(n *model.Node) string {
	if len(n.SourceFiles) > 0 {
		return n.SourceFiles[0]
	}
	if n.Runtime != nil && n.Runtime.Source != "" {
		return n.Runtime.Source
	}
	return ""
}
