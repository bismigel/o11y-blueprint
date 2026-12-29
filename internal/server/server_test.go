package server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/policy"
	"github.com/bismigel/o11y-blueprint/internal/probes"
	"github.com/bismigel/o11y-blueprint/internal/scorer"
	"github.com/bismigel/o11y-blueprint/internal/server"
	"github.com/bismigel/o11y-blueprint/internal/store"
)

func TestStrictHTTPPolicyAndSSE(t *testing.T) {
	t.Setenv(policy.EnvModeVar, "")
	pol, _ := policy.Resolve("strict", "", nil, 4, 30)
	st := store.NewMemoryStore()
	srv := server.New(st, pol, ".", "")
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Strict mode must return 403 on /api/dispatch and /api/verify.
	res, err := http.Post(ts.URL+"/api/dispatch", "application/json", strings.NewReader(`{"gap_key":"app:a:logs"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on /api/dispatch in strict mode, got %d", res.StatusCode)
	}

	res, err = http.Post(ts.URL+"/api/verify", "application/json", strings.NewReader(`{"gap_key":"app:a:logs","target":"https://example.com"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on /api/verify in strict mode, got %d", res.StatusCode)
	}

	// SSE /api/events receives ready event and broadcasts.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/events", nil)
	sseResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()

	sc := bufio.NewScanner(sseResp.Body)
	gotReady := false
	for sc.Scan() {
		if strings.HasPrefix(sc.Text(), "event: ready") {
			gotReady = true
			break
		}
	}
	if !gotReady {
		t.Fatal("expected SSE ready event")
	}

	srv.Broadcast(model.ProbeEvent{Type: "probe_done", Worker: "app", Message: "ok", Timestamp: "2026-01-01T00:00:00Z"})
	gotBroadcast := false
	for sc.Scan() {
		if strings.Contains(sc.Text(), "probe_done") {
			gotBroadcast = true
			break
		}
	}
	if !gotBroadcast {
		t.Fatal("expected broadcasted probe_done SSE event")
	}
}

func TestMockedBYOADispatcherWorktreeAndProofGate(t *testing.T) {
	t.Setenv(policy.EnvModeVar, "")
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}

	_ = os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\nimport \"net/http\"\nfunc main(){ http.ListenAndServe(\":8080\", nil) }\n"), 0o644)
	runGit("init")
	runGit("add", "-A")
	runGit("commit", "-m", "init")

	pol, _ := policy.Resolve("assisted", "", []string{"127.0.0.1"}, 2, 60)
	st := store.NewMemoryStore()

	bp, _, err := probes.Run(context.Background(), probes.Options{AppPath: repo, Policy: pol})
	if err != nil {
		t.Fatal(err)
	}
	scorer.ScoreAndPlan(bp, nil)
	if _, err := st.Ingest(context.Background(), "demo", bp, nil); err != nil {
		t.Fatal(err)
	}

	// Mock BYOA agent adds structured slog logging so app:app:logs passes proof gate.
	agentCmd := `printf 'package main\nimport (\n\t"log/slog"\n\t"net/http"\n\t"os"\n)\nfunc main(){ _ = slog.New(slog.NewJSONHandler(os.Stdout, nil)); http.ListenAndServe(":8080", nil) }\n' > main.go && echo "fixed logs"`
	srv := server.New(st, pol, repo, agentCmd)
	srv.PRCreator = func(_ context.Context, _, branch, gapKey, _ string) (string, error) {
		return "https://github.com/example/repo/pull/42?branch=" + branch + "&gap=" + gapKey, nil
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	body, _ := json.Marshal(map[string]string{"gap_key": "app:app:logs"})
	res, err := http.Post(ts.URL+"/api/dispatch", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on dispatch, got %d", res.StatusCode)
	}
	var out struct {
		Result struct {
			ProofPassed bool   `json:"proof_passed"`
			PRURL       string `json:"pr_url"`
		} `json:"result"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !out.Result.ProofPassed || !strings.HasPrefix(out.Result.PRURL, "https://github.com/example/repo/pull/42") {
		t.Fatalf("expected proofPassed and PR URL, got %+v", out.Result)
	}

	wi, err := st.GetWorkItem(context.Background(), "app:app:logs")
	if err != nil || wi.Status != model.StatusImplemented || wi.ExternalRef != out.Result.PRURL {
		t.Fatalf("expected implemented work item with external_ref, got %+v err=%v", wi, err)
	}
}
