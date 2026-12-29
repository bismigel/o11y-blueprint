import { readFile, writeFile, mkdir, rename, unlink } from 'node:fs/promises';
import { dirname } from 'node:path';

export const LAYERS = ['app', 'infra', 'network'];
export const DEFAULT_WEIGHTS = { app: 0.6, infra: 0.25, network: 0.15 };
export const emptyOverrides = () => ({ version: '1.0', journeys: [], nodes: {}, edges: {}, dismissed_gaps: {} });
export const record = (v) => v !== null && typeof v === 'object' && !Array.isArray(v);
export const owns = (o, k) => Object.hasOwn(o ?? {}, k);
export const reasoned = (entry) => typeof entry?.reason === 'string' && !!entry.reason.trim();
export const located = (v) => Array.isArray(v) ? v.length > 0 && v.every(located) :
  typeof v === 'string' && /^(?![/\\]|[A-Za-z]:)[^\r\n]+:[1-9]\d*$/.test(v) &&
  !v.split(/[/\\]/).includes('..');

function ensure(c, message) { if (!c) throw new Error(message); }
function id(v) { return typeof v === 'string' && /^[A-Za-z0-9][A-Za-z0-9_.-]*$/.test(v) && !['constructor','prototype'].includes(v); }
export function weights(input = {}) {
  ensure(record(input), 'weights must be an object');
  ensure(Object.keys(input).every(k => LAYERS.includes(k)), 'unknown layer in weights');
  const result = { ...DEFAULT_WEIGHTS, ...input };
  ensure(Object.values(result).every(v => Number.isFinite(v) && v >= 0) &&
    Number.isFinite(Object.values(result).reduce((a,b) => a+b, 0)) &&
    Object.values(result).some(v => v > 0), 'weights must be finite, nonnegative, with at least one positive layer');
  return result;
}

export function position(p) {
  return record(p) && ['x','y','w','h'].every(k => Number.isFinite(p[k]) && p[k] >= 0) &&
    p.w > 0 && p.h > 0 && p.x+p.w <= 1000 && p.y+p.h <= 1000;
}

function journey(j, partial = false) {
  ensure(record(j) && id(j.id), 'each journey needs a valid id');
  if (!partial || owns(j,'name')) ensure(typeof j.name === 'string' && j.name.trim(), `journey ${j.id} needs a name`);
  if (!partial || owns(j,'tier')) ensure([0,1,2].includes(j.tier), `invalid tier for journey ${j.id}`);
  if (!partial || owns(j,'steps')) ensure(Array.isArray(j.steps) && j.steps.every(id), `invalid steps for journey ${j.id}`);
}

export function validateBlueprint(bp) {
  ensure(record(bp) && bp.version === '1.0' && typeof bp.project === 'string', 'invalid blueprint version or project');
  ensure(Array.isArray(bp.journeys), 'journeys must be an array');
  const journeyIds = new Set();
  for (const j of bp.journeys) {
    journey(j);
    ensure(!journeyIds.has(j.id), `duplicate journey: ${j.id}`);
    journeyIds.add(j.id);
  }
  const nodes = new Set(), edges = new Set();
  for (const l of LAYERS) {
    const layer = bp.layers?.[l];
    ensure(Array.isArray(layer?.nodes) && Array.isArray(layer?.edges), `invalid layer: ${l}`);
    for (const n of layer.nodes) {
      ensure(id(n.id) && !nodes.has(n.id) && typeof n.label === 'string' && position(n.pos), `invalid or duplicate node: ${n.id}`);
      ensure(record(n.obs) && record(n.obs.evidence), `invalid observations for ${n.id}`);
      ensure(Array.isArray(n.runs_on) && n.runs_on.every(id), `invalid runs_on for ${n.id}`);
      nodes.add(n.id);
    }
    for (const e of layer.edges) {
      ensure(id(e.id) && !edges.has(e.id) && id(e.from) && id(e.to) && record(e.evidence) &&
        Array.isArray(e.network_via) && e.network_via.every(id), `invalid or duplicate edge: ${e.id}`);
      edges.add(e.id);
    }
  }
  for (const l of LAYERS) for (const e of bp.layers[l].edges) {
    ensure(nodes.has(e.from) && nodes.has(e.to), `unknown edge endpoint: ${e.id}`);
  }
  weights(bp.weights);
  return bp;
}

export function validateOverrides(o) {
  ensure(record(o) && o.version === '1.0', 'overrides must be an object with version "1.0"');
  const result = { ...emptyOverrides(), ...o };
  ensure(Array.isArray(result.journeys), 'override journeys must be an array');
  const seen = new Set();
  for (const j of result.journeys) {
    journey(j, true);
    ensure(!seen.has(j.id), `duplicate journey override: ${j.id}`); seen.add(j.id);
  }
  for (const key of ['nodes','edges','dismissed_gaps']) {
    ensure(record(result[key]), `override ${key} must be an object`);
    for (const [k,v] of Object.entries(result[key])) {
      ensure(record(v) && (key === 'dismissed_gaps' ? /^(app|infra|network):[\w.-]+:[\w.-]+$/.test(k) : id(k)), `invalid ${key} override: ${k}`);
      if (key === 'dismissed_gaps') ensure(reasoned(v), `dismissal ${k} requires a reason`);
      if (v.pinned === true && owns(v, 'pos')) ensure(position(v.pos), `invalid pinned position: ${k}`);
      if (owns(v,'obs')) ensure(record(v.obs) && Object.values(v.obs).every(x => typeof x === 'boolean') && reasoned(v), `observation override ${k} needs boolean signals and a reason`);
      if (owns(v,'trace_propagated')) ensure(typeof v.trace_propagated === 'boolean' && reasoned(v), `trace override ${k} needs a boolean and a reason`);
    }
  }
  return result;
}

export async function readJSON(path, fallback) {
  try { return JSON.parse(await readFile(path, 'utf8')); }
  catch (err) {
    if (err.code === 'ENOENT' && fallback !== undefined) return fallback;
    throw new Error(`${path}: ${err.message}`, { cause: err });
  }
}
export async function writeText(path, content) {
  await mkdir(dirname(path), { recursive: true });
  const temp = `${path}.${process.pid}.${Math.random().toString(36).slice(2)}.tmp`;
  try { await writeFile(temp, content, { flag: 'wx' }); await rename(temp, path); }
  finally { await unlink(temp).catch(() => {}); }
}
export const writeJSON = (path, value) => writeText(path, JSON.stringify(value, null, 2) + '\n');
