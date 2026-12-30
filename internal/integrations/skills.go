package integrations

import (
	"fmt"
	"strings"

	"github.com/bismigel/o11y-blueprint/internal/model"
)

// Built-in optimal remediation prompt embedded in the binary so single-binary
// release users get battle-tested OTel/sampling/PII guidance in any repository,
// even when .agents/skills/o11y-fix-gap/SKILL.md is not present locally.
const DefaultFixGapGuidance = `You are fixing ONE observability gap inside an isolated git worktree.

Rules:
1. Prefer runtime-native config (no duplicate OTEL_* vars): for third-party images (Ory Kratos/Hydra TRACING_*, Traefik, Envoy, Kong), configure ONLY the image's native OTLP variables unless the pinned image reads OTEL_*.
2. Always set an explicit sampling ratio when wiring tracing (e.g. 0.1 prod default, never rely on silent zero-default root-span samplers).
3. Check NetworkPolicy / CiliumNetworkPolicy manifests in the repo and add the minimal collector egress (TCP 4318/4317) or Prometheus scrape ingress rule if needed.
4. Never capture request bodies, passwords, tokens, cookies, or authorization headers in spans or logs.
5. If the gap cannot be fixed cleanly inside this repository (crosses another team/repo, cloud IAM/firewall, or privileged cluster-wide DaemonSet), make NO file edits and return outcome "needs_human" with target_team, impact, and exact_action.

End your response with a single fenced JSON block:
` + "```json" + `
{ "outcome": "fixed", "summary": "...", "files_changed": ["..."] }
` + "```" + `
or:
` + "```json" + `
{ "outcome": "needs_human", "target_team": "...", "impact": "...", "exact_action": "..." }
` + "```"

// BuildCopyableFixPrompt creates a standalone prompt a user can paste into
// Cursor, Claude Code, ChatGPT, or any coding agent when no local CLI agent is installed.
func BuildCopyableFixPrompt(gap model.Gap, projectName, targetStack string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Fix observability gap `%s` in project `%s`.\n\n", gap.ID, projectName)
	fmt.Fprintf(&b, "- **Title:** %s\n", gap.Title)
	fmt.Fprintf(&b, "- **Layer / Rule:** %s / %s\n", gap.Layer, gap.RuleID)
	fmt.Fprintf(&b, "- **Target Component:** `%s`\n", gap.TargetID)
	if gap.EvidenceFile != "" {
		fmt.Fprintf(&b, "- **Evidence File:** `%s`\n", gap.EvidenceFile)
	}
	if targetStack != "" {
		fmt.Fprintf(&b, "- **Target Stack:** %s (OpenTelemetry-first)\n", targetStack)
	}
	b.WriteString("\n### Requirements\n")
	b.WriteString("1. Make the minimal surgical change in this repository.\n")
	b.WriteString("2. Prefer runtime-native OTLP settings for third-party images (avoid duplicate unused `OTEL_*` vars).\n")
	b.WriteString("3. If wiring tracing, always set an explicit sampling ratio (e.g. `0.1` prod default) so root spans are not silently dropped.\n")
	b.WriteString("4. Update any `NetworkPolicy` / `CiliumNetworkPolicy` if egress to the OTel collector or ingress from Prometheus is blocked.\n")
	b.WriteString("5. Do not log or attach credentials, tokens, cookies, or PII to spans.\n")
	b.WriteString("6. Provide a smoke-check command and rollback note in your summary.\n")
	return b.String()
}
