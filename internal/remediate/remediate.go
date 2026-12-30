package remediate

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/bismigel/o11y-blueprint/internal/graph"
	"github.com/bismigel/o11y-blueprint/internal/integrations"
	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/probes"
	"github.com/bismigel/o11y-blueprint/internal/store"
)

type Options struct {
	RepoPath  string
	ForceRepo bool // when true, use RepoPath directly without resolveTargetRepo
	GapID     string
	Model     string // optional "provider/model" override for pi
	Store     *store.Store
	PiBinary  string
	Timeout   time.Duration
	OnLog     func(line string)
	PiRunner  func(ctx context.Context, wtDir string, gap model.Gap) (string, error)
	PRCreator func(ctx context.Context, wtDir, branch string, gap model.Gap) (string, error)
}

type Result struct {
	GapID          string                `json:"gap_id"`
	Status         string                `json:"status"` // agent_in_progress | needs_human | open
	RepoPath       string                `json:"repo_path,omitempty"`
	Branch         string                `json:"branch,omitempty"`
	PRURL          string                `json:"pr_url,omitempty"`
	Summary        string                `json:"summary,omitempty"`
	DiffStat       string                `json:"diff_stat,omitempty"`
	DiffPatch      string                `json:"diff_patch,omitempty"`
	ProofPassed    bool                  `json:"proof_passed,omitempty"`
	Recommendation *model.Recommendation `json:"recommendation,omitempty"`
	Output         string                `json:"output,omitempty"`
}

type piFixOutcome struct {
	Outcome     string   `json:"outcome"` // fixed | needs_human
	Summary     string   `json:"summary,omitempty"`
	Files       []string `json:"files_changed,omitempty"`
	TargetTeam  string   `json:"target_team,omitempty"`
	Impact      string   `json:"impact,omitempty"`
	ExactAction string   `json:"exact_action,omitempty"`
}

var jsonFenceRe = regexp.MustCompile("(?s)```json\\s*(\\{.*\\})\\s*```")

// Run implements Stage 2: Agent-First, Human-Fallback Remediation.
// 1. Creates isolated git worktree on o11y/fix-<gap_id>.
// 2. Runs local `pi` with /skill:o11y-fix-gap.
// 3. If outcome == needs_human: aborts without pushing, cleans worktree, records Recommendation.
// 4. If outcome == fixed: runs deterministic proof re-scan, opens Draft PR, sets agent_in_progress + pr_url.
func Run(ctx context.Context, opts Options) (*Result, error) {
	if opts.Store == nil {
		return nil, errors.New("store is required")
	}
	gap, err := opts.Store.GetGap(ctx, opts.GapID)
	if err != nil {
		return nil, err
	}
	repoPath := opts.RepoPath
	if repoPath == "" {
		repoPath, _ = opts.Store.GetMeta(ctx, "repo_path")
	}
	if repoPath == "" {
		repoPath = "."
	}
	if !opts.ForceRepo && (opts.RepoPath == "" || strings.HasPrefix(gap.EvidenceFile, "iac/")) {
		repoPath = resolveTargetRepo(ctx, opts.Store, repoPath, *gap)
	}
	repoAbs, err := filepath.Abs(repoPath)
	if err != nil {
		return nil, err
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	branch := "o11y/fix-" + probes.Slug(gap.ID)
	wtDir, err := os.MkdirTemp("", "o11y-fix-*")
	if err != nil {
		return nil, err
	}
	_ = os.RemoveAll(wtDir)

	emit := func(line string) {
		if opts.OnLog != nil && strings.TrimSpace(line) != "" {
			opts.OnLog(line)
		}
	}
	emit("[step:worktree] Creating isolated git worktree on branch " + branch + " in " + repoAbs + "...")
	if out, err := runGit(tctx, repoAbs, "worktree", "add", "-B", branch, wtDir, "HEAD"); err != nil {
		return nil, fmt.Errorf("git worktree add: %w (%s)", err, strings.TrimSpace(out))
	}
	var cleanupBranch bool
	defer func() {
		cleanCtx, cancelClean := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancelClean()
		_, _ = runGit(cleanCtx, repoAbs, "worktree", "remove", "--force", wtDir)
		_ = os.RemoveAll(wtDir)
		if cleanupBranch {
			_, _ = runGit(cleanCtx, repoAbs, "branch", "-D", branch)
		}
	}()

	emit("[step:agent] Running pi (/skill:o11y-fix-gap) on " + gap.TargetID + "...")
	var rawOut string
	if opts.PiRunner != nil {
		rawOut, err = opts.PiRunner(tctx, wtDir, *gap)
	} else {
		rawOut, err = defaultPiRunner(tctx, opts.PiBinary, opts.Model, wtDir, *gap, emit)
	}
	if err != nil {
		return nil, fmt.Errorf("pi remediation failed: %w", err)
	}

	outcome := parseOutcome(rawOut)

	// Path B: Automatic Human Fallback (needs_human) — abort without pushing.
	if outcome.Outcome == "needs_human" {
		cleanupBranch = true
		rec := model.Recommendation{
			TargetTeam:  nonEmpty(outcome.TargetTeam, defaultTeamForLayer(gap.Layer)),
			Impact:      nonEmpty(outcome.Impact, fmt.Sprintf("Gap %s affects %s (%s)", gap.ID, gap.TargetID, gap.Title)),
			ExactAction: nonEmpty(outcome.ExactAction, "Apply infrastructure/network observability configuration outside this repository."),
		}
		if _, err := opts.Store.SetNeedsHuman(ctx, gap.ID, rec); err != nil {
			return nil, err
		}
		return &Result{
			GapID:          gap.ID,
			Status:         model.StatusNeedsHuman,
			RepoPath:       repoAbs,
			Summary:        outcome.Summary,
			Recommendation: &rec,
			Output:         rawOut,
		}, nil
	}

	// Capture diff stat before proof check so both pass and fail paths report what the agent changed.
	diffStat, _ := runGit(tctx, wtDir, "diff", "--stat")
	if strings.TrimSpace(diffStat) == "" {
		diffStat, _ = runGit(tctx, wtDir, "status", "--short")
	}
	diffStat = strings.TrimSpace(diffStat)
	diffPatch, _ := runGit(tctx, wtDir, "diff")
	if len(diffPatch) > 32000 {
		diffPatch = diffPatch[:32000] + "\n... (diff truncated)"
	}

	// Path A: Deterministic proof check — re-scan worktree to verify gap disappeared.
	emit("[step:proof] Running deterministic proof re-scan on worktree...")
	rawDisc, err := probes.Run(tctx, probes.Options{RepoPath: wtDir})
	if err != nil {
		return nil, fmt.Errorf("proof re-scan failed: %w", err)
	}
	bp := graph.Build(rawDisc)
	stillPresent := false
	for _, g := range bp.Gaps {
		if g.ID == gap.ID && g.Status == model.StatusOpen {
			stillPresent = true
			break
		}
	}
	if stillPresent {
		// Agent tried to fix in-repo but proof gate still sees the gap -> discard empty branch and fall back to needs_human.
		cleanupBranch = true
		impact := fmt.Sprintf("Automated fix attempt did not satisfy proof check for %s (%s)", gap.ID, gap.Title)
		if outcome.Summary != "" {
			impact += ". Agent reported: " + outcome.Summary
		}
		action := fmt.Sprintf("Inspect %s and manually implement: %s", nonEmpty(gap.EvidenceFile, gap.TargetID), gap.Title)
		if diffStat != "" {
			action += "\n\nUncommitted files touched by agent (discarded):\n" + diffStat
		}
		rec := model.Recommendation{
			TargetTeam:  defaultTeamForLayer(gap.Layer),
			Impact:      impact,
			ExactAction: action,
		}
		_, _ = opts.Store.SetNeedsHuman(ctx, gap.ID, rec)
		return &Result{
			GapID:          gap.ID,
			Status:         model.StatusNeedsHuman,
			RepoPath:       repoAbs,
			Branch:         branch,
			Summary:        outcome.Summary,
			DiffStat:       diffStat,
			DiffPatch:      strings.TrimSpace(diffPatch),
			ProofPassed:    false,
			Recommendation: &rec,
			Output:         rawOut,
		}, nil
	}

	// Proof check passed -> commit on branch / open Draft PR, and set agent_in_progress.
	emit("[step:commit] Proof check passed! Committing fix to " + branch + "...")
	creator := opts.PRCreator
	if creator == nil {
		creator = defaultPRCreator
	}
	prURL, err := creator(tctx, wtDir, branch, *gap)
	if err != nil {
		cleanupBranch = true
		return nil, fmt.Errorf("open draft PR: %w", err)
	}
	if _, err := opts.Store.SetAgentInProgress(ctx, gap.ID, prURL); err != nil {
		return nil, err
	}
	return &Result{
		GapID:       gap.ID,
		Status:      model.StatusAgentInProgress,
		RepoPath:    repoAbs,
		Branch:      branch,
		PRURL:       prURL,
		Summary:     outcome.Summary,
		DiffStat:    diffStat,
		DiffPatch:   strings.TrimSpace(diffPatch),
		ProofPassed: true,
		Output:      rawOut,
	}, nil
}

// resolveTargetRepo picks the git repository whose worktree should carry the fix
// for gap. Infra/network gaps whose evidence lives in an attached gitops/infra
// repository (e.g. iac/<repo>/...) are remediated there instead of the primary
// app repo. Falls back to defaultRepo when no attached source resolves to a git
// repository root.
func resolveTargetRepo(ctx context.Context, st *store.Store, defaultRepo string, gap model.Gap) string {
	if st == nil {
		return defaultRepo
	}
	if gap.Layer != "infra" && gap.Layer != "network" && !strings.HasPrefix(gap.EvidenceFile, "iac/") {
		return defaultRepo
	}
	active, err := st.ActiveProject(ctx)
	if err != nil || active == nil {
		return defaultRepo
	}
	var candidates []model.ProjectSource
	for _, src := range active.Sources {
		if src.Role == "gitops" || src.Role == "infra" {
			candidates = append(candidates, src)
		}
	}
	if len(candidates) == 0 {
		return defaultRepo
	}
	// Prefer a source whose directory base name matches the second path segment
	// of the evidence file (iac/<base>/...).
	want := ""
	if parts := strings.Split(gap.EvidenceFile, "/"); len(parts) >= 2 {
		want = parts[1]
	}
	ordered := candidates
	if want != "" {
		var preferred, rest []model.ProjectSource
		for _, src := range candidates {
			if filepath.Base(src.Path) == want {
				preferred = append(preferred, src)
			} else {
				rest = append(rest, src)
			}
		}
		ordered = append(preferred, rest...)
	}
	for _, src := range ordered {
		if root, ok := gitRepoRoot(ctx, src.Path); ok {
			return root
		}
	}
	return defaultRepo
}

// gitRepoRoot resolves path (a directory, or a file inside the repo) to the git
// repository root containing it.
func gitRepoRoot(ctx context.Context, path string) (string, bool) {
	dir := path
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		dir = filepath.Dir(path)
	}
	out, err := runGit(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", false
	}
	root := strings.TrimSpace(out)
	if root == "" {
		return "", false
	}
	return root, true
}

func defaultPiRunner(ctx context.Context, piBinary, modelSpec, wtDir string, gap model.Gap, onLog func(string)) (string, error) {
	if piBinary == "" {
		piBinary = integrations.DetectPreferredAgent()
		if piBinary == "" {
			return "", errors.New("no supported local coding agent found on PATH (tried: pi, claude, codex, opencode). Install pi (`npm i -g @mariozechner/pi-coding-agent`) or use Copy Fix Prompt")
		}
	}
	gapJSON, _ := json.Marshal(gap)
	hasLocalSkill := false
	if _, err := os.Stat(filepath.Join(wtDir, ".agents", "skills", "o11y-fix-gap", "SKILL.md")); err == nil {
		hasLocalSkill = true
	}

	var prompt string
	if piBinary == "pi" && hasLocalSkill {
		prompt = fmt.Sprintf("/skill:o11y-fix-gap Fix gap %s (%s) on %s (evidence: %s). Return the fenced JSON outcome.",
			gap.ID, gap.Title, gap.TargetID, gap.EvidenceFile)
	} else {
		// Use embedded optimal default skill prompt so single-binary release users
		// get the full OTel/sampling/PII guidance in any repo and with any BYOA CLI.
		prompt = fmt.Sprintf("%s\n\nTarget gap:\n%s\n\nFix gap %s (%s) on %s (evidence: %s) and return the fenced JSON outcome.",
			integrations.DefaultFixGapGuidance, string(gapJSON), gap.ID, gap.Title, gap.TargetID, gap.EvidenceFile)
	}

	var args []string
	switch filepath.Base(piBinary) {
	case "claude":
		args = []string{"-p", prompt}
	case "codex":
		args = []string{"exec", prompt}
	case "opencode":
		args = []string{"run", prompt}
	default:
		args = []string{"--no-session"}
		if modelSpec = strings.TrimSpace(modelSpec); modelSpec != "" {
			if i := strings.IndexByte(modelSpec, '/'); i > 0 {
				args = append(args, "--provider", modelSpec[:i], "--model", modelSpec[i+1:])
			} else {
				args = append(args, "--model", modelSpec)
			}
		}
		args = append(args, "-p", prompt)
	}
	cmd := exec.CommandContext(ctx, piBinary, args...)
	cmd.Dir = wtDir
	cmd.Env = append(os.Environ(),
		"O11Y_GAP_ID="+gap.ID,
		"O11Y_GAP_CONTEXT="+string(gapJSON),
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	var buf strings.Builder
	var mu sync.Mutex
	var wg sync.WaitGroup
	readPipe := func(r io.Reader) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			mu.Lock()
			buf.WriteString(line)
			buf.WriteByte('\n')
			mu.Unlock()
			if onLog != nil {
				onLog(line)
			}
		}
	}
	wg.Add(2)
	go readPipe(stdout)
	go readPipe(stderr)
	wg.Wait()
	err = cmd.Wait()
	return buf.String(), err
}

func defaultPRCreator(ctx context.Context, wtDir, branch string, gap model.Gap) (string, error) {
	statusOut, err := runGit(ctx, wtDir, "status", "--porcelain")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(statusOut) == "" {
		return "", fmt.Errorf("agent made no file changes in worktree for %s", gap.ID)
	}
	if _, err := runGit(ctx, wtDir, "add", "-A"); err != nil {
		return "", err
	}
	if out, err := runGit(ctx, wtDir, "commit", "-m", fmt.Sprintf("o11y: fix %s", gap.ID)); err != nil {
		return "", fmt.Errorf("git commit: %w (%s)", err, strings.TrimSpace(out))
	}
	remoteURL, _ := runGit(ctx, wtDir, "remote", "get-url", "origin")
	remoteURL = strings.TrimSpace(remoteURL)
	if !strings.Contains(remoteURL, "github.com") {
		// Non-GitHub remote (e.g. Forgejo/Gitea): attempt non-interactive push and open PR or return compare URL.
		if remoteURL == "" {
			return "branch:" + branch, nil
		}
		pushOut, err := runGit(ctx, wtDir, "push", "-u", "origin", branch)
		if err != nil {
			// Offline, no push permission, or pre-push hook failed: preserve the verified local branch.
			return "branch:" + branch, nil
		}
		compareURL := extractCompareURL(pushOut)
		if prURL := createForgejoPR(ctx, remoteURL, compareURL, branch, gap); prURL != "" {
			return prURL, nil
		}
		if compareURL != "" {
			return compareURL, nil
		}
		return "branch:" + branch, nil
	}
	if out, err := runGit(ctx, wtDir, "push", "-u", "origin", branch); err != nil {
		// Read-only upstream clone or no push permission: preserve the verified local branch instead of failing.
		if strings.Contains(out, "Permission") || strings.Contains(out, "403") || strings.Contains(out, "denied") {
			return "branch:" + branch, nil
		}
		return "", fmt.Errorf("git push: %w (%s)", err, strings.TrimSpace(out))
	}
	cmd := exec.CommandContext(ctx, "gh", "pr", "create", "--draft",
		"--title", fmt.Sprintf("o11y: %s (%s)", gap.Title, gap.TargetID),
		"--body", BuildPRBody(gap, branch),
		"--head", branch,
	)
	cmd.Dir = wtDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("gh pr create: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

var compareURLRe = regexp.MustCompile(`https?://[^\s]+/compare/[^\s]+`)

func extractCompareURL(pushOut string) string {
	return strings.TrimSpace(compareURLRe.FindString(pushOut))
}

func createForgejoPR(ctx context.Context, remoteURL, compareURL, branch string, gap model.Gap) string {
	token := strings.TrimSpace(os.Getenv("FORGEJO_TOKEN"))
	if token == "" {
		token = strings.TrimSpace(os.Getenv("GITEA_TOKEN"))
	}
	if token == "" {
		return ""
	}
	// Derive API base + owner/repo from remoteURL or compareURL (e.g. http://127.0.0.1:18085/owner/repo.git).
	src := remoteURL
	if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
		src = compareURL
	}
	if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
		return ""
	}
	parts := strings.SplitN(src, "://", 2)
	scheme := parts[0]
	rest := strings.TrimSuffix(parts[1], ".git")
	segs := strings.Split(rest, "/")
	if len(segs) < 3 {
		return ""
	}
	apiURL := fmt.Sprintf("%s://%s/api/v1/repos/%s/%s/pulls", scheme, segs[0], segs[1], segs[2])
	payload, _ := json.Marshal(map[string]any{
		"title": fmt.Sprintf("WIP: o11y: %s (%s)", gap.Title, gap.TargetID),
		"body":  BuildPRBody(gap, branch),
		"head":  branch,
		"base":  "main",
	})
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(tctx, http.MethodPost, apiURL, bytes.NewReader(payload))
	if err != nil {
		return ""
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "token "+token)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	var out struct {
		HTMLURL string `json:"html_url"`
	}
	if json.NewDecoder(resp.Body).Decode(&out) == nil && out.HTMLURL != "" {
		return out.HTMLURL
	}
	return ""
}

// PushAndOpenPR pushes an existing local o11y fix branch (gap.PRURL == "branch:<name>")
// to origin and creates a Draft/WIP PR (or returns a compare URL). It searches repoDirs
// to find the git repository containing the branch.
func PushAndOpenPR(ctx context.Context, repoDirs []string, gap model.Gap) (string, string, error) {
	return PushAndOpenPRStream(ctx, repoDirs, gap, nil)
}

// PushAndOpenPRStream pushes an existing local o11y fix branch while streaming git push
// and PR creation output lines to onLog.
func PushAndOpenPRStream(ctx context.Context, repoDirs []string, gap model.Gap, onLog func(string)) (string, string, error) {
	emit := func(line string) {
		if onLog != nil && strings.TrimSpace(line) != "" {
			onLog(line)
		}
	}
	if !strings.HasPrefix(gap.PRURL, "branch:") {
		return "", "", fmt.Errorf("gap %s does not have a local branch fix (pr_url=%q)", gap.ID, gap.PRURL)
	}
	branch := strings.TrimSpace(strings.TrimPrefix(gap.PRURL, "branch:"))
	if branch == "" {
		return "", "", fmt.Errorf("empty branch name for gap %s", gap.ID)
	}

	repoDir, err := findBranchRepo(ctx, repoDirs, branch)
	if err != nil {
		return "", "", err
	}

	remoteURL, err := runGit(ctx, repoDir, "remote", "get-url", "origin")
	if err != nil || strings.TrimSpace(remoteURL) == "" {
		return "", "", fmt.Errorf("no origin remote configured in %s", repoDir)
	}
	remoteURL = strings.TrimSpace(remoteURL)

	// Allow up to 5 minutes so repo pre-push CI hooks (tests, schema checks) can complete.
	pctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	emit(fmt.Sprintf("Pushing %s to origin (%s)...", branch, repoDir))
	pushOut, err := runGitStream(pctx, repoDir, onLog, "push", "-u", "origin", branch)
	if err != nil {
		return "", strings.TrimSpace(pushOut), fmt.Errorf("git push failed: %w", err)
	}

	if !strings.Contains(remoteURL, "github.com") {
		compareURL := extractCompareURL(pushOut)
		emit("Creating Draft/WIP PR on Forgejo/Gitea...")
		if prURL := createForgejoPR(pctx, remoteURL, compareURL, branch, gap); prURL != "" {
			emit("PR created: " + prURL)
			return prURL, strings.TrimSpace(pushOut), nil
		}
		if compareURL != "" {
			emit("Compare URL: " + compareURL)
			return compareURL, strings.TrimSpace(pushOut), nil
		}
		if strings.HasPrefix(remoteURL, "http://") || strings.HasPrefix(remoteURL, "https://") {
			base := strings.TrimSuffix(remoteURL, ".git")
			u := fmt.Sprintf("%s/compare/main...%s", base, branch)
			emit("Compare URL: " + u)
			return u, strings.TrimSpace(pushOut), nil
		}
		return "", strings.TrimSpace(pushOut), fmt.Errorf("branch %s pushed, but could not determine PR or compare URL", branch)
	}

	emit("Creating Draft PR via gh CLI...")
	cmd := exec.CommandContext(pctx, "gh", "pr", "create", "--draft",
		"--title", fmt.Sprintf("o11y: %s (%s)", gap.Title, gap.TargetID),
		"--body", BuildPRBody(gap, branch),
		"--head", branch,
	)
	cmd.Dir = repoDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		viewCmd := exec.CommandContext(pctx, "gh", "pr", "view", branch, "--json", "url", "-q", ".url")
		viewCmd.Dir = repoDir
		if viewOut, verr := viewCmd.Output(); verr == nil && strings.TrimSpace(string(viewOut)) != "" {
			u := strings.TrimSpace(string(viewOut))
			emit("Existing PR: " + u)
			return u, strings.TrimSpace(pushOut), nil
		}
		return "", strings.TrimSpace(string(out)), fmt.Errorf("gh pr create failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	u := strings.TrimSpace(string(out))
	emit("PR created: " + u)
	return u, strings.TrimSpace(pushOut), nil
}

// DiscardBranch deletes a local o11y/fix-* branch for a gap. Refuses to delete non-o11y branches.
func DiscardBranch(ctx context.Context, repoDirs []string, gap model.Gap) (string, error) {
	var branch string
	if strings.HasPrefix(gap.PRURL, "branch:") {
		branch = strings.TrimSpace(strings.TrimPrefix(gap.PRURL, "branch:"))
	} else {
		branch = "o11y/fix-" + probes.Slug(gap.ID)
	}
	if !strings.HasPrefix(branch, "o11y/fix-") {
		return "", fmt.Errorf("refusing to delete non-o11y branch %q", branch)
	}
	repoDir, err := findBranchRepo(ctx, repoDirs, branch)
	if err != nil {
		// Branch already gone locally — still allow resetting the gap state cleanly.
		return branch, nil
	}
	if out, err := runGit(ctx, repoDir, "branch", "-D", branch); err != nil {
		return "", fmt.Errorf("git branch -D %s: %w (%s)", branch, err, strings.TrimSpace(out))
	}
	return branch, nil
}

func findBranchRepo(ctx context.Context, repoDirs []string, branch string) (string, error) {
	seen := map[string]bool{}
	for _, dir := range repoDirs {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		checkDir := dir
		if info, err := os.Stat(checkDir); err == nil && !info.IsDir() {
			checkDir = filepath.Dir(checkDir)
		}
		top, err := runGit(ctx, checkDir, "rev-parse", "--show-toplevel")
		if err != nil {
			continue
		}
		top = strings.TrimSpace(top)
		if seen[top] {
			continue
		}
		seen[top] = true
		if _, err := runGit(ctx, top, "rev-parse", "--verify", "refs/heads/"+branch); err == nil {
			return top, nil
		}
	}
	return "", fmt.Errorf("local branch %q not found in attached repositories", branch)
}

func runGitStream(ctx context.Context, dir string, onLog func(string), args ...string) (string, error) {
	if onLog == nil {
		return runGit(ctx, dir, args...)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	var mu sync.Mutex
	var wg sync.WaitGroup
	readPipe := func(r io.Reader) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 512*1024)
		for sc.Scan() {
			line := sc.Text()
			mu.Lock()
			buf.WriteString(line)
			buf.WriteByte('\n')
			mu.Unlock()
			onLog(line)
		}
	}
	wg.Add(2)
	go readPipe(stdout)
	go readPipe(stderr)
	wg.Wait()
	err = cmd.Wait()
	return buf.String(), err
}

// GapDiff holds the git diff for a gap's fix branch so the UI can render a GitHub-style diff view.
type GapDiff struct {
	Branch        string `json:"branch"`
	RepoPath      string `json:"repo_path"`
	CommitSHA     string `json:"commit_sha,omitempty"`
	CommitSubject string `json:"commit_subject,omitempty"`
	DiffStat      string `json:"diff_stat,omitempty"`
	DiffPatch     string `json:"diff_patch"`
}

// GetGapDiff locates the local or remote fix branch for gap across repoDirs and returns its unified diff.
func GetGapDiff(ctx context.Context, repoDirs []string, gap model.Gap) (*GapDiff, error) {
	var branch string
	if strings.HasPrefix(gap.PRURL, "branch:") {
		branch = strings.TrimSpace(strings.TrimPrefix(gap.PRURL, "branch:"))
	} else {
		branch = "o11y/fix-" + probes.Slug(gap.ID)
	}
	if branch == "" {
		return nil, fmt.Errorf("no branch associated with gap %s", gap.ID)
	}

	var repoDir, ref string
	seen := map[string]bool{}
	for _, dir := range repoDirs {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		checkDir := dir
		if info, err := os.Stat(checkDir); err == nil && !info.IsDir() {
			checkDir = filepath.Dir(checkDir)
		}
		top, err := runGit(ctx, checkDir, "rev-parse", "--show-toplevel")
		if err != nil {
			continue
		}
		top = strings.TrimSpace(top)
		if seen[top] {
			continue
		}
		seen[top] = true
		if _, err := runGit(ctx, top, "rev-parse", "--verify", "refs/heads/"+branch); err == nil {
			repoDir = top
			ref = "refs/heads/" + branch
			break
		}
		if _, err := runGit(ctx, top, "rev-parse", "--verify", "refs/remotes/origin/"+branch); err == nil {
			repoDir = top
			ref = "refs/remotes/origin/" + branch
			break
		}
	}
	if repoDir == "" {
		return nil, fmt.Errorf("branch %q not found in attached repositories", branch)
	}

	// Worktrees are created from HEAD, so prefer HEAD...ref first to isolate the agent's fix commits.
	diffRange := "HEAD..." + ref
	diffPatch, _ := runGit(ctx, repoDir, "diff", "--no-color", diffRange)
	diffStat, _ := runGit(ctx, repoDir, "diff", "--stat", diffRange)
	if strings.TrimSpace(diffPatch) == "" {
		// Fallback if branch is already merged into HEAD: show the tip commit itself.
		diffPatch, _ = runGit(ctx, repoDir, "show", "--no-color", "--format=", ref)
		diffStat, _ = runGit(ctx, repoDir, "show", "--stat", "--format=", ref)
	}
	if len(diffPatch) > 48000 {
		diffPatch = diffPatch[:48000] + "\n... (diff truncated)\n"
	}

	sha, _ := runGit(ctx, repoDir, "rev-parse", "--short", ref)
	subj, _ := runGit(ctx, repoDir, "log", "-1", "--format=%s", ref)

	return &GapDiff{
		Branch:        branch,
		RepoPath:      repoDir,
		CommitSHA:     strings.TrimSpace(sha),
		CommitSubject: strings.TrimSpace(subj),
		DiffStat:      strings.TrimSpace(diffStat),
		DiffPatch:     strings.TrimSpace(diffPatch),
	}, nil
}

func parseOutcome(raw string) piFixOutcome {
	var out piFixOutcome
	if m := jsonFenceRe.FindStringSubmatch(raw); len(m) == 2 {
		if json.Unmarshal([]byte(m[1]), &out) == nil && out.Outcome != "" {
			return out
		}
	}
	start := strings.LastIndex(raw, "{")
	end := strings.LastIndex(raw, "}")
	if start >= 0 && end > start {
		_ = json.Unmarshal([]byte(raw[start:end+1]), &out)
	}
	if out.Outcome == "" {
		out.Outcome = "fixed"
	}
	return out
}

func defaultTeamForLayer(layer string) string {
	switch layer {
	case "network":
		return "Network"
	case "infra":
		return "Platform"
	default:
		return "App Owner"
	}
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fallback
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// BuildPRBody generates a structured PR description with rule-specific smoke checks,
// PII/redaction reminders, and rollback instructions.
func BuildPRBody(gap model.Gap, branch string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Automated observability fix generated by `o11y-blueprint`.\n\n")
	fmt.Fprintf(&b, "- **Gap:** `%s`\n", gap.ID)
	fmt.Fprintf(&b, "- **Layer / Rule:** `%s` / `%s`\n", gap.Layer, gap.RuleID)
	fmt.Fprintf(&b, "- **Target:** `%s`\n", gap.TargetID)
	fmt.Fprintf(&b, "- **Branch:** `%s`\n\n", branch)

	b.WriteString("### Smoke Check & Acceptance Criteria\n")
	switch gap.RuleID {
	case "otel_wiring", "trace_enabled", "trace_propagation":
		b.WriteString("- [ ] Confirm an explicit sampling ratio is configured (e.g. `0.1` prod, or `1.0` temporarily in staging for deterministic smoke testing) so root spans are not silently dropped.\n")
		b.WriteString("- [ ] After deploy, trigger a synthetic request **without** an incoming `traceparent` header and confirm spans for this service arrive in VictoriaTraces / Jaeger.\n")
		b.WriteString("- [ ] Inspect emitted span attributes to confirm no credentials, session tokens, cookies, or PII are exported (redact before raising sampling if any appear).\n")
	case "infra_metrics", "red_metrics":
		b.WriteString("- [ ] After deploy, confirm the scrape target is `UP` in Prometheus / VictoriaMetrics and RED/infra series are populated.\n")
		b.WriteString("- [ ] Confirm any `NetworkPolicy` / `CiliumNetworkPolicy` allows only the monitoring namespace/scraper to reach the metrics port.\n")
	case "log_correlation":
		b.WriteString("- [ ] After deploy, trigger a request and confirm structured logs in VictoriaLogs include `trace_id` / `span_id` without logging secrets or tokens.\n")
	default:
		b.WriteString("- [ ] After deploy, confirm the change is active in the cluster / runtime.\n")
	}
	fmt.Fprintf(&b, "- [ ] Run `o11y-blueprint verify %s` (or click **Verify Live** in the UI) to attach a runtime verification receipt and mark this gap `resolved`.\n\n", gap.ID)

	b.WriteString("### Rollback\n")
	b.WriteString("- Revert this PR (or `git revert` the merge commit) and let GitOps/ArgoCD reconcile the previous manifest.\n")
	return b.String()
}
