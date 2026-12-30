package remediate_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bismigel/o11y-blueprint/internal/graph"
	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/probes"
	"github.com/bismigel/o11y-blueprint/internal/remediate"
	"github.com/bismigel/o11y-blueprint/internal/store"
)

func initTempRepoAt(t *testing.T, repo string) string {
	t.Helper()
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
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

func initTempRepo(t *testing.T) string {
	t.Helper()
	return initTempRepoAt(t, t.TempDir())
}

func gitCommonDir(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("git", "-C", dir, "rev-parse", "--git-common-dir")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git rev-parse --git-common-dir in %s: %v (%s)", dir, err, string(out))
	}
	p := strings.TrimSpace(string(out))
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatalf("EvalSymlinks %s: %v", p, err)
	}
	return resolved
}

func TestResolveTargetRepoMultiRepo(t *testing.T) {
	ctx := context.Background()
	parent := t.TempDir()
	appRepo := initTempRepoAt(t, filepath.Join(parent, "app"))
	gitopsRepo := initTempRepoAt(t, filepath.Join(parent, "gitops"))

	st, err := store.Open(filepath.Join(t.TempDir(), "workspace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	if _, err := st.EnsureProject(ctx, "default", "default", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSource(ctx, "default", "app", appRepo); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddSource(ctx, "default", "gitops", gitopsRepo); err != nil {
		t.Fatal(err)
	}

	bp := &model.Blueprint{
		Project: "default",
		Nodes: []model.Node{
			{ID: "app:app", Layer: "app", Service: "app", Kind: "service"},
		},
		Gaps: []model.Gap{
			{
				ID: "infra:ingress-nginx:readiness_probe", Layer: "infra", TargetID: "infra:ingress-nginx",
				RuleID: "readiness_probe", Severity: "high", Title: "Configure container readinessProbe",
				Status: model.StatusOpen, EvidenceFile: "iac/gitops/deploy.yaml",
			},
			{
				ID: "app:app:log_correlation", Layer: "app", TargetID: "app:app",
				RuleID: "log_correlation", Severity: "medium", Title: "Emit structured logs with trace correlation",
				Status: model.StatusOpen, EvidenceFile: "main.go",
			},
		},
	}
	if err := st.SaveDiscovery(ctx, bp); err != nil {
		t.Fatal(err)
	}

	needsHuman := "```json\n{\"outcome\":\"needs_human\",\"target_team\":\"Platform\",\"impact\":\"infra change\",\"exact_action\":\"edit iac/gitops/deploy.yaml\"}\n```"

	// Infra gap with iac/ evidence -> worktree must be created in the gitops repo.
	var infraCommonDir string
	resInfra, err := remediate.Run(ctx, remediate.Options{
		RepoPath: appRepo,
		GapID:    "infra:ingress-nginx:readiness_probe",
		Store:    st,
		PiRunner: func(_ context.Context, wtDir string, _ model.Gap) (string, error) {
			infraCommonDir = gitCommonDir(t, wtDir)
			return needsHuman, nil
		},
	})
	if err != nil {
		t.Fatalf("infra gap run failed: %v", err)
	}
	if resInfra.Status != model.StatusNeedsHuman {
		t.Fatalf("expected needs_human, got %+v", resInfra)
	}
	wantGitops := gitCommonDir(t, gitopsRepo)
	wantApp := gitCommonDir(t, appRepo)
	if infraCommonDir != wantGitops {
		t.Fatalf("expected worktree in gitops repo %s, got common dir %s (app repo is %s)", wantGitops, infraCommonDir, wantApp)
	}

	// App gap without iac/ evidence -> worktree stays in the primary app repo.
	var appCommonDir string
	resApp, err := remediate.Run(ctx, remediate.Options{
		RepoPath: appRepo,
		GapID:    "app:app:log_correlation",
		Store:    st,
		PiRunner: func(_ context.Context, wtDir string, _ model.Gap) (string, error) {
			appCommonDir = gitCommonDir(t, wtDir)
			return needsHuman, nil
		},
	})
	if err != nil {
		t.Fatalf("app gap run failed: %v", err)
	}
	if resApp.Status != model.StatusNeedsHuman {
		t.Fatalf("expected needs_human, got %+v", resApp)
	}
	if appCommonDir != wantApp {
		t.Fatalf("expected worktree in app repo %s, got common dir %s", wantApp, appCommonDir)
	}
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

func TestIsOTelEnvAndPRBody(t *testing.T) {
	// Vendor-native OTLP vars (e.g. Ory Kratos) must be recognized without requiring duplicate OTEL_* vars.
	for _, tc := range []struct {
		name, val string
		want      bool
	}{
		{"TRACING_PROVIDER", "otel", true},
		{"TRACING_PROVIDERS_OTLP_SERVER_URL", "otel-collector.observability.svc:4318", true},
		{"OTEL_EXPORTER_OTLP_ENDPOINT", "http://otel:4318", true},
		{"CUSTOM_OTLP_TRACE_ENDPOINT", "http://otel:4318", true},
		{"TRACING_PROVIDER", "jaeger", false},
		{"DATABASE_URL", "postgres://db:5432", false},
	} {
		if got := probes.IsOTelEnv(tc.name, tc.val); got != tc.want {
			t.Errorf("IsOTelEnv(%q, %q) = %v, want %v", tc.name, tc.val, got, tc.want)
		}
	}

	body := remediate.BuildPRBody(model.Gap{
		ID:       "infra:infra-deployment-kratos:otel_wiring",
		Layer:    "infra",
		RuleID:   "otel_wiring",
		TargetID: "infra-deployment-kratos",
	}, "o11y/fix-infra-infra-deployment-kratos-otel-wiring")
	for _, must := range []string{"sampling ratio", "traceparent", "credentials", "Rollback"} {
		if !strings.Contains(body, must) {
			t.Errorf("PR body missing %q:\n%s", must, body)
		}
	}
}
