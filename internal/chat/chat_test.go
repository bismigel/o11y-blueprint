package chat_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bismigel/o11y-blueprint/internal/chat"
	"github.com/bismigel/o11y-blueprint/internal/store"
)

func TestProjectContextMultiRepoAndChatDiagramMutation(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "workspace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	fixture := filepath.Join("..", "..", "examples", "checkout-platform")
	infraDir := filepath.Join(t.TempDir(), "hosts", "worker-01")
	_ = os.MkdirAll(infraDir, 0o755)
	_ = os.WriteFile(filepath.Join(infraDir, "default.nix"), []byte("{\n  networking.hostName = \"worker-01\";\n}\n"), 0o644)

	proj, err := st.EnsureProject(ctx, "checkout", "checkout-platform", "Multi-team checkout app")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSource(ctx, proj.ID, "app", fixture); err != nil {
		t.Fatal(err)
	}

	// Send chat message that adds the NixOS infra repo, triggers probe, and upserts a custom journey.
	res, err := chat.Send(ctx, chat.Options{
		Store:     st,
		ProjectID: proj.ID,
		Message:   "Add our infra hosts repo, run discovery, and add the Add New Job journey.",
		PiRunner: func(_ context.Context, _, _ string) (string, error) {
			return "```json\n" +
				`{"reply":"Added infra hosts, refreshed topology, and added the Add New Job journey.","actions":[` +
				`{"type":"add_source","role":"infra","path":"` + filepath.Dir(infraDir) + `"},` +
				`{"type":"update_notes","notes":"Checkout runs on worker-01"},` +
				`{"type":"trigger_probe","deep_pi":false},` +
				`{"type":"upsert_journey","journey":{"id":"add-new-job","name":"Add New Job","entrypoint":"POST /jobs","steps":["web-app","checkout-api","infra-statefulset-pg-main"]}}` +
				"]}\n" +
				"```", nil
		},
	})
	if err != nil {
		t.Fatalf("chat.Send: %v", err)
	}
	if len(res.AppliedActions) != 4 {
		t.Fatalf("expected 4 applied actions, got %d: %+v", len(res.AppliedActions), res.AppliedActions)
	}
	if res.Project.ContextNotes != "Checkout runs on worker-01" {
		t.Fatalf("expected updated notes, got %q", res.Project.ContextNotes)
	}
	foundHost := false
	for _, n := range res.Blueprint.Nodes {
		if n.Label == "worker-01" && n.RuntimeType == "host" {
			foundHost = true
		}
	}
	if !foundHost {
		t.Fatal("expected worker-01 host node after chat add_source + trigger_probe")
	}
	foundJourney := false
	for _, j := range res.Blueprint.Journeys {
		if j.ID == "add-new-job" && j.Name == "Add New Job" {
			foundJourney = true
		}
	}
	if !foundJourney {
		t.Fatal("expected Add New Job journey persisted by chat")
	}
	if len(res.Messages) != 2 {
		t.Fatalf("expected 2 persisted chat messages (user + assistant), got %d", len(res.Messages))
	}
}

func TestParsePiModelsAndArgs(t *testing.T) {
	sample := "provider        model                         context  max-out  thinking  images\n" +
		"antigravity     claude-opus-5-5               1M       65.5K    yes       yes\n" +
		"local-llm    vela:local/auto               127.0K   16.4K    yes       no\n"
	models := chat.ParseListModelsOutput(sample)
	if len(models) != 2 || models[0].ID != "antigravity/claude-opus-5-5" || !models[0].Thinking {
		t.Fatalf("unexpected parsed models: %+v", models)
	}
	args := chat.ModelArgs("antigravity/claude-opus-5-5")
	if len(args) != 4 || args[1] != "antigravity" || args[3] != "claude-opus-5-5" {
		t.Fatalf("unexpected model args: %v", args)
	}
}

func TestChatFullGraphAndContextControl(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "workspace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.EnsureProject(ctx, "demo", "demo", "Initial note"); err != nil {
		t.Fatal(err)
	}
	res, err := chat.Send(ctx, chat.Options{
		Store:     st,
		ProjectID: "demo",
		Message:   "Add Cloudflare edge node, connect it to api, record stack and gap",
		PiRunner: func(_ context.Context, _, _ string) (string, error) {
			return "```json\n" + `{
  "reply": "Added Cloudflare Tunnel node, edge, gap, and updated stack & notes.",
  "actions": [
    { "type": "append_notes", "notes": "Ingress terminates TLS at Cloudflare." },
    { "type": "set_target_stack", "target_stack": "Datadog" },
    { "type": "upsert_node", "node": { "id": "net-cf", "layer": "network", "label": "Cloudflare Tunnel", "kind": "tunnel", "ports": [443] } },
    { "type": "upsert_node", "node": { "id": "app-api", "layer": "app", "label": "API" } },
    { "type": "upsert_edge", "edge": { "id": "e-cf-api", "layer": "network", "from": "net-cf", "to": "app-api", "protocol": "https", "relation": "routes_to", "tls": "yes" } },
    { "type": "upsert_gap", "gap": { "id": "net:net-cf:tls_visibility", "layer": "network", "target_id": "net-cf", "rule_id": "tls_visibility", "severity": "high", "title": "Monitor Cloudflare edge cert expiry" } }
  ]
}` + "\n```", nil
		},
	})
	if err != nil {
		t.Fatalf("chat.Send failed: %v", err)
	}
	if len(res.AppliedActions) != 6 {
		t.Fatalf("expected 6 applied actions, got %d", len(res.AppliedActions))
	}
	if !strings.Contains(res.Project.ContextNotes, "Initial note") || !strings.Contains(res.Project.ContextNotes, "Cloudflare") {
		t.Fatalf("expected appended notes, got %q", res.Project.ContextNotes)
	}
	if stack, _ := st.GetMeta(ctx, "target_stack"); stack != "Datadog" {
		t.Fatalf("expected target_stack=Datadog, got %q", stack)
	}
	if len(res.Blueprint.Nodes) != 2 || len(res.Blueprint.Edges) != 1 || len(res.Blueprint.Gaps) != 1 {
		t.Fatalf("expected 2 nodes, 1 edge, 1 gap, got %d/%d/%d", len(res.Blueprint.Nodes), len(res.Blueprint.Edges), len(res.Blueprint.Gaps))
	}
}
