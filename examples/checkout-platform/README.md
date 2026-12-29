# Checkout platform fixture

Sample (not deployed) observability fixture. Ideal journeys:

1. **Checkout** (primary): `web-app` -> `fetch('http://checkout-api/...')` -> `checkout-api` -> `fetch('http://payments-api/...')` (propagating `traceparent`) and writes to `pg-main` / enqueues to `redis-queue`.
2. **Send receipt**: `checkout-api` enqueues on `redis-queue`; `notification-worker` (Python consumer) pops and sends receipts.

Files: `services/*` Express/Python source, `k8s/*` Deployments/StatefulSets/Services/Ingress/NetworkPolicy/ServiceMonitors, `prometheus/rules.yaml` alerts, `network/main.tf` illustrative Terraform, `.o11y-blueprint.config.json` detectors, `.o11y-blueprint/blueprint.overrides.json` committable overrides sample.

Intentional gaps: notification-worker has no probes/limits/scrape annotation; payments-api has no ServiceMonitor; no TLS-expiry alert (monitored externally).
