package probes

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/policy"
	"golang.org/x/sync/errgroup"
)

type Options struct {
	AppPath     string
	IaCPaths    []string
	K8sDump     string
	PromTargets []string
	Policy      *policy.Policy
	Config      *model.Config
	Emit        func(model.ProbeEvent)
}

type SourceFile struct {
	Path    string
	Real    string
	Content string
}

var (
	skipDirs = map[string]bool{
		".git": true, ".o11y-blueprint": true, "node_modules": true,
		"vendor": true, ".terraform": true, ".venv": true, "dist": true,
		"coverage": true, "__pycache__": true, "_site": true,
	}
	allowExt   = regexp.MustCompile(`(?i)\.(mjs|cjs|js|ts|tsx|jsx|py|go|ya?ml|json|tf|conf|sh|toml|md|nix)$`)
	iacExt     = regexp.MustCompile(`(?i)\.(ya?ml|tf|conf|nix)$`)
	secretFile = regexp.MustCompile(`(?i)(^|/)(\.env(\..*)?|.*credentials.*|.*secrets?.*|.*\.pem$|.*\.key$|.*\.p12$|.*\.pfx$|id_rsa(\..*)?|id_ed25519(\..*)?|.*\.crt$|.*\.cer$)`)
	slugRe     = regexp.MustCompile(`[^a-z0-9]+`)
)

const maxFileBytes = 2 * 1024 * 1024

func Slug(s string) string {
	out := slugRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "-")
	out = strings.Trim(out, "-")
	if out == "" {
		return "node"
	}
	return out
}

func LineOf(content string, offset int) int {
	if offset <= 0 {
		return 1
	}
	if offset > len(content) {
		offset = len(content)
	}
	return strings.Count(content[:offset], "\n") + 1
}

func LoadConfig(appPath string) (*model.Config, error) {
	p := filepath.Join(appPath, ".o11y-blueprint.config.json")
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return &model.Config{}, nil
	}
	if err != nil {
		return nil, err
	}
	var cfg model.Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", p, err)
	}
	return &cfg, nil
}

func LoadOverrides(appPath string) (*model.Overrides, error) {
	p := filepath.Join(appPath, ".o11y-blueprint", "blueprint.overrides.json")
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return &model.Overrides{
			Version:       "1.0",
			Journeys:      []model.Journey{},
			Nodes:         map[string]model.NodeOverride{},
			Edges:         map[string]model.EdgeOverride{},
			DismissedGaps: map[string]model.Dismissal{},
		}, nil
	}
	if err != nil {
		return nil, err
	}
	var ov model.Overrides
	if err := json.Unmarshal(b, &ov); err != nil {
		return nil, fmt.Errorf("parse %s: %w", p, err)
	}
	if ov.Nodes == nil {
		ov.Nodes = map[string]model.NodeOverride{}
	}
	if ov.Edges == nil {
		ov.Edges = map[string]model.EdgeOverride{}
	}
	if ov.DismissedGaps == nil {
		ov.DismissedGaps = map[string]model.Dismissal{}
	}
	return &ov, nil
}

func walkFiles(root string, ext *regexp.Regexp, excludePaths map[string]bool) ([]SourceFile, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	var files []SourceFile
	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if path != absRoot && excludePaths[path] {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if skipDirs[name] {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(absRoot, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if secretFile.MatchString(rel) {
			return nil
		}
		if !ext.MatchString(name) && !strings.HasPrefix(name, "Dockerfile") && !strings.HasPrefix(name, "Containerfile") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > maxFileBytes {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		// Skip binary files.
		for _, ch := range b {
			if ch == 0 {
				return nil
			}
		}
		files = append(files, SourceFile{Path: rel, Real: path, Content: string(b)})
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, err
}

func loadIaCFiles(iacPaths []string, appAbs string) ([]SourceFile, []string, error) {
	var out []SourceFile
	var aliases []string
	used := map[string]bool{}
	seenReal := map[string]bool{}

	aliasFor := func(p string) string {
		base := filepath.Base(p)
		a := "iac/" + base
		if !used[a] {
			used[a] = true
			return a
		}
		ext := filepath.Ext(base)
		stem := strings.TrimSuffix(base, ext)
		for i := 2; ; i++ {
			cand := fmt.Sprintf("iac/%s-%d%s", stem, i, ext)
			if !used[cand] {
				used[cand] = true
				return cand
			}
		}
	}

	for _, input := range iacPaths {
		abs, err := filepath.Abs(input)
		if err != nil || abs == appAbs {
			continue
		}
		info, err := os.Lstat(abs)
		if err != nil {
			return nil, nil, fmt.Errorf("read iac input %s: %w", filepath.Base(input), err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if info.IsDir() {
			list, err := walkFiles(abs, iacExt, nil)
			if err != nil {
				return nil, nil, err
			}
			for _, f := range list {
				if seenReal[f.Real] {
					continue
				}
				seenReal[f.Real] = true
				a := aliasFor(f.Real)
				aliases = append(aliases, a)
				out = append(out, SourceFile{Path: a, Real: f.Real, Content: f.Content})
			}
		} else {
			if secretFile.MatchString(filepath.Base(abs)) || !iacExt.MatchString(abs) || info.Size() > maxFileBytes {
				continue
			}
			if seenReal[abs] {
				continue
			}
			seenReal[abs] = true
			b, err := os.ReadFile(abs)
			if err != nil {
				return nil, nil, err
			}
			a := aliasFor(abs)
			aliases = append(aliases, a)
			out = append(out, SourceFile{Path: a, Real: abs, Content: string(b)})
		}
	}
	return out, aliases, nil
}

// Run executes Stage 1 probes concurrently using errgroup and returns the merged Blueprint + runtime receipts.
func Run(ctx context.Context, opts Options) (*model.Blueprint, map[string]model.VerificationReceipt, error) {
	if opts.Policy == nil {
		var err error
		opts.Policy, err = policy.Resolve("", "", nil, 4, 120)
		if err != nil {
			return nil, nil, err
		}
	}
	timeoutCtx, cancel := context.WithTimeout(ctx, opts.Policy.WorkerTimeout)
	defer cancel()

	emit := func(typ, worker, msg string) {
		if opts.Emit != nil {
			opts.Emit(model.ProbeEvent{
				Type:      typ,
				Worker:    worker,
				Message:   msg,
				Timestamp: time.Now().UTC().Format(time.RFC3339),
			})
		}
	}

	appAbs, err := filepath.Abs(opts.AppPath)
	if err != nil {
		return nil, nil, err
	}
	exclude := map[string]bool{}
	for _, p := range opts.IaCPaths {
		if abs, err := filepath.Abs(p); err == nil && abs != appAbs {
			exclude[abs] = true
		}
	}

	appFiles, err := walkFiles(appAbs, allowExt, exclude)
	if err != nil {
		return nil, nil, err
	}
	iacFiles, iacAliases, err := loadIaCFiles(opts.IaCPaths, appAbs)
	if err != nil {
		return nil, nil, err
	}
	allManifestFiles := append(append([]SourceFile(nil), appFiles...), iacFiles...)

	var (
		appRes     appProbeResult
		infraRes   infraProbeResult
		netRes     networkProbeResult
		runtimeRes runtimeProbeResult
	)

	g, gctx := errgroup.WithContext(timeoutCtx)
	g.SetLimit(opts.Policy.MaxConcurrency)

	g.Go(func() error {
		emit("probe_start", "app", "Scanning application services, routes, SDKs, and alerts")
		appRes = probeApp(gctx, appFiles, allManifestFiles, opts.Config)
		emit("probe_done", "app", fmt.Sprintf("Found %d app services and %d outbound calls", len(appRes.Nodes), len(appRes.Calls)))
		return nil
	})

	g.Go(func() error {
		emit("probe_start", "infra", "Scanning K8s, Compose, Terraform, NixOS, Ansible, and k8s-dump")
		var err error
		infraRes, err = probeInfra(gctx, allManifestFiles, opts.K8sDump)
		if err != nil {
			return err
		}
		emit("probe_done", "infra", fmt.Sprintf("Found %d infra workloads/hosts", len(infraRes.Nodes)))
		return nil
	})

	g.Go(func() error {
		emit("probe_start", "network", "Scanning Ingress, Services, Gateways, and NetworkPolicies")
		var err error
		netRes, err = probeNetwork(gctx, allManifestFiles, opts.K8sDump)
		if err != nil {
			return err
		}
		emit("probe_done", "network", fmt.Sprintf("Found %d network resources and %d routes", len(netRes.Nodes), len(netRes.Edges)))
		return nil
	})

	g.Go(func() error {
		emit("probe_start", "runtime", "Checking Prometheus target snapshots and runtime receipts")
		var err error
		runtimeRes, err = probeRuntime(gctx, opts.PromTargets)
		if err != nil {
			return err
		}
		emit("probe_done", "runtime", fmt.Sprintf("Loaded %d runtime scrape targets", len(runtimeRes.Targets)))
		return nil
	})

	if err := g.Wait(); err != nil {
		return nil, nil, err
	}

	// Fuse runtime placements (Pod.spec.nodeName -> workload.runs_on -> host).
	applyPlacements(infraRes.Nodes, infraRes.Placements)

	// Fuse Prometheus targets onto infra + network nodes and collect receipts.
	receipts := applyPromTargets(append(append([]*model.Node(nil), infraRes.Nodes...), netRes.Nodes...), runtimeRes.Targets, runtimeRes.VirtualPath)

	// Wire app -> infra runs_on (skipping hosts and templates).
	for _, an := range appRes.Nodes {
		for _, in := range infraRes.Nodes {
			if in.Runtime != nil && (in.Runtime.Type == "host" || in.Runtime.Type == "template" || in.Runtime.Type == "external") {
				continue
			}
			if matchesAppToInfra(an, in) {
				an.RunsOn = appendUnique(an.RunsOn, in.ID)
			}
		}
	}

	// Resolve app outbound calls to app/infra targets (or external datastore/http nodes).
	appByID := map[string]*model.Node{}
	for _, n := range appRes.Nodes {
		appByID[n.ID] = n
	}
	infraByName := map[string]*model.Node{}
	for _, n := range infraRes.Nodes {
		infraByName[n.ID] = n
		infraByName[n.Service] = n
		if n.Identity != nil && n.Identity.Name != "" {
			infraByName[n.Identity.Name] = n
		}
	}

	var appEdges []*model.Edge
	edgeSeen := map[string]bool{}
	for _, c := range appRes.Calls {
		targetID := ""
		if t, ok := appByID[Slug(c.Dest)]; ok {
			targetID = t.ID
		} else if t, ok := infraByName[Slug(c.Dest)]; ok {
			targetID = t.ID
		} else {
			// Create external infra node for grounded endpoint/datastore.
			extID := fmt.Sprintf("infra-%s-%s", c.Protocol, Slug(c.Dest))
			if _, ok := infraByName[extID]; !ok {
				extNode := &model.Node{
					ID:          extID,
					Layer:       "infra",
					Label:       c.Dest,
					Description: fmt.Sprintf("External %s dependency %s", c.Protocol, c.Dest),
					Service:     Slug(c.Dest),
					Kind:        c.Protocol,
					Zone:        "external",
					Runtime:     &model.RuntimeInfo{Type: "external", Platform: "external"},
					Identity:    &model.Identity{Name: Slug(c.Dest)},
					Obs:         model.Observability{Evidence: map[string]string{}},
				}
				infraRes.Nodes = append(infraRes.Nodes, extNode)
				infraByName[extID] = extNode
			}
			targetID = extID
		}
		if targetID == "" || targetID == c.From {
			continue
		}
		eid := fmt.Sprintf("edge-%s-%s-%s", Slug(c.From), Slug(targetID), Slug(c.Protocol))
		if edgeSeen[eid] {
			continue
		}
		edgeSeen[eid] = true
		ev := map[string]string{"link": c.Evidence}
		if c.TracePropagated {
			ev["trace_propagated"] = c.Evidence
		}
		appEdges = append(appEdges, &model.Edge{
			ID:              eid,
			Layer:           "app",
			From:            c.From,
			To:              targetID,
			Protocol:        c.Protocol,
			Relation:        "calls",
			TLS:             c.TLS,
			TracePropagated: c.TracePropagated,
			Endpoint:        c.Endpoint,
			Evidence:        ev,
			Obs:             model.Observability{Evidence: map[string]string{}},
		})
	}

	// Build infra -> host runs_on edges for scheduled workloads.
	var infraEdges []*model.Edge
	infraIDs := map[string]bool{}
	for _, n := range infraRes.Nodes {
		infraIDs[n.ID] = true
	}
	for _, n := range infraRes.Nodes {
		for _, target := range n.RunsOn {
			if infraIDs[target] && target != n.ID {
				eid := fmt.Sprintf("edge-%s-%s-runs-on", Slug(n.ID), Slug(target))
				if edgeSeen[eid] {
					continue
				}
				edgeSeen[eid] = true
				evSrc := ""
				if n.Runtime != nil && n.Runtime.Placement != nil {
					evSrc = n.Runtime.Placement.Source
				} else if len(n.SourceFiles) > 0 {
					evSrc = n.SourceFiles[0]
				}
				infraEdges = append(infraEdges, &model.Edge{
					ID:       eid,
					Layer:    "infra",
					From:     n.ID,
					To:       target,
					Protocol: "runs_on",
					Relation: "runs_on",
					Evidence: map[string]string{"link": evSrc},
					Obs:      model.Observability{Evidence: map[string]string{}},
				})
			}
		}
	}

	project := filepath.Base(appAbs)
	if opts.Config != nil && opts.Config.Project != "" {
		project = opts.Config.Project
	}

	bp := &model.Blueprint{
		Version:     "2.0",
		Project:     project,
		Mode:        string(opts.Policy.Mode),
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Journeys:    []model.Journey{},
		Layers: map[string]*model.Layer{
			"app":     {Nodes: sortNodes(appRes.Nodes), Edges: sortEdges(appEdges)},
			"infra":   {Nodes: sortNodes(infraRes.Nodes), Edges: sortEdges(infraEdges)},
			"network": {Nodes: sortNodes(netRes.Nodes), Edges: sortEdges(netRes.Edges)},
		},
		Receipts: receipts,
		Sources: &model.Sources{
			AppPath:     filepath.Base(appAbs),
			IaC:         iacAliases,
			IaCFiles:    len(iacFiles),
			K8sDump:     infraRes.DumpVirtualPath,
			DumpItems:   infraRes.DumpItems,
			PromTargets: runtimeRes.TargetFiles,
		},
	}

	// Apply overrides if present in target repo.
	if ov, err := LoadOverrides(appAbs); err == nil && ov != nil {
		ApplyOverrides(bp, ov)
	}

	// Assign deterministic initial grid positions for unpinned nodes.
	assignLayout(bp)

	return bp, receipts, nil
}

func ApplyOverrides(bp *model.Blueprint, ov *model.Overrides) {
	if bp == nil || ov == nil {
		return
	}
	if len(ov.Journeys) > 0 {
		bp.Journeys = append([]model.Journey(nil), ov.Journeys...)
	}
	if len(ov.DismissedGaps) > 0 {
		bp.Dismissed = ov.DismissedGaps
	}
	for _, layer := range bp.Layers {
		for _, n := range layer.Nodes {
			no, ok := ov.Nodes[n.ID]
			if !ok {
				continue
			}
			if no.Label != "" {
				n.Label = no.Label
			}
			if no.Description != "" {
				n.Description = no.Description
			}
			if no.Tier != nil {
				n.Tier = *no.Tier
			}
			if len(no.RunsOn) > 0 {
				n.RunsOn = append([]string(nil), no.RunsOn...)
			}
			if no.Pinned != nil && *no.Pinned && no.Pos != nil {
				n.Pinned = true
				n.Pos = *no.Pos
			}
			if len(no.Obs) > 0 {
				if n.Obs.Reasons == nil {
					n.Obs.Reasons = map[string]string{}
				}
				for k, v := range no.Obs {
					setObsField(&n.Obs, k, v)
					if no.Reason != "" {
						n.Obs.Reasons[k] = no.Reason
					}
				}
			}
		}
		for _, e := range layer.Edges {
			eo, ok := ov.Edges[e.ID]
			if !ok {
				continue
			}
			if eo.TLS != "" {
				e.TLS = eo.TLS
			}
			if eo.TracePropagated != nil {
				e.TracePropagated = *eo.TracePropagated
			}
			if len(eo.NetworkVia) > 0 {
				e.NetworkVia = append([]string(nil), eo.NetworkVia...)
			}
			if len(eo.Obs) > 0 {
				if e.Obs.Reasons == nil {
					e.Obs.Reasons = map[string]string{}
				}
				for k, v := range eo.Obs {
					setObsField(&e.Obs, k, v)
					if eo.Reason != "" {
						e.Obs.Reasons[k] = eo.Reason
					}
				}
			}
		}
	}
}

func setObsField(o *model.Observability, key string, val bool) {
	switch key {
	case "rate":
		o.Rate = val
	case "errors":
		o.Errors = val
	case "duration":
		o.Duration = val
	case "logs":
		o.Logs = val
	case "metrics":
		o.Metrics = val
	case "tracing":
		o.Tracing = val
	case "error_rate":
		o.ErrorRateAlert = val
	case "latency":
		o.LatencyAlert = val
	case "slo_defined":
		o.SLODefined = val
	case "runbook_url":
		o.RunbookURL = val
	case "cardinality_risk":
		o.CardinalityRisk = val
	case "readiness_probe":
		o.ReadinessProbe = val
	case "liveness_probe":
		o.LivenessProbe = val
	case "resource_limits":
		o.ResourceLimits = val
	case "use_metrics":
		o.UseMetrics = val
	case "cpu_metrics":
		o.CPUMetrics = val
	case "memory_metrics":
		o.MemoryMetrics = val
	case "restart_metrics":
		o.RestartMetrics = val
	case "replica_metrics":
		o.ReplicaMetrics = val
	case "availability_metrics":
		o.AvailabilityMetrics = val
	case "filesystem_metrics":
		o.FilesystemMetrics = val
	case "scrape_target":
		o.ScrapeTarget = val
	case "reachability_metrics":
		o.ReachabilityMetrics = val
	case "latency_metrics":
		o.LatencyMetrics = val
	case "tls_expiry_alert":
		o.TLSExpiryAlert = val
	case "dns_monitoring":
		o.DNSMonitoring = val
	}
}

func matchesAppToInfra(appNode, infraNode *model.Node) bool {
	if infraNode.Service == appNode.ID || infraNode.Service == appNode.Service {
		return true
	}
	if infraNode.Identity != nil {
		if infraNode.Identity.Name == appNode.ID {
			return true
		}
		if infraNode.Identity.Labels["app"] == appNode.ID || infraNode.Identity.Labels["app.kubernetes.io/name"] == appNode.ID {
			return true
		}
	}
	return false
}

func appendUnique(slice []string, val string) []string {
	for _, s := range slice {
		if s == val {
			return slice
		}
	}
	return append(slice, val)
}

func sortNodes(nodes []*model.Node) []*model.Node {
	if nodes == nil {
		return []*model.Node{}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	return nodes
}

func sortEdges(edges []*model.Edge) []*model.Edge {
	if edges == nil {
		return []*model.Edge{}
	}
	sort.Slice(edges, func(i, j int) bool { return edges[i].ID < edges[j].ID })
	return edges
}

func assignLayout(bp *model.Blueprint) {
	layerY := map[string]float64{"app": 80, "network": 340, "infra": 600}
	for name, layer := range bp.Layers {
		baseY := layerY[name]
		const cols = 4
		const w, h = 210.0, 88.0
		const gapX, gapY = 56.0, 44.0
		for i, n := range layer.Nodes {
			if n.Pinned && (n.Pos.W > 0 || n.Pos.X != 0 || n.Pos.Y != 0) {
				if n.Pos.W == 0 {
					n.Pos.W = w
				}
				if n.Pos.H == 0 {
					n.Pos.H = h
				}
				continue
			}
			col := i % cols
			row := i / cols
			n.Pos = model.Position{
				X: 60 + float64(col)*(w+gapX),
				Y: baseY + float64(row)*(h+gapY),
				W: w,
				H: h,
			}
		}
	}
}
