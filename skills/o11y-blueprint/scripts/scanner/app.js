// App-layer detection. Heuristic, file-local only. Observability credit
// requires a real signal in the owning service's files (or a bound alert
// block); imports, README mentions and bare "slo" words are not proof.
// Detector regexes from .o11y-blueprint.config.json (logs/metrics/tracing)
// set only their own signal, never rate/errors/duration/trace continuity.
export function slug(s) { return String(s || '').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '') || 'app'; }
export function lineOf(content, idx) { return content.slice(0, idx).split('\n').length; }
export const SRC_EXT = /\.(mjs|cjs|js|ts|tsx|jsx|py|go)$/i;
const HIGH_CARD = /\b(user[_-]?id|request[_-]?id|email|session[_-]?id|ip[_-]?address|client[_-]?ip|trace[_-]?id|span[_-]?id|phone|username|token)\b/i;
const LOW_CARD = new Set(['status','method','route','service','env','environment','namespace','pod','region','zone','instance','job','version','framework','protocol','kind','level','severity','host','cluster','deployment','handler','endpoint','operation','status_code','statuscode','code']);
const FRAMEWORKS = [
  { name: 'express', re: /(?:require\(['"]express['"]\)|from\s+['"]express['"]|import\s+[^'"]*from\s+['"]express['"])/ },
  { name: 'fastapi', re: /from\s+fastapi\s+import|import\s+fastapi\b/ },
  { name: 'flask', re: /from\s+flask\s+import|import\s+flask\b/ },
  { name: 'go-net-http', re: /"net\/http"/ },
];
// Real entry points only: registered routes or worker consumers/handlers.
const ROUTE_RE = /(?:\b\w+\.(?:get|post|put|patch|delete|use|route|all|options|head)\s*\(|@\w+\.(?:get|post|put|patch|delete|route|api_route)\s*\(|@\w+\.route\s*\(|(?:\.(?:HandleFunc|Handle)\s*\(|mux\.Handle|router\.Handle|http\.HandleFunc)|@app\.(?:get|post|route)|(?:\b\w+\.HandleFunc\s*\())/;
const WORKER_RE = /\.(?:blpop|brpop|xreadgroup|receive_message)\s*\(|(?:\.consume\s*\(|\.onMessage\s*\(|\.subscribe\s*\(|consume\s*\(|KafkaConsumer|Channel\.Consume|celery\.task|@task|Worker\s*\(|on\s*\(\s*['"]message['"]|handler\s*:\s*|export\s+(?:async\s+)?function\s+\w*[Hh]andler|func\s+\w*[Hh]andler\s*\()/;
function hasEntry(srcFiles) { return srcFiles.some(f => ROUTE_RE.test(f.content) || WORKER_RE.test(f.content)); }
// Metric definitions with label lists.
function metricDefs(files) {
  const defs = [];
  for (const f of files) {
    const lines = f.content.split('\n');
    lines.forEach((ln, i) => {
      if (/(?:\bnew\s+(?:\w+\.)?|\b(?:prometheus_client|prometheus)\.|\b)(Counter|Histogram|Gauge|Summary)\s*\(/.test(ln) && !/^\s*(?:\/\/|#)/.test(ln)) {
        const start = ln.search(/\b(?:Counter|Histogram|Gauge|Summary)\s*\(/);
        const span = collectSpan([ln.slice(start), ...lines.slice(i+1,i+8)], 0);
        defs.push({ path: f.path, line: i + 1, block: span });
      }
    });
  }
  return defs;
}
function firstHit(files, re) {
  for (const f of files) { const m = re.exec(f.content); if (m) return `${f.path}:${lineOf(f.content, m.index)}`; }
  return null;
}
function applyDetectors(files, detectors) {
  // detectors: {logs:[RegExp], metrics:[], tracing:[]}; per-service src lines.
  const out = {};
  for (const [signal, res] of Object.entries(detectors || {})) {
    for (const re of res) {
      re.lastIndex = 0;
      for (const f of files) {
        if (!SRC_EXT.test(f.path)) continue;
        re.lastIndex = 0;
        const m = re.exec(f.content);
        if (m) { out[signal] = `${f.path}:${lineOf(f.content, m.index)}`; break; }
      }
      if (out[signal]) break;
    }
  }
  return out;
}
export function detectServiceObs(files, detectors, boundAlerts, serviceFiles = files) {
  const obs = { rate: false, errors: false, duration: false, logs: false, error_rate: false, latency: false, runbook_url: false, slo_defined: false, cardinality_risk: false, cardinality_safe: false };
  const evidence = {};
  const set = (k, hit) => { if (hit && !obs[k]) { obs[k] = true; evidence[k] = hit; } };
  const defs = metricDefs(files);
  const requestCounter = defs.find(d => /Counter\s*\(/i.test(d.block) && /(http|request)[_-]?(requests?|total|count)/i.test(d.block));
  set('rate', requestCounter ? `${requestCounter.path}:${requestCounter.line}` : null);
  const errorCounter = defs.find(d => /Counter/i.test(d.block) && /(error|errors)[_-]?(total|count)/i.test(d.block));
  set('errors', errorCounter ? `${errorCounter.path}:${errorCounter.line}` : null);
  // Duration only from a duration/latency-named histogram, not any Histogram.
  const durHist = defs.find(d => /Histogram/i.test(d.block) && /(duration|latency)[_-]?(seconds|histogram|bucket|total)/i.test(d.block));
  set('duration', durHist ? `${durHist.path}:${durHist.line}` : null);
  set('logs', firstHit(files, /\b(?:pino|winston\.createLogger|structlog\.get_logger|zap\.New(?:Production|Development)|slog\.NewJSONHandler)\s*\(|\b(?:logger|log)\.(?:info|warn|error|debug)\s*\(\s*\{|\b(?:print|logging\.\w+)\s*\(\s*json\.dumps\s*\(\s*\{/));
  set('metrics', firstHit(files, /(?:prom-client|prometheus_client|@opentelemetry\/metrics|prometheus\.New(?:Counter|Histogram)|datadog|statsd\.)/i));
  set('tracing', firstHit(files, /(?:@opentelemetry\/|from\s+opentelemetry|go\.opentelemetry\.io|dd-trace|ddtrace|tracer\.startSpan)/i));
  // Structured SLO definition, not a mention of "SLO".
  for (const f of serviceFiles) {
    if (/\.(ya?ml|json)$/i.test(f.path) && /(?:\bkind:\s*(?:SLO|ServiceLevelObjective)\b|^slo:\s*$)/im.test(f.content)
        && /\b(?:objective|target|budget|sli)\s*:/i.test(f.content)) {
      set('slo_defined', firstHit([f], /slo|ServiceLevelObjective/i));
    }
  }
  for (const a of boundAlerts || []) {
    const rb = a.text.search(/\brunbook_url:\s*['"]?https?:\/\//i);
    if (rb >= 0) set('runbook_url', `${a.path}:${a.line + lineOf(a.text,rb) - 1}`);
    const expr = a.text.split(/^\s*(?:for|labels|annotations):/m)[0];
    if (/(?:latency|duration|histogram_quantile)/i.test(expr)) set('latency', `${a.path}:${a.line}`);
    if (/(?:error.?rate|errors?_total|5\.\.)/i.test(expr)) set('error_rate', `${a.path}:${a.line}`);
  }
  // Cardinality risk from metric label definitions with high-card names.
  for (const d of defs) {
    if (/label/i.test(d.block) && (HIGH_CARD.test(d.block) || /\b(?:url|path|raw_url)\b/i.test(d.block))) { set('cardinality_risk', `${d.path}:${d.line}`); break; }
  }
  // Cardinality safe: explicit low-card labels AND bounded-value evidence.
  if (!obs.cardinality_risk && defs.length) {
    const bounded = files.some(f => /(?:enum\s+\w+|const\s+\w*(?:LABELS?|ALLOWED|ALLOWLIST|WHITELIST|VALUES)\w*\s*[:=]\s*\[|new\s+Set\(|\ballowlist\b|\bwhitelist\b|bounded\s+labels?)/i.test(f.content));
    const explicitLow = defs.some(d => {
      const m = d.block.match(/label(?:Names|s)?\s*[:=]\s*\[([^\]]*)\]/i);
      if (!m) return false;
      const names = [...m[1].matchAll(/['"]([A-Za-z_][\w-]*)['"]/g)].map(x => x[1].toLowerCase().replace(/-/g, '_'));
      return names.length > 0 && names.every(n => LOW_CARD.has(n));
    });
    if (bounded && explicitLow) {
      const d = defs.find(d => /labels?\s*[:=]\s*\[/i.test(d.block)) || defs[0];
      set('cardinality_safe', `${d.path}:${d.line}`);
    }
  }
  // Custom detectors: capability signals only.
  for (const [signal, hit] of Object.entries(applyDetectors(files, detectors))) {
    if (signal === 'logs' || signal === 'metrics' || signal === 'tracing') { obs[signal] = true; evidence[signal] = hit; }
  }
  obs.evidence = evidence;
  return obs;
}
// --- Outbound calls: per-line candidates, destination resolved per call ---
const CALL_START = /(?:\bfetch\s*\(|\baxios\.(?:get|post|put|patch|delete|request)\s*\(|\brequests\.(?:get|post|put|patch|delete|request)\s*\(|\burllib\.request\.urlopen\s*\(|\bhttp\.NewRequest(?:WithContext)?\s*\(|\.get\s*\(\s*['"]https?:|\.post\s*\(\s*['"]https?:)/;
const CLIENT_START = [
  ['postgres', /\b(?:new\s+(?:pg\.)?Pool|new\s+(?:pg\.)?Client|psycopg(?:2)?\.connect|pgx\.Connect)\s*\(/],
  ['redis', /\b(?:new\s+Redis|(?:redis\.)?createClient|redis\.Redis|redis\.NewClient)\s*\(/],
  ['mongo', /\b(?:new\s+MongoClient|mongoose\.connect|MongoClient|mongo\.Connect)\s*\(/],
  ['mysql', /\b(?:mysql2?\.(?:createPool|createConnection)|pymysql\.connect)\s*\(/],
  ['kafka', /\b(?:new\s+Kafka|KafkaProducer|KafkaConsumer)\s*\(/],
  ['rabbitmq', /\b(?:amqplib\.connect|pika\.BlockingConnection|amqp\.Dial)\s*\(/],
  ['sqs', /\b(?:new\s+SQSClient|boto3\.client\s*\(\s*['"]sqs['"])/],
  ['grpc', /\b(?:grpc\.(?:Dial|NewClient|insecure_channel|secure_channel)|new\s+\w+Stub)\s*\(/],
];
function collectSpan(lines, start) {
  let depth = 0, seenOpen = false, end = start;
  for (let i = start; i < Math.min(lines.length, start + 6); i++) {
    for (const ch of lines[i]) { if (ch === '(') { depth++; seenOpen = true; } else if (ch === ')') depth--; }
    end = i;
    if (seenOpen && depth <= 0) break;
    if (i > start && !/,\s*$/.test(lines[i]) && !/\(\s*$/.test(lines[i])) break;
  }
  return lines.slice(start, end + 1).join('\n');
}
function parsedEndpoint(value) {
  const u = new URL(value), host = u.hostname.toLowerCase(), scheme = u.protocol.slice(0,-1);
  if (!host) throw new Error('no host');
  const port = u.port ? Number(u.port) : scheme==='https' ? 443 : scheme==='http' ? 80 : null;
  return { dest:host, port, scheme, endpoint:{ host, scheme, ...(port ? { port } : {}) } };
}
function resolveDest(span, varValues) {
  const url = span.match(/['"`]([a-z][a-z0-9+.-]*:\/\/[^'"`\s]+)['"`]/i);
  if (url) { try { return parsedEndpoint(url[1]); } catch { /* fall through */ } }
  const host = span.match(/\b(?:hostname|host)\s*[:=]\s*['"]([A-Za-z0-9_.-]+)['"]/i) ??
    span.match(/\(\s*['"]([A-Za-z0-9_.-]+)(?::(\d+))?['"]/);
  if (host) { const port = host[2] ? Number(host[2]) : (span.match(/\bport\s*[:=]\s*(\d+)/)?.[1] ? Number(span.match(/\bport\s*[:=]\s*(\d+)/)[1]) : null); return { dest: host[1].toLowerCase(), port, scheme: null, endpoint: port ? { host: host[1].toLowerCase(), port } : { host: host[1].toLowerCase() } }; }
  const ident = span.match(/(?:fetch|axios\.\w+|requests\.\w+|urlopen|NewRequest)\s*\(\s*([A-Za-z_][\w.]*)/);
  if (ident && varValues[ident[1]]) {
    const v = varValues[ident[1]];
    try { return parsedEndpoint(v); } catch { return { dest:v.split(/[:\/]/)[0].toLowerCase(), port:null, scheme:null }; }
  }
  return null;
}
function propagates(span) {
  // Only copied trace headers / injected carrier on this call. Never
  // x-request-id, inbound extract, or SDK import alone.
  return /(?:\bheaders\s*:\s*\{[\s\S]*?['"]?(?:traceparent|x-b3-traceid)['"]?\s*:|\bpropagation\.inject\s*\(|\bpropagator\.inject\s*\()/i.test(span)
    && !/propagation\.extract/i.test(span.split('inject')[0] || '');
}
function detectCalls(files) {
  const calls = [];
  for (const f of files) {
    if (!SRC_EXT.test(f.path)) continue;
    const lines = f.content.split('\n');
    const varValues = {};
    for (const ln of lines) {
      const m = ln.match(/(?:const|let|var|)\s*([A-Za-z_]\w*)\s*[:=]\s*['"`](https?:\/\/[^'"`]+)['"`]/);
      if (m) varValues[m[1]] = m[2];
      const m2 = ln.match(/([A-Za-z_]\w*)\s*[:=]\s*['"`]([A-Za-z0-9_-]+\.[A-Za-z0-9_.-]+)['"`]/);
      if (m2 && !varValues[m2[1]]) varValues[m2[1]] = m2[2];
    }
    for (const [i, ln] of lines.entries()) {
      if (/^\s*(?:\/\/|#|\/\*|\*)/.test(ln)) continue;
      const candidates = [[null,CALL_START], ...CLIENT_START];
      for (const [client, re] of candidates) {
        const start = ln.search(re);
        if (start < 0) continue;
        const span = collectSpan([ln.slice(start), ...lines.slice(i+1,i+6)], 0);
        if (client === 'postgres' && /\bnew\s+Client/.test(span) && !/from ['"]pg['"]|require\(['"]pg['"]\)/.test(f.content)) continue;
        const dest = resolveDest(span, varValues);
        if (!dest && !client) continue;
        calls.push({ ...dest, dest:dest?.dest ?? client, protocol:client, trace_propagated: !client && propagates(span), ...(dest?.endpoint ? { endpoint: dest.endpoint } : {}), evidence: `${f.path}:${i + 1}` });
      }
    }
  }
  return calls;
}
export function detectServices(files) {
  const groups = new Map();
  for (const f of files) {
    const parts = f.path.split('/');
    const dir = /^(services|apps)$/.test(parts[0]) && parts.length > 2 ? parts.slice(0,2).join('/') + '/' : '';
    if (!groups.has(dir)) groups.set(dir, []);
    groups.get(dir).push(f);
  }
  const services = [];
  for (const [groupDir, group] of groups) {
    const srcFiles = group.filter(f => SRC_EXT.test(f.path));
    const fw = FRAMEWORKS.find(fr => srcFiles.some(f => fr.re.test(f.content)));
    const worker = srcFiles.some(f => WORKER_RE.test(f.content));
    if ((!fw && !worker) || !hasEntry(srcFiles)) continue;
    const pkg = group.find(f => f.path === 'package.json');
    const name = groupDir.split('/')[1] || pkg?.content.match(/"name"\s*:\s*"([^"]+)"/)?.[1].split('/').pop() || 'app';
    services.push({
      id: slug(name), name, framework: fw?.name ?? 'worker', srcFiles, groupDir, files: group,
      source_files: srcFiles.map(f => f.path), calls: detectCalls(srcFiles),
    });
  }
  return services;
}

// Scope alert credit to a single named rule and an exact service selector or directory.
export function bindAlerts(service, allFiles) {
  const bound = [];
  for (const f of allFiles) {
    if (!/\.(ya?ml)$/i.test(f.path)) continue;
    const rules = [...f.content.matchAll(/^[ \t]*(?:-[ \t]*)?alert:[ \t]*[^\n]+/gm)];
    for (const [i, m] of rules.entries()) {
      const body = f.content.slice(m.index, rules[i+1]?.index ?? f.content.length).split(/^---\s*$/m)[0];
      const label = body.match(/\bservice[ \t]*[:=][ \t]*["']?([A-Za-z0-9_-]+)/)?.[1];
      const ownDir = !!service.groupDir && f.path.startsWith(service.groupDir);
      if (label === service.id || (!label && ownDir)) bound.push({ path:f.path,text:body,line:lineOf(f.content,m.index) });
    }
  }
  return bound;
}
export function kindForDest(call) {
  if (call.protocol) return call.protocol;
  const d = call.dest;
  if (/\b(kafka|broker)/.test(d) || call.port === 9092) return 'kafka';
  if (/\b(rabbit|amqp|mq)\b/.test(d) || call.port === 5672) return 'rabbitmq';
  if (/\b(redis|cache)/.test(d) || call.port === 6379) return 'redis';
  if (/\b(mongo)/.test(d) || call.port === 27017) return 'mongo';
  if (/\b(postgres|pg)\b/.test(d) || call.port === 5432 || /postgres/i.test(call.scheme || '')) return 'postgres';
  if (/\b(mysql)/.test(d) || call.port === 3306) return 'mysql';
  if (/\b(sqs|queue)/.test(d)) return 'sqs';
  if (/\bgrpc\b/.test(d)) return 'grpc';
  return 'http';
}
