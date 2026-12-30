package verify_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bismigel/o11y-blueprint/internal/graph"
	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/probes"
	"github.com/bismigel/o11y-blueprint/internal/scorer"
	"github.com/bismigel/o11y-blueprint/internal/store"
	"github.com/bismigel/o11y-blueprint/internal/verify"
)

func TestStrictValidationLifecycleAndValidatedScore(t *testing.T) {
	ctx := context.Background()
	fixture := filepath.Join("..", "..", "examples", "checkout-platform")
	st, err := store.Open(filepath.Join(t.TempDir(), "workspace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 1. Initial discovery -> all detected gaps are open, validated score is 0%.
	raw, err := probes.Run(ctx, probes.Options{
		RepoPath: fixture,
		IaCPaths: []string{filepath.Join(fixture, "infra-repo")},
		K8sDump:  filepath.Join(fixture, "k8s-dump.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	bp := graph.Build(raw)
	if err := st.SaveDiscovery(ctx, bp); err != nil {
		t.Fatal(err)
	}
	loaded, _ := st.LoadBlueprint(ctx)
	s0 := scorer.Calculate(loaded)
	if s0.Overall != 0 || s0.ResolvedChecks != 0 {
		t.Fatalf("expected 0%% validated score before runtime verification, got %+v", s0)
	}

	// 2. Mark a gap `implemented` -> MUST NOT increase validated score!
	targetGap := "app:checkout-api:red_metrics"
	if _, err := st.SetImplemented(ctx, targetGap); err != nil {
		// Fall back to any infra_metrics gap if checkout-api already had red_metrics statically.
		for _, g := range loaded.Gaps {
			if g.RuleID == "infra_metrics" || g.RuleID == "red_metrics" {
				targetGap = g.ID
				break
			}
		}
		if _, err := st.SetImplemented(ctx, targetGap); err != nil {
			t.Fatalf("set implemented %s: %v", targetGap, err)
		}
	}
	loaded, _ = st.LoadBlueprint(ctx)
	sImpl := scorer.Calculate(loaded)
	if sImpl.Overall != 0 || sImpl.ImplementedChecks == 0 {
		t.Fatalf("implemented gaps must NOT increase validated score: %+v", sImpl)
	}

	// 3. Passing runtime verify against prom-targets.json -> attaches receipt, moves to resolved, increases score!
	vRes, err := verify.Run(ctx, verify.Options{
		Store:       st,
		All:         true,
		K8sDump:     filepath.Join(fixture, "k8s-dump.json"),
		PromTargets: []string{filepath.Join(fixture, "prom-targets.json")},
	})
	if err != nil {
		t.Fatalf("verify.Run: %v", err)
	}
	if len(vRes.Resolved) == 0 {
		t.Fatalf("expected at least 1 resolved gap from checkout-platform prom-targets.json, got %+v", vRes)
	}
	g, _ := st.GetGap(ctx, targetGap)
	if g.Status != model.StatusResolved || g.Receipt == nil || g.Receipt.Status != "pass" {
		t.Fatalf("expected resolved gap with passing receipt, got %+v", g)
	}
	loaded, _ = st.LoadBlueprint(ctx)
	sResolved := scorer.Calculate(loaded)
	if sResolved.Overall <= sImpl.Overall || sResolved.ResolvedChecks == 0 {
		t.Fatalf("expected validated score to increase after runtime verification: before=%+v after=%+v", sImpl, sResolved)
	}

	// 4. Subsequent failing check on a resolved gap -> reopens as regression and drops score.
	downProm := filepath.Join(t.TempDir(), "down-prom.json")
	_ = os.WriteFile(downProm, []byte(`[{"labels":{"service":"checkout-api","namespace":"checkout"},"health":"down"}]`), 0o644)
	if _, err := verify.Run(ctx, verify.Options{
		Store:       st,
		GapID:       targetGap,
		PromTargets: []string{downProm},
	}); err != nil {
		t.Fatalf("verify fail check: %v", err)
	}
	gReg, _ := st.GetGap(ctx, targetGap)
	if gReg.Status != model.StatusRegression {
		t.Fatalf("expected regression on failing re-verification, got %s", gReg.Status)
	}
}

func TestVerifyNetworkPromSnapshot(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "workspace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Network gaps target edges, not nodes.
	bp := &model.Blueprint{
		Project: "net-verify",
		Nodes: []model.Node{
			{ID: "app:app", Layer: "app", Service: "app", Kind: "service"},
			{ID: "network:ingress-nginx", Layer: "network", Service: "ingress-nginx", Kind: "ingress", Namespace: "ingress-nginx"},
		},
		Edges: []model.Edge{
			{ID: "network:edge-dns", Layer: "network", From: "app:app", To: "network:ingress-nginx", Protocol: "udp", Relation: "routes_to"},
			{ID: "network:edge-lat", Layer: "network", From: "app:app", To: "network:ingress-nginx", Protocol: "http", Relation: "routes_to"},
		},
		Gaps: []model.Gap{
			{ID: "network:edge-dns:dns_visibility", Layer: "network", TargetID: "network:edge-dns", RuleID: "dns_visibility", Severity: "medium", Title: "Monitor DNS resolution for network hop", Status: model.StatusOpen},
			{ID: "network:edge-lat:latency_metrics", Layer: "network", TargetID: "network:edge-lat", RuleID: "latency_metrics", Severity: "critical", Title: "Measure network hop latency", Status: model.StatusOpen},
		},
	}
	if err := st.SaveDiscovery(ctx, bp); err != nil {
		t.Fatal(err)
	}

	snap := filepath.Join(t.TempDir(), "prom-targets.json")
	_ = os.WriteFile(snap, []byte(`[
		{"labels":{"job":"coredns","namespace":"kube-system","__meta_kubernetes_pod_name":"coredns-abc123"},"health":"up"},
		{"labels":{"job":"ingress-nginx","namespace":"ingress-nginx","app":"ingress-nginx"},"health":"up"}
	]`), 0o644)

	res, err := verify.Run(ctx, verify.Options{
		Store:       st,
		All:         true,
		PromTargets: []string{snap},
	})
	if err != nil {
		t.Fatalf("verify.Run: %v", err)
	}
	for _, id := range []string{"network:edge-dns:dns_visibility", "network:edge-lat:latency_metrics"} {
		g, err := st.GetGap(ctx, id)
		if err != nil {
			t.Fatalf("GetGap %s: %v", id, err)
		}
		if g.Status != model.StatusResolved || g.Receipt == nil ||
			g.Receipt.Method != "prom-snapshot" || g.Receipt.Status != "pass" {
			t.Fatalf("expected %s resolved via prom-snapshot pass receipt, got status=%s receipt=%+v (run=%+v)", id, g.Status, g.Receipt, res)
		}
	}
}

func TestSyncRuntimeReadOnlyK8sProxy(t *testing.T) {
	dir := t.TempDir()
	var calls []string
	res, err := verify.SyncRuntime(context.Background(), verify.SyncOptions{
		OutDir:    dir,
		Namespace: "checkout-app",
		PromURL:   "k8s://monitoring/victoriametrics:8428",
		ExecRunner: func(ctx context.Context, bin string, args ...string) ([]byte, error) {
			calls = append(calls, strings.Join(args, " "))
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "/api/v1/targets") {
				return []byte(`{"status":"success","data":{"activeTargets":[{"labels":{"namespace":"checkout-app","service":"app","job":"checkout-app"},"health":"up"}]}}`), nil
			}
			if strings.Contains(joined, "get nodes") {
				return []byte(`{"items":[{"kind":"Node","metadata":{"name":"worker-01"},"status":{"addresses":[{"type":"InternalIP","address":"10.0.0.12"}]}}]}`), nil
			}
			return []byte(`{"items":[{"kind":"Pod","metadata":{"name":"app-1","namespace":"checkout-app"},"spec":{"nodeName":"worker-01"}}]}`), nil
		},
	})
	if err != nil {
		t.Fatalf("SyncRuntime failed: %v", err)
	}
	if res.K8sItemCount != 2 {
		t.Fatalf("expected 2 merged k8s items, got %d", res.K8sItemCount)
	}
	if res.PromTargetCount != 1 {
		t.Fatalf("expected 1 prom target, got %d", res.PromTargetCount)
	}
	if len(calls) != 3 {
		t.Fatalf("expected 3 read-only kubectl calls, got %d: %v", len(calls), calls)
	}
}

func TestCheckTracesLivePIIGuard(t *testing.T) {
	ctx := context.Background()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/services":
			_, _ = w.Write([]byte(`{"data":["kratos","checkout-api"]}`))
		case "/api/traces":
			svc := r.URL.Query().Get("service")
			if svc == "kratos" {
				_, _ = w.Write([]byte(`{"data":[{"spans":[{"tags":[{"key":"http.request.header.authorization"},{"key":"http.method"}]}]}]}`))
			} else {
				_, _ = w.Write([]byte(`{"data":[{"spans":[{"tags":[{"key":"http.method"},{"key":"http.status_code"}]}]}]}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "workspace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	bp := model.Blueprint{
		Project: "demo",
		Nodes: []model.Node{
			{ID: "app:kratos", Layer: "app", Service: "kratos", Label: "kratos"},
			{ID: "app:checkout-api", Layer: "app", Service: "checkout-api", Label: "checkout-api"},
		},
		Gaps: []model.Gap{
			{ID: "app:kratos:trace_enabled", Layer: "app", TargetID: "app:kratos", RuleID: "trace_enabled", Severity: "high", Title: "Trace", Status: model.StatusOpen},
			{ID: "app:checkout-api:trace_enabled", Layer: "app", TargetID: "app:checkout-api", RuleID: "trace_enabled", Severity: "high", Title: "Trace", Status: model.StatusOpen},
		},
	}
	if err := st.SaveDiscovery(ctx, &bp); err != nil {
		t.Fatal(err)
	}

	res, err := verify.Run(ctx, verify.Options{
		Store:     st,
		All:       true,
		TracesURL: ts.URL,
	})
	if err != nil {
		t.Fatalf("verify.Run failed: %v", err)
	}
	if len(res.Resolved) != 1 || res.Resolved[0] != "app:checkout-api:trace_enabled" {
		t.Fatalf("expected only checkout-api resolved, got resolved=%v failed=%v", res.Resolved, res.Failed)
	}
	kratosGap, _ := st.GetGap(ctx, "app:kratos:trace_enabled")
	if kratosGap.Receipt == nil || kratosGap.Receipt.Status != "fail" || !strings.Contains(kratosGap.Receipt.EvidenceOutput, "authorization") {
		t.Fatalf("expected kratos PII failure receipt, got %+v", kratosGap.Receipt)
	}
	cleanGap, _ := st.GetGap(ctx, "app:checkout-api:trace_enabled")
	if cleanGap.Receipt == nil || cleanGap.Receipt.Status != "pass" || !strings.Contains(cleanGap.Receipt.EvidenceOutput, "PII check: clean") {
		t.Fatalf("expected clean PII pass receipt, got %+v", cleanGap.Receipt)
	}
}

func TestRegressionTrackingAndWebhook(t *testing.T) {
	ctx := context.Background()
	var gotBody string
	wh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if txt, ok := payload["text"].(string); ok {
			gotBody = txt
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer wh.Close()

	res := &verify.Result{Checked: 2, Failed: []string{"app:web:red_metrics"}, Regressed: []string{"app:web:red_metrics"}}
	if err := verify.SendWebhook(ctx, wh.URL, "demo", model.ScoreSummary{Overall: 50, App: 40, Infra: 60, Network: 50}, res); err != nil {
		t.Fatalf("SendWebhook failed: %v", err)
	}
	if !strings.Contains(gotBody, "1 regression(s)") || !strings.Contains(gotBody, "app:web:red_metrics") {
		t.Fatalf("unexpected webhook payload: %q", gotBody)
	}
}

func TestFetchLiveTelemetry(t *testing.T) {
	ctx := context.Background()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/query":
			q := r.URL.Query().Get("query")
			switch {
			case strings.Contains(q, "node_uname_info"):
				_, _ = w.Write([]byte(`{"status":"success","data":{"result":[{"metric":{"instance":"10.0.0.12:9100","nodename":"worker-01"},"value":[1,"1"]}]}}`))
			case strings.Contains(q, "node_cpu_seconds_total"):
				_, _ = w.Write([]byte(`{"status":"success","data":{"result":[{"metric":{"instance":"10.0.0.12:9100"},"value":[1,"23.45"]}]}}`))
			case strings.Contains(q, "node_memory_MemAvailable_bytes"):
				_, _ = w.Write([]byte(`{"status":"success","data":{"result":[{"metric":{"instance":"10.0.0.12:9100"},"value":[1,"61.2"]}]}}`))
			case strings.Contains(q, "container_cpu_usage_seconds_total"):
				_, _ = w.Write([]byte(`{"status":"success","data":{"result":[{"metric":{"namespace":"prod","pod":"checkout-api-abc-123"},"value":[1,"42.5"]}]}}`))
			case strings.Contains(q, "container_memory_working_set_bytes"):
				_, _ = w.Write([]byte(`{"status":"success","data":{"result":[{"metric":{"namespace":"prod","pod":"checkout-api-abc-123"},"value":[1,"185.0"]}]}}`))
			default:
				_, _ = w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
			}
		case "/api/v1/rules":
			_, _ = w.Write([]byte(`{"status":"success","data":{"groups":[{"name":"checkout-alerts","rules":[{"name":"CheckoutApiHighErrorRate","type":"alerting","state":"inactive","labels":{"severity":"critical"}}]}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	bp := &model.Blueprint{
		Project: "checkout",
		Nodes: []model.Node{
			{ID: "infra-host-worker-01", Layer: "infra", RuntimeType: "host", Label: "worker-01", IP: "10.0.0.12"},
			{ID: "infra-deployment-checkout-api", Layer: "infra", Platform: "kubernetes", Service: "checkout-api", Namespace: "prod"},
			{ID: "checkout-api", Layer: "app", Service: "checkout-api", Label: "Checkout API"},
		},
	}
	snap := verify.FetchLiveTelemetry(ctx, bp, verify.TelemetryOptions{
		PromURL:           ts.URL,
		AlertsURL:         ts.URL,
		GrafanaURL:        "https://grafana.example.com",
		GrafanaDashboards: map[string]string{"host": "cluster-overview", "service": "checkout-slo"},
		Namespace:         "prod",
	})
	hostT := snap.ByNode["infra-host-worker-01"]
	if hostT.CPUPercent == nil || *hostT.CPUPercent != 23.5 || hostT.MemPercent == nil || *hostT.MemPercent != 61.2 {
		t.Fatalf("unexpected host telemetry: %+v", hostT)
	}
	podT := snap.ByNode["infra-deployment-checkout-api"]
	if podT.CPUMillicores == nil || *podT.CPUMillicores != 42.5 || podT.MemMiB == nil || *podT.MemMiB != 185.0 {
		t.Fatalf("unexpected pod telemetry: %+v", podT)
	}
	if len(hostT.Links) == 0 || !strings.Contains(hostT.Links[0].URL, "grafana.example.com/d/cluster-overview") {
		t.Fatalf("expected grafana host deep link, got %+v", hostT.Links)
	}
	if snap.TotalRules != 1 || len(snap.ProjectAlerts) != 1 {
		t.Fatalf("expected 1 existing rule, got total=%d proj=%d", snap.TotalRules, len(snap.ProjectAlerts))
	}
}
