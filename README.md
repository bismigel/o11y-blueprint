# o11y-blueprint

Single-binary Go CLI + embedded Svelte 5 UI that maps your App, Infra, and Network topology, tracks observability gaps through a strict verification lifecycle, and computes a **Validated Score** that only counts runtime-proven checks.

[Live demo](https://bismigel.github.io/o11y-blueprint/) · [Apache 2.0](LICENSE)

## The 4-stage loop

1. **Discovery** — `probe` statically scans your repo, IaC, Kubernetes dumps, and Prometheus target snapshots into a topology graph (services, workloads, hosts, network resources, user journeys) and detects observability gaps.
2. **Agent-First / Human-Fallback Remediation** — `fix <gap_id>` hands a gap to an agent to implement; gaps that need a human decision are marked `needs_human` with an exact recommended action.
3. **Runtime Validation** — `verify` proves fixes live (k8s dump, Prometheus snapshots or live read-only endpoints, HTTP/TLS probes). A gap is only `resolved` when a runtime receipt passes; a later failure reopens it as `regression`.
4. **Validated Score** — `score` reports 0–100% per layer (App / Infra / Network). Only `resolved` checks count; `implemented` (fix seen in code, not yet proven live) does not.

Gap lifecycle: `open` → `agent_in_progress` / `needs_human` → `implemented` → `resolved` → `regression`.

## Quick start

```sh
cd ui && npm install && npm run build && cd ..
CGO_ENABLED=0 go build -o o11y-blueprint ./cmd/o11y-blueprint

# 1. Discover topology and gaps (persistent SQLite workspace)
./o11y-blueprint probe examples/checkout-platform \
  --iac examples/checkout-platform/infra-repo \
  --k8s-dump examples/checkout-platform/k8s-dump.json \
  --prom-targets examples/checkout-platform/prom-targets.json

# 2. Validate fixes against runtime evidence
./o11y-blueprint verify --all \
  --k8s-dump examples/checkout-platform/k8s-dump.json \
  --prom-targets examples/checkout-platform/prom-targets.json

# 3. See the Validated Score and open gaps
./o11y-blueprint score

# 4. Export a self-contained offline HTML report and/or a Markdown overview
./o11y-blueprint export --html ./report.html --md ./overview.md

# 5. Serve the interactive UI
./o11y-blueprint serve --port 4173
```

Open `http://127.0.0.1:4173`. All state lives in `.o11y-blueprint/workspace.db` (override with `--db`).

Supports Kubernetes YAML + `--k8s-dump` (including `Node` and `Pod.spec.nodeName` placement), Docker Compose, Terraform, NixOS, Ansible inventories, and Prometheus `--prom-targets` snapshots.

## Plain-English overview + interactive diagrams

- `o11y-blueprint export --md overview.md` (or `--md -` for stdout) renders a plain-English Markdown brief: validated score, system inventory, user journeys, and the top 10 open gaps.
- `o11y-blueprint export --html report.html` injects the blueprint into the embedded single-file UI as `window.__BLUEPRINT_DATA__` (read-only mode) — a fully offline, shareable interactive diagram of your topology, journeys, and gaps.
- `o11y-blueprint serve` gives the full interactive UI: graph diagrams, gap tracking, chat-driven project notes, and journey editing.

## Multi-project & live read-only runtime sync

- The workspace stores multiple **projects**, each with its own sources (app repo, gitops/IaC repo, k8s dump, prom targets) and context notes. Switch, add, and remove projects and sources from the UI (`/api/projects`) — each project keeps its own blueprint state and chat history.
- **Live read-only runtime sync**: point verification at read-only endpoints — `--prom-url` accepts `http(s)://...` or `k8s://<namespace>/<service>:<port>` (proxied through the Kubernetes API service proxy), plus `--target` for explicit HTTP/TLS probes. The UI's runtime panel (`/api/runtime/sync`) configures namespace, Prometheus/Loki/Tempo-style logs and traces URLs per project. Nothing is ever written to the target cluster; all live checks are read-only.

## Docker self-hosting

```sh
docker compose up --build
# UI on http://127.0.0.1:4173, workspace persisted in the `workspace` volume.
# Mount a repo read-only at /repo by setting O11Y_REPO (default: ./examples/checkout-platform):
O11Y_REPO=/path/to/your/repo docker compose up --build
```

The image is a multi-stage build: Node 22 builds the Svelte 5 UI, Go 1.24 builds a `CGO_ENABLED=0` static binary with the UI embedded, and a minimal Alpine runtime serves it from `/data`.

## License

Apache 2.0 — see [LICENSE](LICENSE).

---

> Built by the team behind [jiffley.com](https://jiffley.com) - fixed-scope observability & alerting audits and self-hosted private AI setups.
