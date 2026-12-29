package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/bismigel/o11y-blueprint/internal/dispatch"
	"github.com/bismigel/o11y-blueprint/internal/export"
	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/policy"
	"github.com/bismigel/o11y-blueprint/internal/probes"
	"github.com/bismigel/o11y-blueprint/internal/scorer"
	"github.com/bismigel/o11y-blueprint/internal/server"
	"github.com/bismigel/o11y-blueprint/internal/store"
)

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	var err error
	switch cmd {
	case "scan", "all":
		err = cmdScan(args)
	case "workspace":
		err = cmdWorkspace(args)
	case "plan":
		err = cmdPlan(args)
	case "verify":
		err = cmdVerify(args)
	case "dispatch":
		err = cmdDispatch(args)
	case "export":
		err = cmdExport(args)
	case "serve":
		err = cmdServe(args)
	case "-h", "--help", "help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", cmd)
		printUsage()
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`o11y-blueprint — single-binary observability blueprint & verification engine

Usage:
  o11y-blueprint scan <app-path> [--iac ...] [--k8s-dump ...] [--prom-targets ...] [--out report.html] [--mode strict|assisted|yolo]
  o11y-blueprint workspace init [blueprint.json] [--db .o11y-blueprint/workspace.db]
  o11y-blueprint workspace ingest <app-path> [--iac ...] [--k8s-dump ...] [--prom-targets ...] [--db ...] [--mode ...]
  o11y-blueprint plan [--phase 1|2|3] [--next] [--db ...]
  o11y-blueprint verify [gap_key | --all] [--target URL] [--method http-probe|tls-check] [--db ...] [--mode ...]
  o11y-blueprint dispatch <gap_key> [--phase 1|2|3] [--repo .] [--db ...] [--mode ...]
  o11y-blueprint export grafana [--in blueprint.json] [--out ./grafana] [--db ...]
  o11y-blueprint serve [--port 4173] [--db .o11y-blueprint/workspace.db] [--mode strict|assisted|yolo]`)
}

func cmdScan(args []string) error {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	var iac multiFlag
	var prom multiFlag
	var k8sDump, outHTML, mode string
	fs.Var(&iac, "iac", "External IaC file or directory (repeatable)")
	fs.Var(&prom, "prom-targets", "Prometheus targets JSON snapshot (repeatable)")
	fs.StringVar(&k8sDump, "k8s-dump", "", "Kubernetes List JSON snapshot")
	fs.StringVar(&outHTML, "out", "", "Output HTML report path (default: <app>/.o11y-blueprint/report.html)")
	fs.StringVar(&mode, "mode", "", "Policy mode: strict | assisted | yolo")

	appPath, rest := extractPositional(args)
	if appPath == "" {
		return errors.New("scan requires <app-path>")
	}
	if err := fs.Parse(rest); err != nil {
		return err
	}

	cfg, err := probes.LoadConfig(appPath)
	if err != nil {
		return err
	}
	pol, err := policy.Resolve(mode, cfg.Mode, cfg.Allowlist, cfg.MaxConcurrency, cfg.TimeoutSeconds)
	if err != nil {
		return err
	}

	ctx := context.Background()
	bp, receipts, err := probes.Run(ctx, probes.Options{
		AppPath:     appPath,
		IaCPaths:    iac,
		K8sDump:     k8sDump,
		PromTargets: prom,
		Policy:      pol,
		Config:      cfg,
	})
	if err != nil {
		return err
	}
	scorer.ScoreAndPlan(bp, nil)

	mem := store.NewMemoryStore()
	if _, err := mem.Ingest(ctx, bp.Project, bp, receipts); err != nil {
		return err
	}
	bp, _ = mem.LatestBlueprint(ctx)

	outDir := filepath.Join(appPath, ".o11y-blueprint")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	bpPath := filepath.Join(outDir, "blueprint.json")
	bpBytes, _ := json.MarshalIndent(bp, "", "  ")
	if err := os.WriteFile(bpPath, append(bpBytes, '\n'), 0o644); err != nil {
		return err
	}

	if outHTML == "" {
		outHTML = filepath.Join(outDir, "report.html")
	}
	ov, _ := probes.LoadOverrides(appPath)
	snaps, _ := mem.Snapshots(ctx, 10)
	if err := export.WriteReportHTML(outHTML, bp, ov, snaps); err != nil {
		return err
	}

	fmt.Printf("Blueprint: %s\n", bpPath)
	fmt.Printf("Report:    %s\n", outHTML)
	fmt.Printf("Mode: %s | Verified %d | Configured %d (App %d | Infra %d | Network %d)\n",
		pol.Mode, bp.Scores.VerifiedScore, bp.Scores.ConfiguredScore,
		bp.Scores.Layers.App, bp.Scores.Layers.Infra, bp.Scores.Layers.Network)
	if bp.GraphMetrics != nil && len(bp.GraphMetrics.SPOFs) > 0 {
		fmt.Printf("SPOFs (%d): %s\n", len(bp.GraphMetrics.SPOFs), strings.Join(bp.GraphMetrics.SPOFs, ", "))
	}
	for i := 0; i < len(bp.Gaps) && i < 3; i++ {
		g := bp.Gaps[i]
		fmt.Printf("  [%s] P%d %s — %s (blast=%d)\n", g.Severity, g.Phase, g.ID, g.Title, g.BlastRadius)
	}
	return nil
}

func cmdWorkspace(args []string) error {
	if len(args) < 1 {
		return errors.New("workspace requires subcommand: init | ingest")
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "init":
		fs := flag.NewFlagSet("workspace init", flag.ContinueOnError)
		var dbPath string
		fs.StringVar(&dbPath, "db", ".o11y-blueprint/workspace.db", "SQLite workspace DB path")
		bpFile, flagArgs := extractPositional(rest)
		if err := fs.Parse(flagArgs); err != nil {
			return err
		}
		st, err := store.OpenSqlite(dbPath)
		if err != nil {
			return err
		}
		defer st.Close()
		if bpFile != "" {
			b, err := os.ReadFile(bpFile)
			if err != nil {
				return err
			}
			var bp model.Blueprint
			if err := json.Unmarshal(b, &bp); err != nil {
				return err
			}
			if _, err := st.Ingest(context.Background(), bp.Project, &bp, bp.Receipts); err != nil {
				return err
			}
		}
		fmt.Printf("Initialized workspace at %s\n", dbPath)
		return nil

	case "ingest":
		fs := flag.NewFlagSet("workspace ingest", flag.ContinueOnError)
		var iac multiFlag
		var prom multiFlag
		var k8sDump, dbPath, mode string
		fs.Var(&iac, "iac", "External IaC file or directory (repeatable)")
		fs.Var(&prom, "prom-targets", "Prometheus targets JSON snapshot (repeatable)")
		fs.StringVar(&k8sDump, "k8s-dump", "", "Kubernetes List JSON snapshot")
		fs.StringVar(&dbPath, "db", ".o11y-blueprint/workspace.db", "SQLite workspace DB path")
		fs.StringVar(&mode, "mode", "", "Policy mode: strict | assisted | yolo")

		appPath, flagArgs := extractPositional(rest)
		if appPath == "" {
			return errors.New("workspace ingest requires <app-path>")
		}
		if err := fs.Parse(flagArgs); err != nil {
			return err
		}
		cfg, err := probes.LoadConfig(appPath)
		if err != nil {
			return err
		}
		pol, err := policy.Resolve(mode, cfg.Mode, cfg.Allowlist, cfg.MaxConcurrency, cfg.TimeoutSeconds)
		if err != nil {
			return err
		}
		st, err := store.OpenSqlite(dbPath)
		if err != nil {
			return err
		}
		defer st.Close()

		ctx := context.Background()
		bp, receipts, err := probes.Run(ctx, probes.Options{
			AppPath: appPath, IaCPaths: iac, K8sDump: k8sDump, PromTargets: prom, Policy: pol, Config: cfg,
		})
		if err != nil {
			return err
		}
		existingItems, _ := st.ListWorkItems(ctx, store.WorkItemFilter{})
		scorer.ScoreAndPlan(bp, existingItems)
		res, err := st.Ingest(ctx, bp.Project, bp, receipts)
		if err != nil {
			return err
		}
		fmt.Printf("Ingested %s (snapshot #%d): Verified %d | Configured %d | implemented=%d resolved=%d regressed=%d\n",
			bp.Project, res.SnapshotID, res.VerifiedScore, res.ConfiguredScore, len(res.Implemented), len(res.Resolved), len(res.Regressed))
		return nil

	default:
		return fmt.Errorf("unknown workspace subcommand %q", sub)
	}
}

func cmdPlan(args []string) error {
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	var phase int
	var next bool
	var dbPath string
	fs.IntVar(&phase, "phase", 0, "Filter to phase 1, 2, or 3")
	fs.BoolVar(&next, "next", false, "Print only the highest-priority next task")
	fs.StringVar(&dbPath, "db", ".o11y-blueprint/workspace.db", "SQLite workspace DB path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	st, err := store.OpenSqlite(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	bp, err := st.LatestBlueprint(context.Background())
	if err != nil || bp == nil || bp.Plan == nil {
		return errors.New("no blueprint found in workspace; run workspace ingest first")
	}
	for _, ph := range bp.Plan.Phases {
		if phase > 0 && ph.Phase != phase {
			continue
		}
		fmt.Printf("\n%s (+%d pts)\n", ph.Name, ph.PointsGain)
		for _, t := range ph.Tasks {
			fmt.Printf("  [%s] %s (+%d pts, blast=%d) — %s\n", t.Severity, t.GapID, t.PointsGain, t.BlastRadius, t.Title)
			if next {
				fmt.Printf("\nAgent Prompt:\n%s\n", t.AgentPrompt)
				return nil
			}
		}
	}
	return nil
}

func cmdVerify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	var all bool
	var target, method, dbPath, mode string
	fs.BoolVar(&all, "all", false, "Verify all open/implemented items with endpoints")
	fs.StringVar(&target, "target", "", "Read-only verification target URL/host")
	fs.StringVar(&method, "method", "http-probe", "Verification method: http-probe | tls-check")
	fs.StringVar(&dbPath, "db", ".o11y-blueprint/workspace.db", "SQLite workspace DB path")
	fs.StringVar(&mode, "mode", "", "Policy mode: strict | assisted | yolo")
	gapKey, flagArgs := extractPositional(args)
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	cfg, _ := probes.LoadConfig(".")
	pol, err := policy.Resolve(mode, cfg.Mode, cfg.Allowlist, cfg.MaxConcurrency, cfg.TimeoutSeconds)
	if err != nil {
		return err
	}
	if !all && gapKey == "" {
		return errors.New("verify requires <gap_key> or --all")
	}
	receipt, err := probes.VerifyLive(context.Background(), pol, gapKey, target, method)
	if err != nil {
		return err
	}
	if st, err := store.OpenSqlite(dbPath); err == nil {
		defer st.Close()
		if gapKey != "" {
			_, _ = st.RecordVerification(context.Background(), gapKey, receipt)
		}
	}
	b, _ := json.MarshalIndent(receipt, "", "  ")
	fmt.Println(string(b))
	return nil
}

func cmdDispatch(args []string) error {
	fs := flag.NewFlagSet("dispatch", flag.ContinueOnError)
	var phase int
	var repo, dbPath, mode string
	fs.IntVar(&phase, "phase", 0, "Batch dispatch all tasks in phase (yolo mode only)")
	fs.StringVar(&repo, "repo", ".", "Target git repository path")
	fs.StringVar(&dbPath, "db", ".o11y-blueprint/workspace.db", "SQLite workspace DB path")
	fs.StringVar(&mode, "mode", "", "Policy mode: strict | assisted | yolo")
	gapKey, flagArgs := extractPositional(args)
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	cfg, err := probes.LoadConfig(repo)
	if err != nil {
		return err
	}
	pol, err := policy.Resolve(mode, cfg.Mode, cfg.Allowlist, cfg.MaxConcurrency, cfg.TimeoutSeconds)
	if err != nil {
		return err
	}
	if phase > 0 {
		if err := pol.CheckBatchDispatch(); err != nil {
			return err
		}
	}
	st, err := store.OpenSqlite(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	res, err := dispatch.Run(context.Background(), dispatch.Options{
		RepoPath: repo, GapKey: gapKey, AgentCommand: cfg.AgentCommand, Policy: pol, Store: st,
		Emit: func(ev model.ProbeEvent) { fmt.Printf("[%s] %s\n", ev.Type, ev.Message) },
	})
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(b))
	return nil
}

func cmdExport(args []string) error {
	if len(args) < 1 || args[0] != "grafana" {
		return errors.New("export requires subcommand: grafana")
	}
	fs := flag.NewFlagSet("export grafana", flag.ContinueOnError)
	var inFile, outDir, dbPath string
	fs.StringVar(&inFile, "in", "", "Input blueprint.json (default: latest from workspace DB)")
	fs.StringVar(&outDir, "out", "./grafana", "Output directory for Grafana Canvas JSON files")
	fs.StringVar(&dbPath, "db", ".o11y-blueprint/workspace.db", "SQLite workspace DB path")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	var bp *model.Blueprint
	if inFile != "" {
		b, err := os.ReadFile(inFile)
		if err != nil {
			return err
		}
		var parsed model.Blueprint
		if err := json.Unmarshal(b, &parsed); err != nil {
			return err
		}
		bp = &parsed
	} else {
		st, err := store.OpenSqlite(dbPath)
		if err != nil {
			return err
		}
		defer st.Close()
		bp, err = st.LatestBlueprint(context.Background())
		if err != nil || bp == nil {
			return errors.New("no blueprint found; pass --in blueprint.json or run workspace ingest")
		}
	}
	files, err := export.WriteGrafana(outDir, bp)
	if err != nil {
		return err
	}
	for _, f := range files {
		fmt.Println(f)
	}
	return nil
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	var port int
	var host, dbPath, mode, repo string
	fs.IntVar(&port, "port", 4173, "HTTP port")
	fs.StringVar(&host, "host", "127.0.0.1", "Bind host (default loopback)")
	fs.StringVar(&dbPath, "db", ".o11y-blueprint/workspace.db", "SQLite workspace DB path")
	fs.StringVar(&mode, "mode", "", "Policy mode: strict | assisted | yolo")
	fs.StringVar(&repo, "repo", ".", "Repository path for config & dispatch")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, _ := probes.LoadConfig(repo)
	pol, err := policy.Resolve(mode, cfg.Mode, cfg.Allowlist, cfg.MaxConcurrency, cfg.TimeoutSeconds)
	if err != nil {
		return err
	}
	st, err := store.OpenSqlite(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	srv := server.New(st, pol, repo, cfg.AgentCommand)
	addr := fmt.Sprintf("%s:%d", host, port)
	fmt.Printf("o11y-blueprint server listening on http://%s (mode=%s, db=%s)\n", addr, pol.Mode, dbPath)
	return http.ListenAndServe(addr, srv.Handler())
}

// extractPositional separates the first non-flag argument from flags (even when flags come after it).
func extractPositional(args []string) (string, []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args[0], args[1:]
	}
	return "", args
}
