// O11y blueprint scanner. Heuristic and file-local; no execution, no
// network. Journeys left empty for an agent (never guessed tiers).
// All node evidence lives inside obs.evidence. Config is exactly
// .o11y-blueprint.config.json; detectors: {logs|metrics|tracing: [regex...]}.
import { readdir, readFile, lstat } from 'node:fs/promises';
import { join, basename, resolve } from 'node:path';
import { detectServices, detectServiceObs, bindAlerts, kindForDest, slug } from './app.js';
import { detectInfra } from './infra.js';
import { detectNetwork } from './network.js';
import { layout } from './layout.js';
import { connectivityAlerts } from '../connectivity.js';
import { loadExternalNodes, mergeNodes, enrichIdentity } from './external.js';
import { loadRuntimeNodes, fuseRuntime, applyRuntimePlacements, disambiguateNamespaces, applyPromTargets } from './runtime.js';
const SKIP_DIRS = new Set(['.git', '.o11y-blueprint', 'node_modules', 'vendor', '.terraform', '.venv', 'dist', 'coverage']);
const MAX_FILE = 2 * 1024 * 1024;
const ALLOW = /\.(mjs|cjs|js|ts|tsx|jsx|py|go|ya?ml|json|tf|conf|sh|toml|md|nix)$/i;
const SECRET_FILE = /(^|\/)(\.env(\..*)?|.*credentials.*|.*secrets?.*|.*\.pem$|.*\.key$|.*\.p12$|.*\.pfx$|id_rsa(\..*)?|id_ed25519(\..*)?|.*\.crt$|.*\.cer$)/i;
async function walk(root, dir, out, excluded = new Set()) {
  let entries; try { entries = await readdir(join(root, dir), { withFileTypes: true }); } catch { return; }
  entries.sort((a, b) => a.name.localeCompare(b.name));
  for (const e of entries) {
    if (SKIP_DIRS.has(e.name)) continue;
    const rel = dir ? `${dir}/${e.name}` : e.name;
    if (excluded.has(resolve(root,rel))) continue;
    if (SECRET_FILE.test(rel)) continue;
    let st; try { st = await lstat(join(root, rel)); } catch { continue; }
    if (st.isSymbolicLink()) continue;
    if (st.isDirectory()) await walk(root, rel, out, excluded);
    else if (st.isFile() && st.size <= MAX_FILE && (ALLOW.test(e.name) || /^(?:Dockerfile|Containerfile)(?:\.[\w-]+)?$/i.test(e.name))) {
      try {
        const buf = await readFile(join(root, rel));
        if (buf.includes(0)) continue;
        out.push({ path: rel, content: buf.toString('utf8') });
      } catch { /* unreadable: skip */ }
    }
  }
}
const CONFIG_PATH = '.o11y-blueprint.config.json';
async function loadConfig(root) {
  try {
    const p = join(root,CONFIG_PATH), st = await lstat(p);
    if (!st.isFile() || st.size > MAX_FILE) throw new Error('expected a regular config file under 2 MiB');
    const config = JSON.parse(await readFile(p, 'utf8'));
    if (!config || Array.isArray(config) || typeof config !== 'object') throw new Error('expected an object');
    return config;
  }
  catch (e) { if (e.code === 'ENOENT') return {}; throw new Error(`Invalid config ${CONFIG_PATH}: ${e.message}`); }
}
function compileDetectors(config) {
  const raw = config.detectors;
  if (raw === undefined) return {};
  if (!raw || typeof raw !== 'object' || Array.isArray(raw) || Object.keys(raw).some(k => !['logs','metrics','tracing'].includes(k))) throw new Error(`Invalid detectors in ${CONFIG_PATH}: expected an object with logs/metrics/tracing arrays of regex strings`);
  const out = {};
  for (const signal of ['logs', 'metrics', 'tracing']) {
    if (raw[signal] === undefined) continue;
    if (!Array.isArray(raw[signal])) throw new Error(`Invalid detectors.${signal} in ${CONFIG_PATH}: expected an array of regex strings`);
    out[signal] = raw[signal].map((d, i) => {
      if (typeof d !== 'string') throw new Error(`Invalid detectors.${signal}[${i}] in ${CONFIG_PATH}: expected a regex string`);
      try { return new RegExp(d); } catch (e) { throw new Error(`Invalid detector regex in detectors.${signal}[${i}] of ${CONFIG_PATH}: ${JSON.stringify(d)}: ${e.message}`); }
    });
  }
  return out;
}
function dedupNodes(nodes) {
  const byId = new Map();
  for (const n of nodes) {
    if (byId.has(n.id)) {
      const ex = byId.get(n.id);
      for (const s of n.source_files) if (!ex.source_files.includes(s)) ex.source_files.push(s);
      ex.source_files.sort();
      for (const r of n.runs_on || []) if (!ex.runs_on.includes(r)) ex.runs_on.push(r);
      for (const [k, v] of Object.entries(n.obs || {})) if (v === true && !ex.obs[k]) { ex.obs[k] = true; if (n.obs.evidence?.[k]) ex.obs.evidence[k] = n.obs.evidence[k]; }
      for (const [k, v] of Object.entries(n.obs?.evidence || {})) if (!ex.obs.evidence[k]) ex.obs.evidence[k] = v;
    } else byId.set(n.id, n);
  }
  return [...byId.values()].sort((a, b) => a.id.localeCompare(b.id));
}
export async function scan(root, options = {}) {
  if (!options || typeof options !== 'object' || Array.isArray(options)) throw new Error('scan options must be an object with optional iac, k8sDump, promTargets');
  if (options.iac !== undefined && !Array.isArray(options.iac)) throw new Error('scan option iac must be an array of local paths');
  if (options.k8sDump !== undefined && typeof options.k8sDump !== 'string') throw new Error('scan option k8sDump must be a local file path');
  const config = await loadConfig(root);
  const detectors = compileDetectors(config || {});
  const files = [];
  const excluded=new Set((options.iac ?? []).map(p=>resolve(p)).filter(p=>p!==resolve(root)));
  await walk(root, '', files,excluded);
  const services = detectServices(files);
  const appNodes = services.map(s => ({
    id: s.id, label: s.name, description: `${s.framework} service ${s.name}`, service: slug(s.name),
    kind: s.framework, zone: s.framework === 'worker' ? 'Background processing' : 'Application services', pos: { x: 0, y: 0, w: 180, h: 120 }, pinned: false,
    source_files: s.source_files, runs_on: [], identity: { name: s.id, labels: { app: s.id } },
    obs: detectServiceObs(s.srcFiles, detectors, bindAlerts(s, files), s.files),
  }));
  const fileByPath = new Map(files.map(f => [f.path, f]));
  let infraNodes = dedupNodes(detectInfra(files,services));
  let netNodes = dedupNodes(detectNetwork(files));
  let ext = { counts: { iac_files: 0 } };
  if (options.iac !== undefined) { ext = await loadExternalNodes(options.iac, root); infraNodes = mergeNodes(infraNodes, ext.infra); netNodes = mergeNodes(netNodes, ext.network); for (const f of ext.files) fileByPath.set(f.path, f); }
  enrichIdentity([...infraNodes, ...netNodes], fileByPath);
  let runtimeInfo = null;
  if (options.k8sDump !== undefined) { runtimeInfo = await loadRuntimeNodes(options.k8sDump); infraNodes = disambiguateNamespaces(applyRuntimePlacements(fuseRuntime(infraNodes, runtimeInfo.nodes.filter(n => n.kind !== 'service' && n.id.startsWith('infra-'))), runtimeInfo.placements)); netNodes = disambiguateNamespaces(fuseRuntime(netNodes, runtimeInfo.nodes.filter(n => !n.id.startsWith('infra-')))); }
  if (options.promTargets !== undefined) await applyPromTargets([...infraNodes, ...netNodes], options.promTargets);
  // runs_on: app -> infra workload matching name or label app/name.
  for (const s of services) {
    const app = appNodes.find(a => a.id === s.id);
    const matched = infraNodes.filter(n => n._names.includes(s.id) || n._labels?.app === s.id || n._labels?.name === s.id || n._labels?.service === s.id || n.identity?.name === s.id || n.identity?.labels?.app === s.id || n.identity?.labels?.['app.kubernetes.io/name'] === s.id);
    app.runs_on = matched.filter(n=>n.runtime?.type!=='template' && n.runtime?.type!=='host').map(n=>n.id);
    if (matched.some(n=>n.runtime?.type==='template')) app.built_from=matched.filter(n=>n.runtime?.type==='template').map(n=>n.id);
  }
  const edges = []; const seen = new Set();
  const addEdge = (e) => {
    const key = `${e.from}|${e.to}|${e.protocol || ''}`;
    if (seen.has(key)) return; seen.add(key);
    edges.push({ ...e, id: `edge-${slug(e.from)}-${slug(e.to)}-${slug(e.protocol || 'call')}` });
  };
  const appByName = new Map(); for (const n of appNodes) appByName.set(n.id, n);
  const infraByName = new Map(); for (const n of infraNodes) { for (const nm of n._names) infraByName.set(nm, n); if (n.identity?.name) infraByName.set(n.identity.name, n); }
  const netByName = new Map(); for (const n of netNodes) for (const nm of n._names) netByName.set(nm, n);
  const extSeen = new Map();
  const externalNode = (kind, serviceName, destKey) => {
    const key = `${kind}:${slug(destKey || serviceName)}`;
    if (!extSeen.has(key)) {
      const node = { id: `infra-${kind}-${slug(destKey || serviceName)}`, label: `${kind} ${destKey || serviceName}`, description: `External ${kind} dependency ${destKey || serviceName} of ${serviceName}`, service: slug(destKey || serviceName), kind, zone: 'default', pos: { x: 0, y: 0, w: 180, h: 120 }, pinned: false, source_files: [], runs_on: [], obs: { cpu_metrics:false, memory_metrics:false, restart_metrics:false, replica_metrics:false, availability_metrics:false, filesystem_metrics:false, evidence: {} }, runtime: { type:'external', platform:'external', containers:[] }, _names: [slug(destKey || serviceName), String(destKey || serviceName).toLowerCase()], _labels: {} };
      extSeen.set(key, node); infraNodes.push(node);
    }
    return extSeen.get(key);
  };
  const resolveDest = (call) => {
    const d = call.dest;
    const segMatch = d.split('.').find(seg => appByName.has(slug(seg)) && slug(seg) !== '__root__');
    if (segMatch && appByName.has(slug(segMatch))) return appByName.get(slug(segMatch));
    if (appByName.has(slug(d))) return appByName.get(slug(d));
    if (infraByName.has(d)) return infraByName.get(d);
    if (infraByName.has(slug(d))) return infraByName.get(slug(d));
    return null;
  };
  const matches = (selector,labels) => Object.keys(selector ?? {}).length > 0 &&
    Object.entries(selector).every(([k,v]) => labels?.[k] === v);
  const netViaFor = (target) => {
    const names = new Set([target.id,target.service,...(target._names ?? [])]);
    const workloads = [target,...infraNodes.filter(n => (target.runs_on ?? []).includes(n.id))];
    const netServices = netNodes.filter(n => n.kind === 'service' &&
      (n._names.some(name => names.has(name)) || workloads.some(w => matches(n._selector,w._labels))));
    return netNodes.filter(n => netServices.includes(n) ||
      (n.kind === 'networkpolicy' && netServices.some(s => matches(n._selector,s._selector)))).map(n => n.id);
  };
  for (const s of services) {
    const done = new Set();
    for (const call of s.calls) {
      const key = `${call.dest}|${kindForDest(call)}`;
      if (done.has(key)) continue; done.add(key);
      const target = resolveDest(call) || externalNode(kindForDest(call), s.name, call.dest);
      addEdge({ from: s.id, to: target.id, protocol: kindForDest(call), trace_propagated: call.trace_propagated, ...(call.endpoint ? { endpoint:call.endpoint } : { connection_unbound:true }), network_via: netViaFor(target), evidence: call.trace_propagated ? { trace_propagated: call.evidence, link: call.evidence } : { link: call.evidence } });
    }
  }
  // Workload -> host placement edges in the Infra layer.
  const infraIds = new Set(infraNodes.map(n => n.id));
  for (const n of infraNodes) {
    for (const targetId of n.runs_on || []) {
      if (infraIds.has(targetId) && targetId !== n.id) {
        addEdge({ from: n.id, to: targetId, protocol: 'runs_on', relation: 'runs_on', trace_propagated: false, network_via: [], evidence: { link: n.runtime?.placement?.source || n.source_files[0] } });
      }
    }
  }
  // Native network edges only between actual nodes.
  for (const n of netNodes) {
    if (n.kind === 'ingress' || n.kind === 'gateway' || n.kind === 'httproute') {
      for (const b of n._backends || []) {
        const svc = netByName.get(b); const tls = n._backendTls?.[b];
        if (svc?.kind === 'service') addEdge({ from: n.id, to: svc.id, protocol: 'http', trace_propagated: false, ...(tls ? { tls } : {}), network_via: [], evidence: { link: n._backendEvidence?.[b] } });
        else { const target = infraByName.get(b) || appByName.get(slug(b)); if (target) addEdge({ from: n.id, to: target.id, protocol: 'http', trace_propagated: false, ...(tls ? { tls } : {}), network_via: [], evidence: { link:n._backendEvidence?.[b] } }); }
      }
    }
    if (n.kind === 'networkpolicy' && n._selector) {
      for (const svc of netNodes) {
        if (svc.kind === 'service' && svc._selector && matches(n._selector,svc._selector)) {
          addEdge({ from: n.id, to: svc.id, protocol: 'network', relation: 'policy_support', trace_propagated: false, network_via: [], evidence: { link: n._resourceEvidence } });
        }
      }
    }
  }
  for (const n of [...appNodes, ...infraNodes, ...netNodes]) { delete n._names; delete n._labels; delete n._hosts; delete n._selector; delete n._backends; delete n._backendEvidence; delete n._resourceEvidence; delete n._backendTls; delete n._namespace; }
  const layerOf = new Map();
  for (const n of appNodes) layerOf.set(n.id, 'app');
  for (const n of infraNodes) layerOf.set(n.id, 'infra');
  for (const n of netNodes) layerOf.set(n.id, 'network');
  const layers = {
    app: { nodes: dedupNodes(appNodes), edges: [] },
    infra: { nodes: dedupNodes(infraNodes), edges: [] },
    network: { nodes: dedupNodes(netNodes), edges: [] },
  };
  for (const e of edges) layers[layerOf.get(e.from) || 'app'].edges.push(e);
  for (const l of Object.values(layers)) { const s = new Set(); l.edges = l.edges.filter(e => s.has(e.id) ? false : (s.add(e.id), true)); }
  layout(layers);
  const blueprint = { version: '1.0', project: (typeof config.project === 'string' && config.project) || basename(root.replace(/\/+$/, '')) || 'app', journeys: [], layers, connectivity_alerts:connectivityAlerts([...files,...(ext.files ?? [])]) };
  if (options.iac !== undefined || options.k8sDump !== undefined || options.promTargets !== undefined) blueprint.sources = { ...(options.iac !== undefined ? { iac: (ext.aliases || []).map(a => a.alias), iac_files: ext.counts?.iac_files ?? 0 } : {}), ...(options.k8sDump !== undefined ? { k8sDump: runtimeInfo.virtualPath, dump_items: runtimeInfo.count } : {}), ...(options.promTargets !== undefined ? { promTargets: Array.isArray(options.promTargets) ? options.promTargets.map(p => `prometheus/${basename(p)}`) : `prometheus/${basename(options.promTargets)}` } : {}) };
  if (Object.hasOwn(config,'weights')) blueprint.weights = config.weights;
  return blueprint;
}
export default scan;
