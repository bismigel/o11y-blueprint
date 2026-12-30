package chat

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	"github.com/bismigel/o11y-blueprint/internal/remediate"
	"github.com/bismigel/o11y-blueprint/internal/scorer"
	"github.com/bismigel/o11y-blueprint/internal/store"
	"github.com/bismigel/o11y-blueprint/internal/verify"
)

type Options struct {
	Store     *store.Store
	ProjectID string
	Message   string
	Model     string // optional "provider/model" override for pi
	PiBinary  string
	Timeout   time.Duration
	OnLog     func(line string)
	PiRunner  func(ctx context.Context, dir, prompt string) (string, error)
	PRCreator func(ctx context.Context, wtDir, branch string, gap model.Gap) (string, error)
}

type Result struct {
	Reply          string              `json:"reply"`
	AppliedActions []model.ChatAction  `json:"applied_actions,omitempty"`
	Project        *model.Project      `json:"project"`
	Blueprint      *model.Blueprint    `json:"blueprint"`
	Messages       []model.ChatMessage `json:"messages"`
}

type piChatResponse struct {
	Reply   string             `json:"reply"`
	Actions []model.ChatAction `json:"actions"`
}

var jsonFenceRe = regexp.MustCompile("(?s)```json\\s*(\\{.*\\})\\s*```")

// ProbeProject runs decomposed discovery across all sources attached to a Project.
func ProbeProject(ctx context.Context, st *store.Store, projectID string, deepPi bool) (*model.Blueprint, error) {
	proj, err := st.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	var appPaths, iacPaths, promTargets []string
	var k8sDump string
	for _, src := range proj.Sources {
		switch src.Role {
		case "app":
			appPaths = append(appPaths, src.Path)
		case "gitops", "infra":
			iacPaths = append(iacPaths, src.Path)
		case "k8s_dump":
			k8sDump = src.Path
		case "prom_targets":
			promTargets = append(promTargets, src.Path)
		}
	}
	if len(appPaths) == 0 {
		return nil, fmt.Errorf("project %q has no app repo source configured yet", proj.Name)
	}
	raw, err := probes.Run(ctx, probes.Options{
		ProjectName:  proj.Name,
		AppPaths:     appPaths,
		IaCPaths:     iacPaths,
		K8sDump:      k8sDump,
		ContextNotes: proj.ContextNotes,
		DeepPi:       deepPi,
	})
	if err != nil {
		return nil, err
	}
	bp := graph.Build(raw)
	if err := st.SaveDiscovery(ctx, bp); err != nil {
		return nil, err
	}
	_ = st.SetMeta(ctx, "active_project", proj.ID)
	if k8sDump != "" {
		_ = st.SetMeta(ctx, "k8s_dump", k8sDump)
	}
	if len(promTargets) > 0 {
		b, _ := json.Marshal(promTargets)
		_ = st.SetMeta(ctx, "prom_targets", string(b))
	}
	loaded, err := st.LoadBlueprint(ctx)
	if err != nil {
		return nil, err
	}
	loaded.Score = scorer.Calculate(loaded)
	_ = st.SaveSnapshot(ctx, loaded.Score)
	return loaded, nil
}

// Send records the user's message, invokes local `pi` with `/skill:o11y-chat` and full
// project context, applies any structured diagram/project actions, and returns the updated state.
func Send(ctx context.Context, opts Options) (*Result, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("store is required")
	}
	proj, err := opts.Store.GetProject(ctx, opts.ProjectID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.Message) == "" {
		return nil, fmt.Errorf("message is required")
	}
	if _, err := opts.Store.AddChatMessage(ctx, proj.ID, "user", opts.Message, nil); err != nil {
		return nil, err
	}

	bp, _ := opts.Store.LoadBlueprint(ctx)
	history, _ := opts.Store.ListChatMessages(ctx, proj.ID, 8)
	prompt := buildPrompt(proj, bp, history, opts.Message)

	workDir := "."
	for _, s := range proj.Sources {
		if s.Role == "app" {
			workDir = s.Path
			break
		}
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var rawOut string
	if opts.PiRunner != nil {
		rawOut, err = opts.PiRunner(tctx, workDir, prompt)
	} else {
		rawOut, err = defaultPiChat(tctx, opts.PiBinary, opts.Model, workDir, prompt, opts.OnLog)
	}
	if err != nil {
		detail := strings.TrimSpace(rawOut)
		if len(detail) > 300 {
			detail = detail[len(detail)-300:]
		}
		if detail != "" {
			return nil, fmt.Errorf("agent chat failed: %w (%s)", err, detail)
		}
		return nil, fmt.Errorf("agent chat failed: %w", err)
	}

	parsed := parseChatResponse(rawOut)
	var applied []model.ChatAction
	var actionNotes []string

	// Order actions so source setup + discovery (trigger_probe) always run BEFORE
	// graph/gap overlays (upsert_node/edge/journey/gap), preventing trigger_probe
	// from wiping AI-added nodes/edges emitted earlier in the same turn.
	actionPriority := func(t string) int {
		switch t {
		case "add_source", "remove_source", "update_notes", "append_notes", "set_target_stack", "set_runtime_config":
			return 1
		case "trigger_probe":
			return 2
		case "upsert_node", "delete_node", "upsert_edge", "delete_edge", "upsert_journey", "delete_journey", "set_placement", "upsert_gap", "set_needs_human":
			return 3
		default:
			return 4
		}
	}
	orderedActions := append([]model.ChatAction(nil), parsed.Actions...)
	for i := 1; i < len(orderedActions); i++ {
		for j := i; j > 0 && actionPriority(orderedActions[j].Type) < actionPriority(orderedActions[j-1].Type); j-- {
			orderedActions[j], orderedActions[j-1] = orderedActions[j-1], orderedActions[j]
		}
	}

	for _, act := range orderedActions {
		switch act.Type {
		case "add_source":
			srcPath := strings.TrimSpace(act.Path)
			if integrations.IsGitURL(srcPath) {
				cloneRoot := filepath.Join(os.TempDir(), "o11y-blueprint-repos", proj.ID)
				if cloned, cerr := integrations.CloneRepo(ctx, srcPath, cloneRoot); cerr == nil {
					srcPath = cloned
				} else {
					actionNotes = append(actionNotes, "add_source clone failed: "+cerr.Error())
					continue
				}
			}
			if _, err := opts.Store.AddSource(ctx, proj.ID, act.Role, srcPath); err == nil {
				applied = append(applied, act)
			} else {
				actionNotes = append(actionNotes, "add_source failed: "+err.Error())
			}
		case "remove_source":
			if err := opts.Store.RemoveSource(ctx, proj.ID, act.Path); err == nil {
				applied = append(applied, act)
			}
		case "update_notes":
			if err := opts.Store.UpdateProjectNotes(ctx, proj.ID, act.Notes); err == nil {
				applied = append(applied, act)
			}
		case "append_notes":
			if strings.TrimSpace(act.Notes) != "" {
				cur := proj.ContextNotes
				if pNow, err := opts.Store.GetProject(ctx, proj.ID); err == nil && pNow != nil {
					cur = pNow.ContextNotes
				}
				joined := strings.TrimSpace(cur)
				if joined != "" {
					joined += "\n" + strings.TrimSpace(act.Notes)
				} else {
					joined = strings.TrimSpace(act.Notes)
				}
				if err := opts.Store.UpdateProjectNotes(ctx, proj.ID, joined); err == nil {
					applied = append(applied, act)
				}
			}
		case "set_target_stack":
			if strings.TrimSpace(act.TargetStack) != "" {
				if err := opts.Store.SetMeta(ctx, "target_stack", strings.TrimSpace(act.TargetStack)); err == nil {
					applied = append(applied, act)
				}
			}
		case "set_runtime_config":
			changed := false
			if act.K8sNamespace != "" {
				_ = opts.Store.SetMeta(ctx, "k8s_namespace", strings.TrimSpace(act.K8sNamespace))
				changed = true
			}
			if act.PromURL != "" {
				_ = opts.Store.SetMeta(ctx, "prom_url", strings.TrimSpace(act.PromURL))
				changed = true
			}
			if act.LogsURL != "" {
				_ = opts.Store.SetMeta(ctx, "logs_url", strings.TrimSpace(act.LogsURL))
				changed = true
			}
			if act.TracesURL != "" {
				_ = opts.Store.SetMeta(ctx, "traces_url", strings.TrimSpace(act.TracesURL))
				changed = true
			}
			if act.AlertsURL != "" {
				_ = opts.Store.SetMeta(ctx, "alerts_url", strings.TrimSpace(act.AlertsURL))
				changed = true
			}
			if act.GrafanaURL != "" {
				_ = opts.Store.SetMeta(ctx, "grafana_url", strings.TrimSpace(act.GrafanaURL))
				changed = true
			}
			if len(act.GrafanaDashboards) > 0 {
				if b, err := json.Marshal(act.GrafanaDashboards); err == nil {
					_ = opts.Store.SetMeta(ctx, "grafana_dashboards", string(b))
					changed = true
				}
			}
			if act.DatadogSite != "" {
				_ = opts.Store.SetMeta(ctx, "datadog_site", strings.TrimSpace(act.DatadogSite))
				changed = true
			}
			if changed {
				applied = append(applied, act)
			}
		case "upsert_journey":
			if act.Journey != nil {
				if err := opts.Store.UpsertJourney(ctx, *act.Journey); err == nil {
					applied = append(applied, act)
				}
			}
		case "delete_journey":
			if act.JourneyID != "" {
				if err := opts.Store.DeleteJourney(ctx, act.JourneyID); err == nil {
					applied = append(applied, act)
				}
			}
		case "upsert_node":
			if act.Node != nil {
				if err := opts.Store.UpsertNode(ctx, *act.Node); err == nil {
					applied = append(applied, act)
				} else {
					actionNotes = append(actionNotes, "upsert_node failed: "+err.Error())
				}
			}
		case "delete_node":
			if act.NodeID != "" {
				if err := opts.Store.DeleteNode(ctx, act.NodeID); err == nil {
					applied = append(applied, act)
				}
			}
		case "upsert_edge":
			if act.Edge != nil {
				if err := opts.Store.UpsertEdge(ctx, *act.Edge); err == nil {
					applied = append(applied, act)
				} else {
					actionNotes = append(actionNotes, "upsert_edge failed: "+err.Error())
				}
			}
		case "delete_edge":
			if act.EdgeID != "" {
				if err := opts.Store.DeleteEdge(ctx, act.EdgeID); err == nil {
					applied = append(applied, act)
				}
			}
		case "set_placement":
			if act.NodeID != "" && act.Host != "" {
				if err := opts.Store.SetNodePlacement(ctx, act.NodeID, act.Host); err == nil {
					applied = append(applied, act)
				}
			}
		case "upsert_gap":
			if act.Gap != nil {
				if err := opts.Store.UpsertGap(ctx, *act.Gap); err == nil {
					applied = append(applied, act)
				} else {
					actionNotes = append(actionNotes, "upsert_gap failed: "+err.Error())
				}
			}
		case "set_needs_human":
			if act.GapID != "" && act.Recommendation != nil {
				if _, err := opts.Store.SetNeedsHuman(ctx, act.GapID, *act.Recommendation); err == nil {
					applied = append(applied, act)
				}
			}
		case "trigger_probe":
			if _, err := ProbeProject(ctx, opts.Store, proj.ID, act.DeepPi); err == nil {
				applied = append(applied, act)
			} else {
				actionNotes = append(actionNotes, "probe failed: "+err.Error())
			}
		case "trigger_verify":
			k8sDump, _ := opts.Store.GetMeta(ctx, "k8s_dump")
			promURL, _ := opts.Store.GetMeta(ctx, "prom_url")
			logsURL, _ := opts.Store.GetMeta(ctx, "logs_url")
			tracesURL, _ := opts.Store.GetMeta(ctx, "traces_url")
			var promTargets []string
			if raw, _ := opts.Store.GetMeta(ctx, "prom_targets"); raw != "" {
				_ = json.Unmarshal([]byte(raw), &promTargets)
			}
			if _, err := verify.Run(ctx, verify.Options{
				Store: opts.Store, GapID: act.GapID, All: act.GapID == "",
				K8sDump: k8sDump, PromTargets: promTargets,
				PromURL: promURL, LogsURL: logsURL, TracesURL: tracesURL,
			}); err == nil {
				applied = append(applied, act)
			}
		case "trigger_fix":
			if act.GapID != "" {
				if _, err := remediate.Run(ctx, remediate.Options{
					RepoPath: workDir, GapID: act.GapID, Model: opts.Model, Store: opts.Store, PRCreator: opts.PRCreator,
				}); err == nil {
					applied = append(applied, act)
				}
			}
		}
	}
	if len(applied) > 0 {
		_ = opts.Store.SaveProjectState(ctx, proj.ID)
	}

	reply := parsed.Reply
	if len(actionNotes) > 0 {
		reply += "\n\nNotes: " + strings.Join(actionNotes, "; ")
	}
	if _, err := opts.Store.AddChatMessage(ctx, proj.ID, "assistant", reply, applied); err != nil {
		return nil, err
	}

	updatedProj, _ := opts.Store.GetProject(ctx, proj.ID)
	updatedBP, _ := opts.Store.LoadBlueprint(ctx)
	if updatedBP != nil {
		updatedBP.Score = scorer.Calculate(updatedBP)
	}
	msgs, _ := opts.Store.ListChatMessages(ctx, proj.ID, 50)
	return &Result{
		Reply:          reply,
		AppliedActions: applied,
		Project:        updatedProj,
		Blueprint:      updatedBP,
		Messages:       msgs,
	}, nil
}

func defaultPiChat(ctx context.Context, piBinary, modelSpec, dir, prompt string, onLog func(string)) (string, error) {
	if piBinary == "" {
		piBinary = integrations.DetectPreferredAgent()
		if piBinary == "" {
			return "", fmt.Errorf("no local coding agent found on PATH (tried: pi, claude, codex, opencode)")
		}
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
		args = append([]string{"--tools", "read,grep,find,ls", "--no-session"}, ModelArgs(modelSpec)...)
		args = append(args, "-p", prompt)
	}
	cmd := exec.CommandContext(ctx, piBinary, args...)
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
	var buf strings.Builder
	var mu sync.Mutex
	var wg sync.WaitGroup
	readPipe := func(r io.Reader) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			mu.Lock()
			buf.WriteString(line + "\n")
			mu.Unlock()
			if onLog != nil && strings.TrimSpace(line) != "" {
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

func buildPrompt(proj *model.Project, bp *model.Blueprint, history []model.ChatMessage, userMsg string) string {
	var b strings.Builder
	b.WriteString("/skill:o11y-chat\n\n")
	b.WriteString("Project: " + proj.Name + " (" + proj.ID + ")\n")
	if proj.ContextNotes != "" {
		b.WriteString("Context Notes:\n" + proj.ContextNotes + "\n\n")
	}
	b.WriteString("Attached Sources:\n")
	for _, s := range proj.Sources {
		b.WriteString(fmt.Sprintf("- [%s] %s\n", s.Role, s.Path))
	}
	if bp != nil {
		b.WriteString("\nCurrent Diagram Summary:\n")
		var jNames, appIDs, infraIDs, netIDs []string
		for _, j := range bp.Journeys {
			jNames = append(jNames, fmt.Sprintf("%s (%s: %s)", j.ID, j.Name, strings.Join(j.Steps, " -> ")))
		}
		for _, n := range bp.Nodes {
			switch n.Layer {
			case "app":
				appIDs = append(appIDs, n.ID)
			case "infra":
				infraIDs = append(infraIDs, n.ID)
			case "network":
				netIDs = append(netIDs, n.ID)
			}
		}
		b.WriteString("Journeys: " + strings.Join(jNames, "; ") + "\n")
		b.WriteString(fmt.Sprintf("Validated Score: Overall %d%% (App %d%%, Infra %d%%, Network %d%%) — %d resolved / %d total (%d implemented)\n",
			bp.Score.Overall, bp.Score.App, bp.Score.Infra, bp.Score.Network,
			bp.Score.ResolvedChecks, bp.Score.TotalChecks, bp.Score.ImplementedChecks))
		b.WriteString("App nodes: " + strings.Join(appIDs, ", ") + "\n")
		b.WriteString("Infra nodes (" + fmt.Sprint(len(infraIDs)) + "): " + strings.Join(limitSlice(infraIDs, 25), ", ") + "\n")
		b.WriteString("Network nodes (" + fmt.Sprint(len(netIDs)) + "): " + strings.Join(limitSlice(netIDs, 20), ", ") + "\n")
		var edgeList []string
		for _, e := range bp.Edges {
			edgeList = append(edgeList, fmt.Sprintf("%s -> %s (%s)", e.From, e.To, e.Relation))
		}
		if len(edgeList) > 0 {
			b.WriteString("Edges (" + fmt.Sprint(len(edgeList)) + "): " + strings.Join(limitSlice(edgeList, 25), "; ") + "\n")
		}
		var openGaps []string
		for _, g := range bp.Gaps {
			if g.Status != model.StatusResolved {
				openGaps = append(openGaps, fmt.Sprintf("%s [%s]", g.ID, g.Status))
			}
		}
		if len(openGaps) > 0 {
			b.WriteString("Open Gaps (" + fmt.Sprint(len(openGaps)) + " total, top 20): " + strings.Join(limitSlice(openGaps, 20), ", ") + "\n")
		}
	}
	if len(history) > 1 {
		b.WriteString("\nRecent Conversation:\n")
		recent := history[:len(history)-1]
		if len(recent) > 6 {
			recent = recent[len(recent)-6:]
		}
		for _, m := range recent {
			txt := m.Content
			if len(txt) > 500 {
				txt = txt[:500] + "..."
			}
			b.WriteString(fmt.Sprintf("%s: %s\n", m.Role, txt))
		}
	}
	b.WriteString("\nAvailable Actions (emit in \"actions\" array to update the graph, gaps, and project context live):\n")
	b.WriteString("- add_source (supports local path or Git URL), remove_source, update_notes, append_notes, set_target_stack, set_runtime_config\n")
	b.WriteString("- upsert_node (add/edit App/Infra/Network node with id/layer/label/kind/platform/ip/ports/host_placement), delete_node\n")
	b.WriteString("- upsert_edge (connect nodes with from/to/layer/protocol/relation/tls), delete_edge\n")
	b.WriteString("- upsert_journey, delete_journey, set_placement\n")
	b.WriteString("- upsert_gap, set_needs_human, trigger_probe, trigger_verify, trigger_fix\n")
	b.WriteString("\nUser Message:\n" + userMsg + "\n\nReturn a single fenced ```json``` block with {\"reply\": \"...\", \"actions\": [...]}.\n")
	return b.String()
}

func limitSlice(s []string, max int) []string {
	if len(s) <= max {
		return s
	}
	return append(s[:max], fmt.Sprintf("...+%d more", len(s)-max))
}

func parseChatResponse(raw string) piChatResponse {
	var out piChatResponse
	if m := jsonFenceRe.FindStringSubmatch(raw); len(m) == 2 {
		if json.Unmarshal([]byte(m[1]), &out) == nil && (out.Reply != "" || len(out.Actions) > 0) {
			return out
		}
	}
	start := strings.LastIndex(raw, "{")
	end := strings.LastIndex(raw, "}")
	if start >= 0 && end > start {
		if json.Unmarshal([]byte(raw[start:end+1]), &out) == nil && (out.Reply != "" || len(out.Actions) > 0) {
			return out
		}
	}
	return piChatResponse{Reply: strings.TrimSpace(raw)}
}
