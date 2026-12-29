import { layout } from './scanner/layout.js';
import { deriveConnectivity } from './connectivity.js';
import { linkBlueprint } from './graph/linker.js';
import { analyzeGraph } from './graph/analyze.js';
import { MemoryGraphStore } from './store/memory.js';
import { LAYERS, located, owns, validateBlueprint, validateOverrides, weights } from './schema.js';

const scrub = (value) => {
  for (const [key, signal] of Object.entries(value.obs)) {
    if (typeof signal === 'boolean' && signal && !located(value.obs.evidence[key])) value.obs[key] = false;
  }
  delete value.obs.reasons;
};

export function merge(generated, rawOverrides, previous, baseline, probes = {}) {
  let bp = structuredClone(validateBlueprint(generated));
  const overrides = validateOverrides(rawOverrides);
  bp.weights = weights(bp.weights);
  const journeys = new Map(bp.journeys.map(j => [j.id,j]));
  for (const j of overrides.journeys) {
    journeys.set(j.id, { name: j.id, tier: 2, steps: [], ...journeys.get(j.id), ...j });
  }
  bp.journeys = [...journeys.values()];
  for (const layer of LAYERS) {
    for (const n of bp.layers[layer].nodes) {
      scrub(n);
      const o = owns(overrides.nodes,n.id) ? overrides.nodes[n.id] : null;
      if (!o) continue;
      for (const key of ['label','description','service','kind','zone','tier','runs_on','pinned']) {
        if (owns(o,key)) n[key] = structuredClone(o[key]);
      }
      if (o.pinned === true && o.pos) n.pos = { ...o.pos };
      if (o.obs && Object.keys(o.obs).length) {
        n.obs.reasons = {};
        for (const [key,value] of Object.entries(o.obs)) {
          if (['constructor','prototype','__proto__'].includes(key)) continue;
          n.obs[key] = value;
          n.obs.reasons[key] = o.reason;
          delete n.obs.evidence[key];
        }
        if (o.obs.cardinality_risk === false && !owns(o.obs, 'cardinality_safe')) {
          n.obs.cardinality_safe = true;
          n.obs.reasons.cardinality_safe = o.reason;
        }
      }
    }
    for (const e of bp.layers[layer].edges) {
      delete e.trace_reason;
      e.trace_propagated = e.trace_propagated === true && located(e.evidence.trace_propagated);
      const o = owns(overrides.edges,e.id) ? overrides.edges[e.id] : null;
      if (!o) continue;
      if (owns(o,'network_via')) e.network_via = structuredClone(o.network_via);
      if (owns(o,'tls')) { e.tls=o.tls; e.tls_reason=o.reason; }
      if (owns(o,'trace_propagated')) {
        e.trace_propagated = o.trace_propagated; e.trace_reason = o.reason;
        delete e.evidence.trace_propagated;
      }
    }
  }
  layout(bp.layers, (previous ?? baseline)?.layers);
  bp = linkBlueprint(bp,overrides);
  bp.connectivity = deriveConnectivity(bp.layers,bp.connectivity_alerts,overrides.edges,probes);
  delete bp.connectivity_alerts;
  bp.dismissed_gaps = structuredClone(overrides.dismissed_gaps);
  delete bp.scores;
  delete bp.gaps;
  const memory = new MemoryGraphStore(bp);
  bp.graph_metrics = analyzeGraph(memory.getBlueprint(),[]);
  return validateBlueprint(bp);
}

function active(bp) { return new Set((bp.gaps ?? []).filter(g => !g.dismissed).map(g => g.id)); }
function nodeMap(bp) { return new Map(LAYERS.flatMap(l => bp.layers[l].nodes.map(n => [n.id, n]))); }
function byKey(v) {
  if (Array.isArray(v)) return v.map(byKey);
  if (v !== null && typeof v === 'object') return Object.fromEntries(Object.keys(v).sort().map(k => [k,byKey(v[k])]));
  return v;
}

export function diffScores(bp, baseline) {
  if (!baseline?.scores) throw new Error('baseline must be a previously scored blueprint.json');
  const old = nodeMap(validateBlueprint(baseline)), now = nodeMap(bp);
  const oldGaps = active(baseline), newGaps = active(bp);
  const sorted = (xs) => [...xs].sort();
  const a = bp.scores, b = baseline.scores;
  if (a.model !== b.model) return { comparable:false, reason:'Readiness rules changed. Create a fresh baseline to compare scores and gaps.' };
  const changed = (id,n) => JSON.stringify(byKey(n)) !== JSON.stringify(byKey(old.get(id))) || a.nodes[id] !== b.nodes[id];
  return {
    overall: a.overall - b.overall,
    layers: Object.fromEntries(LAYERS.map(l => [l,a.layers[l]-b.layers[l]])),
    resolved_gaps: sorted([...oldGaps].filter(id => !newGaps.has(id))),
    new_gaps: sorted([...newGaps].filter(id => !oldGaps.has(id))),
    changed_nodes: sorted([...now].filter(([id,n]) => old.has(id) && changed(id,n)).map(([id]) => id)),
    improved_nodes: sorted([...now.keys()].filter(id => old.has(id) && a.nodes[id] > b.nodes[id])),
    regressed_nodes: sorted([...now.keys()].filter(id => old.has(id) && a.nodes[id] < b.nodes[id])),
    added_nodes: sorted([...now.keys()].filter(id => !old.has(id))),
    removed_nodes: sorted([...old.keys()].filter(id => !now.has(id))),
    changed_links: sorted(Object.keys(a.links ?? {}).filter(id => owns(b.links,id) && a.links[id] !== b.links[id])),
    added_links: sorted(Object.keys(a.links ?? {}).filter(id => !owns(b.links,id))),
    removed_links: sorted(Object.keys(b.links ?? {}).filter(id => !owns(a.links,id))),
  };
}
