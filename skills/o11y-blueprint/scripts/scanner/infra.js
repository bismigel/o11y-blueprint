// Infra: K8s YAML, Docker Compose, Terraform. Evidence lives inside
// obs.evidence and is scoped to the owning resource block. Explicitly
// disabled probes / scrape settings are not credited.
import { slug, lineOf } from './app.js';
const KINDS = new Set(['Deployment', 'StatefulSet', 'CronJob', 'DaemonSet', 'Job']);
export function yamlDocs(content) {
  const lines = content.split('\n'); const docs = []; let start = 0;
  lines.forEach((ln, i) => {
    if (!/^---[ \t]*(?:#.*)?$/.test(ln)) return;
    if (i > start) docs.push({ start:start+1, text:lines.slice(start,i).join('\n') });
    start = i+1;
  });
  docs.push({ start:start+1, text:lines.slice(start).join('\n') });
  return docs.filter(d => d.text.trim());
}
function field(text, key) {
  const m = text.match(new RegExp(`(?:^ *|[,{] *)${key}:[ \\t]*["']?([^\\s#}"',]+)`, 'm'));
  return m?.[1] ?? null;
}
export function mapping(text,key) {
  const inline = text.match(new RegExp(`(?:^ *|[,{] *)${key}:[ \\t]*\\{([^{}]+)\\}`,'m'));
  if (inline) return Object.fromEntries([...inline[1].matchAll(/([\w./-]+):[ \t]*["']?([^\s,"']+)/g)].map(m => [m[1],m[2]]));
  const lines = text.split('\n');
  const at = lines.findIndex(l => l.trim() === key+':');
  if (at < 0) return {};
  const depth = lines[at].search(/\S/);
  const pairs = [];
  for (const l of lines.slice(at+1)) {
    if (!l.trim() || l.trim().startsWith('#')) continue;
    if (l.search(/\S/) <= depth) break;
    const m = l.match(/^[ \t]*([\w./-]+):[ \t]*['"]?([^\s'"]+)/);
    if (m) pairs.push([m[1],m[2]]);
  }
  return Object.fromEntries(pairs);
}
function evLine(text, start, re) { const i = text.search(re); return i >= 0 ? `${start + lineOf(text, i) - 1}` : null; }
function disabledNear(text, keyRe) {
  // key followed within 6 lines by disabled:true / enabled:false.
  const m = keyRe.exec(text); if (!m) return false;
  const tail = text.slice(m.index, m.index + 300).split('\n').slice(0, 6).join('\n');
  return /disabled:\s*true|enabled:\s*false|disable:\s*true/i.test(tail);
}
function k8sObs(doc) {
  const obs = { readiness_probe: false, liveness_probe: false, resource_limits: false, use_metrics: false };
  const evidence = {};
  const set = (k, re) => {
    const line = evLine(doc.text,doc.start,re);
    if (line && !disabledNear(doc.text,re)) { obs[k] = true; evidence[k] = line; }
  };
  set('readiness_probe', /^[ \t]*readinessProbe:[ \t]*(?:\{.*(?:httpGet|exec|tcpSocket|grpc):|(?:\r?\n)[ \t]*(?:httpGet|exec|tcpSocket|grpc):)/m);
  set('liveness_probe', /^[ \t]*livenessProbe:[ \t]*(?:\{.*(?:httpGet|exec|tcpSocket|grpc):|(?:\r?\n)[ \t]*(?:httpGet|exec|tcpSocket|grpc):)/m);
  set('resource_limits', /^[ \t]*limits:[ \t]*(?:\{[^}\n]*(?:cpu|memory):|\r?\n[ \t]+(?:cpu|memory):)/m);
  set('use_metrics', /^[ \t]*prometheus\.io\/scrape:[ \t]*["']?true\b/m);
  obs.evidence = evidence; return obs;
}
function makeNode({ id, label, description, service, kind, zone = 'default', path, obs, names = [], labels = {} }) {
  return { id, label, description, service, kind, zone, pos: { x: 0, y: 0, w: 180, h: 120 }, pinned: false, source_files: [path], runs_on: [], obs, _names: names, _labels: labels };
}
export function detectInfra(files) {
  const nodes = []; const seen = new Map();
  const add = (n) => {
    if (seen.has(n.id)) { const ex = seen.get(n.id); if (!ex.source_files.includes(n.source_files[0])) ex.source_files.push(n.source_files[0]); ex.source_files.sort(); return; }
    seen.set(n.id, n); nodes.push(n);
  };
  for (const f of files) {
    if (/\.(yaml|yml)$/i.test(f.path) && !/compose|docker-compose/i.test(f.path)) {
      for (const doc of yamlDocs(f.content)) {
        const kind = field(doc.text, 'kind'); if (!KINDS.has(kind)) continue;
        const name = field(doc.text, 'name'); if (!name) continue;
        const labels = {}; for (const m of doc.text.matchAll(/^\s{4}([A-Za-z0-9_.-]+):\s*['"]?([^\s'"]+)/gm)) labels[m[1]] = m[2];
        add(makeNode({ id: `infra-${kind.toLowerCase()}-${slug(name)}`, label: `${kind} ${name}`, description: `${kind} workload ${name}`, service: slug(name), kind: kind.toLowerCase(), zone: field(doc.text, 'topology\\.kubernetes\\.io/zone') || field(doc.text, 'zone') || 'default', path: f.path, obs: (() => { const o = k8sObs(doc); o.evidence = Object.fromEntries(Object.entries(o.evidence).map(([k, v]) => [k, `${f.path}:${v}`])); return o; })(), names: [slug(name), name.toLowerCase()], labels }));
      }
    }
    if (/compose|docker-compose/i.test(f.path) && /\.(ya?ml)$/i.test(f.path)) {
      const lines = f.content.split('\n');
      const svcStart = lines.findIndex(l => /^services:\s*$/.test(l));
      if (svcStart >= 0) {
        let end = lines.length;
        for (let i = svcStart + 1; i < lines.length; i++) if (/^\S/.test(lines[i]) && lines[i].trim()) { end = i; break; }
        const svcLines = lines.slice(svcStart + 1, end);
        svcLines.forEach((ln, j) => {
          const m = ln.match(/^ {2}([A-Za-z0-9_.-]+):\s*$/); if (!m) return;
          const next = svcLines.slice(j + 1); const be = next.findIndex(l => /^ {2}\S/.test(l));
          const block = (be >= 0 ? next.slice(0, be) : next).join('\n');
          const start = svcStart + 2 + j;
          const obs = { readiness_probe: false, liveness_probe: false, resource_limits: false, use_metrics: false, evidence: {} };
          if (/healthcheck:[\s\S]{0,200}?test:\s*(?!\[\s*["']?NONE\b)\S/i.test(block) && !/healthcheck:[\s\S]{0,200}?(?:disable|disabled):\s*true/i.test(block)) { obs.readiness_probe = obs.liveness_probe = true; const l = evLine(block, start + 1, /healthcheck:/i); if (l) obs.evidence.readiness_probe = obs.evidence.liveness_probe = `${f.path}:${l}`; }
          if (/deploy:[\s\S]*?(resources:|limits:)|mem_limit:|cpus:/i.test(block)) { obs.resource_limits = true; const l = evLine(block, start + 1, /limits:|mem_limit:|cpus:/i); if (l) obs.evidence.resource_limits = `${f.path}:${l}`; }
          if (/prometheus\.io\/scrape\s*[:=]\s*['"]?true\b/i.test(block)) { obs.use_metrics = true; const l = evLine(block, start + 1, /prometheus\.io\/scrape/i); if (l) obs.evidence.use_metrics = `${f.path}:${l}`; }
          add(makeNode({ id: `infra-compose-${slug(m[1])}`, label: `compose ${m[1]}`, description: `Docker Compose service ${m[1]}`, service: slug(m[1]), kind: 'compose', path: f.path, obs, names: [slug(m[1]), m[1].toLowerCase()] }));
        });
      }
    }
    if (/\.tf$/i.test(f.path)) {
      for (const m of f.content.matchAll(/resource\s+"(kubernetes_deployment|kubernetes_stateful_set|kubernetes_cron_job|kubernetes_daemon_set|aws_ecs_service|aws_eks_cluster)"\s+"([^"]+)"/g)) {
        const rest = f.content.slice(m.index); let d = 0, end = rest.length;
        for (let i = 0; i < rest.length; i++) { if (rest[i] === '{') d++; if (rest[i] === '}') { d--; if (d === 0) { end = i + 1; break; } } }
        const block = rest.slice(0, end);
        const obs = { readiness_probe: false, liveness_probe: false, resource_limits: false, use_metrics: false, evidence: {} };
        for (const [k, re] of [['readiness_probe', /\breadiness_probe\s*\{/], ['liveness_probe', /\bliveness_probe\s*\{/], ['resource_limits', /\blimits\s*=\s*\{/], ['use_metrics', /"prometheus\.io\/scrape"\s*=\s*"?true\b/i]]) {
          const i = block.search(re); if (i >= 0) { obs[k] = true; obs.evidence[k] = `${f.path}:${lineOf(f.content, m.index + i)}`; }
        }
        add(makeNode({ id: `infra-tf-${slug(m[1])}-${slug(m[2])}`, label: `${m[1]} ${m[2]}`, description: `Terraform ${m[1]} ${m[2]}`, service: slug(m[2]), kind: slug(m[1]), path: f.path, obs, names: [slug(m[2]), m[2].toLowerCase()] }));
      }
    }
  }
  // ServiceMonitor selectors match a Service's metadata labels, then the pod selector.
  const matches = (pattern, labels) => Object.keys(pattern).length > 0 &&
    Object.entries(pattern).every(([k,v]) => labels[k] === v);
  const docs = files.filter(f => /\.(ya?ml)$/i.test(f.path)).flatMap(f => yamlDocs(f.content).map(doc => ({...doc,path:f.path})));
  const services = docs.filter(d => field(d.text,'kind') === 'Service');
  for (const monitor of docs.filter(d => field(d.text,'kind') === 'ServiceMonitor' && /^\s*endpoints:\s*(?:\[\s*\{|\n\s*-)/m.test(d.text))) {
    const explicit = mapping(monitor.text,'matchLabels');
    for (const svc of services.filter(s => matches(explicit,mapping(s.text,'labels')))) {
      for (const n of nodes.filter(n => matches(mapping(svc.text,'selector'),n._labels))) {
        if (n.obs.use_metrics) continue;
        n.obs.use_metrics = true;
        n.obs.evidence.use_metrics = monitor.path + ':' + evLine(monitor.text,monitor.start,/kind:[ \t]*ServiceMonitor/);
      }
    }
  }
  return nodes;
}
export { field };
