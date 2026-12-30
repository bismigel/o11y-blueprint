package server_test

import (
	"context"
	"encoding/json"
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
