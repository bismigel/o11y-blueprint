const STATUSES = new Set(['open', 'in_progress', 'blocked', 'waived', 'resolved']);
const isRecord = (v) => v !== null && typeof v === 'object' && !Array.isArray(v);

function normalizePrevious(row) {
  // Accept snake_case DB rows or camelCase-ish equivalents.
  return {
    gap_key: row.gap_key ?? row.id ?? row.gapKey,
    target_id: row.target_id ?? row.targetId ?? row.target_id ?? null,
    layer: row.layer ?? null,
    severity: row.severity ?? null,
    blast_radius: row.blast_radius ?? row.blastRadius ?? null,
    title: row.title ?? null,
    plain_english_why: row.plain_english_why ?? row.plainEnglishWhy ?? null,
    fix_snippet: row.fix_snippet ?? row.fixSnippet ?? null,
    status: row.status ?? 'open',
    owner: row.owner ?? '',
    milestone: row.milestone ?? '',
    external_ref: row.external_ref ?? row.externalRef ?? '',
    dismiss_reason: row.dismiss_reason ?? row.dismissReason ?? '',
    first_seen_at: row.first_seen_at ?? row.firstSeenAt ?? null,
    verified_at: row.verified_at ?? row.verifiedAt ?? null,
    verified_commit: row.verified_commit ?? row.verifiedCommit ?? null,
    regression: row.regression === true || row.regression === 1 || row.regression === 'true',
    spof: row.spof === true || row.spof === 1 || row.spof === 'true',
  };
}

function spofFor(gap, metrics) {
  if (typeof gap.spof === 'boolean') return gap.spof;
  if (Array.isArray(metrics?.spof)) return metrics.spof.includes(gap.target_id) || metrics.spof.includes(gap.id);
  if (Array.isArray(metrics?.spof_ids)) return metrics.spof_ids.includes(gap.target_id) || metrics.spof_ids.includes(gap.id);
  if (Array.isArray(metrics?.spofTargets)) return metrics.spofTargets.includes(gap.target_id);
  if (isRecord(metrics?.spof)) return Boolean(metrics.spof[gap.target_id] ?? metrics.spof[gap.id]);
  return false;
}

function fromGap(gap, { now, metrics }) {
  return {
    gap_key: gap.id,
    target_id: gap.target_id ?? null,
    layer: gap.layer ?? null,
    severity: gap.severity ?? null,
    blast_radius: gap.blast_radius ?? (gap.impact ?? null),
    title: gap.title ?? null,
    plain_english_why: gap.plain_english_why ?? null,
    fix_snippet: gap.fix_snippet ?? null,
    status: 'open',
    owner: '',
    milestone: '',
    external_ref: '',
    dismiss_reason: '',
    first_seen_at: now,
    verified_at: null,
    verified_commit: null,
    regression: false,
    spof: spofFor(gap, metrics),
  };
}

export function reconcileWorkItems(previousRows, gaps, options = {}) {
  const now = options.now ?? new Date().toISOString();
  const commit = options.commit ?? null;
  const metrics = options.metrics ?? {};
  const prev = (Array.isArray(previousRows) ? previousRows : []).map(normalizePrevious)
    .filter(r => typeof r.gap_key === 'string' && r.gap_key);
  // Dedupe previous by gap_key, first wins (deterministic).
  const byKey = new Map();
  for (const r of prev) if (!byKey.has(r.gap_key)) byKey.set(r.gap_key, r);

  const opened = [], resolved = [], regressions = [];
  const active = new Map(); // gap_key -> normalized new row from gap
  const dismissed = new Map();
  for (const gap of Array.isArray(gaps) ? gaps : []) {
    if (!isRecord(gap) || typeof gap.id !== 'string' || !gap.id) continue;
    if (gap.dismissed) dismissed.set(gap.id, gap); else active.set(gap.id, gap);
  }

  // Present gaps.
  for (const [key, gap] of active) {
    const existing = byKey.get(key);
    if (!existing) {
      byKey.set(key, fromGap(gap, { now, metrics }));
      opened.push(key);
    } else if (existing.status === 'resolved') {
      // Regression: was resolved (verified or manual) and reappeared.
      byKey.set(key, { ...fromGap(gap, { now, metrics }), first_seen_at: existing.first_seen_at ?? now,
        owner: existing.owner, milestone: existing.milestone, external_ref: existing.external_ref, regression: true });
      regressions.push(key);
    } else {
      // Preserve status and human metadata; refresh descriptive fields.
      byKey.set(key, { ...existing, ...pickDescriptive(gap, metrics) });
    }
  }

  // Dismissed gaps: only explicit human reason turns an active item into waived.
  for (const [key, gap] of dismissed) {
    const existing = byKey.get(key);
    const reason = typeof gap.dismiss_reason === 'string' ? gap.dismiss_reason.trim() : '';
    if (existing && reason && ['open', 'in_progress', 'blocked'].includes(existing.status)) {
      byKey.set(key, { ...existing, status: 'waived', dismiss_reason: reason, verified_at: null, verified_commit: null });
    }
    // No previous row: skip new work item entirely. Resolved/waived: leave alone.
  }

  // Absent gaps.
  for (const [key, existing] of [...byKey.entries()]) {
    if (active.has(key) || dismissed.has(key)) continue;
    if (existing.status === 'resolved' && existing.verified_at == null) {
      // Manually resolved locally; this ingest confirms absence.
      byKey.set(key, { ...existing, verified_at: now, verified_commit: commit });
      resolved.push(key);
    } else if (existing.status === 'open' || existing.status === 'in_progress') {
      byKey.set(key, { ...existing, status: 'resolved', verified_at: now, verified_commit: commit });
      resolved.push(key);
    }
    // blocked / waived / verified-resolved stay as-is.
  }

  const rows = [...byKey.values()].sort((a, b) => a.gap_key.localeCompare(b.gap_key));
  return { rows, opened: [...opened].sort(), resolved: [...resolved].sort(), regressions: [...regressions].sort() };
}

function pickDescriptive(gap, metrics) {
  const out = {};
  if ('target_id' in gap) out.target_id = gap.target_id ?? null;
  if ('layer' in gap) out.layer = gap.layer ?? null;
  if ('severity' in gap) out.severity = gap.severity ?? null;
  if ('blast_radius' in gap || 'impact' in gap) out.blast_radius = gap.blast_radius ?? gap.impact ?? null;
  if ('title' in gap) out.title = gap.title ?? null;
  if ('plain_english_why' in gap) out.plain_english_why = gap.plain_english_why ?? null;
  if ('fix_snippet' in gap) out.fix_snippet = gap.fix_snippet ?? null;
  out.spof = spofFor(gap, metrics);
  return out;
}

export { STATUSES };
