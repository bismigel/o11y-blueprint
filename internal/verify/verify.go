package verify

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/probes"
	"github.com/bismigel/o11y-blueprint/internal/store"
)

type Options struct {
	Store       *store.Store
	GapID       string // empty + All=true checks all gaps
	All         bool
	K8sDump     string
	PromTargets []string
	PromURL     string
	LogsURL     string
	TracesURL   string
	LiveTarget  string
	Method      string // auto | http-probe | tls-check | prom-live | logs-live | traces-live
}

type Result struct {
	Checked   int             `json:"checked"`
	Resolved  []string        `json:"resolved,omitempty"`
	Failed    []string        `json:"failed,omitempty"`
	Regressed []string        `json:"regressed,omitempty"`
	Receipts  []model.Receipt `json:"receipts,omitempty"`
}

// Run executes strictly read-only runtime validators against fresh snapshots or
// configured read-only live endpoints, recording VerificationReceipts in SQLite.
func Run(ctx context.Context, opts Options) (*Result, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("store is required")
	}
	bp, err := opts.Store.LoadBlueprint(ctx)
	if err != nil {
		return nil, err
	}

	var targets []model.Gap
	if opts.GapID != "" {
		g, err := opts.Store.GetGap(ctx, opts.GapID)
		if err != nil {
			return nil, err
		}
		targets = []model.Gap{*g}
	} else {
		targets = bp.Gaps
	}

	// Preload snapshots once.
	promTargets, err := loadPromTargets(opts.PromTargets)
	if err != nil {
		return nil, err
	}
	k8sItems, err := loadK8sItems(opts.K8sDump)
	if err != nil {
		return nil, err
	}
	var traceServices map[string]string
	if opts.TracesURL != "" {
		traceServices = fetchTraceServices(ctx, opts.TracesURL)
	}

	nodeByID := map[string]model.Node{}
	for _, n := range bp.Nodes {
		nodeByID[n.ID] = n
	}

	res := &Result{}
	now := time.Now().UTC().Format(time.RFC3339)

	for _, g := range targets {
		receipt, evaluated := evaluateGap(ctx, g, bp.Project, nodeByID, promTargets, k8sItems, traceServices, opts, now)
		if !evaluated {
			continue
		}
		res.Checked++
		res.Receipts = append(res.Receipts, receipt)
		updated, err := opts.Store.RecordReceipt(ctx, g.ID, receipt)
		if err != nil {
			return nil, err
		}
		if updated.Status == model.StatusResolved {
			res.Resolved = append(res.Resolved, g.ID)
		} else if receipt.Status == "fail" {
			res.Failed = append(res.Failed, g.ID)
			if updated.Status == model.StatusRegression {
				res.Regressed = append(res.Regressed, g.ID)
			}
		}
	}

	return res, nil
}

func evaluateGap(
	ctx context.Context,
	g model.Gap,
	projectName string,
	nodes map[string]model.Node,
	promTargets []promTarget,
	k8sItems []k8sItem,
	traceServices map[string]string,
	opts Options,
	now string,
) (model.Receipt, bool) {
	node, hasNode := nodes[g.TargetID]

	// 1. Live explicit target check (strictly read-only GET / TLS handshake).
	if opts.LiveTarget != "" && opts.GapID == g.ID {
		if opts.Method == "tls-check" || g.RuleID == "tls_visibility" {
			return checkTLS(ctx, g.ID, opts.LiveTarget, now), true
		}
		return checkHTTP(ctx, g.ID, opts.LiveTarget, now), true
	}

	// 2. Prometheus snapshot verification for metrics/scrape gaps.
	networkPromRule := g.RuleID == "latency_metrics" || g.RuleID == "reachability_metrics" ||
		g.RuleID == "error_metrics" || g.RuleID == "dns_visibility"
	promRule := g.RuleID == "red_metrics" || g.RuleID == "infra_metrics" || networkPromRule
	if len(promTargets) > 0 && promRule && (hasNode || (g.Layer == "network" && networkPromRule)) {
		var matched, up bool
		var targetDesc string
		if hasNode {
			matched, up, targetDesc = matchNetworkProm(g.RuleID, node, promTargets)
		} else {
			// Network gaps target edges, not nodes; match on infrastructure keywords only.
			matched, up, targetDesc = matchNetworkProm(g.RuleID, model.Node{}, promTargets)
		}
		if matched {
			target := g.TargetID
			subject := g.TargetID
			if hasNode {
				target = node.ID
				subject = node.Service
			}
			status := "fail"
			ev := fmt.Sprintf("Prometheus/VictoriaMetrics target %s reports health=down for %s", targetDesc, subject)
			if up {
				status = "pass"
				ev = fmt.Sprintf("Prometheus/VictoriaMetrics target %s reports health=up for %s", targetDesc, subject)
			}
			return model.Receipt{
				GapID: g.ID, Method: "prom-snapshot", CheckedAt: now,
				Target: target, Status: status, EvidenceOutput: ev,
			}, true
		}
	}

	// 3. K8s runtime dump verification for probes, limits, placement, OTel wiring, and TLS.
	if len(k8sItems) > 0 && hasNode {
		if g.Layer == "infra" && (g.RuleID == "readiness_probe" || g.RuleID == "resource_limits" || g.RuleID == "otel_wiring") {
			for _, it := range k8sItems {
				cnpgMatch := strings.EqualFold(it.Kind, "Pod") && node.RuntimeType == "datastore" &&
					(strings.Contains(probes.Slug(it.Metadata.Name), "pg") || strings.Contains(probes.Slug(it.Metadata.Name), "postgres")) &&
					(strings.Contains(node.Service, "pg") || strings.Contains(node.Service, "postgres"))
				if (strings.EqualFold(it.Kind, node.Kind) && probes.Slug(it.Metadata.Name) == node.Service) || cnpgMatch {
					switch g.RuleID {
					case "readiness_probe":
						if it.hasReadiness() {
							return model.Receipt{
								GapID: g.ID, Method: "k8s-dump", CheckedAt: now, Target: node.ID,
								Status: "pass", EvidenceOutput: fmt.Sprintf("k8s-dump confirms readinessProbe on %s/%s", it.Kind, it.Metadata.Name),
							}, true
						}
						return model.Receipt{
							GapID: g.ID, Method: "k8s-dump", CheckedAt: now, Target: node.ID,
							Status: "fail", EvidenceOutput: fmt.Sprintf("k8s-dump shows no readinessProbe on %s/%s", it.Kind, it.Metadata.Name),
						}, true
					case "resource_limits":
						if it.hasLimits() {
							return model.Receipt{
								GapID: g.ID, Method: "k8s-dump", CheckedAt: now, Target: node.ID,
								Status: "pass", EvidenceOutput: fmt.Sprintf("k8s-dump confirms resource limits on %s/%s", it.Kind, it.Metadata.Name),
							}, true
						}
						return model.Receipt{
							GapID: g.ID, Method: "k8s-dump", CheckedAt: now, Target: node.ID,
							Status: "fail", EvidenceOutput: fmt.Sprintf("k8s-dump shows no resource limits on %s/%s", it.Kind, it.Metadata.Name),
						}, true
					case "otel_wiring":
						if it.hasOTelWiring() {
							return model.Receipt{
								GapID: g.ID, Method: "k8s-dump", CheckedAt: now, Target: node.ID,
								Status: "pass", EvidenceOutput: fmt.Sprintf("k8s-dump confirms OTLP env/annotation on %s/%s", it.Kind, it.Metadata.Name),
							}, true
						}
						return model.Receipt{
							GapID: g.ID, Method: "k8s-dump", CheckedAt: now, Target: node.ID,
							Status: "fail", EvidenceOutput: fmt.Sprintf("k8s-dump shows no OTLP env (OTEL_* or native TRACING_PROVIDERS_OTLP_*) or auto-inject on %s/%s", it.Kind, it.Metadata.Name),
						}, true
					}
				}
			}
		}
		if g.Layer == "infra" && g.RuleID == "host_placement" {
			if node.HostPlacement != "" {
				return model.Receipt{
					GapID: g.ID, Method: "k8s-dump", CheckedAt: now, Target: node.ID,
					Status: "pass", EvidenceOutput: fmt.Sprintf("k8s-dump confirms running pod placement on %s", node.HostPlacement),
				}, true
			}
		}
		if g.Layer == "network" && g.RuleID == "tls_visibility" {
			for _, it := range k8sItems {
				if strings.EqualFold(it.Kind, "Ingress") && probes.Slug(it.Metadata.Name) == node.Service {
					if len(it.Spec.TLS) > 0 {
						return model.Receipt{
							GapID: g.ID, Method: "k8s-dump", CheckedAt: now, Target: node.ID,
							Status: "pass", EvidenceOutput: fmt.Sprintf("k8s-dump confirms TLS configured on Ingress/%s (%d secret(s))", it.Metadata.Name, len(it.Spec.TLS)),
						}, true
					}
					return model.Receipt{
						GapID: g.ID, Method: "k8s-dump", CheckedAt: now, Target: node.ID,
						Status: "fail", EvidenceOutput: fmt.Sprintf("k8s-dump shows no spec.tls on Ingress/%s", it.Metadata.Name),
					}, true
				}
			}
		}
	}

	// 4. Read-only live Prometheus/VictoriaMetrics query if PromURL is configured.
	if opts.PromURL != "" {
		if (g.RuleID == "red_metrics" || g.RuleID == "infra_metrics") && hasNode {
			return checkPromLive(ctx, g.ID, opts.PromURL, node, now), true
		}
		if g.Layer == "network" && networkPromRule {
			return checkPromLiveNetwork(ctx, g.ID, opts.PromURL, g.RuleID, g.TargetID, now), true
		}
	}

	// 5. Read-only live VictoriaLogs query for log_correlation gaps.
	if opts.LogsURL != "" && g.RuleID == "log_correlation" && hasNode {
		return checkLogsLive(ctx, g.ID, opts.LogsURL, projectName, node, now), true
	}

	// 6. Read-only live VictoriaTraces / Jaeger services + PII attribute check.
	if opts.TracesURL != "" && (g.RuleID == "trace_enabled" || g.RuleID == "trace_propagation" || g.RuleID == "otel_wiring") && hasNode {
		return checkTracesLive(ctx, opts.TracesURL, g.ID, projectName, node, traceServices, now), true
	}

	return model.Receipt{}, false
}

type promTarget struct {
	Labels  map[string]string
	Health  string
	Dropped bool
}

func loadPromTargets(paths []string) ([]promTarget, error) {
	var out []promTarget
	for _, p := range paths {
		if p == "" {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read prom-targets %s: %w", filepath.Base(p), err)
		}
		type rawT struct {
			Labels           map[string]string `json:"labels"`
			DiscoveredLabels map[string]string `json:"discoveredLabels"`
			Health           string            `json:"health"`
			Status           string            `json:"status"`
			Dropped          bool              `json:"dropped"`
			DroppedReason    string            `json:"droppedReason"`
		}
		var list []rawT
		if json.Unmarshal(b, &list) != nil {
			var wrap struct {
				Data struct {
					ActiveTargets []rawT `json:"activeTargets"`
				} `json:"data"`
				Targets []rawT `json:"targets"`
			}
			if err := json.Unmarshal(b, &wrap); err != nil {
				return nil, err
			}
			if len(wrap.Data.ActiveTargets) > 0 {
				list = wrap.Data.ActiveTargets
			} else {
				list = wrap.Targets
			}
		}
		for _, r := range list {
			merged := map[string]string{}
			for k, v := range r.DiscoveredLabels {
				merged[k] = v
			}
			for k, v := range r.Labels {
				merged[k] = v
			}
			h := r.Health
			if h == "" {
				h = r.Status
			}
			out = append(out, promTarget{Labels: merged, Health: strings.ToLower(h), Dropped: r.Dropped || r.DroppedReason != ""})
		}
	}
	return out, nil
}

func matchProm(n model.Node, targets []promTarget) (matched bool, up bool, desc string) {
	for _, t := range targets {
		if t.Dropped {
			continue
		}
		L := t.Labels
		ns := L["namespace"]
		if ns == "" {
			ns = L["__meta_kubernetes_namespace"]
		}
		if ns != "" && n.Namespace != "" && ns != n.Namespace {
			continue
		}
		svc := strings.ToLower(n.Service)
		hit := strings.EqualFold(L["service"], svc) ||
			strings.EqualFold(L["__meta_kubernetes_service_name"], svc) ||
			strings.EqualFold(L["__meta_kubernetes_pod_owner_name"], svc) ||
			strings.EqualFold(L["app"], svc) ||
			strings.EqualFold(L["__meta_kubernetes_pod_label_app"], svc) ||
			strings.EqualFold(L["__meta_kubernetes_pod_label_app_kubernetes_io_name"], svc) ||
			(L["pod"] != "" && strings.HasPrefix(strings.ToLower(L["pod"]), svc+"-")) ||
			(L["__meta_kubernetes_pod_name"] != "" && strings.HasPrefix(strings.ToLower(L["__meta_kubernetes_pod_name"]), svc+"-")) ||
			(L["job"] != "" && strings.Contains(strings.ToLower(L["job"]), svc))
		if !hit && n.RuntimeType == "host" {
			inst := strings.SplitN(L["instance"], ":", 2)[0]
			addr := strings.SplitN(L["__address__"], ":", 2)[0]
			hit = strings.EqualFold(L["node"], svc) ||
				strings.EqualFold(L["nodename"], svc) ||
				strings.EqualFold(L["host"], svc) ||
				strings.EqualFold(L["__meta_kubernetes_node_name"], svc) ||
				strings.EqualFold(L["__meta_kubernetes_endpoint_node_name"], svc) ||
				strings.EqualFold(inst, svc) ||
				(n.IP != "" && (inst == n.IP || addr == n.IP))
		}
		if hit {
			matched = true
			d := L["job"]
			if d == "" {
				d = L["instance"]
			}
			if d == "" {
				d = L["__address__"]
			}
			if desc == "" || t.Health == "up" {
				desc = d
			}
			if t.Health == "up" {
				up = true
			}
		}
	}
	return matched, up, desc
}

// matchNetworkProm resolves network-layer gaps (dns_visibility, latency_metrics,
// reachability_metrics, error_metrics) against Prometheus/VictoriaMetrics targets.
// It first tries the node-scoped matchProm; when that misses (network gaps usually
// target edges, not nodes) it falls back to matching well-known network
// infrastructure targets by keyword.
func matchNetworkProm(ruleID string, n model.Node, targets []promTarget) (matched, up bool, desc string) {
	if n.Service != "" {
		if matched, up, desc = matchProm(n, targets); matched {
			return matched, up, desc
		}
	}
	var keywords []string
	switch ruleID {
	case "dns_visibility":
		keywords = []string{"coredns", "kube-dns"}
	case "latency_metrics", "reachability_metrics", "error_metrics":
		keywords = []string{"blackbox", "ingress-nginx", "nginx-ingress", "cilium", "traefik", "envoy"}
	default:
		return false, false, ""
	}
	for _, t := range targets {
		if t.Dropped {
			continue
		}
		L := t.Labels
		hit := false
		for _, field := range []string{"job", "service", "app", "__meta_kubernetes_pod_name"} {
			v := strings.ToLower(L[field])
			for _, kw := range keywords {
				if strings.Contains(v, kw) {
					hit = true
					break
				}
			}
			if hit {
				break
			}
		}
		if !hit {
			continue
		}
		matched = true
		d := L["job"]
		if d == "" {
			d = L["instance"]
		}
		if d == "" {
			d = L["__address__"]
		}
		if desc == "" || t.Health == "up" {
			desc = d
		}
		if t.Health == "up" {
			up = true
		}
	}
	return matched, up, desc
}

type k8sItem struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Spec struct {
		TLS        []any `json:"tls"`
		Containers []struct {
			Env []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"env"`
			ReadinessProbe any `json:"readinessProbe"`
			Resources      struct {
				Limits map[string]any `json:"limits"`
			} `json:"resources"`
		} `json:"containers"`
		Template struct {
			Metadata struct {
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Spec struct {
				Containers []struct {
					Env []struct {
						Name  string `json:"name"`
						Value string `json:"value"`
					} `json:"env"`
					ReadinessProbe any `json:"readinessProbe"`
					Resources      struct {
						Limits map[string]any `json:"limits"`
					} `json:"resources"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

func (k k8sItem) hasOTelWiring() bool {
	for key := range k.Spec.Template.Metadata.Annotations {
		if strings.HasPrefix(key, "instrumentation.opentelemetry.io/inject") {
			return true
		}
	}
	for _, c := range k.Spec.Template.Spec.Containers {
		for _, e := range c.Env {
			if probes.IsOTelEnv(e.Name, e.Value) {
				return true
			}
		}
	}
	return false
}

func (k k8sItem) hasReadiness() bool {
	for _, c := range k.Spec.Template.Spec.Containers {
		if c.ReadinessProbe != nil {
			return true
		}
	}
	for _, c := range k.Spec.Containers {
		if c.ReadinessProbe != nil {
			return true
		}
	}
	return false
}

func (k k8sItem) hasLimits() bool {
	for _, c := range k.Spec.Template.Spec.Containers {
		if len(c.Resources.Limits) > 0 {
			return true
		}
	}
	for _, c := range k.Spec.Containers {
		if len(c.Resources.Limits) > 0 {
			return true
		}
	}
	return false
}

func loadK8sItems(path string) ([]k8sItem, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var list struct {
		Items []k8sItem `json:"items"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, err
	}
	return list.Items, nil
}

func checkHTTP(ctx context.Context, gapID, targetURL, now string) model.Receipt {
	tctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return model.Receipt{GapID: gapID, Method: "http-probe", CheckedAt: now, Target: targetURL, Status: "fail", EvidenceOutput: err.Error()}
	}
	client := &http.Client{
		Timeout:       8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	start := time.Now()
	resp, err := client.Do(req)
	dur := time.Since(start)
	if err != nil {
		return model.Receipt{GapID: gapID, Method: "http-probe", CheckedAt: now, Target: targetURL, Status: "fail", EvidenceOutput: err.Error()}
	}
	_ = resp.Body.Close()
	status := "pass"
	if resp.StatusCode >= 400 {
		status = "fail"
	}
	return model.Receipt{
		GapID: gapID, Method: "http-probe", CheckedAt: now, Target: targetURL,
		Status: status, EvidenceOutput: fmt.Sprintf("HTTP %d in %dms (read-only)", resp.StatusCode, dur.Milliseconds()),
	}
}

func checkTLS(ctx context.Context, gapID, target, now string) model.Receipt {
	host := strings.TrimPrefix(strings.TrimPrefix(target, "https://"), "http://")
	if idx := strings.IndexByte(host, '/'); idx > 0 {
		host = host[:idx]
	}
	if !strings.Contains(host, ":") {
		host += ":443"
	}
	d := &net.Dialer{Timeout: 8 * time.Second}
	conn, err := tls.DialWithDialer(d, "tcp", host, &tls.Config{MinVersion: tls.VersionTLS12})
	if err != nil {
		return model.Receipt{GapID: gapID, Method: "tls-check", CheckedAt: now, Target: target, Status: "fail", EvidenceOutput: err.Error()}
	}
	defer conn.Close()
	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return model.Receipt{GapID: gapID, Method: "tls-check", CheckedAt: now, Target: target, Status: "fail", EvidenceOutput: "no peer certificates"}
	}
	days := int(time.Until(certs[0].NotAfter).Hours() / 24)
	status := "pass"
	if days < 14 {
		status = "fail"
	}
	return model.Receipt{
		GapID: gapID, Method: "tls-check", CheckedAt: now, Target: target,
		Status: status, EvidenceOutput: fmt.Sprintf("TLS cert %s expires in %d days", certs[0].Subject.CommonName, days),
	}
}

func checkPromLive(ctx context.Context, gapID, promURL string, n model.Node, now string) model.Receipt {
	var promQL string
	if n.RuntimeType == "host" {
		if n.IP != "" {
			promQL = fmt.Sprintf(`up{instance=~"%s.*|.*%s.*"}`, n.IP, n.Service)
		} else {
			promQL = fmt.Sprintf(`up{instance=~".*%s.*"} or up{node="%s"}`, n.Service, n.Service)
		}
	} else if n.Namespace != "" {
		promQL = fmt.Sprintf(`up{namespace="%s",service="%s"} or up{namespace="%s",pod=~"%s-.*"}`, n.Namespace, n.Service, n.Namespace, n.Service)
	} else {
		promQL = fmt.Sprintf(`up{service="%s"}`, n.Service)
	}
	return runPromLiveQuery(ctx, gapID, promURL, promQL, n.Service, now)
}

// networkPromQL returns the read-only PromQL used to verify network-layer gaps
// against well-known network infrastructure scrape targets.
func networkPromQL(ruleID string) string {
	if ruleID == "dns_visibility" {
		return `up{job=~".*(coredns|kube-dns).*"}`
	}
	return `up{job=~".*(blackbox|ingress|nginx|cilium|traefik).*"}`
}

func checkPromLiveNetwork(ctx context.Context, gapID, promURL, ruleID, target, now string) model.Receipt {
	return runPromLiveQuery(ctx, gapID, promURL, networkPromQL(ruleID), target, now)
}

func runPromLiveQuery(ctx context.Context, gapID, promURL, promQL, target, now string) model.Receipt {
	var body []byte
	var statusCode int
	if _, _, _, isK8s := parseK8sProxyURL(promURL); isK8s {
		var err error
		body, err = queryPromK8sProxy(ctx, promURL, promQL)
		if err != nil {
			return model.Receipt{GapID: gapID, Method: "prom-live", CheckedAt: now, Target: target, Status: "fail", EvidenceOutput: err.Error()}
		}
		statusCode = 200
	} else {
		tctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		q := fmt.Sprintf("%s/api/v1/query?query=%s", strings.TrimRight(promURL, "/"), strings.ReplaceAll(promQL, " ", "%20"))
		req, err := http.NewRequestWithContext(tctx, http.MethodGet, q, nil)
		if err != nil {
			return model.Receipt{GapID: gapID, Method: "prom-live", CheckedAt: now, Target: q, Status: "fail", EvidenceOutput: err.Error()}
		}
		resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
		if err != nil {
			return model.Receipt{GapID: gapID, Method: "prom-live", CheckedAt: now, Target: q, Status: "fail", EvidenceOutput: err.Error()}
		}
		defer resp.Body.Close()
		statusCode = resp.StatusCode
		var parsed struct {
			Status string `json:"status"`
			Data   struct {
				Result []any `json:"result"`
			} `json:"data"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&parsed)
		if statusCode == 200 && parsed.Status == "success" && len(parsed.Data.Result) > 0 {
			return model.Receipt{
				GapID: gapID, Method: "prom-live", CheckedAt: now, Target: target,
				Status: "pass", EvidenceOutput: fmt.Sprintf("PromQL %s returned %d active series", promQL, len(parsed.Data.Result)),
			}
		}
		return model.Receipt{
			GapID: gapID, Method: "prom-live", CheckedAt: now, Target: target,
			Status: "fail", EvidenceOutput: fmt.Sprintf("PromQL %s returned 0 series (HTTP %d)", promQL, statusCode),
		}
	}

	var parsed struct {
		Status string `json:"status"`
		Data   struct {
			Result []any `json:"result"`
		} `json:"data"`
	}
	_ = json.Unmarshal(body, &parsed)
	if statusCode == 200 && parsed.Status == "success" && len(parsed.Data.Result) > 0 {
		return model.Receipt{
			GapID: gapID, Method: "prom-live", CheckedAt: now, Target: target,
			Status: "pass", EvidenceOutput: fmt.Sprintf("PromQL %s returned %d active series", promQL, len(parsed.Data.Result)),
		}
	}
	return model.Receipt{
		GapID: gapID, Method: "prom-live", CheckedAt: now, Target: target,
		Status: "fail", EvidenceOutput: fmt.Sprintf("PromQL %s returned 0 series", promQL),
	}
}

func fetchTraceServices(ctx context.Context, tracesURL string) map[string]string {
	out := map[string]string{}
	body, status, err := queryK8sOrHTTP(ctx, tracesURL, "/select/jaeger/api/services")
	if err != nil || status >= 400 {
		// Fallback to standard Jaeger API path if non-VictoriaTraces endpoint.
		body, status, err = queryK8sOrHTTP(ctx, tracesURL, "/api/services")
		if err != nil || status >= 400 {
			return out
		}
	}
	var parsed struct {
		Data []string `json:"data"`
	}
	if json.Unmarshal(body, &parsed) == nil {
		for _, s := range parsed.Data {
			out[strings.ToLower(s)] = s
			out[probes.Slug(s)] = s
		}
	}
	return out
}

var sensitiveSpanKeys = []string{
	"password", "passwd", "secret", "authorization", "cookie", "set-cookie",
	"api_key", "apikey", "x-api-key", "access_token", "refresh_token", "id_token",
	"session_token", "private_key", "credit_card", "ssn",
}

func isSensitiveSpanKey(k string) bool {
	lk := strings.ToLower(strings.TrimSpace(k))
	for _, pat := range sensitiveSpanKeys {
		if lk == pat || strings.HasSuffix(lk, "."+pat) || strings.HasSuffix(lk, "_"+pat) || strings.Contains(lk, "password") || strings.Contains(lk, "secret") {
			return true
		}
	}
	return false
}

// inspectTracesForPII queries up to 3 recent traces for serviceName and returns
// (traceCount, uniqueSensitiveKeys). Read-only GET.
func inspectTracesForPII(ctx context.Context, tracesURL, serviceName string) (int, []string) {
	q := "service=" + url.QueryEscape(serviceName) + "&limit=3"
	body, status, err := queryK8sOrHTTP(ctx, tracesURL, "/select/jaeger/api/traces?"+q)
	if err != nil || status >= 400 {
		body, status, err = queryK8sOrHTTP(ctx, tracesURL, "/api/traces?"+q)
		if err != nil || status >= 400 {
			return 0, nil
		}
	}
	var parsed struct {
		Data []struct {
			Spans []struct {
				Tags []struct {
					Key string `json:"key"`
				} `json:"tags"`
			} `json:"spans"`
			Processes map[string]struct {
				Tags []struct {
					Key string `json:"key"`
				} `json:"tags"`
			} `json:"processes"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return 0, nil
	}
	seen := map[string]bool{}
	var found []string
	for _, tr := range parsed.Data {
		for _, sp := range tr.Spans {
			for _, tag := range sp.Tags {
				if isSensitiveSpanKey(tag.Key) && !seen[tag.Key] {
					seen[tag.Key] = true
					found = append(found, tag.Key)
				}
			}
		}
		for _, proc := range tr.Processes {
			for _, tag := range proc.Tags {
				if isSensitiveSpanKey(tag.Key) && !seen[tag.Key] {
					seen[tag.Key] = true
					found = append(found, tag.Key)
				}
			}
		}
	}
	sort.Strings(found)
	return len(parsed.Data), found
}

func checkTracesLive(ctx context.Context, tracesURL, gapID, projectName string, n model.Node, services map[string]string, now string) model.Receipt {
	projSlug := probes.Slug(projectName)
	matchedSvc := services[strings.ToLower(n.Service)]
	if matchedSvc == "" {
		matchedSvc = services[probes.Slug(n.Service)]
	}
	if matchedSvc == "" && (n.Service == "app" || n.Service == projSlug) && projSlug != "" {
		matchedSvc = services[projSlug]
	}
	if matchedSvc != "" {
		trCount, sensitive := inspectTracesForPII(ctx, tracesURL, matchedSvc)
		if len(sensitive) > 0 {
			return model.Receipt{
				GapID: gapID, Method: "victoriatraces-live", CheckedAt: now, Target: matchedSvc,
				Status: "fail",
				EvidenceOutput: fmt.Sprintf("VictoriaTraces found spans for %q, but PII/sensitive attributes detected (%s) — redact before resolving", matchedSvc, strings.Join(sensitive, ", ")),
			}
		}
		detail := fmt.Sprintf("VictoriaTraces confirms live trace spans for service %q", matchedSvc)
		if trCount > 0 {
			detail += fmt.Sprintf(" (PII check: clean across %d trace(s))", trCount)
		}
		return model.Receipt{
			GapID: gapID, Method: "victoriatraces-live", CheckedAt: now, Target: matchedSvc,
			Status: "pass", EvidenceOutput: detail,
		}
	}
	return model.Receipt{
		GapID: gapID, Method: "victoriatraces-live", CheckedAt: now, Target: n.Service,
		Status: "fail", EvidenceOutput: fmt.Sprintf("VictoriaTraces has no recent trace spans for service %q", n.Service),
	}
}

// SendWebhook posts a Slack/Discord/generic JSON drift alert when regressions are detected.
func SendWebhook(ctx context.Context, webhookURL, project string, score model.ScoreSummary, res *Result) error {
	if strings.TrimSpace(webhookURL) == "" || res == nil {
		return nil
	}
	msg := fmt.Sprintf(
		"[o11y-blueprint] %s: %d regression(s) detected (Score: %d%% — App %d%%, Infra %d%%, Net %d%%)\nRegressed: %s",
		project, len(res.Regressed), score.Overall, score.App, score.Infra, score.Network, strings.Join(res.Regressed, ", "),
	)
	payload, _ := json.Marshal(map[string]any{
		"text":      msg, // Slack / generic
		"content":   msg, // Discord
		"project":   project,
		"score":     score,
		"regressed": res.Regressed,
		"failed":    res.Failed,
		"resolved":  res.Resolved,
	})
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, webhookURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	return nil
}

func checkLogsLive(ctx context.Context, gapID, logsURL, projectName string, n model.Node, now string) model.Receipt {
	qTerm := n.Service
	if qTerm == "app" && projectName != "" {
		qTerm = probes.Slug(projectName)
	}
	query := fmt.Sprintf("_time:24h %s", qTerm)
	if n.Namespace != "" {
		query = fmt.Sprintf("_time:24h k8s.namespace.name:%s %s", n.Namespace, qTerm)
	}
	apiPath := "/select/logsql/query?limit=1&query=" + strings.ReplaceAll(query, " ", "%20")
	body, status, err := queryK8sOrHTTP(ctx, logsURL, apiPath)
	if err != nil {
		return model.Receipt{GapID: gapID, Method: "victorialogs-live", CheckedAt: now, Target: n.Service, Status: "fail", EvidenceOutput: err.Error()}
	}
	trimmed := strings.TrimSpace(string(body))
	if status == 200 && len(trimmed) > 2 && strings.Contains(trimmed, `"_msg"`) {
		return model.Receipt{
			GapID: gapID, Method: "victorialogs-live", CheckedAt: now, Target: n.Service,
			Status: "pass", EvidenceOutput: fmt.Sprintf("VictoriaLogs returned live structured logs for %q (%s)", n.Service, query),
		}
	}
	return model.Receipt{
		GapID: gapID, Method: "victorialogs-live", CheckedAt: now, Target: n.Service,
		Status: "fail", EvidenceOutput: fmt.Sprintf("VictoriaLogs returned 0 log entries for %q (HTTP %d)", n.Service, status),
	}
}
