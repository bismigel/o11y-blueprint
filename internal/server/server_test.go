package server_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bismigel/o11y-blueprint/internal/graph"
	"github.com/bismigel/o11y-blueprint/internal/probes"
	"github.com/bismigel/o11y-blueprint/internal/server"
	"github.com/bismigel/o11y-blueprint/internal/store"
)

func TestServerEndpointsAndEmbeddedUI(t *testing.T) {
	ctx := context.Background()
	fixture := filepath.Join("..", "..", "examples", "checkout-platform")
	st, err := store.Open(filepath.Join(t.TempDir(), "workspace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	raw, err := probes.Run(ctx, probes.Options{RepoPath: fixture, K8sDump: filepath.Join(fixture, "k8s-dump.json")})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveDiscovery(ctx, graph.Build(raw)); err != nil {
		t.Fatal(err)
	}

	srv := server.New(st, fixture)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Embedded UI at GET /
	res, err := http.Get(ts.URL + "/")
	if err != nil || res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("expected embedded HTML at /, got status=%v err=%v", res, err)
	}
	_ = res.Body.Close()

	// GET /api/blueprint
	res, err = http.Get(ts.URL + "/api/blueprint")
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("GET /api/blueprint failed: %v", err)
	}
	var bpResp struct {
		Blueprint struct {
			Project string `json:"project"`
			Gaps    []any  `json:"gaps"`
		} `json:"blueprint"`
	}
	_ = json.NewDecoder(res.Body).Decode(&bpResp)
	_ = res.Body.Close()
	if bpResp.Blueprint.Project != "checkout-platform" || len(bpResp.Blueprint.Gaps) == 0 {
		t.Fatalf("unexpected blueprint response: %+v", bpResp)
	}
}

func TestReadOnlyModeBlocksMutations(t *testing.T) {
	ctx := context.Background()
	fixture := filepath.Join("..", "..", "examples", "checkout-platform")
	st, err := store.Open(filepath.Join(t.TempDir(), "workspace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	raw, err := probes.Run(ctx, probes.Options{RepoPath: fixture, K8sDump: filepath.Join(fixture, "k8s-dump.json")})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SaveDiscovery(ctx, graph.Build(raw)); err != nil {
		t.Fatal(err)
	}

	srv := server.New(st, fixture)
	srv.ReadOnly = true
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	post := func(path, body string) *http.Response {
		res, err := http.Post(ts.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("POST %s failed: %v", path, err)
		}
		return res
	}

	// Mutating endpoints are blocked with 403.
	for _, tc := range []struct{ path, body string }{
		{"/api/fix", `{"gap_id":"app:checkout-api:red_metrics"}`},
		{"/api/gaps/open-pr", `{"gap_id":"app:checkout-api:red_metrics"}`},
		{"/api/gaps/open-pr/stream", `{"gap_id":"app:checkout-api:red_metrics"}`},
		{"/api/gaps/discard-branch", `{"gap_id":"app:checkout-api:red_metrics"}`},
		{"/api/projects/wizard", `{"name":"demo"}`},
		{"/api/projects/sources", `{"role":"gitops","path":"/tmp/x"}`},
	} {
		res := post(tc.path, tc.body)
		var errResp struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(res.Body).Decode(&errResp)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusForbidden {
			t.Fatalf("POST %s: expected 403, got %d", tc.path, res.StatusCode)
		}
		if errResp.Error != "server is running in read-only mode" {
			t.Fatalf("POST %s: unexpected error body: %q", tc.path, errResp.Error)
		}
	}

	// Read endpoints stay available and report readonly mode.
	res, err := http.Get(ts.URL + "/api/blueprint")
	if err != nil {
		t.Fatal(err)
	}
	var bpResp struct {
		Readonly bool `json:"readonly"`
	}
	_ = json.NewDecoder(res.Body).Decode(&bpResp)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || !bpResp.Readonly {
		t.Fatalf("GET /api/blueprint: expected 200 with readonly=true, got status=%d readonly=%v", res.StatusCode, bpResp.Readonly)
	}

	res, err = http.Get(ts.URL + "/api/export/markdown")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/export/markdown: expected 200, got %d", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !strings.Contains(ct, "text/markdown") {
		t.Fatalf("GET /api/export/markdown: unexpected content type %q", ct)
	}
	if !strings.Contains(string(body), "# Observability Overview") {
		t.Fatalf("GET /api/export/markdown: unexpected body:\n%s", body)
	}
}
