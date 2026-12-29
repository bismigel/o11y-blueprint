import { lstat, readFile } from 'node:fs/promises';
import { basename } from 'node:path';
import { slug, lineOf } from './app.js';
import { INFRA_METRICS } from './infra.js';
const KINDS = new Map([['Deployment','infra'],['StatefulSet','infra'],['DaemonSet','infra'],['Job','infra'],['CronJob','infra'],['Node','infra'],['Pod','placement'],['ReplicaSet','meta'],['Service','network'],['Ingress','network'],['NetworkPolicy','network']]);
const MAX_FILE = 2 * 1024 * 1024;
async function readNamed(path, label, virtualPrefix) {
  let st; try { st = await lstat(path); } catch (e) { throw new Error(`Cannot read ${label} ${basename(path)}: ${e.message}`); }
  if (st.isSymbolicLink() || !st.isFile()) throw new Error(`${label} ${basename(path)} must be a regular file`);
  if (st.size > MAX_FILE) throw new Error(`${label} ${basename(path)} exceeds 2 MiB`);
  const content = await readFile(path, 'utf8');
  if (content.includes('\0')) throw new Error(`${label} ${basename(path)} contains binary data`);
  return { content, virtualPath: `${virtualPrefix}/${basename(path)}` };
}
function findLine(content, from, needle) {
  const i = content.indexOf(needle, from); return i >= 0 ? lineOf(content, i) : null;
}
export async function loadK8sDump(path) {
  const { content, virtualPath } = await readNamed(path, 'Kubernetes dump', 'runtime');
  let data; try { data = JSON.parse(content); } catch (e) { throw new Error(`Invalid Kubernetes dump ${basename(path)}: ${e.message} (expected a kubectl get --output=json List)`); }
  if (!data || typeof data !== 'object' || Array.isArray(data) || data.kind !== 'List' || !Array.isArray(data.items)) throw new Error(`Invalid Kubernetes dump ${basename(path)}: expected an object with kind "List" and an items array`);
  let cursor = 0; const items = [];
  for (let idx = 0; idx < data.items.length; idx++) {
    const item = data.items[idx];
    if (!item || typeof item !== 'object' || Array.isArray(item)) throw new Error(`Invalid Kubernetes dump ${basename(path)}: items[${idx}] must be an object`);
    const kind = item.kind, md = item.metadata;
    if (!KINDS.has(kind)) throw new Error(`Unsupported kind in Kubernetes dump ${basename(path)}: ${JSON.stringify(kind)} at items[${idx}] (supported: ${[...KINDS.keys()].join(', ')})`);
    if (!md || typeof md !== 'object' || typeof md.name !== 'string' || !md.name) throw new Error(`Invalid Kubernetes dump ${basename(path)}: items[${idx}] (${kind}) needs metadata.name`);
    const line = findLine(content, cursor, JSON.stringify(md.name)) ?? 1;
    cursor = Math.max(cursor, content.indexOf(JSON.stringify(md.name), cursor) + 1);
    items.push({ ...item, _line: line });
  }
  return { items, virtualPath };
}
function labelsOf(o) { const out = {}; if (o && typeof o === 'object' && !Array.isArray(o)) for (const [k, v] of Object.entries(o)) if (typeof v === 'string') out[k] = v; return out; }
function containersOf(item) {
  const cs = item.spec?.template?.spec?.containers; if (!Array.isArray(cs)) return [];
  return cs.filter(c => c && typeof c === 'object').map(c => ({ ...(typeof c.name === 'string' ? { name: c.name } : {}), ...(typeof c.image === 'string' ? { image: c.image } : {}) }));
}
function infraObs() { const o = { readiness_probe: false, liveness_probe: false, resource_limits: false, use_metrics: false, ...Object.fromEntries(INFRA_METRICS.map(k => [k, false])), evidence: {} }; return o; }
function nodeForItem(item, virtualPath) {
  const kind = item.kind, name = item.metadata.name, ns = typeof item.metadata.namespace === 'string' ? item.metadata.namespace : undefined;
  const ev = `${virtualPath}:${item._line}`;
  const identityLabels = labelsOf(item.metadata.labels);
  const podLabels = labelsOf(item.spec?.template?.metadata?.labels);
  const pick = (src) => Object.fromEntries(Object.entries(src).filter(([k]) => ['app', 'app.kubernetes.io/name'].includes(k)));
  const labels = { ...pick(podLabels), ...pick(identityLabels) };
  if (kind === 'Node') {
    const roles = Object.keys(identityLabels).filter(k => k.startsWith('node-role.kubernetes.io/')).map(k => k.slice('node-role.kubernetes.io/'.length)).filter(Boolean);
    return {
      id: `infra-node-${slug(name)}`, label: name,
      description: roles.length ? `Kubernetes node ${name} (${roles.join(', ')})` : `Kubernetes node ${name}`,
      service: slug(name), kind: 'node', zone: 'default', pos: { x: 0, y: 0, w: 180, h: 120 }, pinned: false,
      source_files: [virtualPath], runs_on: [], obs: infraObs(), discovered_in_runtime: true,
      _names: [slug(name), name.toLowerCase()], _labels: identityLabels,
      identity: { name: slug(name), labels: identityLabels, images: [], hosts: [name.toLowerCase()], selectors: {}, backends: [] },
      runtime: { type: 'host', platform: 'kubernetes', containers: [], source: ev },
    };
  }
  if (kind === 'Deployment' || kind === 'StatefulSet' || kind === 'DaemonSet' || kind === 'Job' || kind === 'CronJob') {
    const obs = infraObs();
    const containers = containersOf(item);
    for (const c of containers) {
      if (c.readinessProbe && typeof c.readinessProbe === 'object' && !obs.readiness_probe) { obs.readiness_probe = true; obs.evidence.readiness_probe = ev; }
      if (c.livenessProbe && typeof c.livenessProbe === 'object' && !obs.liveness_probe) { obs.liveness_probe = true; obs.evidence.liveness_probe = ev; }
      if (c.resources?.limits && Object.keys(c.resources.limits).length && !obs.resource_limits) { obs.resource_limits = true; obs.evidence.resource_limits = ev; }
    }
    const images = containers.map(c => c.image).filter(Boolean);
    const isData = kind === 'StatefulSet' && /postgres|mysql|redis|mongo|mariadb/i.test(images.join(' '));
    const base = { id: `infra-${kind.toLowerCase()}-${slug(name)}`, label: `${kind} ${name}`, description: `${kind} workload ${name} (runtime dump)`, service: slug(name), kind: kind.toLowerCase(), zone: 'default', pos: { x: 0, y: 0, w: 180, h: 120 }, pinned: false, source_files: [virtualPath], runs_on: [], obs, discovered_in_runtime: true, _names: [slug(name), name.toLowerCase()], _labels: { ...identityLabels, ...podLabels }, _namespace: ns, identity: { name: slug(name), ...(ns ? { namespace: ns } : {}), labels, images, hosts: [], selectors: Object.keys(labelsOf(item.spec?.selector?.matchLabels)).length ? { matchLabels: labelsOf(item.spec.selector.matchLabels) } : {}, backends: [] }, runtime: { type: isData ? 'datastore' : 'workload', platform: 'kubernetes', containers, ...(Number.isInteger(item.spec?.replicas) ? { replicas: item.spec.replicas } : {}), source: ev } };
    return base;
  }
  const obs = { tls_expiry_alert: false, access_logs: false, flow_logs: false, evidence: {} };
  const extra = { _resourceEvidence: ev };
  if (kind === 'Service') { extra._selector = labelsOf(item.spec?.selector); }
  if (kind === 'NetworkPolicy') { extra._selector = labelsOf(item.spec?.podSelector?.matchLabels); }
  const hosts = [], backends = [];
  if (kind === 'Ingress') {
    for (const r of item.spec?.rules || []) { if (typeof r.host === 'string') hosts.push(r.host.toLowerCase()); for (const p of r.http?.paths || []) { const n = p.backend?.service?.name; if (typeof n === 'string') backends.push(slug(n)); } }
    if (item.spec?.defaultBackend?.service?.name) backends.push(slug(item.spec.defaultBackend.service.name));
  }
  return { id: `net-${kind.toLowerCase()}-${slug(name)}`, label: `${kind} ${name}`, description: `${kind} ${name} (runtime dump)`, service: slug(name), kind: kind.toLowerCase(), zone: 'default', pos: { x: 0, y: 0, w: 180, h: 120 }, pinned: false, source_files: [virtualPath], runs_on: [], obs, discovered_in_runtime: true, _names: [slug(name), name.toLowerCase()], _hosts: hosts, ...extra, ...(backends.length ? { _backends: [...new Set(backends)], _backendEvidence: Object.fromEntries(backends.map(b => [b, ev])) } : {}), identity: { name: slug(name), ...(ns ? { namespace: ns } : {}), labels: pick(identityLabels), images: [], hosts, selectors: extra._selector ? { ...extra._selector } : {}, backends: [...new Set(backends)] } };
}
export async function loadRuntimeNodes(path) {
  const { items, virtualPath } = await loadK8sDump(path);
  const rsOwner = new Map();
  for (const it of items) {
    if (it.kind !== 'ReplicaSet') continue;
    const ns = typeof it.metadata.namespace === 'string' ? it.metadata.namespace : '';
    const ref = (it.metadata.ownerReferences || []).find(r => r && r.kind === 'Deployment' && typeof r.name === 'string');
    if (ref) rsOwner.set(`${ns}:${it.metadata.name}`, ref.name);
  }
  const placements = [];
  for (const it of items) {
    if (it.kind !== 'Pod') continue;
    const nodeName = typeof it.spec?.nodeName === 'string' ? it.spec.nodeName.trim() : '';
    if (!nodeName || !/^[a-zA-Z0-9][\w.-]*$/.test(nodeName)) continue;
    const ns = typeof it.metadata.namespace === 'string' ? it.metadata.namespace : undefined;
    const ev = `${virtualPath}:${it._line}`;
    const ref = (it.metadata.ownerReferences || []).find(r => r && typeof r.kind === 'string' && typeof r.name === 'string');
    if (!ref) continue;
    let ownerKind = ref.kind.toLowerCase(), ownerName = ref.name;
    if (ref.kind === 'ReplicaSet') {
      const dep = rsOwner.get(`${ns || ''}:${ref.name}`);
      ownerKind = 'deployment';
      ownerName = dep || ref.name.replace(/-[a-z0-9]{5,10}$/, '');
    }
    if (['deployment', 'statefulset', 'daemonset', 'job', 'cronjob'].includes(ownerKind)) {
      placements.push({ kind: ownerKind, name: slug(ownerName), rawName: ownerName.toLowerCase(), ns, nodeName, ev });
    }
  }
  const nodes = items.filter(it => ['infra', 'network'].includes(KINDS.get(it.kind))).map(it => nodeForItem(it, virtualPath));
  return { nodes, placements, virtualPath, count: items.length };
}
export function fuseRuntime(base, runtimeNodes) {
  const key = (n) => `${n.kind}:${(n._names?.[1] || n.service)}:${n._namespace || n.identity?.namespace || ''}`;
  for (const rn of runtimeNodes) {
    const ex = (rn.runtime?.type === 'host'
      ? base.find(n => n.runtime?.type === 'host' && (n.service === rn.service || n._names?.includes(rn.service)))
      : null) || base.find(n => key(n) === key(rn));
    if (!ex) { base.push(rn); continue; }
    if (!ex.source_files.includes(rn.source_files[0])) ex.source_files.push(rn.source_files[0]);
    // Preserve static obs/runtime; fill only missing probe/limit evidence.
    for (const [k, v] of Object.entries(rn.obs)) if (v === true && !ex.obs[k]) ex.obs[k] = true;
    for (const [k, v] of Object.entries(rn.obs.evidence || {})) if (!ex.obs.evidence[k]) ex.obs.evidence[k] = v;
    if (!ex.runtime) ex.runtime = rn.runtime;
  }
  return base;
}
export function applyRuntimePlacements(infraNodes, placements = []) {
  if (!placements.length) return infraNodes;
  const hostByName = new Map();
  for (const n of infraNodes) {
    if (n.runtime?.type !== 'host') continue;
    hostByName.set(n.service, n);
    for (const nm of n._names || []) hostByName.set(nm, n);
  }
  for (const n of infraNodes) {
    if (!['deployment', 'statefulset', 'daemonset', 'job', 'cronjob'].includes(n.kind)) continue;
    const ns = n._namespace || n.identity?.namespace;
    const matched = placements.filter(p => p.kind === n.kind && (p.name === n.service || p.rawName === n.service || n._names?.includes(p.rawName)) && (!p.ns || !ns || p.ns === ns));
    if (!matched.length) continue;
    const nodeNames = [...new Set(matched.map(p => p.nodeName))].sort();
    if (n.runtime) n.runtime.placement = { label: nodeNames.join(', '), source: matched[0].ev };
    for (const hostName of nodeNames) {
      const host = hostByName.get(slug(hostName)) || hostByName.get(hostName.toLowerCase());
      if (host && !n.runs_on.includes(host.id)) n.runs_on.push(host.id);
    }
  }
  return infraNodes;
}
export function disambiguateNamespaces(nodes) {
  const byId = new Map(); for (const n of nodes) { if (!byId.has(n.id)) byId.set(n.id, []); byId.get(n.id).push(n); }
  for (const [id, group] of byId) if (group.length > 1) for (const n of group) { const ns = n._namespace || n.identity?.namespace; n.id = `${id}-${slug(ns || 'default')}`; }
  return nodes;
}
async function loadPromTargets(paths) {
  const out = []; let virtualPath;
  for (const p of paths) { const r = await readNamed(p, 'Prometheus targets snapshot', 'prometheus'); virtualPath = r.virtualPath; let data; try { data = JSON.parse(r.content); } catch (e) { throw new Error(`Invalid Prometheus targets snapshot ${basename(p)}: ${e.message}`); }
    const arr = Array.isArray(data?.data?.activeTargets) ? data.data.activeTargets : Array.isArray(data) ? data : Array.isArray(data?.data) ? data.data : Array.isArray(data?.targets) ? data.targets : null;
    if (!arr) throw new Error(`Invalid Prometheus targets snapshot ${basename(p)}: expected an array or an object with data/targets array`);
    let cursor = 0;
    for (let i = 0; i < arr.length; i++) {
      const t = arr[i]; if (!t || typeof t !== 'object' || Array.isArray(t) || !t.labels || typeof t.labels !== 'object') throw new Error(`Invalid Prometheus targets snapshot ${basename(p)}: targets[${i}] needs a labels object`);
      const entry = Object.entries(t.labels)[0]; const needle = entry ? `${JSON.stringify(entry[0])}: ${JSON.stringify(entry[1])}` : null; const at = needle ? r.content.indexOf(needle, cursor) : -1; const line = at >= 0 ? lineOf(r.content, at) : 1; if (at >= 0) cursor = at + 1;
      out.push({ labels: Object.fromEntries(Object.entries({...t.discoveredLabels,...t.labels}).filter(([, v]) => typeof v === 'string')), health: typeof t.health === 'string' ? t.health : (typeof t.status === 'string' ? t.status : undefined), dropped: t.dropped === true || typeof t.droppedReason === 'string' || typeof t.dropped_reason === 'string', _line: line });
    }
  }
  return { targets: out, virtualPath };
}
function nsOf(labels) { return labels.namespace || labels.__meta_kubernetes_namespace || labels['__meta_kubernetes_pod_namespace']; }
function matchesTarget(node, t) {
  const L = t.labels, ns = nsOf(L);
  const nodeNs = node._namespace || node.identity?.namespace;
  if (ns && nodeNs && ns !== nodeNs) return false;
  const name = node.identity?.name || node.service;
  const appLabels = Object.values(node.identity?.labels || {});
  if (node.runtime?.type === 'host') {
    const instHost = typeof L.instance === 'string' ? L.instance.split(':')[0] : null;
    if (L.node === name || L.nodename === name || L.host === name || instHost === name) return true;
  }
  if (L.service === name) return true;
  if (L.__meta_kubernetes_service_name === name) return true;
  if (L.__meta_kubernetes_pod_label_app && appLabels.includes(L.__meta_kubernetes_pod_label_app) && (L.__meta_kubernetes_pod_owner_name === name || L.owner === name)) return true;
  if (L.pod && appLabels.includes(L.app || L.__meta_kubernetes_pod_label_app || '') && (L.__meta_kubernetes_pod_owner_name === name || L.owner === name)) return true;
  if (L.app && appLabels.includes(L.app) && (L.__meta_kubernetes_pod_owner_name === name || L.owner === name)) return true;
  return false;
}
export async function applyPromTargets(nodes, promTargets) {
  if (promTargets === undefined) return { virtualPath: null, count: 0 };
  const paths = Array.isArray(promTargets) ? promTargets : [promTargets];
  if (paths.some(p => typeof p !== 'string' || !p)) throw new Error('scan option promTargets must be a local file path (or array of paths)');
  const { targets, virtualPath } = await loadPromTargets(paths);
  const supported = nodes.filter(n => (n.runtime && ['workload', 'datastore', 'container', 'host'].includes(n.runtime.type)) || n.kind === 'service');
  for (const n of supported) {
    const matched = targets.filter(t => !t.dropped && matchesTarget(n, t));
    if (matched.some(t => t.health === 'up')) { n.obs.scrape_target = true; n.scrape_status = 'up'; n.obs.evidence.scrape_target = `${virtualPath}:${matched.find(t => t.health === 'up')._line}`; }
    else if (matched.length) { n.obs.scrape_target = false; n.scrape_status = 'down'; n.scrape_source = virtualPath; }
    else { n.obs.scrape_target = false; n.scrape_status = 'missing'; n.scrape_source = virtualPath; n.scrape_missing_reason = 'no matching scrape target in snapshot'; }
  }
  return { virtualPath, count: targets.length };
}
