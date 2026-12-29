import { isIP } from 'node:net';
import { located, owns, reasoned } from './schema.js';

export const LINK_SIGNALS = ['reachability_metrics', 'latency_metrics', 'tls_expiry_alert', 'dns_monitoring'];
const LABEL = /[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?/i;
export function literalHost(value) {
  if (typeof value !== 'string' || value.length > 253) return false;
  const host = value.replace(/^\[|\]$/g, '');
  return !!isIP(host) || new RegExp(`^${LABEL.source}\\.?$`).test(host) && !host.includes('..');
}

function endpointOf(edge) {
  const p = edge.endpoint;
  if (!p || !literalHost(p.host)) return undefined;
  return {
    host: p.host,
    ...(typeof p.scheme === 'string' && /^[a-z][a-z0-9+.-]*$/.test(p.scheme) ? { scheme: p.scheme } : {}),
    ...(Number.isInteger(p.port) && p.port > 0 && p.port <= 65535 ? { port: p.port } : {}),
  };
}

function emptySignals() { return { ...Object.fromEntries(LINK_SIGNALS.map(s => [s,false])), evidence:{} }; }

export const linkIdentity = l => JSON.stringify([l.id,l.from,l.to,l.protocol,l.tls,l.endpoint ?? null]);

export function deriveConnectivity(layers, alerts = [], edgeOverrides = {}, probes = {}) {
  const links = [];
  for (const layer of ['app','network']) for (const edge of layers[layer].edges) {
    // Associations and unbound SDK/client constructors are not established traffic paths.
    if (edge.relation === 'policy_support' || !located(edge.evidence?.link) || edge.connection_unbound) continue;
    const endpoint = endpointOf(edge);
    if (layer === 'app' && !endpoint) continue;
    const dns = !!endpoint && !isIP(endpoint.host.replace(/^\[|\]$/g,''));
    const scheme = endpoint?.scheme ?? edge.protocol;
    const tls = ['yes','no'].includes(edge.tls) ? edge.tls : scheme === 'https' || /^(?:grpcs|rediss|amqps|tls)$/.test(scheme) ? 'yes' :
      // 'http' on a generic backend edge is not a declared cleartext setting.
      endpoint?.scheme === 'http' ? 'no' : 'unknown';
    const obs = emptySignals();
    const evidence = Array.isArray(edge.evidence.link) ? edge.evidence.link[0] : edge.evidence.link;
    const o = owns(edgeOverrides,edge.id) && edgeOverrides[edge.id];
    for (const signal of LINK_SIGNALS) {
      const binding = alerts.find(a => a?.id === edge.id && a.signal === signal && located(a.evidence));
      if (binding) { obs[signal] = true; obs.evidence[signal] = binding.evidence; }
      if (reasoned(o) && typeof o.obs?.[signal] === 'boolean') {
        obs[signal] = o.obs[signal]; delete obs.evidence[signal];
        (obs.reasons ??= {})[signal] = o.reason.trim();
      }
    }
    const candidate = owns(probes,edge.id) && probes[edge.id];
    const link = { id:edge.id, from:edge.from, to:edge.to, scope:layer,
      protocol:endpoint?.scheme === 'https' ? 'https' : edge.protocol, tls, dns, network_via:[...edge.network_via],
      provenance:layer === 'network' ? 'declared' : 'discovered', evidence, obs,
      ...(endpoint ? { endpoint } : {}),
      ...(typeof edge.tls_reason === 'string' ? { tls_reason:edge.tls_reason } : {}),
    };
    if (candidate && candidate.link_identity === linkIdentity(link)) link.live = structuredClone(candidate);
    links.push(link);
  }
  return { links };
}

// Look for specific Prometheus expressions on rules explicitly associated with one edge.
// A broad scrape config, a matching URL elsewhere, and a manual one-shot probe do not count.
export function connectivityAlerts(files) {
  const rules = [];
  for (const file of files.filter(f => /\.ya?ml$/i.test(f.path))) {
    const entries = [...file.content.matchAll(/^[ \t]*(?:-[ \t]*)?(?:alert|record):[ \t]*[^\n]+/gm)];
    for (const [i,start] of entries.entries()) {
      const body = file.content.slice(start.index,entries[i+1]?.index ?? file.content.length).split(/^---\s*$/m)[0];
      const id = body.match(/\b(?:o11y_link|connection_id)[ \t]*[:=][ \t]*['"]?([\w.-]+)/)?.[1];
      if (!id) continue;
      const match = body.match(/^[ \t]*expr:[ \t]*([^\n]*(?:\n(?![ \t]*(?:labels|annotations|for):)[^\n]+)*)/m);
      if (!match) continue;
      const expr = match[1];
      for (const [signal,re] of [
        ['reachability_metrics',/\b(?:probe_success|probe_http_status_code|tcp_probe_success)\b/],
        ['latency_metrics',/\b(?:probe_duration_seconds|probe_http_duration_seconds|probe_tcp_duration_seconds)\b/],
        ['tls_expiry_alert',/\b(?:probe_ssl_earliest_cert_expiry|certificate_expiration_timestamp_seconds)\b/],
        ['dns_monitoring',/\b(?:probe_dns_query_succeeded|probe_dns_lookup_time_seconds|probe_dns_duration_seconds)\b/],
      ]) {
        if (!re.test(expr) || (signal==='tls_expiry_alert' && (!/^[ \t]*(?:-[ \t]*)?alert:/m.test(body) || !/[<>]/.test(expr)))) continue;
        const at = start.index + match.index + match[0].indexOf(expr) + expr.search(re);
        rules.push({ id,signal,evidence:`${file.path}:${file.content.slice(0,at).split('\n').length}` });
      }
    }
  }
  return rules;
}
