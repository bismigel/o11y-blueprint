# o11y-blueprint

Single-binary Go observability blueprint engine with an embedded Svelte 5 interactive UI. Maps App, Infra, and Network topology, tracks **Verified vs. Configured** readiness, plans a 3-phase **Path to 100%**, and compiles to Grafana Canvas.

[Live demo](https://bismigel.github.io/o11y-blueprint/) · [Apache 2.0](LICENSE)

| | Quick Scan | Workspace Mode |
|---|---|---|
| Storage | In-memory (`MemoryStore`) | Pure-Go SQLite (`modernc.org/sqlite`, `CGO_ENABLED=0`) |
| Output | Single-file offline `report.html`, `blueprint.json`, Grafana Canvas JSON | Persistent snapshots, strict verification lifecycle, SSE server, BYOA PR dispatcher |
| Best for | Instant repo audit & offline sharing | Tracking fixes over time with runtime proof |

## Quick start

```sh
cd ui && npm install && npm run build && cd ..
CGO_ENABLED=0 go build -o o11y-blueprint ./cmd/o11y-blueprint

# Quick Scan (offline report.html)
./o11y-blueprint scan examples/checkout-platform \
  --iac examples/checkout-platform/infra-repo \
  --k8s-dump examples/checkout-platform/k8s-dump.json \
  --prom-targets examples/checkout-platform/prom-targets.json \
  --out ./report.html
```

Supports Kubernetes YAML + `--k8s-dump` (including `Node` and `Pod.spec.nodeName` placement), Docker Compose, Terraform, NixOS (`networking.hostName`), Ansible YAML inventories, and Prometheus `--prom-targets` snapshots.

## Workspace Mode

```sh
./o11y-blueprint workspace init
./o11y-blueprint workspace ingest ./examples/checkout-platform \
  --iac ./examples/checkout-platform/infra-repo \
  --k8s-dump ./examples/checkout-platform/k8s-dump.json \
  --prom-targets ./examples/checkout-platform/prom-targets.json
./o11y-blueprint plan --next
./o11y-blueprint serve --port 4173 --mode strict
```

Open `http://127.0.0.1:4173`.

### Execution policies (`strict` | `assisted` | `yolo`)

Configure via `--mode`, `.o11y-blueprint.config.json`, or lock via `O11Y_BLUEPRINT_MODE` (env var always wins):

- **`strict`** *(default)*: Static and snapshot probes only. `/api/dispatch` and live `/api/verify` return `403 Disabled by policy`.
- **`assisted`**: Read-only live verification against allowlisted targets + single-task BYOA worktree dispatch (opens Draft PR after proof gate).
- **`yolo`**: Parallel probing, batch phase dispatch, and auto-verify after ingest.

### Strict verification lifecycle

Work items follow `open` → `in_progress` → `implemented` *(static fix seen, amber "Needs Runtime Proof")* → `resolved` *(only when a runtime `VerificationReceipt` passes)* → `regression` *(auto-reopens if a later scan or check fails)*.

## Export to Grafana Canvas

```sh
./o11y-blueprint export grafana --in examples/checkout-platform/.o11y-blueprint/blueprint.json --out ./grafana
```

## Docker self-hosting

```sh
docker compose run --rm blueprint workspace init
docker compose run --rm blueprint workspace ingest /repo
docker compose up --build
```

---

> Built by the team behind [jiffley.com](https://jiffley.com) - fixed-scope observability & alerting audits and self-hosted private AI setups.
