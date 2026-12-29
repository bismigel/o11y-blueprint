// Layout in canonical 0..1000 coordinates.
// - A node matched by id in previousLayers keeps its exact previous
//   {x,y,w,h} (valid finite, positive-size), even when unpinned.
// - A pinned node with a valid explicit pos keeps it exactly (no clamping).
// - Fresh scans: deterministic zoned grid bands, non-overlapping cells.
// - Merge (previousLayers given): brand-new nodes go to a staging band
//   (zone "staging", right-hand column), stacked without overlap in
//   ordinary cases.
const COLS = 3, DEF_W = 180, DEF_H = 120, MAX = 1000;
function isValidPos(p) {
  return !!p && typeof p === 'object' && Number.isFinite(p.x) && Number.isFinite(p.y) &&
    Number.isFinite(p.w) && Number.isFinite(p.h) && p.w > 0 && p.h > 0;
}
function exact(p) { return { x: p.x, y: p.y, w: p.w, h: p.h }; }
function sizeOf(n) {
  const w = Number.isFinite(n?.pos?.w) && n.pos.w > 0 ? Math.min(n.pos.w, MAX) : DEF_W;
  const h = Number.isFinite(n?.pos?.h) && n.pos.h > 0 ? Math.min(n.pos.h, MAX) : DEF_H;
  return { w, h };
}
function clampPos(x, y, w, h) {
  return { x: Math.max(0, Math.min(MAX - w, x)), y: Math.max(0, Math.min(MAX - h, y)), w, h };
}
function overlaps(a, b) {
  return a.x < b.x + b.w && b.x < a.x + a.w && a.y < b.y + b.h && b.y < a.y + a.h;
}
export function layout(layers, previousLayers) {
  if (!layers || typeof layers !== 'object') return layers;
  const prev = previousLayers && typeof previousLayers === 'object' ? previousLayers : null;
  const hasPrevious = !!prev;
  for (const layerName of Object.keys(layers)) {
    const layer = layers[layerName];
    if (!layer || !Array.isArray(layer.nodes)) continue;
    const prevNodes = new Map();
    if (prev && prev[layerName] && Array.isArray(prev[layerName].nodes)) {
      for (const n of prev[layerName].nodes) if (n && n.id) prevNodes.set(n.id, n);
    }
    const nodes = [...layer.nodes].sort((a, b) => String(a.id).localeCompare(String(b.id)));
    layer.nodes = nodes;
    const placed = [];
    for (const n of nodes) {
      if (n.pinned && isValidPos(n.pos)) { n.pos = exact(n.pos); placed.push(n.pos); continue; }
      const p = prevNodes.get(n.id);
      if (p && isValidPos(p.pos)) { n.pos = exact(p.pos); if (p.zone === 'staging') n.zone = p.zone; placed.push(n.pos); continue; }
    }
    const fresh = nodes.filter(n => !placed.includes(n.pos));
    if (!fresh.length) continue;
    if (hasPrevious) {
      for (const n of fresh) {
        const preferred = sizeOf(n);
        n.zone = 'staging';
        let pos;
        for (const factor of [1, 0.75, 0.5, 0.25]) {
          const w = preferred.w * factor, h = preferred.h * factor;
          for (let x = MAX - w - 15; x >= 0 && !pos; x -= w + 15) {
            for (let y = 30; y + h <= MAX && !pos; y += h + 15) {
              const candidate = clampPos(x,y,w,h);
              if (!placed.some(q => overlaps(candidate,q))) pos = candidate;
            }
          }
          if (pos) break;
        }
        n.pos = pos ?? clampPos(990 - preferred.w, 30, preferred.w, preferred.h);
        placed.push(n.pos);
      }
      continue;
    }
    const zones = [...new Set(fresh.map(n => n.zone || 'default'))].sort();
    zones.forEach((zone, zi) => {
      const bandH = MAX / zones.length;
      const znodes = fresh.filter(n => (n.zone || 'default') === zone);
      const rows = Math.max(1, Math.ceil(znodes.length / COLS));
      const cellW = MAX / COLS, cellH = bandH / rows;
      znodes.forEach((n, i) => {
        const size = sizeOf(n), w = Math.min(size.w,cellW*0.87), h = Math.min(size.h,cellH*0.76);
        const col = i % COLS, row = Math.floor(i / COLS);
        const pos = clampPos(col * cellW + (cellW - w) / 2, zi * bandH + row * cellH + (cellH - h) / 2, w, h);
        n.pos = pos; placed.push(pos);
      });
    });
  }
  return layers;
}
export default layout;
