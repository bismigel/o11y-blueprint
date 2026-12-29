// Network: K8s Ingress/Service/NetworkPolicy/Gateway/HTTPRoute,
// Nginx/Envoy, Terraform LB/SG/TLS/DNS. Evidence inside obs.evidence,
// scoped to the owning block; `access_log off` / disabled settings are
// not credited.
import { slug, lineOf, bindAlerts } from './app.js';
import { yamlDocs, field, mapping } from './infra.js';
const KINDS = new Set(['Ingress', 'Service', 'NetworkPolicy', 'Gateway', 'HTTPRoute']);
function netObs(text, start, path) {
  const obs = { tls_expiry_alert: false, access_logs: false, flow_logs: false, evidence: {} };
  const set = (k, re, disabled = false) => { if (re.test(text) && !disabled) { obs[k] = true; const i = text.search(re); if (i >= 0) obs.evidence[k] = `${path}:${start + lineOf(text, i) - 1}`; } };
  set('tls_expiry_alert', /(?:alert:\s*[^\n]*(?:TLS|Cert)[^\n]*(?:Expir|Renew)|\bprobe_ssl_earliest_cert_expiry\b)/i);
  set('access_logs', /(?:access_log\s+(?!off\b)[^;\n]+;|enable-access-log:\s*["']?true\b|access_logs\s*\{[^}]*enabled\s*=\s*true|access_log:\s*\n\s*-\s*name:)/i);
  set('flow_logs', /(?:resource\s+"aws_flow_log"\s+"[^"]+"|flow[_-]?logs?[_-]?enabled\s*[:=]\s*true)/i);
  return obs;
}
function makeNode({ id, label, description, service, kind, path, obs, names = [], extra = {} }) {
  return { id, label, description, service, kind, zone: 'default', pos: { x: 0, y: 0, w: 180, h: 120 }, pinned: false, source_files: [path], runs_on: [], obs, _names: names, ...extra };
}
export function detectNetwork(files) {
  const nodes = []; const seen = new Map();
  const add = (n) => { if (seen.has(n.id)) { const ex = seen.get(n.id); if (!ex.source_files.includes(n.source_files[0])) ex.source_files.push(n.source_files[0]); for (const [k, v] of Object.entries(n.obs)) if (v === true && !ex.obs[k]) { ex.obs[k] = true; if (n.obs.evidence[k]) ex.obs.evidence[k] = n.obs.evidence[k]; } for (const [k, v] of Object.entries(n.obs.evidence)) if (!ex.obs.evidence[k]) ex.obs.evidence[k] = v; return; } seen.set(n.id, n); nodes.push(n); };
  for (const f of files) {
    if (/\.(ya?ml)$/i.test(f.path) && !/compose|docker-compose/i.test(f.path)) {
      for (const doc of yamlDocs(f.content)) {
        const kind = field(doc.text, 'kind'); if (!KINDS.has(kind)) continue;
        const name = field(doc.text, 'name'); if (!name) continue;
        const extra = {
          _resourceEvidence: `${f.path}:${doc.start + lineOf(doc.text,doc.text.search(/kind:/)) - 1}`,
          _hosts: [...doc.text.matchAll(/host:\s*([^\s]+)/g)].map(m => m[1].toLowerCase()),
        };
        if (kind === 'Service' || kind === 'NetworkPolicy') extra._selector = mapping(doc.text,kind === 'Service' ? 'selector' : 'matchLabels');
        const backendPattern = kind === 'Ingress'
          ? /\bservice:\s*(?:\{\s*|[\r\n]+\s*)name:\s*['"]?([A-Za-z0-9_.-]+)/g
          : kind === 'HTTPRoute' ? /\bbackendRefs:\s*\n\s*-\s*name:\s*['"]?([A-Za-z0-9_.-]+)/g : null;
        if (backendPattern) {
          extra._backendEvidence = Object.fromEntries([...doc.text.matchAll(backendPattern)].map(m => [slug(m[1]), `${f.path}:${doc.start + lineOf(doc.text,m.index) - 1}`]));
          extra._backends = Object.keys(extra._backendEvidence);
          const bp = doc.text.match(/backend-protocol:\s*["']?(HTTPS|HTTP)\b/i);
          if (bp) extra._backendTls = Object.fromEntries(extra._backends.map(b => [b, bp[1].toUpperCase() === 'HTTPS' ? 'yes' : 'no']));
        }
        add(makeNode({ id: `net-${kind.toLowerCase()}-${slug(name)}`, label: `${kind} ${name}`, description: `${kind} ${name}`, service: slug(name), kind: kind.toLowerCase(), path: f.path, obs: netObs(doc.text, doc.start, f.path), names: [slug(name), name.toLowerCase()], extra }));
      }
    }
    if (/\.(conf)$/i.test(f.path) && /server\s*\{|listener\s*\{/.test(f.content) || /nginx|envoy/i.test(f.path) && /\.(ya?ml|conf)$/i.test(f.path)) {
      const name = slug(f.path.replace(/\.[^.]+$/, '').split('/').pop());
      add(makeNode({ id: `net-proxy-${name}`, label: name, description: `Proxy config ${f.path}`, service: name, kind: 'proxy', path: f.path, obs: netObs(f.content, 1, f.path), names: [name], extra: { _hosts: [...f.content.matchAll(/server_name\s+([^\s;]+)/g)].map(m => m[1].toLowerCase()) } }));
    }
    if (/\.tf$/i.test(f.path)) {
      for (const m of f.content.matchAll(/resource\s+"(aws_lb|aws_alb|aws_lb_listener|aws_lb_target_group|aws_security_group|aws_acm_certificate|aws_route53_zone|aws_route53_record|aws_network_acl|aws_flow_log)"\s+"([^"]+)"/g)) {
        const rest = f.content.slice(m.index); let d = 0, end = rest.length;
        for (let i = 0; i < rest.length; i++) { if (rest[i] === '{') d++; if (rest[i] === '}') { d--; if (d === 0) { end = i + 1; break; } } }
        const block = rest.slice(0, end);
        const kind = m[1] === 'aws_flow_log' ? 'flow-logs' : /route53/.test(m[1]) ? 'dns' : /security_group|network_acl/.test(m[1]) ? 'security-group' : /acm/.test(m[1]) ? 'tls' : 'load-balancer';
        add(makeNode({ id: `net-tf-${slug(m[1])}-${slug(m[2])}`, label: `${m[1]} ${m[2]}`, description: `Terraform ${m[1]} ${m[2]}`, service: slug(m[2]), kind, path: f.path, obs: netObs(block, lineOf(f.content, m.index), f.path), names: [slug(m[2]), m[2].toLowerCase()] }));
      }
    }
  }
  const candidates = files.filter(f => /\bprobe_ssl_earliest_cert_expiry\b|\bcertificate_expiration_timestamp_seconds\b/.test(f.content));
  for (const n of nodes) {
    if (!['ingress','gateway','load-balancer','proxy','tls'].includes(n.kind)) continue;
    const rule = bindAlerts({id:n.service},candidates).find(a =>
      /\b(?:probe_ssl_earliest_cert_expiry|certificate_expiration_timestamp_seconds)\b[\s\S]*?<\s*\d/.test(a.text.split(/^\s*(?:for|labels|annotations):/m)[0]));
    if (rule) {
      n.obs.tls_expiry_alert = true;
      n.obs.evidence.tls_expiry_alert = rule.path + ':' + rule.line;
    }
  }
  return nodes;
}
