# o11y-blueprint

A portable agent skill and zero-dependency Node.js 18+ CLI. Map customer journeys across application, runtime infrastructure, and connectivity; see what observability is actually evidenced; keep human corrections and layout separate from discovery.

## Quick start

```sh
node skills/o11y-blueprint/scripts/cli.js all examples/checkout-platform
open examples/checkout-platform/.o11y-blueprint/report.html # or open in any modern browser
node --test test/pipeline.test.js
```

Use the absolute path to `scripts/cli.js` for a target outside this repository. Copy or symlink the entire [skill directory](skills/o11y-blueprint/) into your agent's skill search path (for example `.claude/skills/o11y-blueprint` for Claude Code, `.agents/skills/o11y-blueprint` for Codex, or `.pi/skills/o11y-blueprint` for Pi). It includes its own ESM package marker; no npm install. Ask the agent “Make an o11y blueprint” to refine customer journeys and labels from repo context.

| Artifact under `.o11y-blueprint/` | Purpose |
| --- | --- |
| `blueprint.generated.json` | Rebuilt machine discovery |
| `blueprint.overrides.json` | Human decisions and pins; review and commit this file |
| `blueprint.json` | Merged topology, evidence, scores and gaps |
| `blueprint.probes.json` | Optional latest live observation per link; ignored by Git |
| `report.html` | Offline graph. Export Overrides downloads JSON; put it back in the target repo, then merge, score and build |
| `grafana/grafana-{app,infra,network}.json` | Standalone native Canvas dashboards |

`scan`, `merge`, `score --write`, and `build` can be run separately. `score --min-score 70` exits 2 below the floor, or 1 for invalid input. Pass a saved, scored `blueprint.json` to `--baseline` for score and gap deltas. Matching nodes keep their positions; fresh arrivals stage on the right. The scanner doesn't read or write overrides. It bootstraps a local ignore file so generated reports aren't accidentally committed.

## Try it on a real repository

```sh
CLI=/absolute/path/to/o11y-blueprint/skills/o11y-blueprint/scripts/cli.js
cd /path/to/target-repo
node "$CLI" all .
```

Open `.o11y-blueprint/report.html`. **App** shows calls. **Infra** shows declared workloads, container templates, data stores, and identified hosts. It scores CPU, memory, restarts, and replicas/availability or disk telemetry as applicable. Health probes, limits, and scraping configuration are shown separately. The scanner won't infer pod placement. **Connectivity** shows directed links and their evidence. Kubernetes Services, policies, and gateways are supporting resources, not scored links.

Normal scans never probe anything. For a confirmed target only:

```sh
node "$CLI" probe . --list
node "$CLI" probe . --link '<link-id>' --target 'https://<confirmed-host>/healthz'
node "$CLI" all .
```

The HTTP check resolves the name from this machine and makes one `HEAD` request with no redirects or credentials. HTTPS uses standard certificate verification. A response can establish reachability without proving health (for example, a 405). Only the URL origin is stored, not the path or IP address. The specified URL is an operator-selected target, not automatically verified as the deployed address for the link.

Alternatively, use `probe . --link '<link-id>' --kube-context '<confirmed-context>' --namespace '<namespace>' --service '<service>'` to read EndpointSlice readiness if `kubectl` and access are available. Kubernetes API state doesn't prove pod-to-pod reachability. With no confirmed target the link stays **Not checked live**; missing tools or access leave it **Unknown**. Live checks never earn readiness points.

## Evidence and scope

Discovery is static and heuristic. It recognizes common source and manifest shapes, not arbitrary source semantics, all YAML/HCL variants, rendered Helm or live config. It never renders templates or contacts a cluster. Rendered manifests can be scanned if checked into the target; missing evidence is not proof of missing coverage. The agent supplies business journeys and reviews ambiguous detector results. Applicable checks without coverage evidence score zero; unidentified external runtimes and layers with no assessable subjects aren't scored. For App, a node without detected outgoing calls gets not-applicable trace continuity credit. Empty layers display zero but are excluded from the overall weighted denominator. Criticality weights are 3/2/1 by tier; linked infrastructure/network inherit relevant journey weight.

For a trusted repository, register regex strings in `.o11y-blueprint.config.json`. A custom wrapper match credits that signal only, with a source location. Metric SDKs and tracing wrappers don't automatically prove request counters or edge propagation. Runtime queries need a literal selector binding on the matching metric, such as `container_cpu_usage_seconds_total{container="checkout-api"}`. Bind a Prometheus rule to a specific connection using an `o11y_link` or `connection_id` label with its CLI link ID. After the readiness model changes, create a fresh score baseline before comparing deltas.

```json
{
  "detectors": {
    "logs": ["corpLog\\."],
    "metrics": ["acmeMetrics"],
    "tracing": ["acmeTrace"]
  },
  "weights": { "app": 0.6, "infra": 0.25, "network": 0.15 }
}
```

The report opens with a map and an overview. **Start here** plays a customer journey one step at a time, crossing into infrastructure or network when the journey includes those nodes. Set optional `description` and `step_notes` (a map keyed by node ID) on your journey overrides to tell that story in plain language. Use **Gaps** for remediation and **Inspect** for evidence and related components.

See the [example overrides](examples/checkout-platform/.o11y-blueprint/blueprint.overrides.json) and [agent workflows](skills/o11y-blueprint/SKILL.md). The viewer and exported dashboards can contain internal names and paths, so share them only with the intended audience.

## Grafana

Import the three JSON files via **Dashboards → New → Import** on a Canvas-capable Grafana (JSON shapes target Grafana 11.6). Select **DS_PROMETHEUS** for the Canvas placeholder PromQL and **DS_TESTDATA** for the static scores and gap tables; add a TestData data source if necessary. Replace placeholder metrics/labels with deployed ones. Canvas readings are live placeholders with readiness fallbacks, not a live calculation of the static readiness score. Dashboard links preserve the selected service context; they don't redeploy the blueprint or rewrite its layout.
