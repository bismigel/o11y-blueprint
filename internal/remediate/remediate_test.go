package remediate_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/bismigel/o11y-blueprint/internal/graph"
	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/probes"
	"github.com/bismigel/o11y-blueprint/internal/remediate"
	"github.com/bismigel/o11y-blueprint/internal/store"
)

func initTempRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	_ = os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\nimport \"net/http\"\nfunc main(){ http.ListenAndServe(\":8080\", nil) }\n"), 0o644)
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, string(out))
		}
	}
	run("init")
	run("add", "-A")
	run("commit", "-m", "init")
	return repo
}

func TestAgentFixAndHumanFallbackPaths(t *testing.T) {
	ctx := context.Background()
	repo := initTempRepo(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "workspace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	raw, err := probes.Run(ctx, probes.Options{RepoPath: repo})
	if err != nil {
		t.Fatal(err)
	}
	bp := graph.Build(raw)
	if err := st.SaveDiscovery(ctx, bp); err != nil {
		t.Fatal(err)
	}

	// Path A: Successful git worktree fix -> agent_in_progress + pr_url
	resA, err := remediate.Run(ctx, remediate.Options{
		RepoPath: repo,
		GapID:    "app:app:log_correlation",
		Store:    st,
		PiRunner: func(_ context.Context, wtDir string, _ model.Gap) (string, error) {
			code := "package main\nimport (\n\t\"log/slog\"\n\t\"net/http\"\n\t\"os\"\n)\nfunc main(){ _ = slog.New(slog.NewJSONHandler(os.Stdout, nil)); http.ListenAndServe(\":8080\", nil) }\n"
			if err := os.WriteFile(filepath.Join(wtDir, "main.go"), []byte(code), 0o644); err != nil {
				return "", err
			}
			return "```json\n{\"outcome\":\"fixed\",\"summary\":\"Added slog JSON logger\"}\n```", nil
		},
		PRCreator: func(_ context.Context, _, branch string, _ model.Gap) (string, error) {
			return "https://github.com/example/repo/pull/7?branch=" + branch, nil
		},
	})
	if err != nil {
		t.Fatalf("path A failed: %v", err)
	}
	if resA.Status != model.StatusAgentInProgress || !resA.ProofPassed || resA.PRURL == "" {
		t.Fatalf("expected agent_in_progress with PR URL, got %+v", resA)
	}
	gA, _ := st.GetGap(ctx, "app:app:log_correlation")
	if gA.Status != model.StatusAgentInProgress || gA.PRURL != resA.PRURL {
		t.Fatalf("SQLite did not persist agent_in_progress: %+v", gA)
	}

	// Path B: Unfixable boundary fallback -> needs_human with target_team + exact_action, NO PR pushed
	prCalled := false
	resB, err := remediate.Run(ctx, remediate.Options{
		RepoPath: repo,
		GapID:    "app:app:trace_enabled",
		Store:    st,
		PiRunner: func(_ context.Context, _ string, _ model.Gap) (string, error) {
			return "```json\n{\"outcome\":\"needs_human\",\"target_team\":\"Platform\",\"impact\":\"Traces cannot leave private VPC without OTel Collector\",\"exact_action\":\"Deploy otel-collector DaemonSet in cluster platform repo\"}\n```", nil
		},
		PRCreator: func(_ context.Context, _, _ string, _ model.Gap) (string, error) {
			prCalled = true
			return "", nil
		},
	})
	if err != nil {
		t.Fatalf("path B failed: %v", err)
	}
	if prCalled {
		t.Fatal("PRCreator must NOT be called on needs_human fallback")
	}
	if resB.Status != model.StatusNeedsHuman || resB.Recommendation == nil || resB.Recommendation.TargetTeam != "Platform" || resB.Recommendation.ExactAction == "" {
		t.Fatalf("expected needs_human recommendation, got %+v", resB)
	}
	gB, _ := st.GetGap(ctx, "app:app:trace_enabled")
	if gB.Status != model.StatusNeedsHuman || gB.Recommendation == nil || gB.Recommendation.TargetTeam != "Platform" {
		t.Fatalf("SQLite did not persist needs_human recommendation: %+v", gB)
	}
}
