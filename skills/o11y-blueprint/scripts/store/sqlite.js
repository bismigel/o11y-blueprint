import { createRequire } from 'node:module';
import { closeSync, lstatSync, mkdirSync, openSync } from 'node:fs';
import { dirname, isAbsolute } from 'node:path';
import { reconcileWorkItems } from './reconcile.js';

const LAYERS = ['app', 'infra', 'network'];
const STATUSES = ['open', 'in_progress', 'blocked', 'waived', 'resolved'];
const UPDATE_KEYS = new Set(['status', 'owner', 'milestone', 'external_ref', 'dismiss_reason']);

function err(message, code) { const e = new Error(message); if (code) e.code = code; return e; }
const isRecord = (v) => v !== null && typeof v === 'object' && !Array.isArray(v);
const str = (v) => (v === undefined || v === null ? null : String(v));

function scrubAbsolutePaths(value) {
  if (typeof value === 'string') {
    if (/^https?:\/\//i.test(value) || /^file:line/i.test(value) || /^[A-Za-z][\w.-]*:/.test(value) && !/^[A-Za-z]:[\\/]/.test(value) && !value.includes('\\')) {
      // Relative file:line evidence and URLs are fine.
      if (/^[A-Za-z]:[\\/]/.test(value)) return value.split(/[\\/]/).filter(Boolean).pop() ?? '';
      return value;
    }
    if (isAbsolute(value) || /^[A-Za-z]:[\\/]/.test(value)) return value.split(/[\\/]/).filter(Boolean).pop() ?? '';
    return value;
  }
  if (Array.isArray(value)) return value.map(scrubAbsolutePaths);
  if (isRecord(value)) return Object.fromEntries(Object.entries(value).map(([k, v]) => [k, scrubAbsolutePaths(v)]));
  return value;
}

function validatePosition(p) {
  return isRecord(p) && ['x', 'y', 'w', 'h'].every(k => Number.isFinite(p[k]) && p[k] >= 0) &&
    p.w > 0 && p.h > 0 && p.x + p.w <= 1000 && p.y + p.h <= 1000;
}
function validateExternalRef(v) {
  if (v === '') return;
  let u; try { u = new URL(v); } catch { throw err('external_ref must be a valid http(s) URL or empty'); }
  if (!['http:', 'https:'].includes(u.protocol)) throw err('external_ref must be an http(s) URL');
  if (u.username || u.password) throw err('external_ref must not contain credentials');
}
function validateUpdate(patch) {
  if (!isRecord(patch) || !Object.keys(patch).length) throw err('patch must be a non-empty object');
  for (const k of Object.keys(patch)) if (!UPDATE_KEYS.has(k)) throw err(`unknown field in patch: ${k}`);
  if ('status' in patch && !STATUSES.includes(patch.status)) throw err(`invalid status: ${patch.status}`);
  for (const [k, max] of [['owner', 200], ['milestone', 200], ['dismiss_reason', 1000], ['external_ref', 500]]) {
    if (k in patch && (typeof patch[k] !== 'string' || patch[k].length > max)) throw err(`${k} must be a string of at most ${max} characters`);
  }
  if ('external_ref' in patch) validateExternalRef(patch.external_ref);
  if (patch.status === 'waived' && (!patch.dismiss_reason || !patch.dismiss_reason.trim())) {
    // Caller must supply a reason in this patch unless row already has one (checked by caller).
    throw err('waiving requires a dismiss_reason');
  }
}

const SCHEMA = `
CREATE TABLE IF NOT EXISTS snapshots (id INTEGER PRIMARY KEY AUTOINCREMENT, created_at TEXT NOT NULL, commit_sha TEXT, overall_score NUMERIC, app_score NUMERIC, infra_score NUMERIC, network_score NUMERIC);
CREATE TABLE IF NOT EXISTS nodes (id TEXT PRIMARY KEY, layer TEXT NOT NULL, service TEXT, label TEXT, zone TEXT, pos_json TEXT, pinned INTEGER NOT NULL DEFAULT 0, obs_json TEXT, source_repo TEXT, last_seen_at TEXT);
CREATE TABLE IF NOT EXISTS edges (id TEXT PRIMARY KEY, from_id TEXT, to_id TEXT, layer TEXT, relation_type TEXT, trace_propagated INTEGER NOT NULL DEFAULT 0, network_via TEXT, last_seen_at TEXT);
CREATE TABLE IF NOT EXISTS work_items (gap_key TEXT PRIMARY KEY, target_id TEXT, layer TEXT, severity TEXT, blast_radius REAL, title TEXT, plain_english_why TEXT, fix_snippet TEXT, status TEXT NOT NULL DEFAULT 'open', owner TEXT NOT NULL DEFAULT '', milestone TEXT NOT NULL DEFAULT '', external_ref TEXT NOT NULL DEFAULT '', dismiss_reason TEXT NOT NULL DEFAULT '', first_seen_at TEXT, verified_at TEXT, verified_commit TEXT, regression INTEGER NOT NULL DEFAULT 0, spof INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS documents (source_id TEXT PRIMARY KEY, model_json TEXT NOT NULL, inputs_json TEXT);
CREATE TABLE IF NOT EXISTS workspace_state (key TEXT PRIMARY KEY, value_json TEXT NOT NULL);
`;

export function openWorkspace(dbPath) {
  if (typeof dbPath !== 'string' || !dbPath) throw err('dbPath is required');
  const dir = dirname(dbPath);
  if (dir && dir !== '.') mkdirSync(dir, { recursive: true,mode:0o700 });
  try { closeSync(openSync(dbPath,'wx',0o600)); }
  catch (e) { if (e.code!=='EEXIST' || !lstatSync(dbPath).isFile()) throw e; }
  const { DatabaseSync } = createRequire(import.meta.url)('node:sqlite');
  let db;
  try {
    db = new DatabaseSync(dbPath);
  } catch (e) { throw err(`failed to open database: ${e.message}`); }
  try {
    db.exec('PRAGMA busy_timeout = 5000;');
    db.exec('PRAGMA journal_mode = WAL;');
    db.exec(SCHEMA);
  } catch (e) { try { db.close(); } catch {} throw err(`failed to initialize database: ${e.message}`); }

  let closed = false;
  const ensureOpen = () => { if (closed) throw err('workspace is closed'); };

  function getState(key, fallback) {
    const row = db.prepare('SELECT value_json FROM workspace_state WHERE key = ?').get(key);
    return row ? JSON.parse(row.value_json) : fallback;
  }
  function setState(key, value) {
    db.prepare(`INSERT INTO workspace_state(key, value_json) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json`)
      .run(key, JSON.stringify(value));
  }
  function rowToTask(r) {
    if (!r) return null;
    return { gap_key: r.gap_key, target_id: r.target_id, layer: r.layer, severity: r.severity,
      blast_radius: r.blast_radius, title: r.title, plain_english_why: r.plain_english_why,
      fix_snippet: r.fix_snippet, status: r.status, owner: r.owner ?? '', milestone: r.milestone ?? '',
      external_ref: r.external_ref ?? '', dismiss_reason: r.dismiss_reason ?? '',
      first_seen_at: r.first_seen_at, verified_at: r.verified_at, verified_commit: r.verified_commit,
      regression: r.regression === 1 || r.regression === true, spof: r.spof === 1 || r.spof === true };
  }
  const allTasks = () => db.prepare('SELECT * FROM work_items ORDER BY gap_key ASC').all().map(rowToTask);

  function applyPinsToBlueprint(bp, pins) {
    if (!isRecord(bp) || !bp.layers || !pins || !Object.keys(pins).length) return bp;
    const out = structuredClone(bp);
    for (const layer of LAYERS) {
      for (const n of out.layers[layer]?.nodes ?? []) {
        if (pins[n.id]) { n.pos = structuredClone(pins[n.id]); n.pinned = true; }
      }
    }
    return out;
  }

  return {
    close() { if (!closed) { closed = true; try { db.close(); } catch {} } },

    getBlueprint() {
      ensureOpen();
      const bp = getState('current', null);
      if (!bp) return null;
      return { blueprint: applyPinsToBlueprint(bp, getState('pins', {})), work_items: allTasks() };
    },

    getHistory() {
      ensureOpen();
      return db.prepare('SELECT * FROM snapshots ORDER BY id ASC').all().map(r => ({
        id: r.id, created_at: r.created_at, commit_sha: r.commit_sha, overall_score: r.overall_score,
        app_score: r.app_score, infra_score: r.infra_score, network_score: r.network_score }));
    },

    getDocuments() {
      ensureOpen();
      return db.prepare('SELECT source_id, model_json, inputs_json FROM documents ORDER BY rowid ASC').all().map(r => ({
        id: r.source_id, blueprint: r.model_json ? JSON.parse(r.model_json) : null,
        inputs: r.inputs_json ? JSON.parse(r.inputs_json) : null }));
    },

    getPins() {
      ensureOpen();
      const pins = getState('pins', {});
      return isRecord(pins) ? structuredClone(pins) : {};
    },

    ingest(args = {}) {
      ensureOpen();
      if (!isRecord(args) || !isRecord(args.alldata)) throw err('ingest requires { alldata }');
      const now = new Date().toISOString();
      const commit = args.commit ?? args.alldata?.commit_sha ?? null;
      const alldata = scrubAbsolutePaths(structuredClone(args.alldata));
      const sourceBlueprint = args.sourceBlueprint !== undefined ? scrubAbsolutePaths(structuredClone(args.sourceBlueprint)) : alldata;
      const inputs = args.inputs !== undefined ? structuredClone(args.inputs) : null;
      const sourceId = typeof args.sourceId === 'string' && args.sourceId ? args.sourceId : null;
      if (!sourceId) throw err('ingest requires sourceId');
      let previous, rows, opened, resolved, regressions;
      // Apply persisted pins into stored blueprint if caller didn't already.
      let fused;
      const scores = alldata.scores ?? {};
      try {
        db.exec('BEGIN IMMEDIATE');
        try {
          const snapshot = db.prepare('SELECT max(id) AS id FROM snapshots').get().id;
          if (Object.hasOwn(args,'expectedSnapshot') && snapshot!==args.expectedSnapshot) throw err('workspace changed during ingest; retry');
          previous=allTasks();
          ({rows,opened,resolved,regressions}=reconcileWorkItems(previous,alldata.gaps ?? [],{now,commit,metrics:args.metrics ?? {}}));
          fused=applyPinsToBlueprint(alldata,getState('pins',{}));
          setState('current', fused);
          // Upsert nodes, preserving last_seen_at when unchanged.
          for (const layer of LAYERS) for (const n of fused.layers?.[layer]?.nodes ?? []) {
            const pos = n.pos ? JSON.stringify(n.pos) : null;
            const obs = n.obs ? JSON.stringify(n.obs) : null;
            const old = db.prepare('SELECT * FROM nodes WHERE id = ?').get(n.id);
            const unchanged = old && old.layer === layer && (old.service ?? null) === (n.service ?? null) &&
              (old.label ?? null) === (n.label ?? null) && (old.zone ?? null) === (n.zone ?? null) &&
              (old.pos_json ?? null) === pos && Number(old.pinned) === (n.pinned ? 1 : 0) && (old.obs_json ?? null) === obs;
            db.prepare(`INSERT INTO nodes(id,layer,service,label,zone,pos_json,pinned,obs_json,source_repo,last_seen_at) VALUES(?,?,?,?,?,?,?,?,?,?)
              ON CONFLICT(id) DO UPDATE SET layer=excluded.layer, service=excluded.service, label=excluded.label, zone=excluded.zone,
              pos_json=excluded.pos_json, pinned=excluded.pinned, obs_json=excluded.obs_json, source_repo=excluded.source_repo,
              last_seen_at=excluded.last_seen_at`).run(n.id, layer, n.service ?? null, n.label ?? null, n.zone ?? null, pos,
              n.pinned ? 1 : 0, obs, n.source_repo ?? null, unchanged ? old.last_seen_at : now);
          }
          for (const layer of LAYERS) for (const e of fused.layers?.[layer]?.edges ?? []) {
            const via = JSON.stringify(e.network_via ?? []);
            const old = db.prepare('SELECT * FROM edges WHERE id = ?').get(e.id);
            const unchanged = old && old.from_id === (e.from ?? null) && old.to_id === (e.to ?? null) && old.layer === layer &&
              (old.relation_type ?? null) === (e.relation ?? e.protocol ?? null) && Number(old.trace_propagated) === (e.trace_propagated ? 1 : 0) && (old.network_via ?? null) === via;
            db.prepare(`INSERT INTO edges(id,from_id,to_id,layer,relation_type,trace_propagated,network_via,last_seen_at) VALUES(?,?,?,?,?,?,?,?)
              ON CONFLICT(id) DO UPDATE SET from_id=excluded.from_id, to_id=excluded.to_id, layer=excluded.layer, relation_type=excluded.relation_type,
              trace_propagated=excluded.trace_propagated, network_via=excluded.network_via, last_seen_at=excluded.last_seen_at`).run(
              e.id, e.from ?? null, e.to ?? null, layer, e.relation ?? e.protocol ?? null, e.trace_propagated ? 1 : 0, via, unchanged ? old.last_seen_at : now);
          }
          for (const r of rows) {
            db.prepare(`INSERT INTO work_items(gap_key,target_id,layer,severity,blast_radius,title,plain_english_why,fix_snippet,status,owner,milestone,external_ref,dismiss_reason,first_seen_at,verified_at,verified_commit,regression,spof)
              VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(gap_key) DO UPDATE SET target_id=excluded.target_id, layer=excluded.layer,
              severity=excluded.severity, blast_radius=excluded.blast_radius, title=excluded.title, plain_english_why=excluded.plain_english_why,
              fix_snippet=excluded.fix_snippet, status=excluded.status, owner=excluded.owner, milestone=excluded.milestone,
              external_ref=excluded.external_ref, dismiss_reason=excluded.dismiss_reason, first_seen_at=excluded.first_seen_at,
              verified_at=excluded.verified_at, verified_commit=excluded.verified_commit, regression=excluded.regression, spof=excluded.spof`).run(
              r.gap_key, r.target_id, r.layer, r.severity, r.blast_radius, r.title, r.plain_english_why, r.fix_snippet, r.status,
              r.owner ?? '', r.milestone ?? '', r.external_ref ?? '', r.dismiss_reason ?? '', r.first_seen_at, r.verified_at, r.verified_commit, r.regression ? 1 : 0, r.spof ? 1 : 0);
          }
          db.prepare('INSERT INTO documents(source_id, model_json, inputs_json) VALUES(?,?,?) ON CONFLICT(source_id) DO UPDATE SET model_json=excluded.model_json, inputs_json=excluded.inputs_json')
            .run(sourceId, JSON.stringify(sourceBlueprint), inputs === null ? null : JSON.stringify(inputs));
          db.prepare('INSERT INTO snapshots(created_at, commit_sha, overall_score, app_score, infra_score, network_score) VALUES(?,?,?,?,?,?)')
            .run(now, commit, scores.overall ?? null, scores.layers?.app ?? null, scores.layers?.infra ?? null, scores.layers?.network ?? null);
          db.exec('COMMIT');
        } catch (e) { try { db.exec('ROLLBACK'); } catch {} throw err(`ingest failed: ${e.message}`); }
      } catch (e) { if (e.message?.startsWith('ingest failed')) throw e; throw err(`ingest failed: ${e.message}`); }
      return { opened, resolved, regressions, previous, current: rows };
    },

    listTasks(filters = {}) {
      ensureOpen();
      if (!isRecord(filters)) throw err('filters must be an object');
      const clauses = [], params = [];
      if (filters.status !== undefined) { if (!STATUSES.includes(filters.status)) throw err(`invalid status filter: ${filters.status}`); clauses.push('status = ?'); params.push(filters.status); }
      if (filters.layer !== undefined) { if (!LAYERS.includes(filters.layer)) throw err(`invalid layer filter: ${filters.layer}`); clauses.push('layer = ?'); params.push(filters.layer); }
      if (filters.owner !== undefined) { clauses.push('owner = ?'); params.push(filters.owner); }
      if (filters.milestone !== undefined) { clauses.push('milestone = ?'); params.push(filters.milestone); }
      if (filters.spofOnly) { clauses.push('spof = 1'); }
      const sql = `SELECT * FROM work_items${clauses.length ? ' WHERE ' + clauses.join(' AND ') : ''} ORDER BY gap_key ASC`;
      return db.prepare(sql).all(...params).map(rowToTask);
    },

    updateTask(gapKey, patch) {
      ensureOpen();
      if (typeof gapKey !== 'string' || !gapKey) throw err('gapKey is required');
      validateUpdate(patch);
      const row = db.prepare('SELECT * FROM work_items WHERE gap_key = ?').get(gapKey);
      if (!row) throw err(`work item not found: ${gapKey}`, 'NOT_FOUND');
      if (patch.status === 'waived' && !(row.dismiss_reason || '').trim() && !('dismiss_reason' in patch)) throw err('waiving requires a dismiss_reason');
      const next = rowToTask(row);
      const fields = { ...next };
      for (const [k, v] of Object.entries(patch)) fields[k] = v;
      if (fields.status==='waived' && !fields.dismiss_reason?.trim()) throw err('waiving requires a dismiss_reason');
      if (fields.status!==row.status && (fields.status==='resolved' || row.status==='resolved')) {
        fields.verified_at=null;fields.verified_commit=null;
      }
      db.prepare(`UPDATE work_items SET status=?, owner=?, milestone=?, external_ref=?, dismiss_reason=?, verified_at=?, verified_commit=? WHERE gap_key=?`)
        .run(fields.status, fields.owner ?? '', fields.milestone ?? '', fields.external_ref ?? '', fields.dismiss_reason ?? '', fields.verified_at, fields.verified_commit, gapKey);
      return rowToTask(db.prepare('SELECT * FROM work_items WHERE gap_key = ?').get(gapKey));
    },

    pinNode(id, pos) {
      ensureOpen();
      if (typeof id !== 'string' || !id) throw err('node id is required');
      if (!validatePosition(pos)) throw err('invalid position: expected finite x,y,w,h with w,h > 0 within 1000x1000');
      const bp = getState('current', null);
      const exists = bp?.layers && LAYERS.some(l => (bp.layers[l]?.nodes ?? []).some(n => n.id === id));
      if (!exists) throw err(`node not found: ${id}`, 'NOT_FOUND');
      const canonical = { x: pos.x, y: pos.y, w: pos.w, h: pos.h };
      const pins = getState('pins', {});
      pins[id] = canonical;
      // Update the pin, current graph, and nodes atomically.
      try {
        db.exec('BEGIN IMMEDIATE');
        try {
          setState('pins',pins);
          bp.layers && LAYERS.forEach(l => { for (const n of bp.layers[l]?.nodes ?? []) if (n.id === id) { n.pos = { ...canonical }; n.pinned = true; } });
          setState('current', bp);
          db.prepare('UPDATE nodes SET pos_json = ?, pinned = 1 WHERE id = ?').run(JSON.stringify(canonical), id);
          db.exec('COMMIT');
        } catch (e) { try { db.exec('ROLLBACK'); } catch {} throw err(`pinNode failed: ${e.message}`); }
      } catch (e) { if (e.message?.startsWith('pinNode failed')) throw e; throw err(`pinNode failed: ${e.message}`); }
      return { id, pos: { ...canonical } };
    },
  };
}
