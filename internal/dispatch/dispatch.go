package dispatch

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bismigel/o11y-blueprint/internal/model"
	"github.com/bismigel/o11y-blueprint/internal/policy"
	"github.com/bismigel/o11y-blueprint/internal/probes"
	"github.com/bismigel/o11y-blueprint/internal/scorer"
	"github.com/bismigel/o11y-blueprint/internal/store"
)

type Options struct {
	RepoPath     string
	GapKey       string
	AgentCommand string
	Policy       *policy.Policy
	Store        store.GraphStore
	Emit         func(model.ProbeEvent)
	// PRCreator overrides `git push` + `gh pr create --draft` in tests.
	PRCreator func(ctx context.Context, worktreeDir, branch, gapKey, title string) (string, error)
}

type Result struct {
	GapKey      string `json:"gap_key"`
	Branch      string `json:"branch"`
	ProofPassed bool   `json:"proof_passed"`
	PRURL       string `json:"pr_url,omitempty"`
	Output      string `json:"output,omitempty"`
}

// Run executes Stage 2: creates an isolated git worktree on o11y/fix-<gap>,
// runs the BYOA agent command with timeout streaming stdout/stderr over SSE,
// re-scans the worktree as a deterministic proof gate, opens a Draft PR,
// records PR URL on work_items.external_ref, and cleans up the worktree.
func Run(ctx context.Context, opts Options) (*Result, error) {
	if err := opts.Policy.CheckDispatch(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.GapKey) == "" {
		return nil, errors.New("gap_key is required")
	}
	if strings.TrimSpace(opts.AgentCommand) == "" {
		return nil, errors.New("agent_command is not configured in .o11y-blueprint.config.json")
	}
	repoAbs, err := filepath.Abs(opts.RepoPath)
	if err != nil {
		return nil, err
	}

	emit := func(typ, msg string) {
		if opts.Emit != nil {
			opts.Emit(model.ProbeEvent{
				Type:      typ,
				Worker:    "dispatch",
				GapKey:    opts.GapKey,
				Message:   msg,
				Timestamp: time.Now().UTC().Format(time.RFC3339),
			})
		}
	}

	var wi *model.WorkItem
	if opts.Store != nil {
		wi, _ = opts.Store.GetWorkItem(ctx, opts.GapKey)
		inProg := model.StatusInProgress
		_, _ = opts.Store.UpdateWorkItem(ctx, opts.GapKey, store.WorkItemPatch{Status: &inProg})
	}

	branch := "o11y/fix-" + probes.Slug(opts.GapKey)
	wtDir, err := os.MkdirTemp("", "o11y-wt-*")
	if err != nil {
		return nil, fmt.Errorf("create temp worktree dir: %w", err)
	}
	_ = os.RemoveAll(wtDir)

	emit("dispatch_log", fmt.Sprintf("Creating git worktree on branch %s", branch))
	if out, err := runGit(ctx, repoAbs, "worktree", "add", "-B", branch, wtDir, "HEAD"); err != nil {
		return nil, fmt.Errorf("git worktree add failed: %w (%s)", err, strings.TrimSpace(out))
	}
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_, _ = runGit(cleanCtx, repoAbs, "worktree", "remove", "--force", wtDir)
		_ = os.RemoveAll(wtDir)
	}()

	tctx, cancel := context.WithTimeout(ctx, opts.Policy.WorkerTimeout)
	defer cancel()

	cmd := exec.CommandContext(tctx, "sh", "-c", opts.AgentCommand)
	cmd.Dir = wtDir
	prompt := fmt.Sprintf("Fix observability gap %s", opts.GapKey)
	targetID, evFile, title := "", "", opts.GapKey
	if wi != nil {
		if wi.AgentPrompt != "" {
			prompt = wi.AgentPrompt
		}
		targetID = wi.TargetID
		evFile = wi.EvidenceFile
		title = wi.Title
	}
	cmd.Env = append(os.Environ(),
		"O11Y_GAP_KEY="+opts.GapKey,
		"O11Y_TARGET_ID="+targetID,
		"O11Y_EVIDENCE_FILE="+evFile,
		"O11Y_PROMPT="+prompt,
	)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start agent command: %w", err)
	}

	var buf strings.Builder
	var mu sync.Mutex
	var wg sync.WaitGroup
	stream := func(r io.Reader) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			line := sc.Text()
			mu.Lock()
			buf.WriteString(line + "\n")
			mu.Unlock()
			emit("dispatch_log", line)
		}
	}
	wg.Add(2)
	go stream(stdout)
	go stream(stderr)
	wg.Wait()

	if err := cmd.Wait(); err != nil {
		emit("dispatch_done", fmt.Sprintf("Agent exited with error: %v", err))
		return nil, fmt.Errorf("agent command failed: %w", err)
	}

	// Deterministic proof gate: re-scan worktree and check whether gap disappeared.
	emit("dispatch_log", "Running deterministic proof gate scan on worktree")
	cfg, _ := probes.LoadConfig(wtDir)
	bp, _, err := probes.Run(tctx, probes.Options{AppPath: wtDir, Policy: opts.Policy, Config: cfg})
	if err != nil {
		return nil, fmt.Errorf("proof gate scan failed: %w", err)
	}
	scorer.ScoreAndPlan(bp, nil)

	proofPassed := true
	for _, g := range bp.Gaps {
		if g.ID == opts.GapKey && !g.Dismissed && !g.Configured {
			proofPassed = false
			break
		}
	}

	res := &Result{
		GapKey:      opts.GapKey,
		Branch:      branch,
		ProofPassed: proofPassed,
		Output:      buf.String(),
	}

	if !proofPassed {
		emit("dispatch_done", fmt.Sprintf("Proof gate failed: gap %s still present after agent run", opts.GapKey))
		return res, nil
	}

	// Commit worktree changes and create Draft PR.
	creator := opts.PRCreator
	if creator == nil {
		creator = defaultPRCreator
	}
	prURL, err := creator(tctx, wtDir, branch, opts.GapKey, title)
	if err != nil {
		emit("dispatch_done", fmt.Sprintf("Draft PR creation failed: %v", err))
		return res, err
	}
	res.PRURL = prURL

	if opts.Store != nil {
		impl := model.StatusImplemented
		_, _ = opts.Store.UpdateWorkItem(ctx, opts.GapKey, store.WorkItemPatch{
			Status:      &impl,
			ExternalRef: &prURL,
		})
	}
	emit("dispatch_done", fmt.Sprintf("Proof gate passed; Draft PR opened: %s", prURL))
	return res, nil
}

func defaultPRCreator(ctx context.Context, wtDir, branch, gapKey, title string) (string, error) {
	if _, err := runGit(ctx, wtDir, "add", "-A"); err != nil {
		return "", err
	}
	if _, err := runGit(ctx, wtDir, "commit", "-m", fmt.Sprintf("o11y: fix %s", gapKey)); err != nil {
		return "", err
	}
	if out, err := runGit(ctx, wtDir, "push", "-u", "origin", branch); err != nil {
		return "", fmt.Errorf("git push failed: %w (%s)", err, strings.TrimSpace(out))
	}
	cmd := exec.CommandContext(ctx, "gh", "pr", "create", "--draft",
		"--title", fmt.Sprintf("o11y: %s", title),
		"--body", fmt.Sprintf("Automated fix for `%s` verified by o11y-blueprint proof gate.", gapKey),
		"--head", branch,
	)
	cmd.Dir = wtDir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("gh pr create failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}
