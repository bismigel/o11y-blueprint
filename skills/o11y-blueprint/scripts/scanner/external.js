import { createHash } from 'node:crypto';
import { lstat, readFile, readdir, realpath } from 'node:fs/promises';
import { basename, join, resolve } from 'node:path';
import { slug, lineOf } from './app.js';
import { detectInfra, yamlDocs, field, mapping } from './infra.js';
import { detectNetwork } from './network.js';
const MAX_FILE = 2 * 1024 * 1024;
const ALLOW = /\.(ya?ml|tf|conf|nix)$/i;
const secretName = /(?:credential|secret|^\.env)/i;
const SKIP_DIRS = new Set(['.git', '.o11y-blueprint', 'node_modules', 'vendor', '.terraform', '.venv', 'dist', 'coverage']);
export const sourceKeyFor = (p) => 'sha256:' + createHash('sha256').update(resolve(p)).digest('hex');
export async function aliasFor(inputPath, used) {
  const base = basename(inputPath);
  let alias = `iac/${base}`;
  if (used.has(alias)) { let i = 2; while (used.has(`iac/${base.replace(/\.[^.]+$/, '')}-${i}.${base.split('.').pop()}`) || used.has(`iac/${base}-${i}`)) i++; alias = `iac/${base.replace(/\.[^.]+$/, '')}-${i}.${base.split('.').pop()}`; if (alias === `iac/${base}`) alias = `iac/${base}-${i}`; }
  used.add(alias); return alias;
}
async function walkExternal(dir, out) {
  let entries; try { entries = await readdir(dir, { withFileTypes: true }); } catch (e) { throw new Error(`Cannot read IaC directory ${basename(dir)}: ${e.message}`); }
  entries.sort((a, b) => a.name.localeCompare(b.name));
  for (const e of entries) {
    if (SKIP_DIRS.has(e.name) || secretName.test(e.name)) continue;
    const p = join(dir, e.name);
    let st; try { st = await lstat(p); } catch { continue; }
    if (st.isSymbolicLink()) continue;
    if (st.isDirectory()) await walkExternal(p, out);
    else if (st.isFile() && st.size <= MAX_FILE && (ALLOW.test(e.name) || /^(?:Dockerfile|Containerfile)/i.test(e.name))) {
      try { const buf = await readFile(p); if (!buf.includes(0)) out.push({ path: p, content: buf.toString('utf8') }); } catch {}
    }
  }
}
export async function loadIac(inputs, root) {
  if (inputs === undefined) return { files: [], aliases: [] };
  if (!Array.isArray(inputs) || inputs.some(x => typeof x !== 'string' || !x)) throw new Error('scan option iac must be an array of local file or directory paths');
  let rootReal; try { rootReal = await realpath(root); } catch { rootReal = resolve(root); }
  const used = new Set(); const files = []; const aliases = [];
  const seenReal = new Set(), seenInputs = new Set();
  for (const input of inputs) {
    let st; try { st = await lstat(input); } catch (e) { throw new Error(`Cannot read IaC input ${basename(input)}: ${e.message}`); }
    if (st.isSymbolicLink()) continue;
    let real; try { real = await realpath(input); } catch { real = resolve(input); }
    if (real === rootReal) continue;
    if (seenInputs.has(real)) continue; seenInputs.add(real);
    if (!st.isDirectory() && (!st.isFile() || !ALLOW.test(real) || secretName.test(basename(real)))) throw new Error('IaC input must be a directory or supported manifest file');
    if (st.isFile() && st.size > MAX_FILE) throw new Error(`IaC input ${basename(input)} exceeds 2 MiB`);
    const raw = st.isDirectory() ? await (async () => { const o = []; await walkExternal(real, o); return o; })() : [{ path: real, content: (await readFile(real)).toString('utf8') }];
    for (const f of raw) {
      if (seenReal.has(f.path)) continue; seenReal.add(f.path);
      const alias = await aliasFor(f.path, used);
      aliases.push({ alias, source_repo: alias, source_key: sourceKeyFor(f.path) });
      files.push({ ...f, path: alias, _real: f.path });
    }
  }
  return { files, aliases };
}
function docForNode(node, fileByPath) {
  for (const p of node.source_files || []) {
    const f = fileByPath.get(p); if (!f || !/\.(ya?ml)$/i.test(p)) continue;
    for (const d of yamlDocs(f.content)) { if (field(d.text, 'name') === node.service || slug(field(d.text, 'name') || '') === node.service) return d; }
  } return null;
}
export function enrichIdentity(nodes, fileByPath = new Map()) {
  for (const n of nodes) {
    const d = docForNode(n, fileByPath);
    const labels = {};
    if (d) {
      const m = mapping(d.text, 'labels');
      if (m.app) labels.app = m.app; if (m['app.kubernetes.io/name']) labels['app.kubernetes.io/name'] = m['app.kubernetes.io/name'];
      if (!Object.keys(labels).length && d.text) { for (const k of ['app', 'app.kubernetes.io/name']) { const mm = d.text.match(new RegExp(`^\\s{4}${k.replace('/', '\\/')}:[ \\t]*['"]?([^\\s'"]+)`, 'm')); if (mm) labels[k] = mm[1]; } }
    }
    const namespace = d ? field(d.text, 'namespace') : null;
    const images = [...new Set((n.runtime?.containers || []).map(c => c.image).filter(Boolean))];
    const selectors = n._selector ? { ...n._selector } : {};
    if (d && (n.kind === 'deployment' || n.kind === 'statefulset')) { const s = mapping(d.text, 'matchLabels'); if (Object.keys(s).length) selectors.matchLabels = s; }
    n.identity = {
      name: n.service,
      ...(namespace ? { namespace } : {}),
      labels,
      images,
      hosts: [...(n._hosts || [])],
      selectors,
      backends: [...(n._backends || [])],
    };
    if (n._namespace) n.identity.namespace = n._namespace;
  }
  return nodes;
}
export async function loadExternalNodes(inputs, root) {
  const { files, aliases } = await loadIac(inputs, root);
  if (!files.length) return { infra: [], network: [], files, aliases, counts: { iac_files: 0 } };
  // Strip _real before detectors (evidence uses alias path)
  const clean = files.map(({ _real, ...rest }) => rest);
  const infra = detectInfra(clean, []);
  const network = detectNetwork(clean);
  const byPath = new Map(clean.map(f => [f.path, f]));
  const aliasByPath = new Map(files.map(f => [f.path, { source_repo: f.path, source_key: sourceKeyFor(f._real) }]));
  for (const n of [...infra, ...network]) {
    const meta = aliasByPath.get(n.source_files[0]); if (meta) { n.source_repo = meta.source_repo; n.source_key = meta.source_key; }
  }
  enrichIdentity([...infra, ...network], byPath);
  return { infra, network, files: clean, aliases, counts: { iac_files: files.length } };
}
export function mergeNodes(base, extra) {
  for (const n of extra) {
    const ex = base.find(x => x.id === n.id);
    if (!ex) { base.push(n); continue; }
    for (const s of n.source_files) if (!ex.source_files.includes(s)) ex.source_files.push(s);
    ex.source_files.sort();
    // Preserve concrete static probes/placement/evidence: only fill gaps.
    for (const [k, v] of Object.entries(n.obs || {})) if (v === true && !ex.obs[k]) ex.obs[k] = true;
    for (const [k, v] of Object.entries(n.obs?.evidence || {})) if (!ex.obs.evidence[k]) ex.obs.evidence[k] = v;
    if (!ex.identity && n.identity) ex.identity = n.identity;
    else if (ex.identity && n.identity) { ex.identity.images = [...new Set([...(ex.identity.images || []), ...(n.identity.images || [])])]; ex.identity.hosts = [...new Set([...(ex.identity.hosts || []), ...(n.identity.hosts || [])])]; ex.identity.backends = [...new Set([...(ex.identity.backends || []), ...(n.identity.backends || [])])]; }
    if (!ex.source_repo && n.source_repo) { ex.source_repo = n.source_repo; ex.source_key = n.source_key; }
    if (!ex._names) ex._names = n._names; else for (const nm of n._names || []) if (!ex._names.includes(nm)) ex._names.push(nm);
    if (n._labels) ex._labels = { ...(ex._labels || {}), ...n._labels };
    if (n._selector && !ex._selector) ex._selector = n._selector;
    if (n._backends) { ex._backends = [...new Set([...(ex._backends || []), ...n._backends])]; ex._backendEvidence = { ...(ex._backendEvidence || {}), ...(n._backendEvidence || {}) }; }
    if (n._hosts) ex._hosts = [...new Set([...(ex._hosts || []), ...n._hosts])];
  }
  return base;
}
