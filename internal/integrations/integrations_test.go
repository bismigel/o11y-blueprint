package integrations

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bismigel/o11y-blueprint/internal/model"
)

func TestParseMCPConfigSafeNeverLeaksSecrets(t *testing.T) {
	dir := t.TempDir()
	cfgDir := filepath.Join(dir, ".o11y-blueprint")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw := `{
  "mcpServers": {
    "datadog-prod": {
      "command": "/usr/local/bin/mcp-datadog",
      "env": {
        "DD_API_KEY": "SUPER_SECRET_DD_KEY_12345",
        "DD_APP_KEY": "SUPER_SECRET_APP_KEY_99999"
      }
    },
    "grafana-internal": {
      "url": "https://user:TOP_SECRET_PASS@grafana.example.com/mcp?token=LEAK"
    }
  }
}`
	cfgPath := filepath.Join(cfgDir, "mcp.json")
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	servers := parseMCPConfigSafe([]byte(raw), cfgPath)
	if len(servers) != 2 {
		t.Fatalf("expected 2 MCP servers, got %d: %+v", len(servers), servers)
	}
	for _, s := range servers {
		joined := s.Name + " " + s.Category + " " + s.Mode + " " + s.Target
		for _, secret := range []string{"SUPER_SECRET_DD_KEY_12345", "SUPER_SECRET_APP_KEY_99999", "TOP_SECRET_PASS", "LEAK"} {
			if strings.Contains(joined, secret) {
				t.Fatalf("MCP parser leaked secret %q in %+v", secret, s)
			}
		}
		if s.Name == "datadog-prod" && s.Category != "datadog" {
			t.Fatalf("expected datadog category, got %q", s.Category)
		}
		if s.Name == "grafana-internal" && (s.Category != "grafana" || s.Target != "grafana.example.com") {
			t.Fatalf("expected sanitized grafana host, got %+v", s)
		}
	}
}

func TestBuildCopyableFixPrompt(t *testing.T) {
	prompt := BuildCopyableFixPrompt(model.Gap{
		ID:           "infra:kratos:otel_wiring",
		Layer:        "infra",
		RuleID:       "otel_wiring",
		TargetID:     "infra-deployment-kratos",
		Title:        "Wire OpenTelemetry OTLP export",
		EvidenceFile: "deploy/k8s/base/kratos.yaml",
	}, "checkout-platform", "VictoriaMetrics + Grafana")
	for _, must := range []string{"infra:kratos:otel_wiring", "sampling ratio", "VictoriaMetrics + Grafana", "NetworkPolicy"} {
		if !strings.Contains(prompt, must) {
			t.Errorf("copyable fix prompt missing %q:\n%s", must, prompt)
		}
	}
}
