package integrations

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

type AgentInfo struct {
	Name      string `json:"name"`      // pi | claude | codex | opencode
	Label     string `json:"label"`     // Human-readable name
	Installed bool   `json:"installed"`
	Path      string `json:"path,omitempty"`
	Install   string `json:"install"`
}

type GitProviderInfo struct {
	Name       string `json:"name"`   // github | forgejo
	Label      string `json:"label"`
	Configured bool   `json:"configured"`
	Detail     string `json:"detail"`
	SetupHint  string `json:"setup_hint,omitempty"`
}

type K8sInfo struct {
	Installed bool   `json:"installed"`
	Context   string `json:"context,omitempty"`
}

type MCPServerInfo struct {
	Name     string `json:"name"`
	Category string `json:"category"` // datadog | grafana | aws | gcp | kubernetes | github | other
	Source   string `json:"source"`   // config file path where detected
	Mode     string `json:"mode"`     // stdio | http
	Target   string `json:"target"`   // command binary or URL host (never secrets!)
}

type MCPTemplate struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Category    string `json:"category"`
	Description string `json:"description"`
	EnvVars     []string `json:"env_vars"`
	Snippet     string `json:"snippet"`
}

type Status struct {
	Agents         []AgentInfo       `json:"agents"`
	ActiveAgent    string            `json:"active_agent"` // pi | claude | codex | opencode | none
	GitProviders   []GitProviderInfo `json:"git_providers"`
	Kubernetes     K8sInfo           `json:"kubernetes"`
	MCPServers     []MCPServerInfo   `json:"mcp_servers"`
	MCPTemplates   []MCPTemplate     `json:"mcp_templates"`
	MCPConfigPaths []string          `json:"mcp_config_paths"`
}

// Detect inspects local CLIs, read-only auth status, Kubernetes context, and
// configured MCP servers WITHOUT ever reading or returning secret values.
func Detect(ctx context.Context, workspaceDir string) Status {
	agents := []AgentInfo{
		detectAgent("pi", "pi (Recommended)", "npm i -g @mariozechner/pi-coding-agent"),
		detectAgent("claude", "Claude Code", "npm i -g @anthropic-ai/claude-code"),
		detectAgent("codex", "Codex CLI", "npm i -g @openai/codex"),
		detectAgent("opencode", "OpenCode", "curl -fsSL https://opencode.ai/install | bash"),
	}
	activeAgent := "none"
	for _, a := range agents {
		if a.Installed {
			activeAgent = a.Name
			break
		}
	}

	gitProviders := []GitProviderInfo{
		detectGitHub(ctx),
		detectForgejo(),
	}

	k8s := detectK8s(ctx)
	mcpServers, configPaths := DetectMCPServers(workspaceDir)

	return Status{
		Agents:         agents,
		ActiveAgent:    activeAgent,
		GitProviders:   gitProviders,
		Kubernetes:     k8s,
		MCPServers:     mcpServers,
		MCPTemplates:   DefaultMCPTemplates(),
		MCPConfigPaths: configPaths,
	}
}

// DetectPreferredAgent returns the first installed coding agent binary name ("pi", "claude", "codex", "opencode") or "".
func DetectPreferredAgent() string {
	for _, bin := range []string{"pi", "claude", "codex", "opencode"} {
		if _, err := exec.LookPath(bin); err == nil {
			return bin
		}
	}
	return ""
}

func detectAgent(bin, label, install string) AgentInfo {
	p, err := exec.LookPath(bin)
	return AgentInfo{
		Name:      bin,
		Label:     label,
		Installed: err == nil && p != "",
		Path:      p,
		Install:   install,
	}
}

func detectGitHub(ctx context.Context) GitProviderInfo {
	info := GitProviderInfo{
		Name:      "github",
		Label:     "GitHub (gh CLI)",
		SetupHint: "gh auth login",
	}
	if _, err := exec.LookPath("gh"); err != nil {
		info.Detail = "gh CLI not installed"
		return info
	}
	tctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(tctx, "gh", "auth", "status").CombinedOutput()
	text := string(out)
	if err == nil {
		info.Configured = true
		// Extract only the username/host line, never any token.
		for _, line := range strings.Split(text, "\n") {
			l := strings.TrimSpace(line)
			if strings.Contains(l, "Logged in to") {
				info.Detail = l
				break
			}
		}
		if info.Detail == "" {
			info.Detail = "Authenticated"
		}
	} else {
		info.Detail = "Not logged in"
	}
	return info
}

func detectForgejo() GitProviderInfo {
	info := GitProviderInfo{
		Name:      "forgejo",
		Label:     "Forgejo / Gitea",
		SetupHint: "export FORGEJO_TOKEN=<your-token>",
	}
	if strings.TrimSpace(os.Getenv("FORGEJO_TOKEN")) != "" {
		info.Configured = true
		info.Detail = "FORGEJO_TOKEN is set in environment"
	} else if strings.TrimSpace(os.Getenv("GITEA_TOKEN")) != "" {
		info.Configured = true
		info.Detail = "GITEA_TOKEN is set in environment"
	} else {
		info.Detail = "FORGEJO_TOKEN / GITEA_TOKEN not set (falls back to compare URL)"
	}
	return info
}

func detectK8s(ctx context.Context) K8sInfo {
	if _, err := exec.LookPath("kubectl"); err != nil {
		return K8sInfo{}
	}
	tctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(tctx, "kubectl", "config", "current-context").Output()
	if err != nil {
		return K8sInfo{Installed: true}
	}
	return K8sInfo{
		Installed: true,
		Context:   strings.TrimSpace(string(out)),
	}
}

// DetectMCPServers parses standard MCP JSON config files and returns ONLY
// non-secret metadata (server name, category, transport mode, command/host).
// Environment variables, headers, and API keys are intentionally NEVER read.
func DetectMCPServers(workspaceDir string) ([]MCPServerInfo, []string) {
	home, _ := os.UserHomeDir()
	candidates := []string{}
	if workspaceDir != "" {
		candidates = append(candidates, filepath.Join(workspaceDir, ".o11y-blueprint", "mcp.json"))
	}
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".pi", "agent", "mcp.json"),
			filepath.Join(home, ".agent", "mcp", "servers.json"),
			filepath.Join(home, ".claude", "mcp.json"),
		)
	}

	seen := map[string]bool{}
	var found []MCPServerInfo
	var existingPaths []string

	for _, p := range candidates {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		existingPaths = append(existingPaths, p)
		servers := parseMCPConfigSafe(raw, p)
		for _, s := range servers {
			if seen[s.Name] {
				continue
			}
			seen[s.Name] = true
			found = append(found, s)
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Name < found[j].Name })
	return found, existingPaths
}

func parseMCPConfigSafe(raw []byte, sourcePath string) []MCPServerInfo {
	// Support both {"mcpServers": {...}} and top-level {"serverName": {...}}.
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil {
		return nil
	}
	serversMap := doc
	if nested, ok := doc["mcpServers"]; ok {
		var inner map[string]json.RawMessage
		if json.Unmarshal(nested, &inner) == nil {
			serversMap = inner
		}
	}
	var out []MCPServerInfo
	for name, entryRaw := range serversMap {
		var entry struct {
			Command string `json:"command"`
			URL     string `json:"url"`
			Server  string `json:"serverUrl"`
		}
		if json.Unmarshal(entryRaw, &entry) != nil {
			continue
		}
		if entry.Command == "" && entry.URL == "" && entry.Server == "" {
			continue
		}
		mode := "stdio"
		target := filepath.Base(entry.Command)
		u := entry.URL
		if u == "" {
			u = entry.Server
		}
		if u != "" {
			mode = "http"
			target = sanitizeURLHost(u)
		}
		out = append(out, MCPServerInfo{
			Name:     name,
			Category: classifyMCP(name, target),
			Source:   sourcePath,
			Mode:     mode,
			Target:   target,
		})
	}
	return out
}

func sanitizeURLHost(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "://"); idx >= 0 {
		s = s[idx+3:]
	}
	if idx := strings.Index(s, "@"); idx >= 0 {
		// Strip any userinfo credentials if present.
		s = s[idx+1:]
	}
	if idx := strings.IndexAny(s, "/?#"); idx >= 0 {
		s = s[:idx]
	}
	return s
}

func classifyMCP(name, target string) string {
	s := strings.ToLower(name + " " + target)
	switch {
	case strings.Contains(s, "datadog") || strings.Contains(s, "dd-"):
		return "datadog"
	case strings.Contains(s, "grafana") || strings.Contains(s, "loki") || strings.Contains(s, "tempo"):
		return "grafana"
	case strings.Contains(s, "aws") || strings.Contains(s, "eks") || strings.Contains(s, "cloudwatch"):
		return "aws"
	case strings.Contains(s, "gcp") || strings.Contains(s, "gcloud") || strings.Contains(s, "google-cloud"):
		return "gcp"
	case strings.Contains(s, "k8s") || strings.Contains(s, "kube"):
		return "kubernetes"
	case strings.Contains(s, "github") || strings.Contains(s, "gitea") || strings.Contains(s, "forgejo"):
		return "git"
	default:
		return "other"
	}
}

// DefaultMCPTemplates returns ready-to-paste, read-only MCP server snippets
// for the primary observability and cloud ecosystems.
func DefaultMCPTemplates() []MCPTemplate {
	return []MCPTemplate{
		{
			ID:          "datadog",
			Name:        "Datadog MCP",
			Category:    "datadog",
			Description: "Discover existing APM services, monitors, SLOs, and dashboards in Datadog (read-only).",
			EnvVars:     []string{"DD_API_KEY", "DD_APP_KEY", "DD_SITE"},
			Snippet: `{
  "mcpServers": {
    "datadog": {
      "command": "npx",
      "args": ["-y", "@winor30/mcp-server-datadog"],
      "env": {
        "DATADOG_API_KEY": "${DD_API_KEY}",
        "DATADOG_APP_KEY": "${DD_APP_KEY}",
        "DATADOG_SITE": "${DD_SITE}"
      }
    }
  }
}`,
		},
		{
			ID:          "grafana",
			Name:        "Grafana MCP",
			Category:    "grafana",
			Description: "Discover datasources, dashboards, alert rules, Prometheus/Loki/Tempo queries via official Grafana MCP.",
			EnvVars:     []string{"GRAFANA_URL", "GRAFANA_API_KEY"},
			Snippet: `{
  "mcpServers": {
    "grafana": {
      "command": "uvx",
      "args": ["mcp-grafana", "--disable-write"],
      "env": {
        "GRAFANA_URL": "${GRAFANA_URL}",
        "GRAFANA_API_KEY": "${GRAFANA_API_KEY}"
      }
    }
  }
}`,
		},
		{
			ID:          "aws",
			Name:        "AWS MCP (Read-Only)",
			Category:    "aws",
			Description: "Discover ALB/NLB, RDS, SQS, ECS/EKS, Route53, and CloudWatch alarms missed by static IaC.",
			EnvVars:     []string{"AWS_PROFILE", "AWS_REGION"},
			Snippet: `{
  "mcpServers": {
    "aws": {
      "command": "uvx",
      "args": ["awslabs.core-mcp-server@latest"],
      "env": {
        "AWS_PROFILE": "${AWS_PROFILE}",
        "AWS_REGION": "${AWS_REGION}",
        "FASTMCP_LOG_LEVEL": "ERROR"
      }
    }
  }
}`,
		},
		{
			ID:          "gcp",
			Name:        "GCP Observability MCP",
			Category:    "gcp",
			Description: "Discover GKE, Cloud Run, Cloud SQL, Pub/Sub, Load Balancers, and Cloud Monitoring alerts.",
			EnvVars:     []string{"GOOGLE_CLOUD_PROJECT", "GOOGLE_APPLICATION_CREDENTIALS"},
			Snippet: `{
  "mcpServers": {
    "gcp": {
      "command": "npx",
      "args": ["-y", "@google-cloud/observability-mcp"],
      "env": {
        "GOOGLE_CLOUD_PROJECT": "${GOOGLE_CLOUD_PROJECT}"
      }
    }
  }
}`,
		},
	}
}

var gitURLSlugRe = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)

// IsGitURL reports whether s looks like a cloneable Git URL (https://, http://, ssh://, git@).
func IsGitURL(s string) bool {
	s = strings.TrimSpace(s)
	return strings.HasPrefix(s, "https://") ||
		strings.HasPrefix(s, "http://") ||
		strings.HasPrefix(s, "ssh://") ||
		strings.HasPrefix(s, "git@")
}

// CloneRepo shallow-clones gitURL into <destRoot>/<repo-slug> (or updates if already cloned)
// and returns the local checkout directory.
func CloneRepo(ctx context.Context, gitURL, destRoot string) (string, error) {
	u := strings.TrimSpace(gitURL)
	if !IsGitURL(u) {
		return "", fmt.Errorf("not a git URL: %q", u)
	}
	base := strings.TrimSuffix(u, "/")
	base = strings.TrimSuffix(base, ".git")
	if idx := strings.LastIndexAny(base, "/:"); idx >= 0 {
		base = base[idx+1:]
	}
	slug := strings.Trim(gitURLSlugRe.ReplaceAllString(strings.ToLower(base), "-"), "-")
	if slug == "" {
		slug = "repo"
	}
	if err := os.MkdirAll(destRoot, 0o755); err != nil {
		return "", err
	}
	target := filepath.Join(destRoot, slug)
	if _, err := os.Stat(filepath.Join(target, ".git")); err == nil {
		// Already cloned locally; pull fast-forward best-effort.
		tctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		_ = exec.CommandContext(tctx, "git", "-C", target, "pull", "--ff-only").Run()
		return target, nil
	}
	tctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(tctx, "git", "clone", "--depth", "1", u, target)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git clone failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return target, nil
}
