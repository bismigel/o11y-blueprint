package chat_test

import (
	"context"
	"os"
	"path/filepath"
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
	infraDir := filepath.Join(t.TempDir(), "hosts", "sitaw-amd")
	_ = os.MkdirAll(infraDir, 0o755)
	_ = os.WriteFile(filepath.Join(infraDir, "default.nix"), []byte("{\n  networking.hostName = \"sitaw-amd\";\n}\n"), 0o644)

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
				`{"type":"update_notes","notes":"Checkout runs on sitaw-amd"},` +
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
	if res.Project.ContextNotes != "Checkout runs on sitaw-amd" {
		t.Fatalf("expected updated notes, got %q", res.Project.ContextNotes)
	}
	foundHost := false
	for _, n := range res.Blueprint.Nodes {
		if n.Label == "sitaw-amd" && n.RuntimeType == "host" {
			foundHost = true
		}
	}
	if !foundHost {
		t.Fatal("expected sitaw-amd host node after chat add_source + trigger_probe")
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
		"malunggay-ai    vela:local/auto               127.0K   16.4K    yes       no\n"
	models := chat.ParseListModelsOutput(sample)
	if len(models) != 2 || models[0].ID != "antigravity/claude-opus-5-5" || !models[0].Thinking {
		t.Fatalf("unexpected parsed models: %+v", models)
	}
	args := chat.ModelArgs("antigravity/claude-opus-5-5")
	if len(args) != 4 || args[1] != "antigravity" || args[3] != "claude-opus-5-5" {
		t.Fatalf("unexpected model args: %v", args)
	}
}
