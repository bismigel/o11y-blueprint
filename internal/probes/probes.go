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
	"golang.org/x/sync/errgroup"
)

type Options struct {
	ProjectName  string
	RepoPath     string
	AppPaths     []string
	IaCPaths     []string
	K8sDump      string
	ContextNotes string
	DeepPi       bool
	PiBinary     string
	PiRunner     func(ctx context.Context, dir string, args []string) (string, error)
}

type SourceFile struct {
	Path    string
	Real    string
	Content string
}

type AppCall struct {
	From            string
	Dest            string
	Protocol        string
	TLS             string
	TracePropagated bool
	TargetURL       string
	Evidence        string
}

type AppEntrypoint struct {
	Service string
	Route   string
	Evidence string
}

type PodPlacement struct {
	OwnerKind string
	OwnerName string
	Namespace string
	NodeName  string
	Evidence  string
}

type RawDiscovery struct {
	Project       string
	RepoPath      string
	AppNodes      []model.Node
	AppCalls      []AppCall
	InfraEnvCalls []AppCall
	Entrypoints   []AppEntrypoint
	InfraNodes    []model.Node
	Placements    []PodPlacement
	NetworkNodes  []model.Node
	NetworkEdges  []model.Edge
	DeepJourneys  []model.Journey
}

var (
	skipDirs = map[string]bool{
		".git": true, ".o11y-blueprint": true, "node_modules": true,
		"vendor": true, ".terraform": true, ".venv": true, "dist": true,
		"coverage": true, "__pycache__": true, "_site": true,
	}
	allowExt   = regexp.MustCompile(`(?i)(\.(mjs|cjs|js|ts|tsx|jsx|py|go|java|cs|csproj|gradle|mod|ya?ml|json|tf|conf|sh|toml|md|nix)|(^|/)Dockerfile|(^|/)pom\.xml)$`)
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

func appendUnique(slice []string, val string) []string {
	for _, s := range slice {
		if s == val {
			return slice
		}
	}
	return append(slice, val)
}

func walkFiles(root string, ext *regexp.Regexp, exclude map[string]bool) ([]SourceFile, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	var out []SourceFile
	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if path != absRoot && exclude[path] {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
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
		if !ext.MatchString(d.Name()) && !strings.HasPrefix(d.Name(), "Dockerfile") {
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
		for _, ch := range b {
			if ch == 0 {
				return nil
			}
		}
		out = append(out, SourceFile{Path: rel, Real: path, Content: string(b)})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, err
}

func loadIaCFiles(iacPaths []string, appAbs string) ([]SourceFile, error) {
	var out []SourceFile
	seen := map[string]bool{}
	for _, input := range iacPaths {
		abs, err := filepath.Abs(input)
		if err != nil || abs == appAbs {
			continue
		}
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			abs = real
		}
		if abs == appAbs {
			continue
		}
		info, err := os.Stat(abs)
		if err != nil {
			return nil, fmt.Errorf("read iac %s: %w", filepath.Base(input), err)
		}
		if info.IsDir() {
			files, err := walkFiles(abs, iacExt, nil)
			if err != nil {
				return nil, err
			}
			for _, f := range files {
				if seen[f.Real] {
					continue
				}
				seen[f.Real] = true
				out = append(out, SourceFile{Path: "iac/" + filepath.Base(abs) + "/" + f.Path, Real: f.Real, Content: f.Content})
			}
		} else if !secretFile.MatchString(filepath.Base(abs)) && iacExt.MatchString(abs) && info.Size() <= maxFileBytes {
			if seen[abs] {
				continue
			}
			seen[abs] = true
			b, err := os.ReadFile(abs)
			if err != nil {
				return nil, err
			}
			out = append(out, SourceFile{Path: "iac/" + filepath.Base(abs), Real: abs, Content: string(b)})
		}
	}
	return out, nil
}

// Run executes the 3 parallel read-only layer probes (app, infra, network) + optional deep pi skills.
func Run(ctx context.Context, opts Options) (*RawDiscovery, error) {
	tctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	appPaths := append([]string(nil), opts.AppPaths...)
	if opts.RepoPath != "" {
		appPaths = appendUnique(appPaths, opts.RepoPath)
	}
	if len(appPaths) == 0 {
		return nil, fmt.Errorf("at least one app repo path is required")
	}
	primaryAbs, err := filepath.Abs(appPaths[0])
	if err != nil {
		return nil, err
	}
	exclude := map[string]bool{}
	for _, p := range opts.IaCPaths {
		if abs, err := filepath.Abs(p); err == nil && abs != primaryAbs {
			exclude[abs] = true
		}
	}

	var appFiles []SourceFile
	for idx, ap := range appPaths {
		abs, err := filepath.Abs(ap)
		if err != nil {
			return nil, err
		}
		files, err := walkFiles(abs, allowExt, exclude)
		if err != nil {
			return nil, err
		}
		if len(appPaths) > 1 && idx > 0 {
			prefix := "services/" + Slug(filepath.Base(abs)) + "/"
			for i := range files {
				files[i].Path = prefix + files[i].Path
			}
		}
		appFiles = append(appFiles, files...)
	}
	iacFiles, err := loadIaCFiles(opts.IaCPaths, primaryAbs)
	if err != nil {
		return nil, err
	}
	allManifests := append(append([]SourceFile(nil), appFiles...), iacFiles...)

	projName := opts.ProjectName
	if projName == "" {
		projName = filepath.Base(primaryAbs)
	}
	raw := &RawDiscovery{
		Project:  projName,
		RepoPath: primaryAbs,
	}

	g, gctx := errgroup.WithContext(tctx)

	g.Go(func() error {
		nodes, calls, eps := probeApp(gctx, raw.Project, appFiles)
		raw.AppNodes = nodes
		raw.AppCalls = calls
		raw.Entrypoints = eps
		return nil
	})

	g.Go(func() error {
		nodes, placements, envCalls, err := probeInfra(gctx, raw.Project, allManifests, opts.K8sDump)
		if err != nil {
			return err
		}
		raw.InfraNodes = nodes
		raw.Placements = placements
		raw.InfraEnvCalls = envCalls
		return nil
	})

	g.Go(func() error {
		nodes, edges, err := probeNetwork(gctx, raw.Project, allManifests, opts.K8sDump)
		if err != nil {
			return err
		}
		raw.NetworkNodes = nodes
		raw.NetworkEdges = edges
		return nil
	})

	if err := g.Wait(); err != nil {
		return nil, err
	}

	// Load curated journeys from .o11y-blueprint/blueprint.overrides.json if present.
	if ovBytes, err := os.ReadFile(filepath.Join(primaryAbs, ".o11y-blueprint", "blueprint.overrides.json")); err == nil {
		var ov struct {
			Journeys []model.Journey `json:"journeys"`
		}
		if json.Unmarshal(ovBytes, &ov) == nil && len(ov.Journeys) > 0 {
			raw.DeepJourneys = ov.Journeys
		}
	}

	if opts.DeepPi {
		if journeys, err := runDeepPiAppProbe(tctx, primaryAbs, opts.PiBinary, opts.PiRunner); err == nil && len(journeys) > 0 {
			raw.DeepJourneys = journeys
		}
	}

	return raw, nil
}
