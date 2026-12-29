import { LAYERS, located, owns, reasoned, validateBlueprint, weights } from '../schema.js';
import { diffScores } from '../merge.js';
import { analyzeGraph } from '../graph/analyze.js';
import { RULES, TRACE, INFRA_HOST, INFRA_RUNTIME, LINK_CHECKS, fixFor } from './rules.js';

const tierWeight = (tier) => [3,2,1][tier] ?? 1;
const observed = (obs,key) => obs?.[key] === true &&
  (located(obs.evidence?.[key]) || (typeof obs.reasons?.[key] === 'string' && !!obs.reasons[key].trim()));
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
  const upstream = analyzeGraph(bp,[]).nodes;
  const journeys = new Map(bp.journeys.map(j=>[j.id,j]));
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
  for (const [id,m] of Object.entries(upstream)) for (const jid of m.upstream_journeys) add(id,tierWeight(journeys.get(jid)?.tier));
  for (const n of app.nodes) {
    const w = nodeWeights.get(n.id);
    for (const infra of n.runs_on) add(infra,w);
    for (const e of (outgoing.get(n.id) ?? [])) {
      for (const network of e.network_via) add(network,w);
      if (!appNode.has(e.to)) add(e.to,w);
    }
  }
  const allNodes = new Set(LAYERS.flatMap(l => bp.layers[l].nodes.map(n => n.id)));
  const scores = { model:'directed-coverage-v1', overall: 0, layers: {}, nodes: {}, details: {}, links: {}, assessed: { app:0, infra:0, network:0 } };
  const gaps = [];

  // Shared gap/check bookkeeping. `present` requires explicit evidence or reason (via observed()).
  function recordCheck({ layer, target_id, target_type, id, title, why, points, present, weight, evidence, fix, dismissKey }) {
    let earned = present ? points : 0;
    if (!present) {
      const gap_id = dismissKey ?? `${layer}:${target_id}:${id}`;
      const dismissal = owns(bp.dismissed_gaps,gap_id) && bp.dismissed_gaps[gap_id];
      const dismissed = reasoned(dismissal);
      if (dismissed) earned = points;
      const evidence_file = located(evidence) ? evidencePath(evidence) : (typeof evidence === 'string' ? evidence : null);
      const severity = weight === 3 && (points >= 20 || id === 'error_rate') ? 'critical' :
        points >= 10 || weight >= 2 ? 'high' : 'medium';
      gaps.push({
        id: gap_id, target_id, target_type, layer, severity, category: category(id,layer),
        title, plain_english_why: why, evidence_file, fix_snippet: fix, impact: points * weight,
        ...(dismissed ? { dismissed: true, dismiss_reason: dismissal.reason.trim() } : {}),
      });
      return { id, title, points, earned, gap_id };
    }
    return { id, title, points, earned };
  }

  let overallSum = 0, overallWeight = 0;
  const finishLayer = (layer, layerSum, layerWeight) => {
    const rawLayer = layerWeight ? layerSum/layerWeight : 0;
    scores.layers[layer] = Math.round(rawLayer);
    if (layerWeight && bp.weights[layer] > 0) {
      overallSum += rawLayer * bp.weights[layer];
      overallWeight += bp.weights[layer];
    }
  };

  // ---- App: unchanged v2 scoring ----
  {
    let layerSum = 0, layerWeight = 0;
    for (const n of app.nodes) {
      const weight = nodeWeights.get(n.id) ?? 1;
      const checks = [];
      for (const rule of RULES.app) {
        const [id,,title,why] = rule;
        const present = id === 'cardinality_risk' ? observed(n.obs,'cardinality_safe') && !observed(n.obs,id) : observed(n.obs,id);
        checks.push(recordCheck({ layer:'app', target_id:n.id, target_type:'node', id, title, why,
          points: rule[1], present, weight, evidence: n.obs.evidence[id] ?? n.source_files?.[0], fix: fixFor(rule, n) }));
      }
      const edges = outgoing.get(n.id) ?? [];
      if (!edges.length) checks.push({ id:'trace_propagated', title:'Trace continuity (no detected outgoing calls)', points:20, earned:20, not_applicable:true });
      for (const e of edges) {
        const [id,,title,why] = TRACE;
        checks.push(recordCheck({ layer:'app', target_id:e.id, target_type:'edge', id, title, why,
          points: 20/edges.length, present: e.trace_propagated === true && (located(e.evidence.trace_propagated) ||
            (typeof e.trace_reason === 'string' && !!e.trace_reason.trim())), weight,
          evidence: e.evidence?.link ?? e.evidence?.trace_propagated, fix: fixFor(TRACE, n, e) }));
      }
      const raw = checks.reduce((sum,c) => sum+c.earned,0);
      scores.nodes[n.id] = Math.round(raw);
      scores.details[n.id] = { weight, checks };
      scores.assessed.app++;
      layerSum += raw * weight; layerWeight += weight;
    }
    finishLayer('app', layerSum, layerWeight);
  }

  // ---- Infra: runtime telemetry only ----
  {
    let layerSum = 0, layerWeight = 0;
    for (const n of bp.layers.infra.nodes) {
      const rt = n.runtime;
      let rules = null;
      if (rt?.type === 'host') rules = INFRA_HOST;
      else if (['workload','container','datastore'].includes(rt?.type)) {
        rules = INFRA_RUNTIME.filter(r => r[0] !== 'replica_metrics' && r[0] !== 'availability_metrics')
          .concat([ (rt.platform === 'kubernetes' && rt.type === 'workload') ? INFRA_RUNTIME.find(r => r[0] === 'replica_metrics') : INFRA_RUNTIME.find(r => r[0] === 'availability_metrics') ]);
      }
      if (!rules) continue; // external / no runtime / unknown type: unassessed, no fabricated gaps
      const weight = nodeWeights.get(n.id) ?? 1;
      const checks = rules.map(rule => {
        const [id,,title,why] = rule;
        return recordCheck({ layer:'infra', target_id:n.id, target_type:'node', id, title, why,
          points: rule[1], present: observed(n.obs,id), weight, evidence: n.obs.evidence[id] ?? n.runtime?.source ?? n.source_files?.[0], fix: fixFor(rule, n) });
      });
      if (['down','missing'].includes(n.scrape_status)) {
        // Scrape availability is a snapshot finding, not an inferred runtime metric or a change to the scoring denominator.
        recordCheck({layer:'infra', target_id:n.id,target_type:'node',id:'scrape_target',
          title:n.scrape_status==='down'?'Prometheus scrape target is unhealthy':'No matching scrape target in this snapshot',
          why:'Prometheus may not currently be collecting runtime signals for this workload.',
          points:20,present:false,weight,evidence:n.scrape_source,
          fix:'Check Prometheus Targets for the intended service; validate labels, ServiceMonitor, port, and scrape access.'});
      }
      const raw = checks.reduce((sum,c) => sum+c.earned,0);
      scores.nodes[n.id] = Math.round(raw);
      scores.details[n.id] = { weight, checks };
      scores.assessed.infra++;
      layerSum += raw * weight; layerWeight += weight;
    }
    finishLayer('infra', layerSum, layerWeight);
  }

  // ---- Network: grounded connectivity links only (no generic resource-node scoring) ----
  {
    let layerSum = 0, layerWeight = 0;
    for (const link of bp.connectivity?.links ?? []) {
      if (!link || typeof link.id !== 'string' || !allNodes.has(link.from) || !allNodes.has(link.to)) continue;
      const weight = Math.max(nodeWeights.get(link.from) ?? 1, nodeWeights.get(link.to) ?? 1);
      const applicable = LINK_CHECKS.filter(r =>
        (r[0] === 'reachability_metrics' || r[0] === 'latency_metrics') ||
        (r[0] === 'tls_expiry_alert' && link.tls === 'yes') ||
        (r[0] === 'dns_monitoring' && link.dns === true));
      const totalW = applicable.reduce((s,r) => s + r[1], 0);
      const pointsList = applicable.map(r => Math.round(r[1]/totalW*100));
      pointsList[pointsList.length-1] += 100 - pointsList.reduce((s,p) => s+p, 0);
      const checks = applicable.map((rule,i) => {
        const [id,,title,why] = rule;
        const explicit = link.obs?.evidence?.[id];
        return recordCheck({ layer:'network', target_id:link.id, target_type:'edge', id, title, why,
          points: pointsList[i], present: observed(link.obs,id), weight,
          evidence: explicit ?? link.evidence, fix: fixFor(rule, null, null, link) });
      });
      const raw = checks.reduce((sum,c) => sum+c.earned,0);
      scores.links[link.id] = Math.round(raw);
      scores.details[link.id] = { weight, checks };
      scores.assessed.network++;
      layerSum += raw * weight; layerWeight += weight;
    }
    finishLayer('network', layerSum, layerWeight);
  }

  scores.overall = overallWeight ? Math.round(overallSum/overallWeight) : 0;
  bp.scores = scores;
  bp.graph_metrics = analyzeGraph(bp,gaps);
  const metrics = bp.graph_metrics.nodes;
  const nodeInfo = new Map(LAYERS.flatMap(layer=>bp.layers[layer].nodes.map(n=>[n.id,{layer,n}])));
  const connected = new Map(LAYERS.flatMap(l=>bp.layers[l].edges.map(e=>[e.id,e])));
  for (const [id,m] of Object.entries(metrics)) if (m.spof) {
    const {layer,n}=nodeInfo.get(id);
    recordCheck({layer,target_id:id,target_type:'node',id:'shared_visibility_spof',title:'Shared dependency has critical observability gaps',
      why:`This dependency affects ${m.upstream_journeys.length} journeys. Missing signals can slow incident diagnosis; this does not prove a lack of redundancy.`,
      points:30,present:false,weight:3,evidence:n.runtime?.source ?? n.source_files?.[0],
      fix:'Use Show Upstream Impact to review affected journeys; close the critical runtime or connection checks on this shared dependency.'});
  }
  for (const gap of gaps) {
    const edge = connected.get(gap.target_id);
    const ids = edge ? [edge.from,edge.to,...edge.network_via] : [gap.target_id];
    gap.blast_radius = Math.max(1,...ids.map(id=>metrics[id]?.blast_radius ?? 1));
    gap.spof = ids.some(id=>metrics[id]?.spof === true);
    gap.impact *= gap.blast_radius;
  }
  const severity = { critical: 3, high: 2, medium: 1 };
  gaps.sort((a,b) => Number(!!a.dismissed)-Number(!!b.dismissed) || b.impact-a.impact || severity[b.severity]-severity[a.severity] || a.id.localeCompare(b.id));
  bp.scores = scores;
  bp.gaps = gaps;
  if (baseline) scores.delta = diffScores(bp,baseline);
  return bp;
}
