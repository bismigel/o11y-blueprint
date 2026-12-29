# o11y-blueprint

An interactive App, Infra, and Network blueprint that scores observability gaps, tracks fixes, and compiles to Grafana Canvas.

[Live demo](https://bismigel.github.io/o11y-blueprint/) · [Agent skill](skills/o11y-blueprint/SKILL.md) · [Apache 2.0](LICENSE)

| | Quick Scan | Workspace Mode |
|---|---|---|
| Runtime | Node.js 18+, no dependencies | Node.js 22+ with built-in SQLite |
| Output | Offline `report.html`, merged graph, Grafana JSON | Persistent multi-repo graph, score history, checklist, local web server |
| Use it for | Understanding a repo or a customer journey | Tracking fixes and verifying what changed over time |

## Quick start

Clone this repository. Copy or symlink the entire `skills/o11y-blueprint` directory into `.claude/skills/`, `.agents/skills/` (Codex), or `.pi/skills/` in your target repo. Ask the agent **“Make an o11y blueprint”** to refine the customer journeys, or run the CLI directly:

```sh
CLI=/absolute/path/to/o11y-blueprint/skills/o11y-blueprint/scripts/cli.js
node "$CLI" all /path/to/app
```

Open `/path/to/app/.o11y-blueprint/report.html`. **App** shows calls, **Infra** shows runtime declarations and telemetry, and **Connectivity** shows directed paths and their evidence. **Start here** walks through a customer journey. **Roadmap** lets you stage checklist edits for export. The scanner won't invent nodes, pod placement, or monitor coverage. Missing evidence isn't proof that telemetry doesn't exist elsewhere.

### Fuse a separate deployment repo and snapshots

```sh
node "$CLI" all /path/to/app \
  --iac /path/to/gitops --iac /path/to/terraform \
  --k8s-dump /path/to/k8s-dump.json \
  --prom-targets /path/to/prom-targets.json
```

These are local inputs. For Kubernetes, use a pre-collected read-only `kubectl get deploy,sts,svc,ing,netpol -o json` snapshot; for Prometheus, a saved `/api/v1/targets` response. Use sources from the same intended environment. Static Helm templates are heuristic; use rendered manifests when you need accurate values. Scrape health proves target state in the supplied snapshot, not that specific metrics were collected. Relative evidence prefixes identify external inputs. GitOps manifests, snapshots, and generated reports can contain internal names; only publish fixtures or reviewed data.

The graph counts affected upstream journeys and direct fan-in. **SPOF** means shared dependency with a critical visibility gap, not proof that the service has no redundancy. **Blind paths** are bounded examples of consecutive observability gaps, not an exhaustive outage forecast.

### Optional live checks

Normal scans never contact endpoints. If you own or are authorized to check a confirmed health URL:

```sh
node "$CLI" probe /path/to/app --list
node "$CLI" probe /path/to/app --link '<link-id>' --target 'https://<confirmed-host>/healthz'
node "$CLI" all /path/to/app
```

This performs name resolution and one `HEAD` request with certificate verification, no redirects or credentials. Alternatively supply `--kube-context CTX --namespace NS --service NAME` instead of `--target` to read EndpointSlice readiness. Results are scoped to the CLI machine or Kubernetes API; neither proves pod-to-pod reachability. Missing access is unknown, and live results do not earn readiness points.

## Workspace Mode

From a directory where you want to keep the workspace (not necessarily any of the scanned repos):

```sh
node "$CLI" workspace init                       # optionally pass a scored blueprint.json
node "$CLI" workspace ingest /path/to/app --iac /path/to/gitops
node "$CLI" workspace ingest /path/to/another-app
node "$CLI" tasks list --status open --spof-only
node "$CLI" tasks update '<gap-key>' --status in_progress --owner 'platform'
node "$CLI" tasks export --format csv
node "$CLI" serve --port 4173
```

Open `http://127.0.0.1:4173`. Ingest replaces the selected repo's contribution, not the whole workspace. Subsequent ingests remember its external input paths. The checklist preserves ownership and milestones, verifies resolved gaps on re-scan, and reopens regressions. Keep the workspace DB private: it stores graph history, checklist metadata, and local input paths. The built-in server is single-user, loopback-only by default, and should not be exposed directly to the internet.

### Docker self-hosting

From this repository, with Docker Compose installed:

```sh
docker compose run --rm blueprint workspace init
docker compose run --rm blueprint workspace ingest /repo
docker compose up --build
```

The example repo is mounted read-only at `/repo`. Set `O11Y_REPO` to another local path for both ingest and serve; the named volume at `/data` retains the workspace database. Compose maps port 4173 to the host loopback interface.

## Overrides, config, and Grafana

- Commit `.o11y-blueprint/blueprint.overrides.json` for journey descriptions, pins, evidence-backed manual corrections (with reasons), and dismissals. Scans never overwrite it. Generated artifacts, probes, and SQLite stay ignored.
- `.o11y-blueprint.config.json` can declare custom detector regexes (`logs`, `metrics`, `tracing`) and layer weights (`app`, `infra`, `network`). Wrapper evidence only credits the matching signal.
- Create a fresh scored baseline when the readiness model changes. Use `all --baseline <previous-blueprint.json>` for incremental comparisons.

```sh
node "$CLI" export grafana /path/to/app/.o11y-blueprint/blueprint.json \
  -o /path/to/app/.o11y-blueprint/grafana/
```

Import all three Canvas dashboards. Select `DS_PROMETHEUS` and `DS_TESTDATA` for the placeholders and static tables; replace placeholder PromQL for your deployment.

## Develop

```sh
node --test test/pipeline.test.js
node skills/o11y-blueprint/scripts/cli.js all examples/checkout-platform --iac examples/checkout-platform/infra-repo --k8s-dump examples/checkout-platform/k8s-dump.json --prom-targets examples/checkout-platform/prom-targets.json
mkdir -p ./_site
cp examples/checkout-platform/.o11y-blueprint/report.html ./_site/index.html
```

---

> Built by the team behind [jiffley.com](https://jiffley.com) - fixed-scope observability & alerting audits and self-hosted private AI setups.
