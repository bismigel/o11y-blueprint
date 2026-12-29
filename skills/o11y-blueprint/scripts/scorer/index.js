import { LAYERS, located, owns, reasoned, validateBlueprint, weights } from '../schema.js';
import { diffScores } from '../merge.js';
import { RULES, TRACE, fixFor } from './rules.js';

const tierWeight = (tier) => [3,2,1][tier] ?? 1;
const observed = (node,key) => node.obs[key] === true &&
  (located(node.obs.evidence[key]) || (typeof node.obs.reasons?.[key] === 'string' && !!node.obs.reasons[key].trim()));
const evidencePath = (v) => Array.isArray(v) ? v[0] : v;
const category = (id,layer) => ({
  rate:'golden_signals',errors:'golden_signals',duration:'golden_signals',logs:'golden_signals',
  trace_propagated:'trace_continuity',error_rate:'alerting',latency:'alerting',runbook_url:'alerting',
  slo_defined:'slo_hygiene',cardinality_risk:'slo_hygiene',
}[id] ?? layer);

export function score(input, baseline) {
  const bp = structuredClone(validateBlueprint(input));
  bp.weights = weights(bp.weights);
  const nodeWeights = new Map();
  const app = bp.layers.app;
  const appNode = new Map(app.nodes.map(n => [n.id,n]));
  const add = (id,w) => nodeWeights.set(id, Math.max(w,nodeWeights.get(id) ?? 1));
  const outgoing = new Map();
  for (const e of app.edges) {
    if (!outgoing.has(e.from)) outgoing.set(e.from, []);
    outgoing.get(e.from).push(e);
  }
  for (const layer of LAYERS) for (const n of bp.layers[layer].nodes) add(n.id,tierWeight(n.tier));
  for (const j of bp.journeys) for (const step of j.steps) add(step,tierWeight(j.tier));
  for (const n of app.nodes) {
    const w = nodeWeights.get(n.id);
    for (const infra of n.runs_on) add(infra,w);
    for (const e of (outgoing.get(n.id) ?? [])) {
      for (const network of e.network_via) add(network,w);
      if (!appNode.has(e.to)) add(e.to,w);
    }
  }
  const scores = { overall: 0, layers: {}, nodes: {}, details: {} };
  const gaps = [];
  let overallSum = 0, overallWeight = 0;
  for (const layer of LAYERS) {
    let layerSum = 0, layerWeight = 0;
    for (const n of bp.layers[layer].nodes) {
      const weight = nodeWeights.get(n.id) ?? 1;
      const checks = [];
      function check(rule, present, points = rule[1], edge) {
        const [id,,title,why] = rule;
        const target_id = edge?.id ?? n.id;
        let earned = present ? points : 0;
        let gap_id;
        if (!present) {
          gap_id = `${layer}:${target_id}:${id}`;
          const dismissal = owns(bp.dismissed_gaps,gap_id) && bp.dismissed_gaps[gap_id];
          const dismissed = reasoned(dismissal);
          if (dismissed) earned = points;
          const explicit = edge?.evidence?.link ?? n.obs.evidence[id];
          const evidence_file = located(explicit) ? evidencePath(explicit) : (n.source_files?.[0] ?? null);
          const severity = weight === 3 && (points >= 20 || id === 'error_rate') ? 'critical' :
            points >= 10 || weight >= 2 ? 'high' : 'medium';
          gaps.push({
            id: gap_id, target_id, target_type: edge ? 'edge' : 'node', layer, severity, category: category(id,layer),
            title, plain_english_why: why, evidence_file, fix_snippet: fixFor(rule,n,edge), impact: points * weight,
            ...(dismissed ? { dismissed: true, dismiss_reason: dismissal.reason.trim() } : {}),
          });
        }
        checks.push({ id, title, points, earned, ...(gap_id ? { gap_id } : {}) });
      }
      for (const rule of RULES[layer]) {
        const [id] = rule;
        check(rule, id === 'cardinality_risk' ? observed(n,'cardinality_safe') && !observed(n,id) : observed(n,id));
      }
      if (layer === 'app') {
        const edges = outgoing.get(n.id) ?? [];
        if (!edges.length) checks.push({ id:'trace_propagated', title:'Trace continuity (no detected outgoing calls)', points:20, earned:20, not_applicable:true });
        for (const e of edges) {
          check(TRACE, e.trace_propagated === true && (located(e.evidence.trace_propagated) ||
            (typeof e.trace_reason === 'string' && !!e.trace_reason.trim())), 20/edges.length, e);
        }
      }
      const raw = checks.reduce((sum,c) => sum+c.earned,0);
      scores.nodes[n.id] = Math.round(raw);
      scores.details[n.id] = { weight, checks };
      layerSum += raw * weight; layerWeight += weight;
    }
    const rawLayer = layerWeight ? layerSum/layerWeight : 0;
    scores.layers[layer] = Math.round(rawLayer);
    if (layerWeight && bp.weights[layer] > 0) {
      overallSum += rawLayer * bp.weights[layer];
      overallWeight += bp.weights[layer];
    }
  }
  scores.overall = overallWeight ? Math.round(overallSum/overallWeight) : 0;
  const severity = { critical: 3, high: 2, medium: 1 };
  gaps.sort((a,b) => Number(!!a.dismissed)-Number(!!b.dismissed) || severity[b.severity]-severity[a.severity] || b.impact-a.impact || a.id.localeCompare(b.id));
  bp.scores = scores;
  bp.gaps = gaps;
  if (baseline) scores.delta = diffScores(bp,baseline);
  return bp;
}
