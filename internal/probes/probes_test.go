package probes_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/bismigel/o11y-blueprint/internal/policy"
	"github.com/bismigel/o11y-blueprint/internal/probes"
	"github.com/bismigel/o11y-blueprint/internal/scorer"
)

func TestCheckoutPlatformParallelProbesAndPlan(t *testing.T) {
	fixture := filepath.Join("..", "..", "examples", "checkout-platform")
	pol, _ := policy.Resolve("strict", "", nil, 4, 60)

	bp, receipts, err := probes.Run(context.Background(), probes.Options{
		AppPath:     fixture,
		IaCPaths:    []string{filepath.Join(fixture, "infra-repo")},
		K8sDump:     filepath.Join(fixture, "k8s-dump.json"),
		PromTargets: []string{filepath.Join(fixture, "prom-targets.json")},
		Policy:      pol,
	})
	if err != nil {
		t.Fatalf("probes.Run: %v", err)
	}
	scorer.ScoreAndPlan(bp, nil)

	if len(bp.Layers["app"].Nodes) < 3 {
		t.Fatalf("expected >= 3 app services, got %d", len(bp.Layers["app"].Nodes))
	}
	// Runtime-only deployment receipt-exporter must be flagged.
	foundRuntimeOnly := false
	for _, n := range bp.Layers["infra"].Nodes {
		if n.Service == "receipt-exporter" && n.DiscoveredInRuntime {
			foundRuntimeOnly = true
		}
	}
	if !foundRuntimeOnly {
		t.Fatal("expected receipt-exporter with discovered_in_runtime=true")
	}
	if len(receipts) == 0 {
		t.Fatal("expected Prometheus snapshot verification receipts")
	}
	if len(bp.Graph.Arcs) == 0 {
		t.Fatal("expected cross-layer graph arcs")
	}
	if bp.GraphMetrics == nil || len(bp.GraphMetrics.Nodes) == 0 {
		t.Fatal("expected graph metrics")
	}
	if bp.Plan == nil || len(bp.Plan.Phases) != 3 {
		t.Fatalf("expected 3-phase Path-to-100%% plan, got %+v", bp.Plan)
	}
	totalTasks := 0
	for _, ph := range bp.Plan.Phases {
		totalTasks += len(ph.Tasks)
		for _, task := range ph.Tasks {
			if task.AgentPrompt == "" || task.AcceptanceCheck == "" || task.FixSnippet == "" {
				t.Fatalf("plan task %s missing prompt/snippet/check", task.GapID)
			}
		}
	}
	if totalTasks == 0 {
		t.Fatal("expected non-empty Path-to-100% tasks")
	}
}

func TestHostFusionNixOSAnsibleAndK8sPodPlacement(t *testing.T) {
	dir := t.TempDir()
	appDir := filepath.Join(dir, "app")
	iacDir := filepath.Join(dir, "iac")
	_ = os.MkdirAll(filepath.Join(appDir, "k8s"), 0o755)
	_ = os.MkdirAll(filepath.Join(iacDir, "hosts", "sitaw-amd"), 0o755)

	_ = os.WriteFile(filepath.Join(appDir, "main.go"), []byte("package main\nimport \"net/http\"\nfunc main(){ http.ListenAndServe(\":8080\", nil) }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(appDir, "k8s", "app.yaml"), []byte("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n  namespace: prod\nspec:\n  replicas: 1\n  template:\n    spec:\n      containers:\n        - name: web\n          image: web:1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(iacDir, "hosts", "sitaw-amd", "default.nix"), []byte("{\n  networking.hostName = \"sitaw-amd\";\n}\n"), 0o644)
	_ = os.WriteFile(filepath.Join(iacDir, "inventory.yml"), []byte("all:\n  children:\n    edge:\n      hosts:\n        gw-opnsense:\n          ansible_host: 192.168.10.1\n"), 0o644)

	dump := map[string]any{
		"apiVersion": "v1", "kind": "List",
		"items": []any{
			map[string]any{"apiVersion": "v1", "kind": "Node", "metadata": map[string]any{"name": "sitaw-amd"}},
			map[string]any{"apiVersion": "apps/v1", "kind": "ReplicaSet", "metadata": map[string]any{"name": "web-abc123", "namespace": "prod", "ownerReferences": []any{map[string]any{"kind": "Deployment", "name": "web"}}}},
			map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "web-abc123-xyz", "namespace": "prod", "ownerReferences": []any{map[string]any{"kind": "ReplicaSet", "name": "web-abc123"}}}, "spec": map[string]any{"nodeName": "sitaw-amd"}},
		},
	}
	dumpBytes, _ := json.Marshal(dump)
	dumpPath := filepath.Join(dir, "k8s-dump.json")
	_ = os.WriteFile(dumpPath, dumpBytes, 0o644)

	pol, _ := policy.Resolve("strict", "", nil, 4, 30)
	bp, _, err := probes.Run(context.Background(), probes.Options{
		AppPath: appDir, IaCPaths: []string{iacDir}, K8sDump: dumpPath, Policy: pol,
	})
	if err != nil {
		t.Fatalf("probes.Run: %v", err)
	}
	scorer.ScoreAndPlan(bp, nil)

	sitawCount := 0
	var sitawID string
	foundGW := false
	foundPlacement := false
	for _, n := range bp.Layers["infra"].Nodes {
		if n.Label == "sitaw-amd" {
			sitawCount++
			sitawID = n.ID
		}
		if n.Label == "gw-opnsense" && n.Runtime != nil && n.Runtime.Platform == "ansible" {
			foundGW = true
		}
		if n.ID == "infra-deployment-web" && n.Runtime != nil && n.Runtime.Placement != nil && n.Runtime.Placement.Label == "sitaw-amd" {
			foundPlacement = true
		}
	}
	if sitawCount != 1 {
		t.Fatalf("expected NixOS + K8s Node sitaw-amd to fuse into 1 node, got %d", sitawCount)
	}
	if !foundGW {
		t.Fatal("expected Ansible host gw-opnsense")
	}
	if !foundPlacement {
		t.Fatal("expected web deployment placement on sitaw-amd")
	}
	foundEdge := false
	for _, e := range bp.Layers["infra"].Edges {
		if e.From == "infra-deployment-web" && e.To == sitawID && e.Relation == "runs_on" {
			foundEdge = true
		}
	}
	if !foundEdge {
		t.Fatal("expected infra runs_on edge from web deployment to sitaw-amd")
	}
}
