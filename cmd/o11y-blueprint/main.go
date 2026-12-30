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

	"github.com/bismigel/o11y-blueprint/internal/generate"
	"github.com/bismigel/o11y-blueprint/internal/graph"
	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/probes"
	"github.com/bismigel/o11y-blueprint/internal/remediate"
	"github.com/bismigel/o11y-blueprint/internal/scorer"
	"github.com/bismigel/o11y-blueprint/internal/server"
	"github.com/bismigel/o11y-blueprint/internal/store"
	"github.com/bismigel/o11y-blueprint/internal/verify"
	"github.com/bismigel/o11y-blueprint/ui"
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
	case "export":
		err = cmdExport(os.Args[2:])
	case "generate":
		err = cmdGenerate(os.Args[2:])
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
  o11y-blueprint export [--html <path>] [--md <path>] [--bundle name=db] [--db ...]
  o11y-blueprint generate [--target prom|grafana|datadog|all] [--out ./o11y-generated] [--db ...]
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
	var all, failOnRegression bool
	var minScore int
	var prom multiFlag
	var k8sDump, promURL, logsURL, tracesURL, target, method, webhookURL, dbPath string
	fs.BoolVar(&all, "all", false, "Verify all tracked gaps")
	fs.Var(&prom, "prom-targets", "Prometheus targets JSON snapshot (repeatable)")
	fs.StringVar(&k8sDump, "k8s-dump", "", "Kubernetes List JSON snapshot")
	fs.StringVar(&promURL, "prom-url", "", "Read-only Prometheus/VictoriaMetrics base URL")
	fs.StringVar(&logsURL, "logs-url", "", "Read-only VictoriaLogs base URL")
	fs.StringVar(&tracesURL, "traces-url", "", "Read-only VictoriaTraces/Jaeger base URL")
	fs.StringVar(&target, "target", "", "Explicit read-only HTTP/TLS target URL")
	fs.StringVar(&method, "method", "auto", "Validation method: auto | http-probe | tls-check")
	fs.BoolVar(&failOnRegression, "fail-on-regression", false, "Exit non-zero if any previously resolved check regresses")
	fs.IntVar(&minScore, "min-score", 0, "Exit non-zero if Overall validated score is below this threshold (0-100)")
	fs.StringVar(&webhookURL, "webhook", "", "Optional Slack/Discord/JSON webhook URL to notify on regressions")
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
		PromTargets: prom, PromURL: promURL, LogsURL: logsURL, TracesURL: tracesURL,
		LiveTarget: target, Method: method,
	})
	if err != nil {
		return err
	}

	bp, _ := st.LoadBlueprint(ctx)
	sc := scorer.Calculate(bp)
	_ = st.SaveSnapshot(ctx, sc)

	fmt.Printf("Verified %d check(s): %d resolved, %d failed, %d regressed\n",
		res.Checked, len(res.Resolved), len(res.Failed), len(res.Regressed))
	fmt.Printf("Validated Score: Overall %d%% | App %d%% | Infra %d%% | Network %d%%\n",
		sc.Overall, sc.App, sc.Infra, sc.Network)

	if webhookURL != "" && len(res.Regressed) > 0 {
		if werr := verify.SendWebhook(ctx, webhookURL, bp.Project, sc, res); werr != nil {
			fmt.Fprintf(os.Stderr, "warning: webhook notification failed: %v\n", werr)
		} else {
			fmt.Printf("Sent regression alert webhook (%d regressed)\n", len(res.Regressed))
		}
	}
	if failOnRegression && len(res.Regressed) > 0 {
		return fmt.Errorf("drift detected: %d regressed check(s): %s", len(res.Regressed), strings.Join(res.Regressed, ", "))
	}
	if minScore > 0 && sc.Overall < minScore {
		return fmt.Errorf("validated score %d%% is below --min-score %d%%", sc.Overall, minScore)
	}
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

func cmdExport(args []string) error {
	fs := flag.NewFlagSet("export", flag.ContinueOnError)
	var htmlPath, mdPath, dbPath string
	var demoTelemetry bool
	var bundles multiFlag
	fs.StringVar(&htmlPath, "html", "", "Output path for self-contained offline HTML")
	fs.StringVar(&mdPath, "md", "", "Output path for plain-English Markdown overview ('-' prints to stdout)")
	fs.Var(&bundles, "bundle", "Additional project DB to bundle into offline HTML as name=dbpath (repeatable)")
	fs.BoolVar(&demoTelemetry, "demo-telemetry", false, "Embed representative sample live telemetry & alert badges for static demo showcases")
	fs.StringVar(&dbPath, "db", defaultDB, "SQLite workspace DB path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if htmlPath == "" && mdPath == "" {
		return errors.New("export requires --html <path> and/or --md <path>")
	}

	ctx := context.Background()
	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	bp, err := st.LoadBlueprint(ctx)
	if err != nil {
		return err
	}
	bp.Score = scorer.Calculate(bp)
	graph.Analyze(bp)
	snapshots, err := st.Snapshots(ctx, 20)
	if err != nil {
		snapshots = []model.Snapshot{}
	}

	extraProjects := map[string]offlineProjectBundle{}
	for _, spec := range bundles {
		parts := strings.SplitN(spec, "=", 2)
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
			return fmt.Errorf("invalid --bundle %q (expected name=dbpath)", spec)
		}
		bName := strings.TrimSpace(parts[0])
		bSt, bErr := store.Open(strings.TrimSpace(parts[1]))
		if bErr != nil {
			return fmt.Errorf("open bundle %s: %w", bName, bErr)
		}
		bBP, bErr := bSt.LoadBlueprint(ctx)
		if bErr == nil && bBP != nil {
			bBP.Score = scorer.Calculate(bBP)
			graph.Analyze(bBP)
			bSnaps, _ := bSt.Snapshots(ctx, 20)
			if bSnaps == nil {
				bSnaps = []model.Snapshot{}
			}
			extraProjects[bName] = offlineProjectBundle{
				ID:        bName,
				Name:      bName,
				Blueprint: bBP,
				Snapshots: bSnaps,
				Generated: buildOfflineGenerated(bBP),
				Telemetry: maybeDemoTelemetry(bBP, demoTelemetry),
			}
		}
		_ = bSt.Close()
	}

	if htmlPath != "" {
		if err := exportHTML(htmlPath, bp, snapshots, extraProjects, demoTelemetry); err != nil {
			return err
		}
		fmt.Printf("Wrote offline HTML export to %s\n", htmlPath)
	}
	if mdPath != "" {
		md := renderMarkdown(bp)
		if mdPath == "-" {
			fmt.Print(md)
		} else {
			if err := writeFileMkdirAll(mdPath, []byte(md)); err != nil {
				return err
			}
			fmt.Printf("Wrote Markdown overview to %s\n", mdPath)
		}
	}
	return nil
}

type offlineProjectBundle struct {
	ID        string                    `json:"id"`
	Name      string                    `json:"name"`
	Blueprint *model.Blueprint          `json:"blueprint"`
	Snapshots []model.Snapshot          `json:"snapshots"`
	Generated map[string]*generate.Artifact `json:"generated,omitempty"`
	Telemetry *verify.TelemetrySnapshot `json:"telemetry,omitempty"`
}

func buildOfflineGenerated(bp *model.Blueprint) map[string]*generate.Artifact {
	out := map[string]*generate.Artifact{}
	for _, t := range []string{"prom", "grafana", "datadog"} {
		if art, err := generate.Generate(bp, t); err == nil {
			out[t] = art
		}
	}
	return out
}

func maybeDemoTelemetry(bp *model.Blueprint, enabled bool) *verify.TelemetrySnapshot {
	if !enabled || bp == nil {
		return nil
	}
	snap := &verify.TelemetrySnapshot{
		FetchedAt:  bp.GeneratedAt,
		ByNode:     map[string]verify.NodeTelemetry{},
		TotalRules: 12,
	}
	hostIdx := 0
	podIdx := 0
	for _, n := range bp.Nodes {
		nt := verify.NodeTelemetry{NodeID: n.ID}
		if n.RuntimeType == "host" {
			cpu := float64(28 + (hostIdx*31)%55)
			mem := float64(46 + (hostIdx*19)%32)
			nt.CPUPercent = &cpu
			nt.MemPercent = &mem
			nt.ExistingAlerts = []verify.ExistingAlert{
				{Name: "NodeHighCPU", Group: "node-exporter", State: "inactive", Severity: "warning"},
				{Name: "NodeMemoryPressure", Group: "node-exporter", State: "inactive", Severity: "warning"},
			}
			hostIdx++
		} else if n.Layer == "infra" && n.Platform == "kubernetes" {
			cpu := float64(14 + (podIdx*17)%80)
			mem := float64(64 + (podIdx*43)%240)
			nt.CPUMillicores = &cpu
			nt.MemMiB = &mem
			podIdx++
		} else if n.Layer == "app" {
			nt.ExistingAlerts = []verify.ExistingAlert{
				{Name: strings.Title(strings.ReplaceAll(n.Service, "-", "")) + "HighErrorRate", Group: bp.Project + "-red", State: "inactive", Severity: "critical"},
			}
		}
		if nt.CPUPercent != nil || nt.CPUMillicores != nil || len(nt.ExistingAlerts) > 0 {
			snap.ByNode[n.ID] = nt
		}
	}
	return snap
}

// exportHTML injects the blueprint (and any bundled extra projects) as window.__BLUEPRINT_DATA__
// into the embedded single-file UI so the result works fully offline, in read-only mode.
func exportHTML(path string, bp *model.Blueprint, snapshots []model.Snapshot, extra map[string]offlineProjectBundle, demoTelemetry bool) error {
	gen := buildOfflineGenerated(bp)
	tel := maybeDemoTelemetry(bp, demoTelemetry)
	payload := map[string]any{
		"blueprint": bp,
		"readonly":  true,
		"snapshots": snapshots,
		"generated": gen,
	}
	if tel != nil {
		payload["telemetry"] = tel
	}
	if len(extra) > 0 {
		all := map[string]offlineProjectBundle{
			bp.Project: {
				ID:        bp.Project,
				Name:      bp.Project,
				Blueprint: bp,
				Snapshots: snapshots,
				Generated: gen,
				Telemetry: tel,
			},
		}
		for k, v := range extra {
			all[k] = v
		}
		payload["projects_data"] = all
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	// Neutralize any </script> inside JSON string values so the injection
	// cannot break out of the script tag.
	safe := strings.ReplaceAll(string(data), "</script>", `<\/script>`)
	script := "<script>window.__BLUEPRINT_DATA__ = " + safe + ";</script>\n"

	html := ui.IndexHTML
	idx := strings.Index(html, "</head>")
	if idx == -1 {
		return errors.New("embedded ui index.html has no </head> tag")
	}
	html = html[:idx] + script + html[idx:]
	return writeFileMkdirAll(path, []byte(html))
}

func writeFileMkdirAll(path string, data []byte) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", dir, err)
		}
	}
	return os.WriteFile(path, data, 0o644)
}

// renderMarkdown builds a plain-English overview of the blueprint.
func renderMarkdown(bp *model.Blueprint) string {
	var b strings.Builder
	sc := bp.Score

	fmt.Fprintf(&b, "# Observability Overview: %s\n\n", bp.Project)

	b.WriteString("## Validated Score\n\n")
	fmt.Fprintf(&b, "- Overall: %d%%\n", sc.Overall)
	fmt.Fprintf(&b, "- App: %d%%\n", sc.App)
	fmt.Fprintf(&b, "- Infra: %d%%\n", sc.Infra)
	fmt.Fprintf(&b, "- Network: %d%%\n", sc.Network)
	fmt.Fprintf(&b, "- Resolved: %d/%d checks\n", sc.ResolvedChecks, sc.TotalChecks)
	fmt.Fprintf(&b, "- Configured (implemented, awaiting runtime proof): %d\n", sc.ImplementedChecks)
	fmt.Fprintf(&b, "- Open: %d\n\n", sc.OpenGaps)

	b.WriteString("## System Inventory\n\n")
	writeNodeSection(&b, "App Services", bp.Nodes, "app")
	writeNodeSection(&b, "Infra Workloads & Hosts", bp.Nodes, "infra")
	writeNodeSection(&b, "Network Resources", bp.Nodes, "network")

	b.WriteString("### OTel Collectors\n\n")
	collectors := bp.OTelCollectors
	if len(collectors) == 0 {
		for _, n := range bp.Nodes {
			if n.RuntimeType == "collector" {
				collectors = append(collectors, n.Label)
			}
		}
	}
	if len(collectors) == 0 {
		b.WriteString("- None discovered\n")
	} else {
		for _, c := range collectors {
			fmt.Fprintf(&b, "- %s\n", c)
		}
	}
	b.WriteString("\n")

	b.WriteString("## User Journeys\n\n")
	if len(bp.Journeys) == 0 {
		b.WriteString("- None discovered\n")
	}
	for _, j := range bp.Journeys {
		fmt.Fprintf(&b, "- %s: %s\n", j.Name, strings.Join(j.Steps, " -> "))
	}
	b.WriteString("\n")

	b.WriteString("## Top 10 Open Gaps\n\n")
	open := make([]model.Gap, 0, len(bp.Gaps))
	for _, g := range bp.Gaps {
		if g.Status != model.StatusResolved {
			open = append(open, g)
		}
	}
	if len(open) == 0 {
		b.WriteString("No open gaps.\n")
	} else {
		b.WriteString("| Priority | Layer | Title | Target | Status |\n")
		b.WriteString("|---|---|---|---|---|\n")
		for i, g := range open {
			if i >= 10 {
				break
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", g.Priority, g.Layer, g.Title, g.TargetID, g.Status)
		}
	}
	return b.String()
}

func writeNodeSection(b *strings.Builder, title string, nodes []model.Node, layer string) {
	fmt.Fprintf(b, "### %s\n\n", title)
	count := 0
	for _, n := range nodes {
		if n.Layer != layer {
			continue
		}
		count++
		fmt.Fprintf(b, "- %s (`%s`)", n.Label, n.ID)
		var meta []string
		if n.Kind != "" {
			meta = append(meta, n.Kind)
		}
		if n.Platform != "" {
			meta = append(meta, n.Platform)
		}
		if len(meta) > 0 {
			fmt.Fprintf(b, " — %s", strings.Join(meta, ", "))
		}
		b.WriteString("\n")
	}
	if count == 0 {
		b.WriteString("- None discovered\n")
	}
	b.WriteString("\n")
}

func cmdGenerate(args []string) error {
	fs := flag.NewFlagSet("generate", flag.ContinueOnError)
	var target, outDir, dbPath string
	fs.StringVar(&target, "target", "all", "Target format: prom | grafana | datadog | all")
	fs.StringVar(&outDir, "out", "", "Output directory (empty prints to stdout for single target, or writes ./o11y-generated for all)")
	fs.StringVar(&dbPath, "db", defaultDB, "SQLite workspace DB path")
	if err := fs.Parse(args); err != nil {
		return err
	}

	ctx := context.Background()
	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()

	bp, err := st.LoadBlueprint(ctx)
	if err != nil {
		return err
	}
	bp.Score = scorer.Calculate(bp)

	targets := []string{target}
	if strings.EqualFold(strings.TrimSpace(target), "all") {
		targets = []string{"prom", "grafana", "datadog"}
		if outDir == "" {
			outDir = "./o11y-generated"
		}
	}

	for _, t := range targets {
		art, err := generate.Generate(bp, t)
		if err != nil {
			return err
		}
		if outDir == "" {
			fmt.Print(art.Content)
			continue
		}
		dest := filepath.Join(outDir, art.Filename)
		if err := writeFileMkdirAll(dest, []byte(art.Content)); err != nil {
			return err
		}
		fmt.Printf("Generated %s (%s)\n", dest, art.Summary)
	}
	return nil
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	var port int
	var host, dbPath string
	var readOnly bool
	fs.IntVar(&port, "port", 4173, "HTTP port")
	fs.StringVar(&host, "host", "127.0.0.1", "Bind host")
	fs.StringVar(&dbPath, "db", defaultDB, "SQLite workspace DB path")
	fs.BoolVar(&readOnly, "readonly", false, "Run server in team-safe read-only mode")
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
	if readOnly {
		srv.ReadOnly = true
	}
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
