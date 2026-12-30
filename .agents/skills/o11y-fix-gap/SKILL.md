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

## Tracing & OTel Remediation Rules
When fixing `otel_wiring`, `trace_enabled`, or `trace_propagation` gaps:
1. **Prefer runtime-native config (no duplicate `OTEL_*` vars):** For third-party images (e.g. Ory Kratos/Hydra `TRACING_*`, Traefik, Envoy, Kong), configure ONLY the image's native OTLP settings. Do not duplicate generic `OTEL_EXPORTER_OTLP_*` env vars unless the pinned image actually reads them.
2. **Always set an explicit sampling ratio:** Never rely on silent zero-default root-span samplers (for example, Ory Kratos defaults root sampling to `0`). Set an explicit production starting ratio (e.g. `0.1`, such as `TRACING_PROVIDERS_OTLP_SAMPLING_SAMPLING_RATIO: "0.1"` or `OTEL_TRACES_SAMPLER: "parentbased_traceidratio"` + `OTEL_TRACES_SAMPLER_ARG: "0.1"`).
3. **Check NetworkPolicies / egress:** If the repo defines `NetworkPolicy` or `CiliumNetworkPolicy` for the workload, add the minimal egress rule to the OTel collector port (typically TCP `4318` or `4317`) or ingress rule for Prometheus scraping.
4. **PII / Auth safety:** On auth, payment, or user-data workloads, never enable request-body or header capture, and call out in your summary that live spans should be inspected for credentials/tokens/cookies before enabling higher sampling.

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
