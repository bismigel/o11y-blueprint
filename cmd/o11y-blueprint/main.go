package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/bismigel/o11y-blueprint/internal/graph"
	"github.com/bismigel/o11y-blueprint/internal/probes"
	"github.com/bismigel/o11y-blueprint/internal/remediate"
	"github.com/bismigel/o11y-blueprint/internal/scorer"
	"github.com/bismigel/o11y-blueprint/internal/server"
	"github.com/bismigel/o11y-blueprint/internal/store"
	"github.com/bismigel/o11y-blueprint/internal/verify"
)

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

const defaultDB = ".o11y-blueprint/workspace.db"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}
	var err error
	switch os.Args[1] {
	case "init":
		err = cmdInit(os.Args[2:])
	case "probe":
		err = cmdProbe(os.Args[2:])
	case "fix":
		err = cmdFix(os.Args[2:])
	case "verify":
		err = cmdVerify(os.Args[2:])
	case "score":
		err = cmdScore(os.Args[2:])
	case "serve":
		err = cmdServe(os.Args[2:])
	case "-h", "--help", "help":
		usage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage()
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Println(`o11y-blueprint v1 — 4-stage verified observability loop

Usage:
  o11y-blueprint init [--db .o11y-blueprint/workspace.db]
  o11y-blueprint probe <path> [--iac ...] [--k8s-dump ...] [--prom-targets ...] [--deep-pi] [--db ...]
  o11y-blueprint fix <gap_id> [--repo .] [--db ...]
  o11y-blueprint verify [gap_id | --all] [--k8s-dump ...] [--prom-targets ...] [--prom-url ...] [--target ...] [--db ...]
  o11y-blueprint score [--db ...]
  o11y-blueprint serve [--port 4173] [--db ...]`)
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	var dbPath string
	fs.StringVar(&dbPath, "db", defaultDB, "SQLite workspace DB path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	fmt.Printf("Initialized workspace at %s\n", dbPath)
	return nil
}

func cmdProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	var iac multiFlag
	var prom multiFlag
	var k8sDump, dbPath string
	var deepPi bool
	fs.Var(&iac, "iac", "External IaC file or directory (repeatable)")
	fs.Var(&prom, "prom-targets", "Prometheus targets JSON snapshot (saved for verify)")
	fs.StringVar(&k8sDump, "k8s-dump", "", "Kubernetes List JSON snapshot")
	fs.BoolVar(&deepPi, "deep-pi", false, "Run read-only pi skills for semantic discovery")
	fs.StringVar(&dbPath, "db", defaultDB, "SQLite workspace DB path")

	repoPath, rest := extractPositional(args)
	if repoPath == "" {
		return errors.New("probe requires <path>")
	}
	if err := fs.Parse(rest); err != nil {
		return err
	}

	ctx := context.Background()
	raw, err := probes.Run(ctx, probes.Options{
		RepoPath: repoPath, IaCPaths: iac, K8sDump: k8sDump, DeepPi: deepPi,
	})
	if err != nil {
		return err
	}
	bp := graph.Build(raw)

	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	if err := st.SaveDiscovery(ctx, bp); err != nil {
		return err
	}
	if k8sDump != "" {
		_ = st.SetMeta(ctx, "k8s_dump", k8sDump)
	}
	if len(prom) > 0 {
		b, _ := json.Marshal([]string(prom))
		_ = st.SetMeta(ctx, "prom_targets", string(b))
	}

	loaded, err := st.LoadBlueprint(ctx)
	if err != nil {
		return err
	}
	sc := scorer.Calculate(loaded)
	_ = st.SaveSnapshot(ctx, sc)

	fmt.Printf("Probed %s -> %d nodes, %d edges, %d journeys, %d gaps\n",
		loaded.Project, len(loaded.Nodes), len(loaded.Edges), len(loaded.Journeys), len(loaded.Gaps))
	fmt.Printf("Validated Score: Overall %d%% | App %d%% | Infra %d%% | Network %d%% (resolved %d/%d, implemented %d)\n",
		sc.Overall, sc.App, sc.Infra, sc.Network, sc.ResolvedChecks, sc.TotalChecks, sc.ImplementedChecks)
	return nil
}

func cmdFix(args []string) error {
	fs := flag.NewFlagSet("fix", flag.ContinueOnError)
	var repoPath, dbPath string
	fs.StringVar(&repoPath, "repo", "", "Repository path (default: probed repo_path)")
	fs.StringVar(&dbPath, "db", defaultDB, "SQLite workspace DB path")

	gapID, rest := extractPositional(args)
	if gapID == "" {
		return errors.New("fix requires <gap_id>")
	}
	if err := fs.Parse(rest); err != nil {
		return err
	}
	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	res, err := remediate.Run(context.Background(), remediate.Options{
		RepoPath: repoPath, GapID: gapID, Store: st,
	})
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(b))
	return nil
}

func cmdVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	var all bool
	var prom multiFlag
	var k8sDump, promURL, target, method, dbPath string
	fs.BoolVar(&all, "all", false, "Verify all tracked gaps")
	fs.Var(&prom, "prom-targets", "Prometheus targets JSON snapshot (repeatable)")
	fs.StringVar(&k8sDump, "k8s-dump", "", "Kubernetes List JSON snapshot")
	fs.StringVar(&promURL, "prom-url", "", "Read-only Prometheus base URL")
	fs.StringVar(&target, "target", "", "Explicit read-only HTTP/TLS target URL")
	fs.StringVar(&method, "method", "auto", "Validation method: auto | http-probe | tls-check")
	fs.StringVar(&dbPath, "db", defaultDB, "SQLite workspace DB path")

	gapID, rest := extractPositional(args)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if !all && gapID == "" {
		return errors.New("verify requires <gap_id> or --all")
	}

	ctx := context.Background()
	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	if k8sDump == "" {
		k8sDump, _ = st.GetMeta(ctx, "k8s_dump")
	}
	if len(prom) == 0 {
		if raw, _ := st.GetMeta(ctx, "prom_targets"); raw != "" {
			var saved []string
			if json.Unmarshal([]byte(raw), &saved) == nil {
				prom = saved
			}
		}
	}

	res, err := verify.Run(ctx, verify.Options{
		Store: st, GapID: gapID, All: all, K8sDump: k8sDump,
		PromTargets: prom, PromURL: promURL, LiveTarget: target, Method: method,
	})
	if err != nil {
		return err
	}

	bp, _ := st.LoadBlueprint(ctx)
	sc := scorer.Calculate(bp)
	_ = st.SaveSnapshot(ctx, sc)

	fmt.Printf("Verified %d check(s): %d resolved, %d failed\n", res.Checked, len(res.Resolved), len(res.Failed))
	fmt.Printf("Validated Score: Overall %d%% | App %d%% | Infra %d%% | Network %d%%\n",
		sc.Overall, sc.App, sc.Infra, sc.Network)
	return nil
}

func cmdScore(args []string) error {
	fs := flag.NewFlagSet("score", flag.ContinueOnError)
	var dbPath string
	fs.StringVar(&dbPath, "db", defaultDB, "SQLite workspace DB path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	bp, err := st.LoadBlueprint(context.Background())
	if err != nil {
		return err
	}
	sc := scorer.Calculate(bp)
	fmt.Printf("Project: %s\n", bp.Project)
	fmt.Printf("Validated Score: Overall %d%% | App %d%% | Infra %d%% | Network %d%%\n",
		sc.Overall, sc.App, sc.Infra, sc.Network)
	fmt.Printf("Checks: %d resolved / %d total (%d implemented awaiting runtime proof, %d needs_human)\n",
		sc.ResolvedChecks, sc.TotalChecks, sc.ImplementedChecks, sc.NeedsHumanGaps)
	fmt.Println("\nOpen gaps:")
	for _, g := range bp.Gaps {
		if g.Status == "resolved" {
			continue
		}
		fmt.Printf("  [%s] (%s) %s — %s\n", g.Status, g.Severity, g.ID, g.Title)
	}
	return nil
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	var port int
	var host, dbPath string
	fs.IntVar(&port, "port", 4173, "HTTP port")
	fs.StringVar(&host, "host", "127.0.0.1", "Bind host")
	fs.StringVar(&dbPath, "db", defaultDB, "SQLite workspace DB path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	repoPath, _ := st.GetMeta(context.Background(), "repo_path")
	srv := server.New(st, repoPath)
	addr := fmt.Sprintf("%s:%d", host, port)
	fmt.Printf("o11y-blueprint v1 UI listening on http://%s (db=%s)\n", addr, dbPath)
	return http.ListenAndServe(addr, srv.Handler())
}

func extractPositional(args []string) (string, []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args[0], args[1:]
	}
	return "", args
}
