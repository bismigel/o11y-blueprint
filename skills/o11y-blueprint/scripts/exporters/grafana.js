import { createHash } from 'node:crypto';
import { lstat, mkdir } from 'node:fs/promises';
import { join } from 'node:path';
import { writeJSON } from '../schema.js';

const LAYERS = ['app', 'infra', 'network'];
const PROM = { type: 'prometheus', uid: '${DS_PROMETHEUS}' };
const TESTDATA_DS = '${DS_TESTDATA}';

function uidFor(project, layer) {
  return `o11y-${layer}-${createHash('sha256').update(`${String(project ?? '')}\0${layer}`).digest('hex').slice(0, 12)}`;
}
function layerData(bp, layer) {
  const l = bp?.layers?.[layer] ?? {};
  return { nodes: Array.isArray(l.nodes) ? l.nodes : [], edges: Array.isArray(l.edges) ? l.edges : [] };
}
const clamp100 = (v, fallback = 0) => {
  const n = Number(v);
  return Number.isFinite(n) ? Math.min(100, Math.max(0, n)) : fallback;
};
const clamp1000 = (v, fallback = 0) => {
  const n = Number(v);
  return Number.isFinite(n) ? Math.min(1000, Math.max(0, n)) : fallback;
};
function nodeScore(bp, layer, node) {
  const s = bp?.scores;
  if (s?.nodes && typeof s.nodes[node?.id] === 'number') return clamp100(s.nodes[node.id]);
  if (s?.assessed) return null;
  if (s?.layers && typeof s.layers[layer] === 'number') return clamp100(s.layers[layer]);
  if (typeof s?.overall === 'number') return clamp100(s.overall);
  return 0;
}
function scoreColor(score) { return score === null ? '#69717a' : score >= 85 ? '#73BF69' : score >= 60 ? '#FF9830' : '#F2495C'; }
function thresholds() {
  return { mode: 'absolute', steps: [
    { value: null, color: 'red' }, { value: 60, color: 'orange' }, { value: 85, color: 'green' },
  ] };
}
function readinessMappings() {
  return [[0,59.999,'red'],[60,84.999,'orange'],[85,100,'green']].map(([from,to,color],index) =>
    ({ type: 'range', options: { from, to, result: { color, index } } }));
}
export function csvEscape(value) {
  const s = value == null ? '' : String(value);
  return /[",\r\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s;
}
const csvRow = (fields) => fields.map(csvEscape).join(',');
const escProm = (s) => String(s ?? '').replace(/["\\]/g, '');

function placeholderExpr(layer, node, score) {
  const svc = escProm(node?.service ?? '');
  const fallback = ` or vector(${score})`;
  switch (layer) {
    case 'app':
      return `clamp((1 - ((sum(rate(http_requests_total{code=~"5..",service="${svc}"}[5m])) or vector(0)) / clamp_min(sum(rate(http_requests_total{service="${svc}"}[5m])), 0.000001))) * 100, 0, 100)${fallback}`;
    case 'infra':
      return `avg(up{service="${svc}"}) * 100${fallback}`;
    case 'network':
      return `avg(probe_success{service="${svc}"}) * 100${fallback}`;
    default:
      return `vector(${score})`;
  }
}

export async function exportGrafana(blueprint, outputDir) {
  await mkdir(outputDir, { recursive: true });
  if (!(await lstat(outputDir)).isDirectory()) throw new Error(`not a real directory: ${outputDir}`);
  const bp = blueprint ?? {};
  const project = String(bp.project ?? '');
  const uids = Object.fromEntries(LAYERS.map((l) => [l, uidFor(project, l)]));
  const allServices = [...new Set(LAYERS.flatMap((l) => layerData(bp, l).nodes.map((n) => n?.service).filter(Boolean)))].sort();
  const gaps = Array.isArray(bp.gaps) ? bp.gaps.filter((g) => g && !g.dismissed) : [];
  const paths = [];

  for (const layer of LAYERS) {
    const { nodes, edges } = layerData(bp, layer);
    const nodeIds = new Set(nodes.map((n) => String(n?.id)));
    const otherLayers = LAYERS.filter((l) => l !== layer);
    const layerGaps = gaps.filter((g) => (g.layer ?? layer) === layer);
    const criticalGaps = layerGaps.filter((g) => String(g.severity ?? '').toLowerCase() === 'critical').length;
    const overall = clamp100(bp?.scores?.overall ?? 0);
    const layerScore = bp.scores?.assessed && !bp.scores.assessed[layer] ? 'Not assessed' : clamp100(bp?.scores?.layers?.[layer] ?? 0);
    const layerLabel = {app:'Application',infra:'Runtime infrastructure',network:'Connectivity resources'}[layer];

    // Supplemental transparent anchors for unique off-layer edge endpoints so every
    // named edge resolves inside this dashboard. Anchors are not true nodes.
    const anchors = new Map();
    for (const e of edges) {
      for (const endpoint of [e?.from, e?.to]) {
        if (endpoint && !nodeIds.has(String(endpoint)) && !anchors.has(String(endpoint))) {
          const srcNode = nodes.find((n) => String(n?.id) === String(e?.from));
          const base = srcNode?.pos ?? {};
          anchors.set(String(endpoint), {
            name: `anchor__${endpoint}`, type: 'text',
            placement: {
              left: clamp1000((clamp1000(base.x) + clamp1000(base.w, 100)) + 20),
              top: clamp1000(base.y), width: 100, height: 40,
            },
            constraint: { horizontal: 'scale', vertical: 'scale' },
            config: { text: { mode: 'fixed', fixed: '' }, align: 'center', size: 1 },
            background: { color: { fixed: 'transparent' } },
            border: { color: { fixed: 'transparent' } },
            connections: [],
          });
        }
      }
    }
    const elementName = (id) => nodeIds.has(String(id)) ? String(id) : `anchor__${id}`;

    const elements = nodes.map((node) => {
      const pos = node?.pos ?? {};
      const score = nodeScore(bp, layer, node);
      const pinned = Boolean(node?.pinned);
      const el = {
        name: String(node?.id ?? ''), type: 'rectangle',
        placement: {
          left: clamp1000(pos.x), top: clamp1000(pos.y),
          width: Math.max(1, clamp1000(pos.w, 100)), height: Math.max(1, clamp1000(pos.h, 40)),
        },
        constraint: pinned ? { horizontal: 'left', vertical: 'top' } : { horizontal: 'scale', vertical: 'scale' },
        config: {
          text: { mode: 'fixed', fixed: String(node?.label ?? node?.id ?? '') }, align: 'center', size: 16,
        },
        background: { color: { ...(score === null ? {} : { field:node.id }), fixed:scoreColor(score) } },
        border: { color: { fixed: scoreColor(score) } },
        links: otherLayers.map((ol) => ({
          title: `${ol} dashboard`,
          url: `/d/${uids[ol]}?var-service=${encodeURIComponent(node?.service ?? '')}`,
        })),
        connections: [],
      };
      return el;
    });

    const byName = new Map([...elements.map((e) => [e.name, e]), ...[...anchors.values()].map((a) => [a.name, a])]);
    for (const e of edges) {
      const source = byName.get(elementName(e?.from));
      if (!source) continue;
      source.connections.push({
        path: 'straight',
        source: { x: 1, y: 0.5 },
        target: { x: 0, y: 0.5 },
        targetName: elementName(e?.to),
        vertices: [],
      });
    }

    const canvasPanel = {
      id: 1, type: 'canvas', title: layerLabel, description: layer==='network' ?
        'Supporting resources. Layer readiness scores directed connections, not individual resources. See the blueprint report for link evidence and live checks.' :
        'Canvas colors may use placeholder Prometheus queries; the stat above is evidence-based coverage, not live uptime.', gridPos: { x: 0, y: 6, w: 24, h: 16 },
      datasource: { ...PROM },
      fieldConfig: {
        defaults: { unit: 'percent', decimals: 0, min: 0, max: 100, color: { mode: 'value' }, thresholds: thresholds(), mappings: readinessMappings() },
        overrides: [],
      },
      options: {
        root: { name: 'root', type: 'frame', elements: [...elements, ...anchors.values()] },
        panZoom: true, infinitePan: true,
      },
      targets: nodes.filter(node=>nodeScore(bp,layer,node)!==null).map((node, i) => ({
        refId: `A${i + 1}`, datasource: { ...PROM },
        expr: placeholderExpr(layer, node, nodeScore(bp, layer, node)),
        legendFormat: String(node?.id ?? `node-${i + 1}`),
        instant: true, range: false, interval: '',
      })),
    };

    const stat = (id, title, value, x, unit = 'none', isScore = false) => ({
      id, type: 'stat', title, gridPos: { x, y: 0, w: 6, h: 6 },
      datasource: TESTDATA_DS,
      fieldConfig: {
        defaults: {
          unit, decimals: 0, min: 0, color: { mode: 'value' },
          thresholds: isScore ? thresholds() : { mode: 'absolute', steps: [{ value: null, color: 'green' }, { value: 1, color: 'red' }] },
          mappings: isScore ? readinessMappings() : [],
        },
        overrides: [],
      },
      options: { colorMode: 'value', graphMode: 'none', justifyMode: 'auto', textMode: 'auto', wide: false },
      targets: [{ refId: 'A', scenarioId: 'csv_content', csvContent: `value\n${value}` }],
    });
    const stats = [
      stat(2, 'Overall Score', overall, 0, 'percent', true),
      stat(3, 'Layer Score', layerScore, 6, 'percent', true),
      stat(4, 'Critical Gaps', criticalGaps, 12),
      stat(5, 'Active Gaps', layerGaps.length, 18),
    ];

    const gapCsv = [
      csvRow(['layer', 'id', 'severity', 'title', 'evidence_file', 'plain_english_why']),
      ...layerGaps.map((g) => csvRow([g.layer ?? layer, g.id ?? '', g.severity ?? '', g.title ?? '', g.evidence_file ?? '', g.plain_english_why ?? ''])),
    ].join('\n');
    const tablePanel = {
      id: 6, type: 'table', title: `${layer} active gaps`, gridPos: { x: 0, y: 22, w: 24, h: 10 },
      datasource: TESTDATA_DS,
      fieldConfig: { defaults: {}, overrides: [] },
      options: { showHeader: true },
      targets: [{ refId: 'A', scenarioId: 'csv_content', csvContent: gapCsv }],
    };

    const dashboard = {
      title: `${project || 'Project'} - ${layerLabel}`, uid: uids[layer], schemaVersion: 39,
      version: 1, editable: true, refresh: '30s', time: { from: 'now-1h', to: 'now' },
      timezone: 'browser', tags: ['o11y-blueprint', layer],
      templating: { list: [
        { name: 'DS_PROMETHEUS', label: 'Prometheus', type: 'datasource', query: 'prometheus', refresh: 1, hide: 0, current: {}, options: [] },
        { name: 'DS_TESTDATA', label: 'TestData', type: 'datasource', query: 'grafana-testdata-datasource', refresh: 1, hide: 0, current: {}, options: [] },
        { name: 'service', label: 'Service', type: 'custom', query: allServices.join(','), refresh: 1, multi: false, includeAll: false,
          current: allServices[0] ? { selected: true, text: allServices[0], value: allServices[0] } : {},
          options: allServices.map((s) => ({ text: s, value: s, selected: s === allServices[0] })) },
      ] },
      panels: [...stats, canvasPanel, tablePanel],
      annotations: { list: [] },
    };
    const file = join(outputDir, `grafana-${layer}.json`);
    await writeJSON(file,dashboard);
    paths.push(file);
  }
  return paths;
}
export default exportGrafana;
