package generate_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bismigel/o11y-blueprint/internal/generate"
	"github.com/bismigel/o11y-blueprint/internal/model"
)

func sampleBlueprint() *model.Blueprint {
	return &model.Blueprint{
		Project: "checkout-platform",
		Score:   model.ScoreSummary{Overall: 45, App: 40, Infra: 50, Network: 50},
		Journeys: []model.Journey{
			{ID: "checkout", Name: "Checkout", Steps: []string{"checkout-api", "payments-api"}},
		},
		Nodes: []model.Node{
			{ID: "checkout-api", Layer: "app", Service: "checkout-api", Label: "Checkout API"},
			{ID: "payments-api", Layer: "app", Service: "payments-api", Label: "Payments API"},
			{ID: "infra-deployment-checkout-api", Layer: "infra", Service: "checkout-api", Platform: "kubernetes", Namespace: "prod"},
			{ID: "net-ingress-checkout", Layer: "network", Kind: "ingress", Label: "Checkout Ingress"},
		},
	}
}

func TestGenerateAllTargets(t *testing.T) {
	bp := sampleBlueprint()

	// 1. Prometheus / VictoriaMetrics YAML
	promArt, err := generate.Generate(bp, "prom")
	if err != nil {
		t.Fatalf("prom generate failed: %v", err)
	}
	for _, must := range []string{"CheckoutApiTargetDown", "CheckoutApiHighErrorRate", "PaymentsApiHighP95Latency", "CheckoutApiPodRestarts", "TLSCertExpiringSoon"} {
		if !strings.Contains(promArt.Content, must) {
			t.Errorf("prom alerts missing %q", must)
		}
	}

	// 2. Grafana Dashboard JSON
	grafArt, err := generate.Generate(bp, "grafana")
	if err != nil {
		t.Fatalf("grafana generate failed: %v", err)
	}
	var grafDoc map[string]any
	if err := json.Unmarshal([]byte(grafArt.Content), &grafDoc); err != nil {
		t.Fatalf("invalid grafana JSON: %v", err)
	}
	if grafDoc["schemaVersion"] != float64(39) {
		t.Fatalf("unexpected grafana schemaVersion: %v", grafDoc["schemaVersion"])
	}

	// 3. Datadog Monitors + Dashboard JSON
	ddArt, err := generate.Generate(bp, "datadog")
	if err != nil {
		t.Fatalf("datadog generate failed: %v", err)
	}
	var ddDoc struct {
		Monitors  []map[string]any `json:"monitors"`
		Dashboard map[string]any   `json:"dashboard"`
	}
	if err := json.Unmarshal([]byte(ddArt.Content), &ddDoc); err != nil {
		t.Fatalf("invalid datadog JSON: %v", err)
	}
	if len(ddDoc.Monitors) < 5 {
		t.Fatalf("expected >=5 datadog monitors, got %d", len(ddDoc.Monitors))
	}
}
