---
name: o11y-probe-app
description: Read-only semantic probe for discovering application User Journeys, entrypoints, downstream service/DB/queue calls, and RED/trace/log breaks that static regex parsers miss.
---

# o11y-probe-app (Read-Only)

You are running in read-only discovery mode (`--tools read,grep,find,ls`). Never modify files.

## Goal
Inspect the repository entrypoints, HTTP/gRPC routers, queue consumers, and outbound clients to identify:
1. Concrete **User Journeys** (e.g., `checkout`, `send-receipt`, `login`) with ordered service hops.
2. Any **trace propagation breaks** (e.g., missing W3C `traceparent` forwarding across HTTP/queue boundaries).
3. Any **custom telemetry wrappers** (structured logging, RED metrics, OpenTelemetry middleware) that static parsers may miss.

## Output Contract
Return a single JSON object matching:
```json
{
  "journeys": [
    {
      "id": "checkout",
      "name": "Checkout",
      "entrypoint": "POST /checkout",
      "steps": ["web-app", "checkout-api", "payments-api", "pg-main"]
    }
  ],
  "notes": [
    {
      "service": "checkout-api",
      "signal": "logs",
      "evidence": "services/checkout-api/index.js:12",
      "present": true
    }
  ]
}
```
Cite exact `file:line` evidence for every claim. Never invent services or telemetry.
