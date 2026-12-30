---
name: o11y-fix-gap
description: Surgical per-gap observability remediation inside an isolated git worktree, with automatic structured human-fallback handoff when the gap crosses a non-repo boundary.
---

# o11y-fix-gap

You are invoked inside a temporary `git worktree` on branch `o11y/fix-<gap_id>` to fix ONE specific observability gap provided via `$O11Y_GAP_ID`, `$O11Y_GAP_CONTEXT`, and the prompt.

## Decision: Fix vs. Human Fallback
First determine whether this gap can be fixed cleanly inside this repository:
- **Fix in repo** when the change belongs in application code, Kubernetes/Compose/Terraform manifests, or Prometheus rule files inside this worktree. Make the minimal surgical edit and run local tests if available.
- **Return Human Fallback (`needs_human`)** WITHOUT modifying files when fixing the gap requires:
  - Access to another repository or team-owned infrastructure
  - Cloud IAM, firewall, DNS, or external SaaS configuration
  - Privileged cluster-wide DaemonSet / eBPF / node-level installation

## Output Contract
End your response with a single JSON block fenced as ` ```json ... ``` `:

If fixed in the worktree:
```json
{
  "outcome": "fixed",
  "summary": "Added readinessProbe and resource limits to checkout-api Deployment",
  "files_changed": ["k8s/checkout-api-deployment.yaml"]
}
```

If human handoff is required:
```json
{
  "outcome": "needs_human",
  "target_team": "Network",
  "impact": "Checkout journey lacks TLS expiry and latency visibility at ingress",
  "exact_action": "Add blackbox_exporter HTTP probe for https://checkout.example.com/healthz and alert on probe_ssl_earliest_cert_expiry - time() < 14*86400 in the cluster monitoring repo."
}
```
