package graph_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/bismigel/o11y-blueprint/internal/graph"
	"github.com/bismigel/o11y-blueprint/internal/probes"
)

func TestCheckoutPlatformThreeLayerDiscoveryAndJourneys(t *testing.T) {
	fixture := filepath.Join("..", "..", "examples", "checkout-platform")
	raw, err := probes.Run(context.Background(), probes.Options{
		RepoPath: fixture,
		IaCPaths: []string{filepath.Join(fixture, "infra-repo")},
		K8sDump:  filepath.Join(fixture, "k8s-dump.json"),
	})
	if err != nil {
		t.Fatalf("probes.Run: %v", err)
	}
	bp := graph.Build(raw)

	appCount, infraCount, netCount := 0, 0, 0
	foundRuntimeOnly := false
	for _, n := range bp.Nodes {
		switch n.Layer {
		case "app":
			appCount++
		case "infra":
			infraCount++
			if n.Service == "receipt-exporter" && n.DiscoveredInRuntime {
				foundRuntimeOnly = true
			}
		case "network":
			netCount++
		}
	}
	if appCount < 3 || infraCount < 5 || netCount < 3 {
		t.Fatalf("expected all 3 layers populated, got app=%d infra=%d network=%d", appCount, infraCount, netCount)
	}
	if !foundRuntimeOnly {
		t.Fatal("expected runtime-only receipt-exporter node from k8s-dump")
	}
	if len(bp.Journeys) == 0 {
		t.Fatal("expected at least 1 concrete User Journey")
	}
	hasHopsWithInfra := false
	for _, j := range bp.Journeys {
		for _, h := range j.Hops {
			if len(h.BackingInfra) > 0 {
				hasHopsWithInfra = true
			}
		}
	}
	if !hasHopsWithInfra {
		t.Fatal("expected journey hops linked to backing infra workloads")
	}
	if len(bp.Gaps) == 0 {
		t.Fatal("expected detected observability gaps")
	}
}

func TestHostFusionAndPodPlacement(t *testing.T) {
	dir := t.TempDir()
	appDir := filepath.Join(dir, "app")
	iacDir := filepath.Join(dir, "iac")
	_ = os.MkdirAll(filepath.Join(appDir, "k8s"), 0o755)
	_ = os.MkdirAll(filepath.Join(iacDir, "hosts", "sitaw-amd"), 0o755)

	_ = os.WriteFile(filepath.Join(appDir, "main.go"), []byte("package main\nimport \"net/http\"\nfunc main(){ http.ListenAndServe(\":8080\", nil) }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(appDir, "k8s", "app.yaml"), []byte("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: prod\nspec:\n  template:\n    spec:\n      containers:\n        - name: web\n          image: web:1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(iacDir, "hosts", "sitaw-amd", "default.nix"), []byte("{\n  networking.hostName = \"sitaw-amd\";\n}\n"), 0o644)
	_ = os.WriteFile(filepath.Join(iacDir, "inventory.yml"), []byte("all:\n  children:\n    edge:\n      hosts:\n        gw-opnsense:\n          ansible_host: 192.168.10.1\n"), 0o644)

	dump, _ := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "List",
		"items": []any{
			map[string]any{"apiVersion": "v1", "kind": "Node", "metadata": map[string]any{"name": "sitaw-amd"}},
			map[string]any{"apiVersion": "apps/v1", "kind": "ReplicaSet", "metadata": map[string]any{"name": "web-abc123", "namespace": "prod", "ownerReferences": []any{map[string]any{"kind": "Deployment", "name": "web"}}}},
			map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "web-abc123-xyz", "namespace": "prod", "ownerReferences": []any{map[string]any{"kind": "ReplicaSet", "name": "web-abc123"}}}, "spec": map[string]any{"nodeName": "sitaw-amd"}},
		},
	})
	dumpPath := filepath.Join(dir, "k8s-dump.json")
	_ = os.WriteFile(dumpPath, dump, 0o644)

	raw, err := probes.Run(context.Background(), probes.Options{
		RepoPath: appDir, IaCPaths: []string{iacDir}, K8sDump: dumpPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	bp := graph.Build(raw)

	sitawCount := 0
	foundPlacement := false
	foundAnsible := false
	for _, n := range bp.Nodes {
		if n.Label == "sitaw-amd" {
			sitawCount++
		}
		if n.Label == "gw-opnsense" && n.Platform == "ansible" {
			foundAnsible = true
		}
		if n.ID == "infra-deployment-web" && n.HostPlacement == "sitaw-amd" {
			foundPlacement = true
		}
	}
	if sitawCount != 1 || !foundPlacement || !foundAnsible {
		t.Fatalf("host fusion failed: sitawCount=%d placement=%v ansible=%v", sitawCount, foundPlacement, foundAnsible)
	}
}
