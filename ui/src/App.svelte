<script>
  import { onMount } from 'svelte';

  let blueprint = $state(null);
  let snapshots = $state([]);
  let overrides = $state({ version: '1.0', journeys: [], nodes: {}, edges: {}, dismissed_gaps: {} });
  let isServer = $state(false);
  let mode = $state('strict');
  let activeLayer = $state('unified');
  let selectedNodeId = $state(null);
  let simulatedFailId = $state(null);
  let hoveredTask = $state(null);
  let openPhases = $state({ 1: true, 2: false, 3: false });
  let toast = $state('');
  let sseLogs = $state([]);
  let sseOpen = $state(false);
  let receiptModal = $state(null);
  let verifyTarget = $state('');
  let verifyMethod = $state('http-probe');

  // Pan & zoom state
  let panX = $state(24);
  let panY = $state(24);
  let scale = $state(0.92);
  let panning = $state(false);
  let panStart = { x: 0, y: 0, px: 0, py: 0 };
  let draggingNode = $state(null);
  let dragStart = { x: 0, y: 0, nx: 0, ny: 0 };

  function notify(msg) {
    toast = msg;
    setTimeout(() => { if (toast === msg) toast = ''; }, 3500);
  }

  async function loadData() {
    if (typeof window !== 'undefined' && window.__BLUEPRINT_DATA__) {
      const d = window.__BLUEPRINT_DATA__;
      blueprint = d.blueprint;
      overrides = d.overrides || overrides;
      snapshots = d.snapshots || [];
      isServer = false;
      mode = d.blueprint?.mode || 'strict';
      return;
    }
    try {
      const res = await fetch('/api/blueprint');
      if (!res.ok) throw new Error('HTTP ' + res.status);
      const d = await res.json();
      blueprint = d.blueprint;
      snapshots = d.snapshots || [];
      isServer = true;
      mode = d.mode || d.blueprint?.mode || 'strict';
    } catch (e) {
      notify('Failed to load blueprint: ' + e.message);
    }
  }

  onMount(() => {
    loadData();
    if (typeof window !== 'undefined' && !window.__BLUEPRINT_DATA__) {
      const es = new EventSource('/api/events');
      const push = (label, ev) => {
        try {
          const d = JSON.parse(ev.data);
          sseLogs = [...sseLogs.slice(-150), `[${d.timestamp || ''}] (${d.worker || label}) ${d.message || ev.data}`];
          if (label === 'dispatch_log' || label === 'dispatch_done') sseOpen = true;
          if (label === 'verify_done' || label === 'dispatch_done') loadData();
        } catch {
          sseLogs = [...sseLogs.slice(-150), `[${label}] ${ev.data}`];
        }
      };
      es.addEventListener('ready', (e) => push('ready', e));
      es.addEventListener('probe_start', (e) => push('probe_start', e));
      es.addEventListener('probe_done', (e) => push('probe_done', e));
      es.addEventListener('dispatch_log', (e) => push('dispatch_log', e));
      es.addEventListener('dispatch_done', (e) => push('dispatch_done', e));
      es.addEventListener('verify_done', (e) => push('verify_done', e));
      return () => es.close();
    }
  });

  const allNodes = $derived.by(() => {
    if (!blueprint?.layers) return [];
    const out = [];
    for (const lname of ['app', 'network', 'infra']) {
      for (const n of blueprint.layers[lname]?.nodes || []) {
        out.push({ ...n, layer: n.layer || lname });
      }
    }
    return out;
  });

  const visibleNodes = $derived.by(() => {
    if (activeLayer === 'unified') return allNodes;
    return allNodes.filter((n) => n.layer === activeLayer);
  });

  const nodeById = $derived.by(() => {
    const m = new Map();
    for (const n of allNodes) m.set(n.id, n);
    return m;
  });

  const visibleEdges = $derived.by(() => {
    if (!blueprint?.graph?.arcs) return [];
    const vis = new Set(visibleNodes.map((n) => n.id));
    return blueprint.graph.arcs.filter((a) => vis.has(a.from) && vis.has(a.to));
  });

  const selectedNode = $derived(selectedNodeId ? nodeById.get(selectedNodeId) : null);

  const impactedSet = $derived.by(() => {
    if (!simulatedFailId || !blueprint?.graph_metrics?.nodes) return new Set();
    const m = blueprint.graph_metrics.nodes[simulatedFailId];
    const s = new Set([simulatedFailId]);
    for (const u of m?.upstream_nodes || []) s.add(u);
    return s;
  });

  const blindArcSet = $derived.by(() => {
    const s = new Set();
    if (!simulatedFailId || !blueprint?.graph_metrics?.blind_paths) return s;
    for (const bp of blueprint.graph_metrics.blind_paths) {
      if (!bp.nodes.includes(simulatedFailId)) continue;
      for (let i = 0; i < bp.nodes.length - 1; i++) {
        s.add(bp.nodes[i] + '->' + bp.nodes[i + 1]);
      }
    }
    return s;
  });

  const workItemMap = $derived.by(() => {
    const m = new Map();
    for (const wi of blueprint?.work_items || []) m.set(wi.gap_key, wi);
    return m;
  });

  const verifiedScore = $derived(blueprint?.scores?.verified_score ?? blueprint?.scores?.overall ?? 0);
  const configuredScore = $derived(blueprint?.scores?.configured_score ?? verifiedScore);
  const previewScore = $derived(
    hoveredTask ? Math.min(100, verifiedScore + (hoveredTask.points_gain || 0)) : null
  );

  function sparklinePoints(snaps) {
    if (!snaps || snaps.length < 2) return '';
    const w = 96, h = 24;
    return snaps.map((s, i) => {
      const x = (i / (snaps.length - 1)) * w;
      const y = h - (Math.max(0, Math.min(100, s.verified_score)) / 100) * h;
      return `${x.toFixed(1)},${y.toFixed(1)}`;
    }).join(' ');
  }

  function onCanvasPointerDown(e) {
    if (e.target.closest('.node-card')) return;
    panning = true;
    panStart = { x: e.clientX, y: e.clientY, px: panX, py: panY };
  }

  function onPointerMove(e) {
    if (draggingNode) {
      const dx = (e.clientX - dragStart.x) / scale;
      const dy = (e.clientY - dragStart.y) / scale;
      const n = findMutableNode(draggingNode);
      if (n) {
        n.pos = { ...n.pos, x: Math.round(dragStart.nx + dx), y: Math.round(dragStart.ny + dy) };
        n.pinned = true;
      }
      return;
    }
    if (panning) {
      panX = panStart.px + (e.clientX - panStart.x);
      panY = panStart.py + (e.clientY - panStart.y);
    }
  }

  async function onPointerUp() {
    if (draggingNode) {
      const nid = draggingNode;
      draggingNode = null;
      const n = findMutableNode(nid);
      if (n) {
        overrides.nodes[nid] = { ...(overrides.nodes[nid] || {}), pinned: true, pos: n.pos };
        if (isServer) {
          try {
            await fetch('/api/nodes/' + encodeURIComponent(nid) + '/pin', {
              method: 'PATCH',
              headers: { 'Content-Type': 'application/json' },
              body: JSON.stringify({ pos: n.pos }),
            });
            notify('Pin saved for ' + n.label);
          } catch (e) {
            notify('Pin save failed: ' + e.message);
          }
        }
      }
    }
    panning = false;
  }

  function findMutableNode(id) {
    if (!blueprint?.layers) return null;
    for (const lname of ['app', 'network', 'infra']) {
      const found = (blueprint.layers[lname]?.nodes || []).find((x) => x.id === id);
      if (found) return found;
    }
    return null;
  }

  function startNodeDrag(e, n) {
    e.stopPropagation();
    selectedNodeId = n.id;
    draggingNode = n.id;
    dragStart = { x: e.clientX, y: e.clientY, nx: n.pos?.x || 0, ny: n.pos?.y || 0 };
  }

  function onWheel(e) {
    e.preventDefault();
    const factor = e.deltaY < 0 ? 1.08 : 0.92;
    scale = Math.max(0.35, Math.min(2.2, scale * factor));
  }

  async function copyPrompt(text) {
    try {
      await navigator.clipboard.writeText(text);
      notify('Agent prompt copied');
    } catch {
      const ta = document.createElement('textarea');
      ta.value = text;
      document.body.appendChild(ta);
      ta.select();
      document.execCommand('copy');
      ta.remove();
      notify('Agent prompt copied');
    }
  }

  function openVerifyModal(task) {
    const wi = workItemMap.get(task.gap_id);
    receiptModal = {
      task,
      receipt: wi?.verification_receipt || blueprint?.receipts?.[task.gap_id] || null,
    };
    verifyTarget = '';
  }

  async function runLiveVerify() {
    if (!receiptModal || !isServer) return;
    try {
      const res = await fetch('/api/verify', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          gap_key: receiptModal.task.gap_id,
          target: verifyTarget,
          method: verifyMethod,
        }),
      });
      const d = await res.json();
      if (!res.ok) throw new Error(d.error || 'HTTP ' + res.status);
      receiptModal = { ...receiptModal, receipt: d.receipt };
      await loadData();
      notify('Verification ' + d.receipt.status);
    } catch (e) {
      notify(e.message);
    }
  }

  async function runDispatch(task) {
    if (!isServer || mode === 'strict') return;
    sseOpen = true;
    notify('Dispatching fix agent for ' + task.gap_id + '...');
    try {
      const res = await fetch('/api/dispatch', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ gap_key: task.gap_id }),
      });
      const d = await res.json();
      if (!res.ok) throw new Error(d.error || 'HTTP ' + res.status);
      notify(d.result?.pr_url ? 'Draft PR opened: ' + d.result.pr_url : 'Dispatch completed');
      await loadData();
    } catch (e) {
      notify('Dispatch failed: ' + e.message);
    }
  }

  async function patchWorkItem(gapKey, patch) {
    if (!isServer) {
      notify('Local edit staged (Export Overrides to save)');
      return;
    }
    try {
      const res = await fetch('/api/work-items/' + encodeURIComponent(gapKey), {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(patch),
      });
      const d = await res.json();
      if (!res.ok) throw new Error(d.error || 'HTTP ' + res.status);
      await loadData();
    } catch (e) {
      notify(e.message);
    }
  }

  function exportOverrides() {
    const blob = new Blob([JSON.stringify(overrides, null, 2) + '\n'], { type: 'application/json' });
    const a = document.createElement('a');
    a.href = URL.createObjectURL(blob);
    a.download = 'blueprint.overrides.json';
    a.click();
    URL.revokeObjectURL(a.href);
  }
</script>

<svelte:window onpointermove={onPointerMove} onpointerup={onPointerUp} />

<div class="shell">
  <header class="topbar">
    <div class="brand">
      <span>o11y-blueprint</span>
      {#if blueprint}
        <span class="pill">{blueprint.project}</span>
      {/if}
      <span class="pill {mode}">{mode.toUpperCase()}</span>
    </div>

    <div class="tabs">
      {#each ['unified', 'app', 'network', 'infra'] as tab}
        <button class:active={activeLayer === tab} onclick={() => (activeLayer = tab)}>
          {tab[0].toUpperCase() + tab.slice(1)}
        </button>
      {/each}
    </div>

    <div style="display:flex;align-items:center;gap:10px;">
      <span class="pill ok" title="Only runtime-verified / resolved items">
        Verified {verifiedScore}%
        {#if previewScore !== null}
          <strong>&rarr; {previewScore}%</strong>
        {/if}
      </span>
      <span class="pill warn" title="Static configured + verified items">
        Configured {configuredScore}%
      </span>
      {#if snapshots.length >= 2}
        <svg width="96" height="24" viewBox="0 0 96 24" aria-label="Score trend">
          <polyline fill="none" stroke="#38bdf8" stroke-width="2" points={sparklinePoints(snapshots)} />
        </svg>
      {/if}
      {#if !isServer}
        <button onclick={exportOverrides}>Export Overrides</button>
      {:else}
        <button onclick={() => (sseOpen = !sseOpen)}>SSE Logs ({sseLogs.length})</button>
      {/if}
    </div>
  </header>

  <div class="workspace">
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div
      class="canvas-wrap"
      class:panning
      onpointerdown={onCanvasPointerDown}
      onwheel={onWheel}
    >
      <div class="stage" style="transform: translate({panX}px, {panY}px) scale({scale});">
        <svg class="edges-svg">
          {#each visibleEdges as arc (arc.id)}
            {@const from = nodeById.get(arc.from)}
            {@const to = nodeById.get(arc.to)}
            {#if from && to}
              {@const x1 = (from.pos?.x || 0) + (from.pos?.w || 210) / 2}
              {@const y1 = (from.pos?.y || 0) + (from.pos?.h || 88) / 2}
              {@const x2 = (to.pos?.x || 0) + (to.pos?.w || 210) / 2}
              {@const y2 = (to.pos?.y || 0) + (to.pos?.h || 88) / 2}
              {@const isBlind = blindArcSet.has(arc.from + '->' + arc.to)}
              {@const isDim = simulatedFailId && !impactedSet.has(arc.from) && !impactedSet.has(arc.to)}
              <line
                x1={x1} y1={y1} x2={x2} y2={y2}
                class:blind-arc={isBlind}
                stroke={isBlind ? '#ef4444' : arc.relation_type === 'runs_on' ? '#a78bfa' : '#475569'}
                stroke-width={hoveredTask && hoveredTask.target_id === arc.edge_id ? 3.5 : 1.75}
                stroke-dasharray={arc.relation_type === 'runs_on' ? '4 4' : undefined}
                opacity={isDim ? 0.15 : 0.85}
              />
            {/if}
          {/each}
        </svg>

        {#each visibleNodes as n (n.id)}
          {@const nm = blueprint?.graph_metrics?.nodes?.[n.id]}
          {@const isFail = simulatedFailId === n.id}
          {@const isImpacted = simulatedFailId && impactedSet.has(n.id) && !isFail}
          {@const isDim = simulatedFailId && !impactedSet.has(n.id)}
          {@const isHover = hoveredTask && hoveredTask.target_id === n.id}
          <!-- svelte-ignore a11y_no_static_element_interactions -->
          <div
            class="node-card layer-{n.layer}"
            class:selected={selectedNodeId === n.id}
            class:hovered={isHover}
            class:failed={isFail}
            class:impacted={isImpacted}
            class:dimmed={isDim}
            style="left:{n.pos?.x || 0}px;top:{n.pos?.y || 0}px;width:{n.pos?.w || 210}px;"
            onpointerdown={(e) => startNodeDrag(e, n)}
          >
            <div class="node-head">
              <span class="node-title">{n.label}</span>
              {#if blueprint?.scores?.nodes?.[n.id] !== undefined}
                <span class="pill">{blueprint.scores.nodes[n.id]}%</span>
              {/if}
            </div>
            <div class="node-sub">
              <span>{n.kind || n.layer}</span>
              {#if n.runtime?.type === 'host'}
                <span class="pill">host</span>
              {/if}
              {#if n.discovered_in_runtime}
                <span class="pill warn">runtime</span>
              {/if}
              {#if nm?.spof}
                <span class="pill danger">SPOF</span>
              {/if}
              {#if n.runtime?.placement?.label}
                <span>@ {n.runtime.placement.label}</span>
              {/if}
            </div>
          </div>
        {/each}
      </div>

      <div class="canvas-controls">
        <button onclick={() => (scale = Math.min(2.2, scale * 1.15))}>+</button>
        <button onclick={() => (scale = Math.max(0.35, scale * 0.85))}>-</button>
        <button onclick={() => { panX = 24; panY = 24; scale = 0.92; }}>Reset</button>
        {#if simulatedFailId}
          <button class="pill danger" onclick={() => (simulatedFailId = null)}>
            Exit Outage Simulation
          </button>
        {/if}
      </div>

      {#if toast}
        <div style="position:absolute;top:12px;left:14px;z-index:30;" class="pill warn">{toast}</div>
      {/if}
    </div>

    <aside class="drawer">
      <div class="drawer-scroll">
        {#if selectedNode}
          {@const sm = blueprint?.graph_metrics?.nodes?.[selectedNode.id]}
          <div class="card">
            <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;">
              <strong>{selectedNode.label}</strong>
              <button onclick={() => (selectedNodeId = null)}>Close</button>
            </div>
            <p style="margin:6px 0;color:var(--muted);">{selectedNode.description || selectedNode.id}</p>
            <div style="display:flex;flex-wrap:wrap;gap:6px;margin-bottom:8px;">
              <span class="pill">{selectedNode.layer}</span>
              {#if sm}
                <span class="pill">Blast radius: {sm.blast_radius}</span>
                {#if sm.spof}<span class="pill danger">SPOF</span>{/if}
              {/if}
            </div>
            {#if selectedNode.layer === 'infra' || selectedNode.layer === 'network'}
              <button
                class:danger={simulatedFailId === selectedNode.id}
                onclick={() => (simulatedFailId = simulatedFailId === selectedNode.id ? null : selectedNode.id)}
              >
                {simulatedFailId === selectedNode.id ? 'Stop Simulating Failure' : 'Simulate Failure'}
              </button>
            {/if}
          </div>
        {/if}

        <div class="card">
          <div style="display:flex;justify-content:space-between;align-items:center;">
            <strong>Path to 100% Roadmap</strong>
            <span class="pill">{blueprint?.gaps?.filter((g) => !g.dismissed).length || 0} gaps</span>
          </div>

          {#each blueprint?.plan?.phases || [] as phase (phase.phase)}
            <div style="margin-top:10px;border-top:1px solid var(--border);padding-top:8px;">
              <button
                class="phase-head"
                onclick={() => (openPhases[phase.phase] = !openPhases[phase.phase])}
              >
                <span>{openPhases[phase.phase] ? '▾' : '▸'} {phase.name}</span>
                <span class="pill ok">+{phase.points_gain} pts</span>
              </button>

              {#if openPhases[phase.phase]}
                {#each phase.tasks as task (task.gap_id)}
                  {@const wi = workItemMap.get(task.gap_id)}
                  {@const status = wi?.status || (task.configured ? 'implemented' : 'open')}
                  <!-- svelte-ignore a11y_no_static_element_interactions -->
                  <div
                    class="task-item"
                    onmouseenter={() => (hoveredTask = task)}
                    onmouseleave={() => (hoveredTask = null)}
                  >
                    <div style="display:flex;justify-content:space-between;gap:6px;">
                      <strong>{task.title}</strong>
                      <span class="pill">+{task.points_gain}</span>
                    </div>
                    <div style="font-size:11px;color:var(--muted);margin-top:3px;">
                      {task.target_id} · blast {task.blast_radius} · {task.severity}
                    </div>
                    {#if status === 'implemented'}
                      <div style="margin-top:5px;">
                        <span class="pill warn">Needs Runtime Proof</span>
                      </div>
                    {:else if status === 'regression'}
                      <div style="margin-top:5px;">
                        <span class="pill danger">Regression</span>
                      </div>
                    {/if}
                    {#if wi?.external_ref}
                      <div style="margin-top:4px;font-size:11px;">
                        PR: <a href={wi.external_ref} target="_blank" rel="noreferrer" style="color:var(--app);">{wi.external_ref}</a>
                      </div>
                    {/if}

                    <div class="task-meta">
                      <select
                        value={status}
                        onchange={(e) => patchWorkItem(task.gap_id, { status: e.currentTarget.value })}
                      >
                        <option value="open">open</option>
                        <option value="in_progress">in_progress</option>
                        <option value="implemented">implemented</option>
                        <option value="regression">regression</option>
                      </select>
                      <input
                        placeholder="owner"
                        value={wi?.owner || ''}
                        onchange={(e) => patchWorkItem(task.gap_id, { owner: e.currentTarget.value })}
                      />
                      <input
                        placeholder="milestone"
                        value={wi?.milestone || ''}
                        onchange={(e) => patchWorkItem(task.gap_id, { milestone: e.currentTarget.value })}
                      />
                    </div>

                    <div class="task-actions">
                      <button onclick={() => copyPrompt(task.agent_prompt)}>Copy Agent Prompt</button>
                      <button onclick={() => openVerifyModal(task)}>Verify Now</button>
                      <button
                        disabled={!isServer || mode === 'strict'}
                        title={!isServer ? 'Requires Workspace Mode server' : mode === 'strict' ? 'Disabled in STRICT policy mode' : 'Dispatch BYOA fix agent in git worktree'}
                        onclick={() => runDispatch(task)}
                      >
                        Fix &amp; Open PR
                      </button>
                    </div>
                  </div>
                {/each}
              {/if}
            </div>
          {/each}
        </div>
      </div>

      {#if isServer && sseOpen}
        <div class="sse-drawer">
          <div class="sse-head">
            <span>Live SSE Stream (/api/events)</span>
            <button onclick={() => (sseOpen = false)}>Hide</button>
          </div>
          <div class="sse-log">{sseLogs.length ? sseLogs.join('\n') : 'Connected — waiting for probe or dispatch events...'}</div>
        </div>
      {/if}
    </aside>
  </div>
</div>

{#if receiptModal}
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div class="modal-backdrop" onclick={() => (receiptModal = null)}>
    <div class="modal" onclick={(e) => e.stopPropagation()}>
      <div style="display:flex;justify-content:space-between;align-items:center;">
        <strong>Verification Receipt</strong>
        <button onclick={() => (receiptModal = null)}>Close</button>
      </div>
      <p style="color:var(--muted);margin:6px 0;">{receiptModal.task.gap_id}</p>

      {#if receiptModal.receipt}
        <pre class="code">{JSON.stringify(receiptModal.receipt, null, 2)}</pre>
      {:else}
        <p style="color:var(--muted);">No runtime verification receipt recorded yet.</p>
      {/if}

      {#if isServer}
        <div style="display:flex;gap:6px;margin-top:10px;">
          <select bind:value={verifyMethod}>
            <option value="http-probe">http-probe</option>
            <option value="tls-check">tls-check</option>
          </select>
          <input style="flex:1;" placeholder="https://service.example/healthz" bind:value={verifyTarget} />
          <button
            disabled={mode === 'strict' || !verifyTarget}
            title={mode === 'strict' ? 'Live verify disabled in STRICT mode' : 'Run read-only live check'}
            onclick={runLiveVerify}
          >
            Run Check
          </button>
        </div>
      {/if}
    </div>
  </div>
{/if}
