package verify

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/probes"
)

type TelemetryLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

type ExistingAlert struct {
	Name     string `json:"name"`
	Group    string `json:"group,omitempty"`
	State    string `json:"state"` // inactive | pending | firing
	Severity string `json:"severity,omitempty"`
}

type NodeTelemetry struct {
	NodeID         string          `json:"node_id"`
	CPUPercent     *float64        `json:"cpu_percent,omitempty"`
	MemPercent     *float64        `json:"mem_percent,omitempty"`
	CPUMillicores  *float64        `json:"cpu_millicores,omitempty"`
	MemMiB         *float64        `json:"mem_mib,omitempty"`
	ExistingAlerts []ExistingAlert `json:"existing_alerts,omitempty"`
	Links          []TelemetryLink `json:"links,omitempty"`
}

type TelemetrySnapshot struct {
	FetchedAt     string                   `json:"fetched_at"`
	ByNode        map[string]NodeTelemetry `json:"by_node"`
	ProjectAlerts []ExistingAlert          `json:"project_alerts,omitempty"`
	TotalRules    int                      `json:"total_rules"`
	FiringAlerts  int                      `json:"firing_alerts"`
}

type TelemetryOptions struct {
	PromURL           string
	AlertsURL         string
	GrafanaURL        string
	GrafanaDashboards map[string]string // keys: host | workload | service | alerts
	DatadogSite       string            // e.g. datadoghq.com, datadoghq.eu
	Namespace         string
}

// FetchLiveTelemetry queries read-only Prometheus/VictoriaMetrics + vmalert/Prometheus rules
// to enrich each blueprint node with live CPU/memory utilization, existing alert rules,
// and direct Grafana / Datadog deep-links.
func FetchLiveTelemetry(ctx context.Context, bp *model.Blueprint, opts TelemetryOptions) *TelemetrySnapshot {
	snap := &TelemetrySnapshot{
		FetchedAt: time.Now().UTC().Format(time.RFC3339),
		ByNode:    map[string]NodeTelemetry{},
	}
	if bp == nil {
		return snap
	}

	hostCPU := map[string]float64{}
	hostMem := map[string]float64{}
	podCPU := map[string]float64{} // key: ns/podPrefix -> millicores
	podMem := map[string]float64{} // key: ns/podPrefix -> MiB

	var (
		unameSamples   []promSample
		hostCPUSamples []promSample
		hostMemSamples []promSample
		podCPUSamples  []promSample
		podMemSamples  []promSample
		allRules       []ExistingAlert
		wg             sync.WaitGroup
	)

	if strings.TrimSpace(opts.PromURL) != "" {
		nsFilter := ""
		if strings.TrimSpace(opts.Namespace) != "" {
			nsFilter = fmt.Sprintf(`namespace=%q,`, strings.TrimSpace(opts.Namespace))
		}
		cpuQ := fmt.Sprintf(`sum by (namespace, pod) (rate(container_cpu_usage_seconds_total{%spod!="",container!="",container!="POD"}[5m])) * 1000`, nsFilter)
		memQ := fmt.Sprintf(`sum by (namespace, pod) (container_memory_working_set_bytes{%spod!="",container!="",container!="POD"}) / 1048576`, nsFilter)

		wg.Add(5)
		go func() { defer wg.Done(); unameSamples = queryPromVector(ctx, opts.PromURL, `node_uname_info`) }()
		go func() { defer wg.Done(); hostCPUSamples = queryPromVector(ctx, opts.PromURL, `100 - (avg by (instance) (rate(node_cpu_seconds_total{mode="idle"}[5m])) * 100)`) }()
		go func() { defer wg.Done(); hostMemSamples = queryPromVector(ctx, opts.PromURL, `(1 - (node_memory_MemAvailable_bytes / node_memory_MemTotal_bytes)) * 100`) }()
		go func() { defer wg.Done(); podCPUSamples = queryPromVector(ctx, opts.PromURL, cpuQ) }()
		go func() { defer wg.Done(); podMemSamples = queryPromVector(ctx, opts.PromURL, memQ) }()
	}

	rulesURL := strings.TrimSpace(opts.AlertsURL)
	if rulesURL == "" {
		rulesURL = strings.TrimSpace(opts.PromURL)
	}
	if rulesURL != "" {
		wg.Add(1)
		go func() { defer wg.Done(); allRules = fetchAlertRules(ctx, rulesURL) }()
	}
	wg.Wait()

	instToHost := map[string]string{}
	for _, s := range unameSamples {
		inst := s.Metric["instance"]
		nn := s.Metric["nodename"]
		if inst != "" && nn != "" {
			instToHost[inst] = strings.ToLower(nn)
			if hostOnly := stripPort(inst); hostOnly != "" {
				instToHost[hostOnly] = strings.ToLower(nn)
			}
		}
	}
	for _, s := range hostCPUSamples {
		inst := s.Metric["instance"]
		if inst == "" {
			continue
		}
		val := round1(s.Value)
		hostCPU[strings.ToLower(inst)] = val
		if h := stripPort(inst); h != "" {
			hostCPU[strings.ToLower(h)] = val
		}
		if nn := instToHost[inst]; nn != "" {
			hostCPU[nn] = val
		}
	}
	for _, s := range hostMemSamples {
		inst := s.Metric["instance"]
		if inst == "" {
			continue
		}
		val := round1(s.Value)
		hostMem[strings.ToLower(inst)] = val
		if h := stripPort(inst); h != "" {
			hostMem[strings.ToLower(h)] = val
		}
		if nn := instToHost[inst]; nn != "" {
			hostMem[nn] = val
		}
	}
	for _, s := range podCPUSamples {
		ns := strings.ToLower(s.Metric["namespace"])
		pod := strings.ToLower(s.Metric["pod"])
		if pod != "" {
			podCPU[ns+"/"+pod] = round1(s.Value)
		}
	}
	for _, s := range podMemSamples {
		ns := strings.ToLower(s.Metric["namespace"])
		pod := strings.ToLower(s.Metric["pod"])
		if pod != "" {
			podMem[ns+"/"+pod] = round1(s.Value)
		}
	}

	snap.TotalRules = len(allRules)
	for _, r := range allRules {
		if r.State == "firing" {
			snap.FiringAlerts++
		}
	}

	projSlug := probes.Slug(bp.Project)
	for _, r := range allRules {
		low := strings.ToLower(r.Name + " " + r.Group)
		if projSlug != "" && strings.Contains(low, projSlug) {
			snap.ProjectAlerts = append(snap.ProjectAlerts, r)
		}
	}

	grafBase := strings.TrimRight(strings.TrimSpace(opts.GrafanaURL), "/")
	ddSite := strings.TrimSpace(opts.DatadogSite)

	for _, n := range bp.Nodes {
		nt := NodeTelemetry{NodeID: n.ID}
		svcLow := strings.ToLower(n.Service)
		lblLow := strings.ToLower(n.Label)
		ipLow := strings.ToLower(n.IP)

		if n.RuntimeType == "host" {
			for _, key := range []string{lblLow, svcLow, ipLow} {
				if key == "" {
					continue
				}
				if v, ok := hostCPU[key]; ok && nt.CPUPercent == nil {
					vc := v
					nt.CPUPercent = &vc
				}
				if v, ok := hostMem[key]; ok && nt.MemPercent == nil {
					vc := v
					nt.MemPercent = &vc
				}
			}
		} else if n.Layer == "infra" && n.Platform == "kubernetes" {
			ns := strings.ToLower(n.Namespace)
			if ns == "" {
				ns = strings.ToLower(opts.Namespace)
			}
			var sumCPU, sumMem float64
			var foundCPU, foundMem bool
			for k, v := range podCPU {
				if matchesPodKey(k, ns, svcLow) {
					sumCPU += v
					foundCPU = true
				}
			}
			for k, v := range podMem {
				if matchesPodKey(k, ns, svcLow) {
					sumMem += v
					foundMem = true
				}
			}
			if foundCPU {
				vc := round1(sumCPU)
				nt.CPUMillicores = &vc
			}
			if foundMem {
				vc := round1(sumMem)
				nt.MemMiB = &vc
			}
		}

		// Attach matching existing alert rules
		for _, r := range allRules {
			low := strings.ToLower(r.Name + " " + r.Group)
			if (svcLow != "" && len(svcLow) >= 3 && strings.Contains(low, svcLow)) ||
				(n.RuntimeType == "host" && (strings.Contains(low, "node") || strings.Contains(low, lblLow))) {
				nt.ExistingAlerts = append(nt.ExistingAlerts, r)
				if len(nt.ExistingAlerts) >= 6 {
					break
				}
			}
		}

		// Build Grafana deep-links
		if grafBase != "" {
			if n.RuntimeType == "host" {
				if uid := opts.GrafanaDashboards["host"]; uid != "" {
					nt.Links = append(nt.Links, TelemetryLink{
						Label: "Grafana Host Dashboard",
						URL:   fmt.Sprintf("%s/d/%s", grafBase, uid),
					})
				}
				expr := fmt.Sprintf(`100 - (avg by (instance) (rate(node_cpu_seconds_total{mode="idle",instance=~"%s.*"}[5m])) * 100)`, nonEmptyStr(n.IP, n.Label))
				nt.Links = append(nt.Links, TelemetryLink{
					Label: "Explore CPU in Grafana",
					URL:   grafanaExploreURL(grafBase, expr),
				})
			} else if n.Layer == "infra" && n.Platform == "kubernetes" {
				if uid := opts.GrafanaDashboards["workload"]; uid != "" {
					nt.Links = append(nt.Links, TelemetryLink{
						Label: "Grafana Workload Dashboard",
						URL:   fmt.Sprintf("%s/d/%s", grafBase, uid),
					})
				}
				ns := nonEmptyStr(n.Namespace, opts.Namespace)
				expr := fmt.Sprintf(`sum by (pod) (rate(container_cpu_usage_seconds_total{namespace=%q,pod=~"%s.*",container!="",container!="POD"}[5m])) * 1000`, ns, n.Service)
				nt.Links = append(nt.Links, TelemetryLink{
					Label: "Explore Pod CPU",
					URL:   grafanaExploreURL(grafBase, expr),
				})
			} else if n.Layer == "app" {
				if uid := opts.GrafanaDashboards["service"]; uid != "" {
					nt.Links = append(nt.Links, TelemetryLink{
						Label: "Grafana Service SLO",
						URL:   fmt.Sprintf("%s/d/%s", grafBase, uid),
					})
				}
				expr := fmt.Sprintf(`up{service=%q}`, n.Service)
				nt.Links = append(nt.Links, TelemetryLink{
					Label: "Explore Metrics",
					URL:   grafanaExploreURL(grafBase, expr),
				})
			}
			if len(nt.ExistingAlerts) > 0 {
				if uid := opts.GrafanaDashboards["alerts"]; uid != "" {
					nt.Links = append(nt.Links, TelemetryLink{
						Label: "Grafana Alerts",
						URL:   fmt.Sprintf("%s/d/%s", grafBase, uid),
					})
				}
			}
		}

		// Build Datadog deep-links
		if ddSite != "" {
			if n.RuntimeType == "host" {
				nt.Links = append(nt.Links, TelemetryLink{
					Label: "Datadog Host",
					URL:   fmt.Sprintf("https://app.%s/infrastructure?search=%s", ddSite, url.QueryEscape(n.Label)),
				})
			} else if n.Layer == "app" && n.Service != "" {
				nt.Links = append(nt.Links, TelemetryLink{
					Label: "Datadog APM",
					URL:   fmt.Sprintf("https://app.%s/apm/service/%s", ddSite, url.PathEscape(n.Service)),
				})
			}
		}

		if nt.CPUPercent != nil || nt.MemPercent != nil || nt.CPUMillicores != nil || nt.MemMiB != nil || len(nt.ExistingAlerts) > 0 || len(nt.Links) > 0 {
			snap.ByNode[n.ID] = nt
		}
	}

	return snap
}

type promSample struct {
	Metric map[string]string
	Value  float64
}

func queryPromVector(ctx context.Context, promURL, expr string) []promSample {
	path := "/api/v1/query?query=" + url.QueryEscape(expr)
	body, status, err := queryK8sOrHTTP(ctx, promURL, path)
	if err != nil || status >= 400 {
		return nil
	}
	var parsed struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Value  []any             `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &parsed) != nil || parsed.Status != "success" {
		return nil
	}
	var out []promSample
	for _, r := range parsed.Data.Result {
		if len(r.Value) < 2 {
			continue
		}
		vs, ok := r.Value[1].(string)
		if !ok {
			continue
		}
		f, err := strconv.ParseFloat(vs, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			continue
		}
		out = append(out, promSample{Metric: r.Metric, Value: f})
	}
	return out
}

func fetchAlertRules(ctx context.Context, rulesURL string) []ExistingAlert {
	body, status, err := queryK8sOrHTTP(ctx, rulesURL, "/api/v1/rules")
	if err != nil || status >= 400 {
		return nil
	}
	var parsed struct {
		Status string `json:"status"`
		Data   struct {
			Groups []struct {
				Name  string `json:"name"`
				Rules []struct {
					Name   string            `json:"name"`
					Type   string            `json:"type"`
					State  string            `json:"state"`
					Labels map[string]string `json:"labels"`
				} `json:"rules"`
			} `json:"groups"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &parsed) != nil || parsed.Status != "success" {
		return nil
	}
	var out []ExistingAlert
	for _, g := range parsed.Data.Groups {
		for _, r := range g.Rules {
			if r.Type != "" && r.Type != "alerting" {
				continue
			}
			st := r.State
			if st == "" {
				st = "inactive"
			}
			out = append(out, ExistingAlert{
				Name:     r.Name,
				Group:    g.Name,
				State:    st,
				Severity: r.Labels["severity"],
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].State != out[j].State {
			return out[i].State == "firing"
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func matchesPodKey(key, ns, svc string) bool {
	if svc == "" {
		return false
	}
	parts := strings.SplitN(key, "/", 2)
	if len(parts) != 2 {
		return false
	}
	pns, pod := parts[0], parts[1]
	if ns != "" && pns != ns {
		return false
	}
	return pod == svc || strings.HasPrefix(pod, svc+"-") || strings.Contains(pod, "-"+svc+"-")
}

func grafanaExploreURL(base, expr string) string {
	panes, _ := json.Marshal(map[string]any{
		"a": map[string]any{
			"queries": []map[string]any{{"refId": "A", "expr": expr}},
		},
	})
	return fmt.Sprintf("%s/explore?schemaVersion=1&panes=%s", base, url.QueryEscape(string(panes)))
}

func stripPort(hostport string) string {
	if i := strings.LastIndexByte(hostport, ':'); i > 0 {
		return hostport[:i]
	}
	return hostport
}

func round1(f float64) float64 {
	return math.Round(f*10) / 10
}

func nonEmptyStr(v, fb string) string {
	if strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fb
}
