// Fix snippets are starting points, deliberately not claimed to be verified patches.
const app = [
  ['rate',10,'Measure request rate','Without a request count, you cannot tell whether traffic stopped or grew.', 'requests.inc({ method: req.method, route: req.route.path }); // use the route template'],
  ['errors',10,'Count failed requests','A service can keep accepting traffic while silently failing requests.', 'errors.inc({ route: req.route.path }); // call on the error path'],
  ['duration',10,'Record request duration','Customers can experience slow responses without triggering an error.', 'duration.observe({ route: req.route.path }, elapsedSeconds); // observe a histogram'],
  ['logs',5,'Emit structured logs','Structured events make failures searchable by service and operation.', 'logger.error({ event: "request_failed", operation: "checkout" }, "Request failed");'],
  ['error_rate',10,'Page on elevated error rate','A sustained failure may otherwise go unnoticed.', '- alert: HighErrorRate\n  expr: sum(rate(http_errors_total[5m])) / clamp_min(sum(rate(http_requests_total[5m])), 1) > 0.05\n  for: 10m'],
  ['latency',10,'Alert on high latency','A slow journey can be effectively unavailable to customers.', '- alert: HighRequestLatency\n  expr: histogram_quantile(0.95, sum by (le) (rate(http_request_duration_seconds_bucket[5m]))) > 0.5\n  for: 10m'],
  ['runbook_url',5,'Link alerts to a runbook','Responders need an agreed starting point during an incident.', 'annotations:\n  runbook_url: https://runbooks.example.invalid/service-investigation'],
  ['slo_defined',10,'Define a service-level objective','An explicit target distinguishes a degraded customer journey from normal noise.', 'name: request-success\nobjective: 99.9\nwindow: 30d\nsli: successful requests / total requests'],
  ['cardinality_risk',10,'Bound metric label values','Unique user IDs or raw paths make metrics expensive and can hide actionable signals.', 'const labels = { route: req.route.path, method: req.method }; // never use user_id or req.originalUrl'],
];
const infra = [
  ['readiness_probe',25,'Add a readiness probe','Traffic can reach a workload before it is ready to serve.', 'readinessProbe:\n  httpGet: { path: /readyz, port: 8080 }\n  periodSeconds: 5'],
  ['liveness_probe',20,'Add a liveness probe','A stuck process can appear healthy until someone restarts it.', 'livenessProbe:\n  httpGet: { path: /healthz, port: 8080 }\n  periodSeconds: 10'],
  ['resource_limits',25,'Set workload resource limits','One workload can starve its neighbors or be evicted unexpectedly.', 'resources:\n  requests: { cpu: 100m, memory: 128Mi }\n  limits: { cpu: 500m, memory: 256Mi }'],
  ['use_metrics',30,'Configure workload metrics scraping','Operators cannot correlate resource or runtime pressure with customer impact.', 'metadata:\n  annotations:\n    prometheus.io/scrape: "true"\n    prometheus.io/port: "8080"'],
];
const network = [
  ['tls_expiry_alert',35,'Alert before TLS certificates expire','An expired certificate can take an otherwise healthy service offline.', '- alert: TLSCertificateExpiring\n  expr: probe_ssl_earliest_cert_expiry - time() < 14 * 86400\n  for: 15m'],
  ['access_logs',35,'Enable network access logs','Without access logs, operators cannot distinguish application failures from traffic delivery failures.', 'access_log /var/log/nginx/access.log combined;'],
  ['flow_logs',30,'Enable network flow logs','Traffic denied or lost between services can be invisible from application logs.', 'resource "aws_flow_log" "vpc" {\n  vpc_id               = aws_vpc.main.id\n  traffic_type         = "ALL"\n  log_destination_type = "s3"\n  log_destination      = aws_s3_bucket.network_logs.arn\n}'],
];
export const RULES = { app, infra, network };
export const TRACE = ['trace_propagated',20,'Propagate trace context on this call','Missing context breaks the end-to-end trace, hiding where the journey slowed or failed.', 'const headers = {};\npropagation.inject(context.active(), headers);\nawait fetch(url, { headers });'];

export function fixFor(rule, node, edge) {
  const [id,,,,fallback] = rule;
  const kind = node.kind ?? '';
  if (kind === 'compose-service' || kind === 'compose') {
    if (id === 'readiness_probe' || id === 'liveness_probe') return 'healthcheck:\n  test: ["CMD", "curl", "-f", "http://localhost:8080/healthz"]\n  interval: 10s\n  timeout: 3s\n  retries: 3';
    if (id === 'resource_limits') return 'mem_limit: 256m\ncpus: 0.5';
  }
  if (id === 'access_logs' && /(?:^|-)aws_|load.balance/i.test(kind)) return 'access_logs {\n  bucket  = aws_s3_bucket.lb_logs.id\n  enabled = true\n}';
  if (id === 'access_logs' && kind === 'ingress') return 'metadata:\n  annotations:\n    nginx.ingress.kubernetes.io/enable-access-log: "true"';
  const python = /fastapi|flask|python/.test(kind);
  const go = /(?:^|-)go(?:-|$)/.test(kind);
  if (id === 'logs' && python) return 'logger.error("request_failed", operation="checkout")  # configure structlog JSON rendering';
  if (id === 'logs' && go) return 'slog.ErrorContext(ctx, "request failed", "operation", "checkout") // use a JSONHandler';
  if (id === 'trace_propagated' && edge?.protocol === 'grpc') {
    if (go) return 'grpc.NewClient(addr, grpc.WithStatsHandler(otelgrpc.NewClientHandler()))';
    if (python) return 'from opentelemetry.instrumentation.grpc import GrpcInstrumentorClient\nGrpcInstrumentorClient().instrument()';
    return '// Initialize GrpcInstrumentation before importing @grpc/grpc-js.\nregisterInstrumentations({ instrumentations: [new GrpcInstrumentation()] });';
  }
  if (id === 'trace_propagated' && ['kafka','rabbitmq','redis','sqs'].includes(edge?.protocol)) {
    return python
      ? 'from opentelemetry.propagate import inject\ncarrier = {}\ninject(carrier)\n# Encode carrier in message headers/attributes; extract it on the consumer.'
      : 'const carrier = {};\npropagation.inject(context.active(), carrier);\n// Encode carrier in message headers/attributes; call propagation.extract on consumer.';
  }
  if (id === 'trace_propagated' && python) return 'from opentelemetry.propagate import inject\nheaders = {}\ninject(headers)\nrequests.get(url, headers=headers)';
  if (id === 'trace_propagated' && go) return 'otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(req.Header))\nresp, err := client.Do(req.WithContext(ctx))';
  if (python && ['rate','errors','duration','cardinality_risk'].includes(id)) return 'from prometheus_client import Counter, Histogram\nrequests = Counter("http_requests_total", "Requests", ["route"])\nduration = Histogram("http_request_duration_seconds", "Duration", ["route"])\n# At request completion, use the route template and count failures separately.';
  if (go && ['rate','errors','duration','cardinality_risk'].includes(id)) return 'requests.WithLabelValues(routeTemplate).Inc()\nduration.WithLabelValues(routeTemplate).Observe(elapsed.Seconds())\n// Register the CounterVec/HistogramVec and count failed responses separately.';
  return fallback;
}
