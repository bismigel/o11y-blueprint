<p align="center">
  <img src="docs/logo.svg" alt="o11y-blueprint logo" width="64" height="64" />
</p>

<h1 align="center">o11y-blueprint</h1>

<p align="center">
  <strong>Take an existing project from 0% to 100% verified observability — fast.</strong><br/>
  Discover your real architecture across App, Infra, and Network, surface MELT gaps, fix them with agents or team handoffs, and only count what's proven live.
</p>

<p align="center">
  <a href="https://bismigel.github.io/o11y-blueprint/">Live Interactive Demo</a> ·
  <a href="https://github.com/bismigel/o11y-blueprint/releases">Releases</a> ·
  <a href="LICENSE">Apache 2.0</a>
</p>

---

![o11y-blueprint Service Map](docs/screenshot-servicemap.png)

## Why `o11y-blueprint`?

Adding observability to an existing multi-repo, multi-team project usually stalls in the same places:

- **Nobody has a current map** of how user journeys actually flow across services, pods, servers, and network hops.
- **"We added OTel" isn't proof** — an exporter can be configured in code or YAML and still drop every trace in production due to a missing sampling ratio, a blocked `NetworkPolicy`, or a misconfigured scrape target.
- **Gaps cross team boundaries** — some fixes are 10-line repo PRs an agent can draft in minutes; others belong to Platform, Network, or Security teams and need a crisp, actionable handoff.

`o11y-blueprint` was built to **quickly discover and analyze the observability maturity of any project** and turn blind spots into concrete fixes and team recommendations without one-shotting blindly.

## How It Works: The 4-Stage Loop

1. **Decomposed Discovery (`probe`)**
   Splits discovery into three layers and links them into a single topology:
   - **App Layer (User Journeys):** Entrypoints, downstream service/DB/queue calls, RED metrics, trace propagation, and log correlation.
   - **Infra Layer (Workloads, Pods & Hosts):** Kubernetes, Docker Compose, Terraform, NixOS, and Ansible inventories — mapping which apps run on which servers, plus probes, limits, and OTel/scrape wiring (including sampling-ratio lints).
   - **Network Layer (Journey Hops):** Ingress, services, DNS, TLS, and network policies along each user journey (with automatic host-to-host fallback when journeys aren't mapped yet).

2. **Agent-First, Human-Fallback Remediation (`fix`)**
   - **Agent tries first:** Works in an isolated `git worktree` branch, runs a deterministic proof re-scan, shows a GitHub-style diff, and lets you push & open a Draft PR with smoke-check, PII-inspection, and rollback checklists.
   - **Human fallback (`needs_human`):** When a gap crosses a non-repo boundary (firewall, IAM, cloud account, another team's repo), the agent aborts cleanly and records a structured handoff (`target_team`, `impact`, `exact_action`).

3. **Strict Runtime Validation (`verify`)**
   Enforces a strict gap lifecycle:

   ```text
   open ──▶ agent_in_progress / needs_human ──▶ implemented ──▶ resolved
                                                                   │
                                                  (later check fails)
                                                                   ▼
                                                               regression
   ```

   All runtime checks are **strictly read-only** (snapshots or live read-only queries against Kubernetes, Prometheus/VictoriaMetrics, VictoriaLogs, VictoriaTraces/Jaeger, and HTTP/TLS endpoints) — including an automated **PII / sensitive-attribute guard** on live trace spans.

4. **Validated Score (`score`)**
   Computes a **0–100% Validated Score** across App, Infra, and Network plus a **MELT** (Metrics, Events, Logs, Traces) breakdown. Only `resolved` (runtime-proven) checks increase the score; `implemented` (configured in code/IaC, awaiting live proof) never inflates it.

![o11y-blueprint Plain-English Overview](docs/screenshot-overview.png)

## OpenTelemetry-First & Tool-Agnostic

`o11y-blueprint` is designed **OpenTelemetry-first** so your instrumentation and maturity model stay portable across vendors.

Primary target ecosystems:
- **Prometheus stack** (Prometheus, Alertmanager, Grafana, Loki, Tempo)
- **VictoriaMetrics stack** (VictoriaMetrics, VictoriaLogs, VictoriaTraces)
- **Grafana**
- **Datadog**

## Roadmap

- **Auto-generated Alerts & Dashboards:** Generate starter SLO/RED alert rules and service/journey dashboards directly from the discovered blueprint and verified signals — targeting **Datadog**, **Grafana**, **Prometheus**, and **VictoriaMetrics**.
- **Continuous Drift Detection:** Scheduled `verify --all --fail-on-regression --webhook <url>` checks in CI/cron to catch dropped scrape targets or newly leaked sensitive span attributes.
- **Deeper Semantic Discovery:** Multi-repo GitOps + runtime correlation across larger polyglot estates.

## Quick Start

Download a prebuilt binary from [Releases](https://github.com/bismigel/o11y-blueprint/releases) or build locally:

```sh
# 1. Discover topology and gaps from your app + IaC + optional runtime snapshots
o11y-blueprint probe examples/checkout-platform \
  --iac examples/checkout-platform/infra-repo \
  --k8s-dump examples/checkout-platform/k8s-dump.json \
  --prom-targets examples/checkout-platform/prom-targets.json

# 2. Prove what is actually working live (read-only)
o11y-blueprint verify --all \
  --k8s-dump examples/checkout-platform/k8s-dump.json \
  --prom-targets examples/checkout-platform/prom-targets.json

# 3. Inspect your Validated Score and open gaps
o11y-blueprint score

# 4. Launch the interactive UI (multi-project, diagrams, gap triage, AI architect)
o11y-blueprint serve --port 4173

# 5. Or export a shareable offline HTML report / plain-English Markdown brief
o11y-blueprint export --html ./report.html --md ./overview.md
```

### CI / Drift Gate

```sh
o11y-blueprint verify --all \
  --prom-url http://victoriametrics:8428 \
  --logs-url http://victorialogs:9428 \
  --traces-url http://victoriatraces:10428 \
  --fail-on-regression \
  --webhook "$SLACK_OR_DISCORD_WEBHOOK"
```

### Docker

```sh
O11Y_REPO=/path/to/your/repo docker compose up --build
# Open http://127.0.0.1:4173
```

## License

Apache 2.0 — see [LICENSE](LICENSE).

---

> Built by the team behind [jiffley.com](https://jiffley.com) - fixed-scope observability & alerting audits and self-hosted private AI setups.
