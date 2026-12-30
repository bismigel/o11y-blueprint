<script>
  import { onMount } from 'svelte';

  let blueprint = $state(null);
  let project = $state(null);
  let projects = $state([]);
  let chatMessages = $state([]);
  let showProjectModal = $state(false);
  let showWizardModal = $state(false);
  let showIntegrationsModal = $state(false);
  let showGenerateModal = $state(false);
  let genTarget = $state('prom'); // prom | grafana | datadog
  let genArtifact = $state(null);
  let genLoading = $state(false);
  let wizardStep = $state(1);
  let wizName = $state('');
  let wizStack = $state('VictoriaMetrics + Grafana');
  let wizSources = $state([{ role: 'app', path: '' }]);
  let wizNotes = $state('');
  let wizAIDump = $state('');
  let wizMCPs = $state([]);
  let wizK8sNs = $state('');
  let wizPromURL = $state('');
  let wizLogsURL = $state('');
  let wizTracesURL = $state('');
  let wizAlertsURL = $state('');
  let wizGrafanaURL = $state('');
  let wizDatadogSite = $state('');
  let integStatus = $state(null);
  let integTargetStack = $state('');
  let integTestResults = $state({});
  let newProjName = $state('');
  let newSourceRole = $state('gitops');
  let newSourcePath = $state('');
  let notesDraft = $state('');
  let chatInput = $state('');
  let chatLiveLines = $state([]);
  let chatElapsed = $state(0);
  let chatScrollEl = $state(null);
  let availableModels = $state([]);
  let defaultModel = $state('');
  let selectedModel = $state('');
  let lightTheme = $state(false);
  let canvasWrapEl = $state(null);

  function displayLabel(n) {
    if (!n) return '';
    if (!plainLabels) return n.id;
    let s = (n.label || n.service || n.id)
      .replace(/^(Deployment|StatefulSet|DaemonSet|CronJob|Job|Service|Ingress|Compose|NetworkPolicy)\s+/i, '')
      .replace(/^infra-(?:http|postgres|redis|host|node|deployment|statefulset)-/i, '')
      .replace(/^net-(?:ingress|service)-/i, '');
    if (n.runtime_type === 'host') return n.label;
    return s
      .split(/[-_]+/)
      .filter(Boolean)
      .map((w) => (/^(api|db|pg|k8s|ai|cv|ui|tls|dns|http|llm)$/i.test(w) ? w.toUpperCase() : w[0].toUpperCase() + w.slice(1)))
      .join(' ');
  }

  function stepDisplay(id) {
    const n = (blueprint?.nodes || []).find((x) => x.id === id);
    return n ? displayLabel(n) : id;
  }

  function toggleTheme() {
    lightTheme = !lightTheme;
    document.documentElement.classList.toggle('light', lightTheme);
  }
  let activeLayer = $state('unified'); // unified | app | infra | network
  let netSubMode = $state('journey'); // journey | host_flows
  let showPolicies = $state(false);
  let showCompose = $state(false);
  let plainLabels = $state(true);
  let diagramLocked = $state(false);
  let selectedJourneyId = $state('');
  let searchQuery = $state('');
  let drawerTab = $state('chat'); // chat | inspector | gaps
  let navCollapsed = $state(false);
  let drawerOpen = $state(true);
  let selectedNodeId = $state(null);
  let selectedEdgeId = $state(null);
  let selectedGapId = $state(null);
  let hoveredGapTarget = $state(null);
  let filterLayer = $state('');
  let filterStatus = $state('');
  let filterPillar = $state('');
  let quickWinsOnly = $state(false);
  let busy = $state('');
  let fixElapsed = $state(0);
  let fixStatusBanner = $state('');
  let fixLiveLines = $state([]);
  let lastFixResult = $state(null);
  let toast = $state('');
  let readOnly = $state(false);
  let snapshots = $state([]);
  let runtimeNs = $state('');
  let runtimePromURL = $state('');
  let runtimeLogsURL = $state('');
  let runtimeTracesURL = $state('');
  let runtimeAlertsURL = $state('');
  let runtimeGrafanaURL = $state('');
  let runtimeDatadogSite = $state('');
  let runtimeSyncMsg = $state('');
  let liveTelemetry = $state(null);
  let showTelemetryFlow = $state(false);
  let blastNodeId = $state('');

  // Agent Fix modal state
  let showFixModal = $state(false);
  let showGapDetailModal = $state(false);
  let gapDiffData = $state(null);
  let gapDiffLoading = $state(false);
  let gapDiffErr = $state('');
  let pushLiveLines = $state([]);
  let pushError = $state('');
  let fixTargetGap = $state(null);
  let fixModelChoice = $state('');
  let fixRepoChoice = $state('');
  let fixStage = $state('idle'); // idle | worktree | agent | proof | commit | done | error
  let fixErrIdx = $state(0);
  let fixLogOpen = $state(true);
  let fixLogEl = $state(null);
  let fixingTargetId = $state('');

  // Pan & zoom + local drag offsets
  let panX = $state(28);
  let panY = $state(62);
  let scale = $state(0.9);
  let panning = $state(false);
  let panStart = { x: 0, y: 0, px: 0, py: 0 };
  let dragOffsets = $state({});
  let draggingNode = $state(null);
  let dragStart = { x: 0, y: 0, ox: 0, oy: 0 };

  function notify(msg) {
    toast = msg;
    setTimeout(() => { if (toast === msg) toast = ''; }, 4000);
  }

  function isOfflineHydrated() {
    return typeof window !== 'undefined' && Boolean(window.__BLUEPRINT_DATA__);
  }

  async function load() {
    if (isOfflineHydrated()) {
      // Zero-API offline mode: hydrate from the static snapshot embedded in the page.
      const d = window.__BLUEPRINT_DATA__;
      blueprint = d.blueprint || null;
      snapshots = d.snapshots || [];
      liveTelemetry = d.telemetry || null;
      readOnly = true;
      if (d.projects_data && Object.keys(d.projects_data).length > 0) {
        projects = Object.values(d.projects_data).map((p) => ({ id: p.id, name: p.name }));
        project = d.project || { id: blueprint?.project || projects[0].id, name: blueprint?.project || projects[0].name };
      } else {
        project = d.project || null;
        projects = d.projects || [];
      }
      chatMessages = d.messages || [];
      if (project) notesDraft = project.context_notes || '';
      if (blueprint?.journeys?.length && !selectedJourneyId) {
        selectedJourneyId = blueprint.journeys[0].id;
      }
      if (!blueprint?.journeys?.length) {
        netSubMode = 'host_flows';
      }
      return;
    }
    try {
      const res = await fetch('/api/blueprint');
      if (!res.ok) throw new Error('HTTP ' + res.status);
      const data = await res.json();
      blueprint = data.blueprint;
      project = data.project || null;
      projects = data.projects || [];
      chatMessages = data.messages || [];
      readOnly = Boolean(data.readonly);
      snapshots = data.snapshots || [];
      if (project) notesDraft = project.context_notes || '';
      if (blueprint?.journeys?.length && !selectedJourneyId) {
        selectedJourneyId = blueprint.journeys[0].id;
      }
      if (!blueprint?.journeys?.length) {
        netSubMode = 'host_flows';
      }
    } catch (e) {
      notify('Failed to load blueprint: ' + e.message);
    }
  }

  async function loadModels() {
    try {
      const res = await fetch('/api/models');
      if (!res.ok) return;
      const d = await res.json();
      availableModels = d.models || [];
      defaultModel = d.default_model || '';
      selectedModel = d.selected_model || '';
    } catch {}
  }

  async function saveSelectedModel(val) {
    selectedModel = val;
    try {
      await fetch('/api/models', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ model: val }),
      });
      notify('Model set to ' + (val || `pi default (${defaultModel || 'auto'})`));
    } catch (e) {
      notify('Failed to save model: ' + e.message);
    }
  }

  async function clearChat() {
    try {
      const q = project?.id ? '?project_id=' + encodeURIComponent(project.id) : '';
      const res = await fetch('/api/chat' + q, { method: 'DELETE' });
      if (!res.ok) throw new Error('HTTP ' + res.status);
      chatMessages = [];
      chatLiveLines = [];
      notify('Chat history cleared (project context notes preserved)');
    } catch (e) {
      notify('Clear chat failed: ' + e.message);
    }
  }

  async function loadRuntimeConfig() {
    try {
      const res = await fetch('/api/runtime/config');
      if (!res.ok) return;
      const d = await res.json();
      if (d.k8s_namespace) runtimeNs = d.k8s_namespace;
      if (d.prom_url) runtimePromURL = d.prom_url;
      if (d.logs_url) runtimeLogsURL = d.logs_url;
      if (d.traces_url) runtimeTracesURL = d.traces_url;
      runtimeAlertsURL = d.alerts_url || '';
      runtimeGrafanaURL = d.grafana_url || '';
      runtimeDatadogSite = d.datadog_site || '';
    } catch {}
  }

  async function loadLiveTelemetry() {
    if (isOfflineHydrated()) return;
    try {
      const res = await fetch('/api/telemetry/live');
      if (!res.ok) return;
      liveTelemetry = await res.json();
    } catch {}
  }

  async function saveMonitoringLinks() {
    if (readOnly) { notify('Read-only mode enabled'); return; }
    busy = 'links';
    try {
      const res = await fetch('/api/runtime/config', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          alerts_url: runtimeAlertsURL.trim(),
          grafana_url: runtimeGrafanaURL.trim(),
          datadog_site: runtimeDatadogSite.trim(),
        }),
      });
      if (!res.ok) throw new Error('HTTP ' + res.status);
      await loadLiveTelemetry();
      notify('Saved monitoring links & refreshed live telemetry');
    } catch (e) {
      notify('Save failed: ' + e.message);
    } finally {
      busy = '';
    }
  }

  async function syncRuntime() {
    busy = 'sync';
    runtimeSyncMsg = 'Syncing read-only K8s placement & VictoriaMetrics / Logs / Traces...';
    try {
      const res = await fetch('/api/runtime/sync', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          project_id: project?.id || '',
          k8s_namespace: runtimeNs.trim(),
          prom_url: runtimePromURL.trim(),
          logs_url: runtimeLogsURL.trim(),
          traces_url: runtimeTracesURL.trim(),
        }),
      });
      const d = await res.json();
      if (!res.ok) throw new Error(d.error || 'sync failed');
      blueprint = d.blueprint;
      if (d.project) project = d.project;
      const v = d.verify || {};
      const msg = `${d.sync?.notes || 'Synced'} · Verified ${v.checked || 0}, resolved ${v.resolved?.length || 0} (Score ${d.score?.overall ?? 0}%)`;
      runtimeSyncMsg = msg;
      notify(msg);
      setTimeout(() => resetView(), 40);
    } catch (e) {
      runtimeSyncMsg = 'Sync failed: ' + e.message;
      notify('Runtime sync failed: ' + e.message);
    } finally {
      busy = '';
    }
  }

  async function loadIntegrations() {
    if (isOfflineHydrated()) return;
    try {
      const res = await fetch('/api/integrations/status');
      if (!res.ok) return;
      const d = await res.json();
      integStatus = d.status || null;
      integTargetStack = d.target_stack || '';
    } catch {}
  }

  async function testRuntimeIntegration(kind, url = '', namespace = '') {
    integTestResults = { ...integTestResults, [kind]: { loading: true } };
    try {
      const res = await fetch('/api/integrations/test-runtime', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ kind, url, namespace }),
      });
      const d = await res.json();
      integTestResults = { ...integTestResults, [kind]: { ok: Boolean(d.ok), detail: d.detail || '' } };
    } catch (e) {
      integTestResults = { ...integTestResults, [kind]: { ok: false, detail: e.message } };
    }
  }

  function openWizard() {
    wizardStep = 1;
    wizName = '';
    wizStack = 'VictoriaMetrics + Grafana';
    wizSources = [{ role: 'app', path: '' }];
    wizNotes = '';
    wizAIDump = '';
    wizMCPs = [];
    wizK8sNs = '';
    wizPromURL = '';
    wizLogsURL = '';
    wizTracesURL = '';
    wizAlertsURL = '';
    wizGrafanaURL = '';
    wizDatadogSite = '';
    loadIntegrations();
    showWizardModal = true;
  }

  function openIntegrations() {
    loadIntegrations();
    showIntegrationsModal = true;
  }

  async function discoverViaMCP() {
    if (readOnly) { notify('Read-only mode enabled'); return; }
    const mcps = (integStatus?.mcp_servers || []).map((m) => `${m.name} (${m.category})`).join(', ');
    showIntegrationsModal = false;
    drawerOpen = true;
    drawerTab = 'chat';
    chatInput = `Using read-only queries on my configured MCP servers (${mcps || 'Datadog/Grafana/AWS/GCP'}) and attached repos, discover existing monitoring setup for "${project?.name || blueprint?.project || 'this project'}": find Grafana URL & dashboard UIDs, Prometheus/VictoriaMetrics/vmalert URLs, Datadog site/monitors, and any cloud infra/network resources (ALB, RDS, SQS, DNS) not yet on the diagram. Save discovered endpoints with set_runtime_config, add missing cloud/monitoring nodes with upsert_node/upsert_edge, and summarize findings with append_notes.`;
    await sendChat();
    await loadRuntimeConfig();
    await loadLiveTelemetry();
  }

  async function loadGeneratedArtifact(target = genTarget) {
    genTarget = target;
    genLoading = true;
    genArtifact = null;
    try {
      if (isOfflineHydrated()) {
        const d = window.__BLUEPRINT_DATA__;
        const activeEntry = project?.id && d?.projects_data?.[project.id] ? d.projects_data[project.id] : d;
        if (activeEntry?.generated?.[target]) {
          genArtifact = activeEntry.generated[target];
          return;
        }
        genArtifact = {
          target,
          filename: `o11y-${blueprint?.project || 'service'}.${target === 'prom' ? 'yaml' : 'json'}`,
          format: target === 'prom' ? 'yaml' : 'json',
          summary: 'Run `o11y-blueprint generate --target ' + target + '` locally with the CLI to export full files.',
          content: `# Offline demo mode — run locally:\no11y-blueprint generate --target ${target} --out ./o11y-generated\n`,
        };
        return;
      }
      const res = await fetch('/api/generate?target=' + encodeURIComponent(target));
      const d = await res.json();
      if (!res.ok) throw new Error(d.error || `HTTP ${res.status}`);
      genArtifact = d;
    } catch (e) {
      notify('Generate failed: ' + e.message);
    } finally {
      genLoading = false;
    }
  }

  function openGenerateModal() {
    showGenerateModal = true;
    loadGeneratedArtifact(genTarget);
  }

  function downloadGeneratedArtifact() {
    if (!genArtifact?.content) return;
    const blob = new Blob([genArtifact.content], { type: 'text/plain;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = genArtifact.filename || 'o11y-generated.txt';
    a.click();
    URL.revokeObjectURL(url);
    notify(`Downloaded ${a.download}`);
  }

  function toggleWizMCP(name) {
    if (wizMCPs.includes(name)) wizMCPs = wizMCPs.filter((x) => x !== name);
    else wizMCPs = [...wizMCPs, name];
  }

  async function startProjectWithAI() {
    if (readOnly) { notify('Read-only mode enabled'); return; }
    const name = wizName.trim() || 'new-project';
    busy = 'wizard';
    try {
      const res = await fetch('/api/projects', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name, context_notes: '' }),
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(d.error || `HTTP ${res.status}`);
      await load();
      showWizardModal = false;
      drawerOpen = true;
      drawerTab = 'chat';
      const starter = wizAIDump.trim()
        ? `Set up this new project ("${name}") from my description below. Attach any repos/URLs with add_source, set_target_stack, set_runtime_config, append_notes, run trigger_probe, and map any missing nodes/edges/journeys:\n\n${wizAIDump.trim()}`
        : `Help me set up this new project ("${name}"). Ask me for my repo paths/URLs, target observability stack (Datadog/Grafana/Prometheus/VictoriaMetrics), and architecture notes, then autofill the project sources, context, and diagram.`;
      chatInput = starter;
      if (wizAIDump.trim()) {
        await sendChat();
      } else {
        notify(`Project "${name}" created — describe your stack in AI Architect chat`);
      }
    } catch (e) {
      notify('AI onboarding failed: ' + e.message);
    } finally {
      busy = '';
    }
  }

  async function submitWizard() {
    if (readOnly) { notify('Read-only mode enabled'); return; }
    if (!wizName.trim()) { notify('Enter a project name'); return; }
    busy = 'wizard';
    try {
      const res = await fetch('/api/projects/wizard', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({
          name: wizName.trim(),
          target_stack: wizStack,
          sources: wizSources.filter((s) => s.path.trim()),
          context_notes: wizNotes,
          enabled_mcps: wizMCPs,
          k8s_namespace: wizK8sNs.trim(),
          prom_url: wizPromURL.trim(),
          logs_url: wizLogsURL.trim(),
          traces_url: wizTracesURL.trim(),
          alerts_url: wizAlertsURL.trim(),
          grafana_url: wizGrafanaURL.trim(),
          datadog_site: wizDatadogSite.trim(),
        }),
      });
      const d = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(d.error || `HTTP ${res.status}`);
      project = d.project || project;
      projects = d.projects || projects;
      blueprint = d.blueprint || blueprint;
      notesDraft = project?.context_notes || '';
      selectedNodeId = null;
      selectedEdgeId = null;
      selectedGapId = null;
      selectedJourneyId = blueprint?.journeys?.[0]?.id || '';
      showWizardModal = false;
      activeLayer = 'overview';
      notify(`Created & mapped project "${wizName.trim()}"`);
      await loadRuntimeConfig();
      await loadLiveTelemetry();
    } catch (e) {
      notify('Project wizard failed: ' + e.message);
    } finally {
      busy = '';
    }
  }

  function copyFixPrompt(gap) {
    if (!gap) return;
    const lines = [
      `Fix observability gap \`${gap.id}\` in project \`${blueprint?.project || project?.name || 'project'}\`.`,
      '',
      `- **Title:** ${gap.title}`,
      `- **Layer / Rule:** ${gap.layer} / ${gap.rule_id}`,
      `- **Target Component:** \`${gap.target_id}\``,
      gap.evidence_file ? `- **Evidence File:** \`${gap.evidence_file}\`` : '',
      integTargetStack ? `- **Target Stack:** ${integTargetStack} (OpenTelemetry-first)` : '',
      '',
      '### Requirements',
      '1. Make the minimal surgical change in this repository.',
      '2. Prefer runtime-native OTLP settings for third-party images (avoid duplicate unused `OTEL_*` vars).',
      '3. If wiring tracing, always set an explicit sampling ratio (e.g. `0.1` prod default) so root spans are not silently dropped.',
      '4. Update any `NetworkPolicy` / `CiliumNetworkPolicy` if collector egress or Prometheus scrape ingress is blocked.',
      '5. Never capture passwords, tokens, cookies, or authorization headers in spans or logs.',
      '6. Provide a smoke-check command and rollback note.',
    ].filter((l) => l !== '');
    copyText(lines.join('\n'), 'Fix prompt');
  }

  onMount(() => {
    const offline = isOfflineHydrated();
    load();
    if (!offline) {
      loadModels();
      loadRuntimeConfig();
      loadIntegrations();
      loadLiveTelemetry();
    }
  });

  const hasK8s = $derived(
    (blueprint?.nodes || []).some((n) => n.layer === 'infra' && n.platform === 'kubernetes')
  );
  const policyCount = $derived(
    (blueprint?.nodes || []).filter((n) => n.kind === 'networkpolicy').length
  );
  const composeCount = $derived(
    (blueprint?.nodes || []).filter((n) => n.platform === 'compose').length
  );
  const allNodes = $derived(
    (blueprint?.nodes || []).filter((n) => {
      if (!showPolicies && n.kind === 'networkpolicy') return false;
      if (!showCompose && hasK8s && n.platform === 'compose') return false;
      return true;
    })
  );
  const allEdges = $derived(blueprint?.edges || []);
  const allGaps = $derived(blueprint?.gaps || []);
  const viewNames = { overview: 'Overview', unified: 'Service Map', app: 'User Journeys', infra: 'Infrastructure', network: 'Network Map' };
  const currentViewName = $derived(viewNames[activeLayer] || 'Overview');
  const openGapCount = $derived(allGaps.filter((g) => g.status !== 'resolved').length);
  const journeys = $derived(blueprint?.journeys || []);

  const activeJourney = $derived(
    journeys.find((j) => j.id === selectedJourneyId) || null
  );

  // Gaps grouped by target_id
  const gapsByTarget = $derived.by(() => {
    const m = new Map();
    for (const g of allGaps) {
      const arr = m.get(g.target_id) || [];
      arr.push(g);
      m.set(g.target_id, arr);
    }
    return m;
  });

  // Compute guaranteed non-overlapping dynamic band layout per view mode
  const layoutData = $derived.by(() => {
    const pos = new Map();
    const bands = [];
    const W = 224, H = 92, GX = 48, GY = 42, PAD_X = 48, PAD_TOP = 42, PAD_BOT = 24, BAND_GAP = 36;

    const placeBand = (title, list, startY, cols) => {
      if (!list.length) return startY;
      const rows = Math.max(1, Math.ceil(list.length / cols));
      const bandW = Math.max(760, PAD_X * 2 + Math.min(list.length, cols) * W + Math.max(0, Math.min(list.length, cols) - 1) * GX);
      const bandH = PAD_TOP + rows * H + Math.max(0, rows - 1) * GY + PAD_BOT;
      bands.push({ title, top: startY, height: bandH, width: bandW });
      list.forEach((n, i) => {
        const col = i % cols;
        const row = Math.floor(i / cols);
        pos.set(n.id, {
          x: 24 + PAD_X + col * (W + GX),
          y: startY + PAD_TOP + row * (H + GY),
          w: W,
          h: H,
        });
      });
      return startY + bandH + BAND_GAP;
    };

    let y = 32;
    if (activeLayer === 'unified') {
      y = placeBand('App Layer · Services & User Journeys', allNodes.filter((n) => n.layer === 'app'), y, 5);
      y = placeBand('Network Layer · Ingress, Services & Hops', allNodes.filter((n) => n.layer === 'network'), y, 5);
      y = placeBand('Infra Layer · Workloads, Pods & Servers', allNodes.filter((n) => n.layer === 'infra'), y, 5);
    } else if (activeLayer === 'app') {
      if (activeJourney) {
        // Show the exact ordered steps of the selected User Journey left-to-right.
        const stepNodes = activeJourney.steps
          .map((id) => (blueprint?.nodes || []).find((n) => n.id === id))
          .filter(Boolean);
        placeBand(`Journey · ${activeJourney.name}`, stepNodes, y, 4);
      } else {
        const list = allNodes.filter((n) => n.layer === 'app' || (n.layer === 'infra' && n.runtime_type === 'external'));
        placeBand('All App Services & External Dependencies', list, y, 4);
      }
    } else if (activeLayer === 'infra') {
      const apps = allNodes.filter((n) => n.layer === 'app');
      const workloads = allNodes.filter((n) => n.layer === 'infra' && n.runtime_type !== 'host' && n.runtime_type !== 'external' && n.runtime_type !== 'collector');
      const hosts = allNodes.filter((n) => n.layer === 'infra' && n.runtime_type === 'host');
      const collectors = allNodes.filter((n) => n.layer === 'infra' && n.runtime_type === 'collector');
      y = placeBand('Applications', apps, y, 5);
      y = placeBand('Workloads & Pods', workloads, y, 5);
      y = placeBand('Servers & Physical Hosts', hosts, y, 5);
      placeBand('Observability Collectors & Agents (OTel / Metrics)', collectors, y, 5);
    } else if (activeLayer === 'network') {
      if (netSubMode === 'journey' && activeJourney) {
        const chainIds = [];
        for (const id of activeJourney.steps || []) {
          if (!chainIds.includes(id)) chainIds.push(id);
        }
        for (const h of activeJourney.hops || []) {
          if (!chainIds.includes(h.from)) chainIds.push(h.from);
          for (const nh of h.network_hops || []) if (!chainIds.includes(nh)) chainIds.push(nh);
          if (!chainIds.includes(h.to)) chainIds.push(h.to);
        }
        const chainNodes = chainIds.map((id) => (blueprint?.nodes || []).find((n) => n.id === id)).filter(Boolean);
        placeBand(`Network Hops · ${activeJourney.name}`, chainNodes, y, 4);
      } else {
        y = placeBand('Network Ingress & Services', allNodes.filter((n) => n.layer === 'network'), y, 5);
        placeBand('Backing Hosts & Workloads', allNodes.filter((n) => n.layer === 'infra' && (n.runtime_type === 'host' || n.runtime_type === 'workload')), y, 5);
      }
    }

    for (const [id, p] of pos.entries()) {
      const off = dragOffsets[id];
      if (off) pos.set(id, { ...p, x: p.x + off.dx, y: p.y + off.dy });
    }
    return { pos, bands };
  });

  const layout = $derived(layoutData.pos);
  const layoutBands = $derived(layoutData.bands);

  function edgePath(e) {
    const a = layout.get(e.from);
    const b = layout.get(e.to);
    if (!a || !b) return '';
    const ax = a.x + a.w / 2, ay = a.y + a.h / 2;
    const bx = b.x + b.w / 2, by = b.y + b.h / 2;
    const dx = bx - ax, dy = by - ay;
    // Vertical curve across bands vs horizontal curve within the same row.
    if (Math.abs(dy) > Math.abs(dx) * 0.6) {
      const sy = dy > 0 ? a.y + a.h : a.y;
      const ty = dy > 0 ? b.y : b.y + b.h;
      const midY = (sy + ty) / 2;
      return `M ${ax} ${sy} C ${ax} ${midY}, ${bx} ${midY}, ${bx} ${ty}`;
    }
    const sx = dx >= 0 ? a.x + a.w : a.x;
    const tx = dx >= 0 ? b.x : b.x + b.w;
    const midX = (sx + tx) / 2;
    return `M ${sx} ${ay} C ${midX} ${ay}, ${midX} ${by}, ${tx} ${by}`;
  }

  const visibleNodes = $derived(
    (blueprint?.nodes || []).filter((n) => layout.has(n.id))
  );

  const journeyEdgePairs = $derived.by(() => {
    const s = new Set();
    if (!activeJourney) return s;
    const steps = activeJourney.steps || [];
    for (let i = 0; i < steps.length - 1; i++) s.add(steps[i] + '->' + steps[i + 1]);
    for (const h of activeJourney.hops || []) s.add(h.from + '->' + h.to);
    return s;
  });

  const visibleEdges = $derived.by(() => {
    const out = [];
    const seen = new Set();
    for (const e of allEdges) {
      if (layout.has(e.from) && layout.has(e.to)) {
        seen.add(e.from + '->' + e.to);
        out.push(e);
      }
    }
    // Always render explicit step-by-step journey arrows when a journey is selected.
    if (activeJourney && activeLayer !== 'infra') {
      const steps = activeJourney.steps || [];
      for (let i = 0; i < steps.length - 1; i++) {
        const key = steps[i] + '->' + steps[i + 1];
        if (layout.has(steps[i]) && layout.has(steps[i + 1]) && !seen.has(key)) {
          seen.add(key);
          out.push({
            id: `journey-step-${i}-${steps[i]}-${steps[i + 1]}`,
            layer: 'app',
            from: steps[i],
            to: steps[i + 1],
            protocol: 'journey',
            relation: 'journey_hop',
          });
        }
      }
    }
    // Optional OTel Telemetry Flow overlay: wired workloads/apps -> otel-collector -> trace/log backends.
    if (showTelemetryFlow && meltStackNodes.length) {
      const otel = meltStackNodes.find((c) => /otel-collector/i.test(c.id)) || meltStackNodes[0];
      if (otel && layout.has(otel.id)) {
        for (const n of visibleNodes) {
          if (n.runtime_type === 'collector' || n.runtime_type === 'host' || n.layer === 'network') continue;
          const m = nodeMelt(n);
          if (m.T.state === 'verified' || m.T.state === 'configured' || m.L.state === 'verified') {
            out.push({
              id: `otel-flow-${n.id}-${otel.id}`,
              layer: 'infra',
              from: n.id,
              to: otel.id,
              protocol: 'otlp',
              relation: 'telemetry_flow',
            });
          }
        }
        for (const backend of meltStackNodes) {
          if (backend.id !== otel.id && layout.has(backend.id)) {
            out.push({
              id: `otel-flow-${otel.id}-${backend.id}`,
              layer: 'infra',
              from: otel.id,
              to: backend.id,
              protocol: 'otlp',
              relation: 'telemetry_flow',
            });
          }
        }
      }
    }
    return out;
  });

  const blastRadiusSet = $derived.by(() => {
    if (!blastNodeId) return null;
    const affected = new Set([blastNodeId]);
    const queue = [blastNodeId];
    while (queue.length) {
      const cur = queue.shift();
      for (const e of allEdges) {
        if (e.to === cur && !affected.has(e.from)) {
          affected.add(e.from);
          queue.push(e.from);
        }
      }
    }
    return affected;
  });

  const blastJourneys = $derived.by(() => {
    if (!blastRadiusSet) return [];
    return journeys.filter((j) => (j.steps || []).some((s) => blastRadiusSet.has(s)));
  });

  const journeySpotlight = $derived.by(() => {
    if (!activeJourney || activeLayer === 'infra') return null;
    const s = new Set(activeJourney.steps || []);
    for (const h of activeJourney.hops || []) {
      s.add(h.from);
      s.add(h.to);
      for (const nh of h.network_hops || []) s.add(nh);
    }
    return s;
  });

  const searchMatches = $derived.by(() => {
    const q = searchQuery.trim().toLowerCase();
    if (!q) return null;
    return new Set(
      visibleNodes
        .filter((n) => n.label.toLowerCase().includes(q) || n.id.toLowerCase().includes(q) || (n.kind || '').toLowerCase().includes(q))
        .map((n) => n.id)
    );
  });

  function gapMeltPillar(g) {
    const r = g?.rule_id || '';
    if (r === 'red_metrics' || r === 'infra_metrics' || r === 'latency_metrics' || r === 'reachability_metrics' || r === 'error_metrics') return 'M';
    if (r === 'log_correlation') return 'L';
    if (r === 'trace_propagation' || r === 'otel_wiring') return 'T';
    return 'E';
  }

  function pillarName(p) {
    if (p === 'M') return 'Metrics';
    if (p === 'E') return 'Events / Probes';
    if (p === 'L') return 'Logs';
    if (p === 'T') return 'Traces / OTel';
    return p;
  }

  function nodeMelt(n) {
    const obs = n?.obs || {};
    const ev = obs.evidence || {};
    const gaps = gapsByTarget.get(n?.id) || [];
    const byPillar = (p) => gaps.filter((g) => gapMeltPillar(g) === p);

    const resolveState = (p, configuredBool, fallbackDetail) => {
      const pg = byPillar(p);
      const resolved = pg.find((g) => g.status === 'resolved');
      if (resolved) {
        return {
          state: 'verified',
          detail: resolved.verification_receipt?.evidence_output || resolved.title,
        };
      }
      const impl = pg.find((g) => g.status === 'implemented');
      if (impl || configuredBool) {
        return {
          state: 'configured',
          detail: fallbackDetail || impl?.evidence_file || impl?.title || 'Configured in code/IaC',
        };
      }
      if (pg.length > 0) {
        return { state: 'missing', detail: pg.map((g) => g.title).join('; ') };
      }
      return { state: 'na', detail: 'Not required for this component' };
    };

    const mCfg = obs.red_metrics || obs.infra_metrics || obs.latency_metrics || obs.error_metrics || obs.scrape_target;
    const eCfg = obs.readiness_probe || obs.liveness_probe || obs.resource_limits || obs.tls_visibility || obs.dns_visibility || Boolean(n?.host_placement);
    const lCfg = obs.log_correlation;
    const tCfg = obs.trace_enabled || obs.otel_wired;

    return {
      M: resolveState('M', mCfg, ev.red_metrics || ev.infra_metrics || ev.latency_metrics || (mCfg ? 'Metrics instrumentation present' : '')),
      E: resolveState('E', eCfg, ev.readiness_probe || ev.resource_limits || ev.tls_visibility || (n?.host_placement ? `Running on ${n.host_placement}` : '')),
      L: resolveState('L', lCfg, ev.log_correlation || (lCfg ? 'Structured logging detected' : '')),
      T: resolveState('T', tCfg, ev.otel_wiring || ev.trace_enabled || (tCfg ? 'OTel / trace propagation detected' : '')),
    };
  }

  const meltStackNodes = $derived(
    (blueprint?.nodes || []).filter((n) => n.runtime_type === 'collector')
  );

  const meltOverview = $derived.by(() => {
    const out = {
      M: { label: 'Metrics', verified: 0, configured: 0, total: 0 },
      E: { label: 'Events', verified: 0, configured: 0, total: 0 },
      L: { label: 'Logs', verified: 0, configured: 0, total: 0 },
      T: { label: 'Traces', verified: 0, configured: 0, total: 0 },
    };
    for (const g of allGaps) {
      const p = gapMeltPillar(g);
      out[p].total += 1;
      if (g.status === 'resolved') out[p].verified += 1;
      else if (g.status === 'implemented') out[p].configured += 1;
    }
    return out;
  });

  // Precomputed MELT state per node (replaces deprecated {@const} tags in templates).
  const nodeMelts = $derived.by(() => {
    const m = new Map();
    for (const n of blueprint?.nodes || []) m.set(n.id, nodeMelt(n));
    return m;
  });

  // MELT overview cards with precomputed percentages (replaces {@const} in the each block).
  const meltCards = $derived(
    ['M', 'E', 'L', 'T'].map((k) => {
      const m = meltOverview[k];
      return {
        k,
        m,
        pctVer: m.total ? Math.round((m.verified / m.total) * 100) : 0,
        pctCfg: m.total ? Math.round((m.configured / m.total) * 100) : 0,
      };
    })
  );

  // Chronological overall-score sparkline points (snapshots arrive oldest-first).
  const sparkPoints = $derived.by(() => {
    const snaps = snapshots || [];
    if (snaps.length < 2) return '';
    const W = 220, H = 48, PAD = 4;
    const vals = snaps.map((s) => Math.max(0, Math.min(100, s.overall ?? 0)));
    const min = Math.min(...vals);
    const max = Math.max(...vals);
    const span = max - min || 1;
    return vals
      .map((v, i) => {
        const x = PAD + (i * (W - PAD * 2)) / (vals.length - 1);
        const y = H - PAD - ((v - min) / span) * (H - PAD * 2);
        return `${x.toFixed(1)},${y.toFixed(1)}`;
      })
      .join(' ');
  });

  // Client-side Markdown summary, used in zero-API offline mode (mirrors GET /api/export/markdown).
  function buildMarkdownSummary() {
    const bp = blueprint || {};
    const sc = bp.score || { overall: 0, app: 0, infra: 0, network: 0, resolved_checks: 0, implemented_checks: 0, open_gaps: 0, needs_human_gaps: 0 };
    const name = project?.name || bp.project || 'Project';
    const prioRank = { P0: 0, P1: 1, P2: 2 };
    const open = allGaps
      .filter((g) => g.status !== 'resolved')
      .slice()
      .sort((a, b) => {
        const pa = prioRank[a.priority] ?? 2;
        const pb = prioRank[b.priority] ?? 2;
        if (pa !== pb) return pa - pb;
        if (a.quick_win !== b.quick_win) return a.quick_win ? -1 : 1;
        return a.title.localeCompare(b.title);
      })
      .slice(0, 10);
    const out = [];
    out.push(`# Observability Overview — ${name}`, '');
    out.push('## Validated Score', '');
    out.push(`- Overall: **${sc.overall ?? 0}%** (proven live by runtime verification)`);
    out.push(`- App layer: ${sc.app ?? 0}% · Infra layer: ${sc.infra ?? 0}% · Network layer: ${sc.network ?? 0}%`);
    out.push(`- Checks: ${sc.resolved_checks ?? 0} resolved live, ${sc.implemented_checks ?? 0} configured awaiting proof, ${sc.open_gaps ?? 0} open gaps (${sc.needs_human_gaps ?? 0} need a human)`, '');
    out.push('## MELT Coverage', '');
    out.push('| Pillar | Verified live | Configured | Total |', '| --- | --- | --- | --- |');
    for (const k of ['M', 'E', 'L', 'T']) {
      const m = meltOverview[k];
      out.push(`| ${k} · ${pillarName(k)} | ${m.verified} | ${m.configured} | ${m.total} |`);
    }
    out.push('', '## Key User Journeys', '');
    const js = bp.journeys || [];
    if (!js.length) {
      out.push('No user journeys mapped yet.', '');
    } else {
      for (const j of js) out.push(`- **${j.name}**: ${(j.steps || []).join(' → ')}`);
      out.push('');
    }
    out.push('## Top Open Gaps', '');
    if (!open.length) {
      out.push('No open gaps — all checks resolved.');
    } else {
      open.forEach((g, i) => out.push(`${i + 1}. **[${g.priority || 'P2'}/${g.layer}]** ${g.title} (on \`${g.target_id}\`, status: ${g.status})`));
    }
    return out.join('\n');
  }

  async function copyMarkdown() {
    try {
      let md;
      if (isOfflineHydrated()) {
        md = buildMarkdownSummary();
      } else {
        const res = await fetch('/api/export/markdown');
        if (!res.ok) throw new Error('HTTP ' + res.status);
        md = await res.text();
      }
      await navigator.clipboard.writeText(md);
      notify('Markdown summary copied to clipboard');
    } catch (e) {
      notify('Copy failed: ' + e.message);
    }
  }

  const overviewSummary = $derived.by(() => {
    const score = blueprint?.score || { overall: 0, app: 0, infra: 0, network: 0, total_checks: 0, resolved_checks: 0, implemented_checks: 0, open_gaps: 0, needs_human_gaps: 0 };
    const nodes = blueprint?.nodes || [];
    const apps = nodes.filter((n) => n.layer === 'app');
    const hosts = nodes.filter((n) => n.runtime_type === 'host');
    const workloads = nodes.filter((n) => n.layer === 'infra' && n.runtime_type !== 'host' && n.runtime_type !== 'collector' && n.runtime_type !== 'external' && !(hasK8s && n.platform === 'compose'));
    const entrypoints = nodes.filter((n) => n.layer === 'network' && (n.kind === 'ingress' || n.kind === 'gateway' || n.kind === 'httproute'));
    const quickWins = allGaps.filter((g) => g.quick_win && g.status !== 'resolved');

    let verdict = 'Just getting started';
    let advice = 'Connect live cluster/telemetry sync or tackle the Quick Wins below to build your baseline.';
    if (score.overall >= 80) {
      verdict = 'Production-ready visibility';
      advice = 'Most critical paths are proven live. Keep periodic verification running to catch regressions.';
    } else if (score.overall >= 50) {
      verdict = 'Solid foundation, closing key blind spots';
      advice = 'Core monitoring is proven live. Focus next on the remaining P0 gaps and trace continuity.';
    } else if (score.overall >= 20) {
      verdict = 'Partially visible — core signals verified';
      advice = `${score.resolved_checks} checks are proven live. Next biggest win: resolve the top P0 gaps or run live verification on configured items.`;
    } else if (score.implemented_checks > 0) {
      verdict = 'Instrumentation exists, awaiting live proof';
      advice = `${score.implemented_checks} checks are already configured in code/IaC — click Sync Cluster to prove them live.`;
    }

    const prioRank = { P0: 0, P1: 1, P2: 2 };
    const topActions = allGaps
      .filter((g) => g.status !== 'resolved')
      .slice()
      .sort((a, b) => {
        const pa = prioRank[a.priority] ?? 2;
        const pb = prioRank[b.priority] ?? 2;
        if (pa !== pb) return pa - pb;
        if (a.quick_win !== b.quick_win) return a.quick_win ? -1 : 1;
        return a.title.localeCompare(b.title);
      })
      .slice(0, 6);

    return { score, apps, hosts, workloads, entrypoints, quickWins, verdict, advice, topActions };
  });

  function plainWhy(ruleId) {
    switch (ruleId) {
      case 'red_metrics': return 'Without request rate, error, and latency metrics, slowdowns and outages go unnoticed until users complain.';
      case 'infra_metrics': return 'Without server/container health metrics, CPU/memory exhaustion or crashes cannot be alerted on early.';
      case 'readiness_probe': return 'Without a readiness check, traffic can be routed to a broken or still-starting container.';
      case 'resource_limits': return 'Without memory/CPU limits, one misbehaving service can starve everything else on the same server.';
      case 'log_correlation': return 'Correlated structured logs let engineers trace a single failing user request across services in seconds.';
      case 'trace_enabled':
      case 'trace_propagation': return 'Distributed traces show exactly which service or database call caused a slow checkout or error.';
      case 'otel_wiring': return 'An OpenTelemetry Collector is already running in your cluster — wiring this service sends telemetry with minimal effort.';
      case 'host_placement': return 'Knowing which physical server runs each workload tells you what breaks if a server goes down.';
      case 'tls_visibility': return 'Monitoring TLS/HTTPS prevents surprise certificate expirations and unencrypted traffic.';
      default: return 'Improves end-to-end visibility so on-call engineers can detect and diagnose failures faster.';
    }
  }

  function meltQuestion(k) {
    if (k === 'M') return 'Can we measure speed, traffic & error rates?';
    if (k === 'E') return 'Do we catch crashes, bad deploys & cert expiry?';
    if (k === 'L') return 'Can we search structured logs when things break?';
    return 'Can we follow a user request end-to-end?';
  }

  const filteredGaps = $derived(
    allGaps.filter((g) => {
      if (filterLayer && g.layer !== filterLayer) return false;
      if (filterStatus && g.status !== filterStatus) return false;
      if (filterPillar && gapMeltPillar(g) !== filterPillar) return false;
      if (quickWinsOnly && !g.quick_win) return false;
      return true;
    })
  );

  const selectedNode = $derived(selectedNodeId ? allNodes.find((n) => n.id === selectedNodeId) : null);
  const selectedEdge = $derived(selectedEdgeId ? allEdges.find((e) => e.id === selectedEdgeId) : null);
  const selectedGap = $derived(selectedGapId ? allGaps.find((g) => g.id === selectedGapId) : null);
  const selectedNodeOpenGaps = $derived(
    selectedNode ? (gapsByTarget.get(selectedNode.id) || []).filter((g) => g.status !== 'resolved') : []
  );
  const selectedNodeResolvedGaps = $derived(
    selectedNode ? (gapsByTarget.get(selectedNode.id) || []).filter((g) => g.status === 'resolved') : []
  );

  function edgeHasOpenGap(e) {
    const gs = gapsByTarget.get(e.id) || [];
    return gs.some((g) => g.status !== 'resolved');
  }

  function nodeOpenGapCount(id) {
    const gs = gapsByTarget.get(id) || [];
    return gs.filter((g) => g.status !== 'resolved').length;
  }

  function statusClass(s) {
    if (s === 'resolved') return 'ok';
    if (s === 'implemented' || s === 'agent_in_progress' || s === 'needs_human') return 'warn';
    if (s === 'regression') return 'danger';
    return '';
  }

  function agentActionLink(gap) {
    if (!gap) return null;
    const raw = (gap.pr_url || '').trim();
    if (raw) {
      if (raw.startsWith('branch:')) {
        const branch = raw.slice(7);
        return {
          kind: 'branch',
          badge: 'Local Branch Fix',
          label: 'Branch Fix',
          branch,
          diffCmd: `git diff HEAD..${branch}`,
          mergeCmd: `git merge ${branch}`,
          url: '',
        };
      }
      if (/\/pulls?\/\d+/i.test(raw)) {
        const m = raw.match(/\/pulls?\/(\d+)/i);
        return { kind: 'pr', badge: 'Pull Request', label: m ? `Open PR #${m[1]}` : 'Open PR', url: raw };
      }
      if (/\/compare\//i.test(raw)) {
        return { kind: 'compare', badge: 'Compare Branch', label: 'Compare & Open PR', url: raw };
      }
      if (/\/commits?\//i.test(raw)) {
        return { kind: 'commit', badge: 'Commit', label: 'View Commit', url: raw };
      }
      if (/\/issues?\/\d+/i.test(raw)) {
        const m = raw.match(/\/issues?\/(\d+)/i);
        return { kind: 'issue', badge: 'Issue', label: m ? `View Issue #${m[1]}` : 'View Issue', url: raw };
      }
      if (/^https?:\/\//i.test(raw)) {
        return { kind: 'link', badge: 'Agent Link', label: 'Open Link', url: raw };
      }
    }
    const handoffText = gap.recommendation?.exact_action || '';
    const urlMatch = handoffText.match(/https?:\/\/[^\s"'<>`)\]]+/i);
    if (urlMatch) {
      return { kind: 'handoff_link', badge: 'Handoff Link', label: 'Open Reference', url: urlMatch[0] };
    }
    if (gap.target_url && /^https?:\/\//i.test(gap.target_url)) {
      return { kind: 'target', badge: 'Target Endpoint', label: 'Open Endpoint', url: gap.target_url };
    }
    return null;
  }

  const selectedGapAction = $derived(agentActionLink(selectedGap));

  function nodeClasses(n) {
    const dimJourney = journeySpotlight && (activeLayer === 'unified' || activeLayer === 'app') && !journeySpotlight.has(n.id);
    const dimSearch = searchMatches && !searchMatches.has(n.id);
    const dimBlast = blastRadiusSet && !blastRadiusSet.has(n.id);
    return [
      'node-card',
      'layer-' + n.layer,
      n.runtime_type === 'host' ? 'host-node' : '',
      selectedNodeId === n.id || blastNodeId === n.id ? 'selected' : '',
      hoveredGapTarget === n.id ? 'hovered' : '',
      fixingTargetId === n.id ? 'fixing-target' : '',
      dimJourney || dimSearch || dimBlast ? 'dimmed' : '',
    ].filter(Boolean).join(' ');
  }

  function isJourneyEdge(e) {
    return journeyEdgePairs.has(e.from + '->' + e.to);
  }

  function onCanvasPointerDown(e) {
    if (e.target.closest('.node-card')) return;
    panning = true;
    panStart = { x: e.clientX, y: e.clientY, px: panX, py: panY };
  }

  function onNodePointerDown(e, n) {
    e.stopPropagation();
    selectedNodeId = n.id;
    selectedEdgeId = null;
    drawerTab = 'inspector';
    drawerOpen = true;
    if (diagramLocked) return;
    const off = dragOffsets[n.id] || { dx: 0, dy: 0 };
    draggingNode = n.id;
    dragStart = { x: e.clientX, y: e.clientY, ox: off.dx, oy: off.dy };
  }

  function onPointerMove(e) {
    if (draggingNode) {
      const dx = dragStart.ox + (e.clientX - dragStart.x) / scale;
      const dy = dragStart.oy + (e.clientY - dragStart.y) / scale;
      dragOffsets = { ...dragOffsets, [draggingNode]: { dx: Math.round(dx), dy: Math.round(dy) } };
      return;
    }
    if (panning) {
      panX = panStart.px + (e.clientX - panStart.x);
      panY = panStart.py + (e.clientY - panStart.y);
    }
  }

  function onPointerUp() {
    draggingNode = null;
    panning = false;
  }

  function zoomAt(factor, clientX, clientY) {
    const oldScale = scale;
    const newScale = Math.max(0.35, Math.min(2.2, oldScale * factor));
    if (newScale === oldScale) return;
    if (canvasWrapEl) {
      const rect = canvasWrapEl.getBoundingClientRect();
      const mx = clientX !== undefined ? clientX - rect.left : rect.width / 2;
      const my = clientY !== undefined ? clientY - rect.top : rect.height / 2;
      const ratio = newScale / oldScale;
      panX = mx - (mx - panX) * ratio;
      panY = my - (my - panY) * ratio;
    }
    scale = newScale;
  }

  function onWheel(e) {
    e.preventDefault();
    const f = e.deltaY < 0 ? 1.1 : 0.91;
    zoomAt(f, e.clientX, e.clientY);
  }

  function restoreLayout() {
    dragOffsets = {};
    setTimeout(resetView, 0);
    notify('Restored nodes to original positions');
  }

  function resetView() {
    dragOffsets = {};
    if (!canvasWrapEl || layout.size === 0) {
      panX = 24;
      panY = 56;
      scale = 0.85;
      return;
    }
    let minX = Infinity, minY = Infinity, maxX = -Infinity, maxY = -Infinity;
    for (const p of layout.values()) {
      minX = Math.min(minX, p.x - 40);
      minY = Math.min(minY, p.y - 50);
      maxX = Math.max(maxX, p.x + p.w + 40);
      maxY = Math.max(maxY, p.y + p.h + 40);
    }
    const vw = canvasWrapEl.clientWidth || 900;
    const vh = (canvasWrapEl.clientHeight || 620) - 70;
    const bw = Math.max(1, maxX - minX);
    const bh = Math.max(1, maxY - minY);
    scale = Math.max(0.35, Math.min(1.15, Math.min(vw / bw, vh / bh)));
    panX = Math.round((vw - bw * scale) / 2 - minX * scale);
    panY = Math.round(54 + (vh - bh * scale) / 2 - minY * scale);
  }

  async function triggerVerify(gapId = '') {
    busy = gapId || 'all';
    try {
      const res = await fetch('/api/verify', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(gapId ? { gap_id: gapId } : { all: true }),
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || 'verify failed');
      notify(`Verified ${data.result.checked} check(s): ${data.result.resolved?.length || 0} resolved`);
      await load();
    } catch (e) {
      notify('Verify failed: ' + e.message);
    } finally {
      busy = '';
    }
  }

  async function openPRForGap(gap) {
    if (readOnly) { notify('Read-only mode enabled'); return; }
    if (!gap?.id) return;
    busy = 'pr:' + gap.id;
    pushLiveLines = ['Starting git push & PR creation...'];
    pushError = '';
    try {
      const res = await fetch('/api/gaps/open-pr/stream', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ gap_id: gap.id }),
      });
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        throw new Error(d.error || `HTTP ${res.status}`);
      }
      const reader = res.body.getReader();
      const dec = new TextDecoder();
      let buf = '';
      let donePR = '';
      let streamErr = '';
      while (true) {
        const { done, value } = await reader.read();
        if (done) break;
        buf += dec.decode(value, { stream: true });
        const parts = buf.split('\n\n');
        buf = parts.pop() || '';
        for (const chunk of parts) {
          const evLine = chunk.split('\n').find((l) => l.startsWith('event: '));
          const dataLine = chunk.split('\n').find((l) => l.startsWith('data: '));
          if (!evLine || !dataLine) continue;
          const ev = evLine.slice(7).trim();
          const payload = JSON.parse(dataLine.slice(6));
          if (ev === 'log' && payload.line) {
            pushLiveLines = [...pushLiveLines.slice(-49), payload.line];
          } else if (ev === 'done') {
            donePR = payload.pr_url || '';
          } else if (ev === 'error') {
            streamErr = payload.error || 'push failed';
          }
        }
      }
      if (streamErr) throw new Error(streamErr);
      if (lastFixResult && lastFixResult.gap_id === gap.id && donePR) {
        lastFixResult = { ...lastFixResult, pr_url: donePR };
      }
      await load();
      notify(donePR ? `PR ready: ${donePR}` : 'Branch pushed');
    } catch (e) {
      pushError = e.message;
      notify('Push & Open PR failed: ' + e.message);
    } finally {
      busy = '';
    }
  }

  async function discardBranchForGap(gap) {
    if (readOnly) { notify('Read-only mode enabled'); return; }
    if (!gap?.id) return;
    busy = 'discard:' + gap.id;
    pushLiveLines = [];
    pushError = '';
    try {
      const res = await fetch('/api/gaps/discard-branch', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ gap_id: gap.id }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
      if (lastFixResult && lastFixResult.gap_id === gap.id) {
        lastFixResult = null;
      }
      gapDiffData = null;
      await load();
      notify(`Discarded ${data.branch || 'branch'} — gap reset to open`);
    } catch (e) {
      notify('Discard branch failed: ' + e.message);
    } finally {
      busy = '';
    }
  }

  const hasActiveGapFilters = $derived(
    Boolean(filterLayer || filterStatus || filterPillar || quickWinsOnly)
  );
  function resetGapFilters() {
    filterLayer = '';
    filterStatus = '';
    filterPillar = '';
    quickWinsOnly = false;
  }

  // Agent Fix modal: 4-step progress + target highlighting.
  const fixSteps = ['worktree', 'agent', 'proof', 'commit'];
  const fixStepLabels = ['Worktree', 'Agent Editing', 'Proof Check', 'Commit / PR'];

  const fixStageIdx = $derived(
    fixStage === 'done'
      ? fixSteps.length
      : fixStage === 'error'
        ? fixErrIdx
        : fixSteps.indexOf(fixStage)
  );

  function fixStepClass(i) {
    if (fixStage === 'error' && i === fixStageIdx) return 'error';
    if (i < fixStageIdx) return 'done';
    if (i === fixStageIdx) return 'active';
    return '';
  }

  // Unique attachable repo paths (app/gitops/infra sources) for the Target Repo picker.
  const fixRepoOptions = $derived.by(() => {
    const seen = new Set();
    const out = [];
    for (const s of project?.sources || []) {
      if (s.role !== 'app' && s.role !== 'gitops' && s.role !== 'infra') continue;
      if (!s.path || seen.has(s.path)) continue;
      seen.add(s.path);
      out.push(s.path);
    }
    return out;
  });

  const fixResultForModal = $derived(
    lastFixResult && fixTargetGap && lastFixResult.gap_id === fixTargetGap.id ? lastFixResult : null
  );
  const fixBranchName = $derived(
    fixResultForModal?.pr_url?.startsWith('branch:') ? fixResultForModal.pr_url.slice(7) : ''
  );
  const fixDiffCmd = $derived(
    fixBranchName ? `git -C ${fixResultForModal.repo_path || '.'} diff HEAD..${fixBranchName}` : ''
  );
  const fixMergeCmd = $derived(
    fixBranchName ? `git -C ${fixResultForModal.repo_path || '.'} merge ${fixBranchName}` : ''
  );

  // Parse unified git diff into structured GitHub-style file/hunk/row objects.
  function parseGitHubDiff(patch) {
    if (!patch || !patch.trim()) return [];
    const files = [];
    let curFile = null;
    let curHunk = null;
    let oldLine = 0;
    let newLine = 0;

    for (const raw of patch.split('\n')) {
      if (raw.startsWith('diff --git ')) {
        const m = raw.match(/^diff --git a\/(.+?) b\/(.+)$/);
        curFile = {
          file: m ? m[2] : raw.slice(11),
          status: 'Modified',
          additions: 0,
          deletions: 0,
          hunks: [],
        };
        files.push(curFile);
        curHunk = null;
        continue;
      }
      if (!curFile) {
        if (raw.startsWith('+++ b/')) {
          curFile = { file: raw.slice(6), status: 'Modified', additions: 0, deletions: 0, hunks: [] };
          files.push(curFile);
        }
        continue;
      }
      if (raw.startsWith('new file mode')) { curFile.status = 'Added'; continue; }
      if (raw.startsWith('deleted file mode')) { curFile.status = 'Deleted'; continue; }
      if (raw.startsWith('index ') || raw.startsWith('--- ') || raw.startsWith('+++ ')) continue;
      if (raw.startsWith('@@')) {
        const hm = raw.match(/^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@(.*)$/);
        oldLine = hm ? Number(hm[1]) : 1;
        newLine = hm ? Number(hm[2]) : 1;
        curHunk = { header: raw, rows: [] };
        curFile.hunks.push(curHunk);
        continue;
      }
      if (!curHunk) continue;
      if (raw.startsWith('+')) {
        curFile.additions += 1;
        curHunk.rows.push({ oldNum: '', newNum: newLine++, type: 'add', sign: '+', text: raw.slice(1) });
      } else if (raw.startsWith('-')) {
        curFile.deletions += 1;
        curHunk.rows.push({ oldNum: oldLine++, newNum: '', type: 'del', sign: '-', text: raw.slice(1) });
      } else if (raw.startsWith('\\')) {
        curHunk.rows.push({ oldNum: '', newNum: '', type: 'ctx', sign: '', text: raw });
      } else {
        const txt = raw.startsWith(' ') ? raw.slice(1) : raw;
        curHunk.rows.push({ oldNum: oldLine++, newNum: newLine++, type: 'ctx', sign: ' ', text: txt });
      }
    }
    return files;
  }

  const fixDiffFiles = $derived(parseGitHubDiff(fixResultForModal?.diff_patch || ''));
  const gapDetailDiffPatch = $derived(
    gapDiffData?.diff_patch ||
    (lastFixResult && selectedGap && lastFixResult.gap_id === selectedGap.id ? lastFixResult.diff_patch : '') ||
    ''
  );
  const gapDetailDiffFiles = $derived(parseGitHubDiff(gapDetailDiffPatch));

  let gapDiffReqId = 0;

  async function loadGapDiff(gap) {
    const reqId = ++gapDiffReqId;
    gapDiffData = null;
    gapDiffErr = '';
    if (!gap || isOfflineHydrated()) {
      gapDiffLoading = false;
      return;
    }
    if (!gap.pr_url && gap.status !== 'agent_in_progress') {
      gapDiffLoading = false;
      return;
    }
    gapDiffLoading = true;
    try {
      const res = await fetch('/api/gaps/diff?gap_id=' + encodeURIComponent(gap.id));
      if (reqId !== gapDiffReqId) return;
      if (!res.ok) {
        const d = await res.json().catch(() => ({}));
        gapDiffErr = d.error || '';
        return;
      }
      gapDiffData = await res.json();
    } catch (e) {
      if (reqId === gapDiffReqId) gapDiffErr = e.message;
    } finally {
      if (reqId === gapDiffReqId) gapDiffLoading = false;
    }
  }

  $effect(() => {
    if (showGapDetailModal && selectedGap) {
      loadGapDiff(selectedGap);
    } else if (!showGapDetailModal) {
      gapDiffData = null;
      gapDiffErr = '';
    }
  });

  $effect(() => {
    if (fixLogEl && fixLiveLines.length) fixLogEl.scrollTop = fixLogEl.scrollHeight;
  });

  // Map an SSE log line to a fix stage: explicit [step:*] markers first, keyword fallback.
  function detectFixStage(line) {
    const m = /\[step:(worktree|agent|proof|commit)\]/.exec(line);
    if (m) return m[1];
    const l = line.toLowerCase();
    if (l.includes('worktree')) return 'worktree';
    if (l.includes('commit') || l.includes('push') || l.includes('draft pr')) return 'commit';
    if (l.includes('proof')) return 'proof';
    if (l.includes('running pi') || l.includes('agent')) return 'agent';
    return '';
  }

  function openFixModal(g) {
    if (!g) return;
    fixTargetGap = g;
    fixModelChoice = selectedModel;
    fixRepoChoice = '';
    showFixModal = true;
    drawerOpen = true;
    fixLogOpen = true;
    fixingTargetId = g.target_id || '';
    hoveredGapTarget = g.target_id || null;
    selectedGapId = g.id;
    const nodes = blueprint?.nodes || [];
    const edges = blueprint?.edges || [];
    if (nodes.some((n) => n.id === g.target_id)) {
      selectedNodeId = g.target_id;
      selectedEdgeId = null;
    } else if (edges.some((e) => e.id === g.target_id)) {
      selectedEdgeId = g.target_id;
      selectedNodeId = null;
    }
    if (!busy.startsWith('fix:')) {
      fixStage = 'idle';
      fixLiveLines = [];
    }
  }

  function closeFixModal() {
    showFixModal = false;
    if (!busy.startsWith('fix:')) {
      fixingTargetId = '';
      hoveredGapTarget = null;
    }
  }

  function openFixDetails() {
    const g =
      fixTargetGap ||
      allGaps.find((x) => x.id === (lastFixResult?.gap_id || selectedGapId)) ||
      null;
    if (g) openFixModal(g);
    else notify('No fix details available yet');
  }

  async function copyText(txt, label) {
    try {
      await navigator.clipboard.writeText(txt);
      notify(label + ' copied to clipboard');
    } catch (e) {
      notify('Copy failed: ' + e.message);
    }
  }

  async function runAgentFix(gapId, model, repoPath) {
    busy = 'fix:' + gapId;
    fixElapsed = 0;
    fixLiveLines = [];
    lastFixResult = null;
    fixStage = 'worktree';
    fixLogOpen = true;
    fixStatusBanner = `Running pi (${model || defaultModel || 'default'}) in isolated git worktree for ${gapId}...`;
    drawerTab = 'gaps';
    drawerOpen = true;
    selectedGapId = gapId;
    const timer = setInterval(() => { fixElapsed += 1; }, 1000);
    try {
      const res = await fetch('/api/fix/stream', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ gap_id: gapId, model: model, repo_path: repoPath }),
      });
      if (!res.ok || !res.body) {
        const errData = await res.json().catch(() => ({}));
        throw new Error(errData.error || 'fix failed');
      }
      const reader = res.body.getReader();
      const dec = new TextDecoder();
      let buf = '';
      let doneResult = null;
      let streamErr = '';
      while (true) {
        const { value, done } = await reader.read();
        if (done) break;
        buf += dec.decode(value, { stream: true });
        const parts = buf.split('\n\n');
        buf = parts.pop() || '';
        for (const chunk of parts) {
          const evLine = chunk.split('\n').find((l) => l.startsWith('event: '));
          const dataLine = chunk.split('\n').find((l) => l.startsWith('data: '));
          if (!evLine || !dataLine) continue;
          const ev = evLine.slice(7).trim();
          const payload = JSON.parse(dataLine.slice(6));
          if (ev === 'log' && payload.line) {
            fixLiveLines = [...fixLiveLines.slice(-39), payload.line];
            const st = detectFixStage(payload.line);
            if (st) fixStage = st;
          } else if (ev === 'done') {
            doneResult = payload.result;
          } else if (ev === 'error') {
            streamErr = payload.error || 'fix failed';
          }
        }
      }
      if (streamErr) throw new Error(streamErr);
      if (doneResult) {
        lastFixResult = doneResult;
        fixStatusBanner = doneResult.status === 'needs_human'
          ? `Human handoff created for ${doneResult.recommendation?.target_team || 'team'} (${gapId})`
          : `Fix verified in worktree (${doneResult.pr_url || doneResult.branch})`;
        notify(fixStatusBanner);
      }
      fixStage = 'done';
      await load();
    } catch (e) {
      fixErrIdx = Math.max(0, fixStageIdx);
      fixStage = 'error';
      fixStatusBanner = 'Fix error: ' + e.message;
      notify('Fix failed: ' + e.message);
    } finally {
      clearInterval(timer);
      busy = '';
    }
  }

  async function switchProject(projectId) {
    if (!projectId || projectId === project?.id) return;
    if (isOfflineHydrated()) {
      const entry = window.__BLUEPRINT_DATA__?.projects_data?.[projectId];
      if (!entry) return;
      project = { id: entry.id, name: entry.name };
      blueprint = entry.blueprint || null;
      snapshots = entry.snapshots || [];
      liveTelemetry = entry.telemetry || null;
      selectedNodeId = null;
      selectedEdgeId = null;
      selectedGapId = null;
      blastNodeId = '';
      selectedJourneyId = blueprint?.journeys?.[0]?.id || '';
      netSubMode = blueprint?.journeys?.length ? 'journey' : 'host_flows';
      dragOffsets = {};
      notify(`Switched demo to ${entry.name}`);
      setTimeout(() => resetView(), 40);
      return;
    }
    busy = 'proj';
    try {
      const res = await fetch('/api/projects/switch', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ project_id: projectId }),
      });
      const d = await res.json();
      if (!res.ok) throw new Error(d.error || 'switch failed');
      project = d.project;
      projects = d.projects || [];
      blueprint = d.blueprint;
      chatMessages = d.messages || [];
      notesDraft = project?.context_notes || '';
      selectedNodeId = null;
      selectedEdgeId = null;
      selectedGapId = null;
      blastNodeId = '';
      selectedJourneyId = blueprint?.journeys?.[0]?.id || '';
      runtimeNs = '';
      runtimePromURL = '';
      runtimeLogsURL = '';
      runtimeTracesURL = '';
      runtimeSyncMsg = '';
      await loadRuntimeConfig();
      notify('Switched to project ' + (project?.name || projectId));
      setTimeout(() => resetView(), 40);
    } catch (e) {
      notify('Switch project failed: ' + e.message);
    } finally {
      busy = '';
    }
  }

  async function createProject() {
    if (!newProjName.trim()) return;
    busy = 'proj';
    try {
      const res = await fetch('/api/projects', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name: newProjName.trim() }),
      });
      const d = await res.json();
      if (!res.ok) throw new Error(d.error || 'failed');
      newProjName = '';
      selectedNodeId = null;
      selectedEdgeId = null;
      selectedGapId = null;
      blastNodeId = '';
      selectedJourneyId = '';
      await load();
      await loadRuntimeConfig();
      notify('Created & switched to project ' + d.project.name);
    } catch (e) {
      notify(e.message);
    } finally {
      busy = '';
    }
  }

  async function addSource() {
    if (!newSourcePath.trim()) return;
    busy = 'src';
    try {
      const res = await fetch('/api/projects/sources', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ project_id: project?.id, role: newSourceRole, path: newSourcePath.trim() }),
      });
      const d = await res.json();
      if (!res.ok) throw new Error(d.error || 'failed');
      project = d.project;
      newSourcePath = '';
      notify('Added ' + newSourceRole + ' source');
    } catch (e) {
      notify(e.message);
    } finally {
      busy = '';
    }
  }

  async function removeSource(id) {
    busy = 'rm:' + id;
    try {
      const res = await fetch('/api/projects/sources', {
        method: 'DELETE',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ project_id: project?.id, id }),
      });
      const d = await res.json();
      if (!res.ok) throw new Error(d.error || 'failed');
      project = d.project;
    } catch (e) {
      notify(e.message);
    } finally {
      busy = '';
    }
  }

  async function saveNotes() {
    busy = 'notes';
    try {
      const res = await fetch('/api/projects/notes', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ project_id: project?.id, notes: notesDraft }),
      });
      const d = await res.json();
      if (!res.ok) throw new Error(d.error || 'failed');
      project = d.project;
      notify('Project context notes saved');
    } catch (e) {
      notify(e.message);
    } finally {
      busy = '';
    }
  }

  async function runProjectDiscovery(deepPi = false) {
    busy = 'probe';
    try {
      const res = await fetch('/api/projects/probe', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ project_id: project?.id, deep_pi: deepPi }),
      });
      const d = await res.json();
      if (!res.ok) throw new Error(d.error || 'probe failed');
      await load();
      showProjectModal = false;
      notify('Discovery complete — diagram updated');
    } catch (e) {
      notify('Discovery failed: ' + e.message);
    } finally {
      busy = '';
    }
  }

  async function sendChat() {
    const msg = chatInput.trim();
    if (!msg || busy === 'chat') return;
    chatInput = '';
    busy = 'chat';
    const activeLabel = selectedModel || defaultModel || 'pi default';
    chatLiveLines = [`Starting pi (${activeLabel})...`];
    chatElapsed = 0;
    chatMessages = [...chatMessages, { id: Date.now(), role: 'user', content: msg }];
    const timer = setInterval(() => { chatElapsed += 1; }, 1000);
    setTimeout(() => { if (chatScrollEl) chatScrollEl.scrollTop = chatScrollEl.scrollHeight; }, 10);

    try {
      const res = await fetch('/api/chat/stream', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ project_id: project?.id, message: msg, model: selectedModel }),
      });
      if (!res.ok || !res.body) {
        const txt = await res.text();
        throw new Error(txt || 'HTTP ' + res.status);
      }
      const reader = res.body.getReader();
      const dec = new TextDecoder();
      let buf = '';
      let evName = 'message';
      while (true) {
        const { done, value } = await reader.read();
        if (done) break;
        buf += dec.decode(value, { stream: true });
        const parts = buf.split('\n\n');
        buf = parts.pop() || '';
        for (const block of parts) {
          evName = 'message';
          let dataLine = '';
          for (const ln of block.split('\n')) {
            if (ln.startsWith('event:')) evName = ln.slice(6).trim();
            else if (ln.startsWith('data:')) dataLine += ln.slice(5).trim();
          }
          if (!dataLine) continue;
          const d = JSON.parse(dataLine);
          if (evName === 'status' && d.message) {
            chatLiveLines = [...chatLiveLines.slice(-25), d.message];
          } else if (evName === 'log' && d.line) {
            chatLiveLines = [...chatLiveLines.slice(-25), d.line];
          } else if (evName === 'error') {
            throw new Error(d.error || 'chat failed');
          } else if (evName === 'done') {
            project = d.project || project;
            blueprint = d.blueprint || blueprint;
            chatMessages = d.messages || chatMessages;
            if (d.applied_actions?.length) {
              notify(`Applied ${d.applied_actions.length} diagram/project update(s)`);
              loadRuntimeConfig();
              loadLiveTelemetry();
            }
          }
          if (chatScrollEl) chatScrollEl.scrollTop = chatScrollEl.scrollHeight;
        }
      }
    } catch (e) {
      chatMessages = [...chatMessages, { id: Date.now() + 1, role: 'assistant', content: 'Error: ' + e.message }];
      notify('Chat error: ' + e.message);
    } finally {
      clearInterval(timer);
      busy = '';
      chatLiveLines = [];
      setTimeout(() => { if (chatScrollEl) chatScrollEl.scrollTop = chatScrollEl.scrollHeight; }, 10);
    }
  }
</script>

<svelte:window onpointermove={onPointerMove} onpointerup={onPointerUp} />

<div class="shell">
  <nav class={navCollapsed ? 'sidenav collapsed' : 'sidenav'}>
    <div class="sidenav-brand">
      <span class="sidenav-brand-icon" aria-hidden="true" style="display:inline-flex;align-items:center;">
        <svg width="26" height="26" viewBox="0 0 64 64" fill="none">
          <path d="M6 40L12 24C13.6 20.2 16.6 18.5 20.5 18.5H27C28 21.3 29.8 22.8 32 22.8C34.2 22.8 36 21.3 37 18.5H43.5C47.4 18.5 50.4 20.2 52 24L58 40H6Z" fill="#3a4152"/>
          <rect x="24" y="34" width="16" height="9" fill="#252b38"/>
          <circle cx="17.5" cy="41.5" r="14" fill="#252b38" stroke="#4f586e" stroke-width="1.3"/>
          <circle cx="46.5" cy="41.5" r="14" fill="#252b38" stroke="#4f586e" stroke-width="1.3"/>
          <circle cx="17.5" cy="41.5" r="9.6" fill="var(--brand)"/>
          <circle cx="46.5" cy="41.5" r="9.6" fill="var(--brand)"/>
          <path d="M12.2 39.2A5.8 5.8 0 0 1 17.5 35.7" stroke="#ffffff" stroke-width="2" stroke-linecap="round" stroke-opacity="0.88"/>
          <path d="M41.2 39.2A5.8 5.8 0 0 1 46.5 35.7" stroke="#ffffff" stroke-width="2" stroke-linecap="round" stroke-opacity="0.88"/>
          <path d="M52 4L54.1 10.4L60.5 12.5L54.1 14.6L52 21L49.9 14.6L43.5 12.5L49.9 10.4Z" fill="#f2b84b"/>
        </svg>
      </span>
      {#if !navCollapsed}
        <span class="sidenav-brand-label">o11y-blueprint</span>
      {/if}
      <button
        class="sidenav-collapse"
        onclick={() => (navCollapsed = !navCollapsed)}
        title={navCollapsed ? 'Expand sidebar' : 'Collapse sidebar'}
      >
        {navCollapsed ? '»' : '«'}
      </button>
    </div>

    <div class="sidenav-section">
      {#if !navCollapsed}<div class="sidenav-section-title">Views</div>{/if}
      <button class={activeLayer === 'overview' ? 'nav-item active' : 'nav-item'} onclick={() => (activeLayer = 'overview')} title="Overview">
        <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4"><rect x="2" y="2" width="5" height="5" rx="1" /><rect x="9" y="2" width="5" height="5" rx="1" /><rect x="2" y="9" width="5" height="5" rx="1" /><rect x="9" y="9" width="5" height="5" rx="1" /></svg>
        {#if !navCollapsed}<span class="nav-label">Overview</span>{/if}
      </button>
      <button class={activeLayer === 'unified' ? 'nav-item active' : 'nav-item'} onclick={() => (activeLayer = 'unified')} title="Service Map">
        <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4"><circle cx="3.5" cy="3.5" r="2" /><circle cx="12.5" cy="3.5" r="2" /><circle cx="8" cy="12.5" r="2" /><path d="M5.5 3.5h5M4.4 5.3 6.9 10.6M11.6 5.3 9.1 10.6" /></svg>
        {#if !navCollapsed}<span class="nav-label">Service Map</span>{/if}
      </button>
      <button class={activeLayer === 'app' ? 'nav-item active' : 'nav-item'} onclick={() => (activeLayer = 'app')} title="User Journeys">
        <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"><circle cx="3" cy="13" r="1.6" /><circle cx="13" cy="3" r="1.6" /><path d="M4.6 13H9a3 3 0 0 0 3-3V4.6" stroke-dasharray="2.5 2" /></svg>
        {#if !navCollapsed}<span class="nav-label">User Journeys</span>{/if}
      </button>
      <button class={activeLayer === 'infra' ? 'nav-item active' : 'nav-item'} onclick={() => (activeLayer = 'infra')} title="Infrastructure">
        <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"><rect x="2" y="2.5" width="12" height="4.5" rx="1" /><rect x="2" y="9" width="12" height="4.5" rx="1" /><path d="M4.5 4.75h.01M4.5 11.25h.01" /></svg>
        {#if !navCollapsed}<span class="nav-label">Infrastructure</span>{/if}
      </button>
      <button class={activeLayer === 'network' ? 'nav-item active' : 'nav-item'} onclick={() => (activeLayer = 'network')} title="Network Map">
        <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4"><circle cx="8" cy="8" r="6" /><path d="M2 8h12M8 2c2.2 2.2 2.2 9.8 0 12M8 2c-2.2 2.2-2.2 9.8 0 12" /></svg>
        {#if !navCollapsed}<span class="nav-label">Network Map</span>{/if}
      </button>
    </div>

    <div class="nav-divider"></div>

    <div class="sidenav-section">
      {#if !navCollapsed}<div class="sidenav-section-title">Workspace</div>{/if}
      <button class={drawerOpen && drawerTab === 'gaps' ? 'nav-item active' : 'nav-item'} onclick={() => { drawerOpen = true; drawerTab = 'gaps'; }} title="Gaps">
        <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><path d="M8 2 14 13.5H2Z" /><path d="M8 6.5v3M8 11.8h.01" /></svg>
        {#if !navCollapsed}
          <span class="nav-label">Gaps</span>
          {#if openGapCount > 0}<span class="nav-badge">{openGapCount}</span>{/if}
        {/if}
      </button>
      <button class={drawerOpen && drawerTab === 'chat' ? 'nav-item active' : 'nav-item'} onclick={() => { drawerOpen = true; drawerTab = 'chat'; }} title="AI Architect">
        <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linejoin="round"><path d="M7 2 8.4 6 12.5 7.4 8.4 8.8 7 12.8 5.6 8.8 1.5 7.4 5.6 6Z" /><path d="M12.5 10l.7 1.8 1.8.7-1.8.7-.7 1.8-.7-1.8-1.8-.7 1.8-.7Z" /></svg>
        {#if !navCollapsed}<span class="nav-label">AI Architect</span>{/if}
      </button>
      <button class={drawerOpen && drawerTab === 'inspector' ? 'nav-item active' : 'nav-item'} onclick={() => { drawerOpen = true; drawerTab = 'inspector'; }} title="Inspector">
        <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"><circle cx="7" cy="7" r="4.2" /><path d="M10.2 10.2 14 14" /></svg>
        {#if !navCollapsed}<span class="nav-label">Inspector</span>{/if}
      </button>
      <button class="nav-item" onclick={openWizard} title="New Project Wizard" disabled={readOnly}>
        <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"><path d="M8 3v10M3 8h10" /></svg>
        {#if !navCollapsed}<span class="nav-label">New Project</span>{/if}
      </button>
      <button class="nav-item" onclick={() => (showProjectModal = true)} title="Project Setup">
        <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round"><circle cx="8" cy="8" r="2.2" /><path d="M8 1.5v2M8 12.5v2M1.5 8h2M12.5 8h2M3.4 3.4l1.4 1.4M11.2 11.2l1.4 1.4M12.6 3.4l-1.4 1.4M4.8 11.2l-1.4 1.4" /></svg>
        {#if !navCollapsed}<span class="nav-label">Project Setup</span>{/if}
      </button>
      <button class="nav-item" onclick={openIntegrations} title="Integrations & Agent Settings">
        <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><path d="M6 2.5v3M10 2.5v3M4 5.5h8v2a4 4 0 0 1-8 0v-2ZM8 11.5V14" /></svg>
        {#if !navCollapsed}<span class="nav-label">Integrations</span>{/if}
      </button>
      <button class="nav-item" onclick={openGenerateModal} title="Generate Alerts & Dashboards">
        <svg width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><path d="M2.5 12.5h11M4 10V7M8 10V4M12 10V5.5" /></svg>
        {#if !navCollapsed}<span class="nav-label">Alerts &amp; Dashboards</span>{/if}
      </button>
    </div>

    <div class="sidenav-bottom">
      <button class="nav-item" onclick={toggleTheme} title={lightTheme ? 'Switch to dark theme' : 'Switch to light theme'}>
        <span class="nav-icon">{lightTheme ? '☾' : '☀'}</span>
        {#if !navCollapsed}<span class="nav-label">{lightTheme ? 'Dark Mode' : 'Light Mode'}</span>{/if}
      </button>
    </div>
  </nav>

  <div class="main-col">
  <header class="topbar">
    <div class="topbar-group" style="min-width:0;">
      {#if projects.length > 1}
        <select
          value={project?.id || ''}
          onchange={(e) => switchProject(e.currentTarget.value)}
          disabled={busy === 'proj'}
          title="Switch active project"
          style="max-width:145px;"
        >
          {#each projects as p (p.id)}
            <option value={p.id}>{p.name}</option>
          {/each}
        </select>
      {:else}
        <strong class="brand-title">{project?.name || blueprint?.project || 'Project'}</strong>
      {/if}
      <span class="topbar-sep">/</span>
      <span class="topbar-view-name">{currentViewName}</span>
    </div>

    <div class="topbar-group">
      {#if blueprint?.score}
        <button
          class="pill ok score-pill-btn"
          onclick={() => (activeLayer = 'overview')}
          title={`Validated ${blueprint.score.overall}% · App ${blueprint.score.app}% · Infra ${blueprint.score.infra}% · Net ${blueprint.score.network}% · OTel Agents: ${blueprint.otel_collectors?.length || 0}`}
        >
          {blueprint.score.overall}% Live
        </button>
      {/if}
      {#if readOnly}
        <span class="pill warn" title="Server is running in read-only mode: mutating actions are disabled">Read-only</span>
      {/if}
      <button
        disabled={busy === 'sync' || readOnly}
        onclick={() => (runtimeNs || runtimePromURL ? syncRuntime() : (showProjectModal = true))}
        title="Read-only kubectl placement + VictoriaMetrics / Logs / Traces sync"
      >
        {busy === 'sync' ? 'Syncing...' : 'Sync'}
      </button>
      <button disabled={busy === 'all' || readOnly} onclick={() => triggerVerify('')} title="Verify all tracked gaps">
        {busy === 'all' ? 'Verifying...' : 'Verify'}
      </button>
    </div>
  </header>

  <div class={drawerOpen ? 'workspace' : 'workspace no-drawer'}>
    {#if activeLayer === 'overview'}
      <div class="overview-wrap">
        <div class="ov-hero">
          <div style="flex:1;min-width:240px;">
            <div style="font-size:11px;text-transform:uppercase;letter-spacing:0.06em;color:var(--muted);font-weight:700;">
              Plain-English Observability Summary · {project?.name || blueprint?.project || 'Project'}
            </div>
            <h2 style="margin:6px 0 4px;font-size:20px;">{overviewSummary.verdict}</h2>
            <p style="margin:0;color:var(--muted);font-size:13px;line-height:1.5;">{overviewSummary.advice}</p>
            <div style="display:flex;gap:8px;margin-top:12px;flex-wrap:wrap;">
              <button class="active" onclick={() => (activeLayer = 'unified')}>Open Full Architecture Map &rarr;</button>
              <button onclick={() => { activeLayer = 'app'; }}>Explore User Journeys</button>
              <button onclick={() => { drawerOpen = true; drawerTab = 'gaps'; quickWinsOnly = true; }}>
                View Quick Wins ({overviewSummary.quickWins.length})
              </button>
              <button onclick={copyMarkdown} title="Copy a plain-English Markdown summary to the clipboard">
                Copy Markdown Summary
              </button>
            </div>
          </div>
          <div class="ov-score-ring">
            <div class="ov-score-num">{overviewSummary.score.overall}%</div>
            <div style="font-size:11px;color:var(--muted);">Proven Live</div>
          </div>
        </div>

        <div class="ov-stat-grid">
          <div class="ov-stat">
            <div class="ov-stat-val" style="color:var(--ok);">{overviewSummary.score.resolved_checks}</div>
            <div class="ov-stat-lbl">Proven Live (Receipts)</div>
          </div>
          <div class="ov-stat">
            <div class="ov-stat-val" style="color:var(--warn);">{overviewSummary.score.implemented_checks}</div>
            <div class="ov-stat-lbl">Configured, Needs Proof</div>
          </div>
          <div class="ov-stat">
            <div class="ov-stat-val" style="color:var(--danger);">{overviewSummary.score.open_gaps}</div>
            <div class="ov-stat-lbl">Remaining Gaps</div>
          </div>
          <div class="ov-stat">
            <div class="ov-stat-val" style="color:var(--app);">{overviewSummary.quickWins.length}</div>
            <div class="ov-stat-lbl">Fast Quick Wins</div>
          </div>
        </div>

        {#if snapshots.length >= 2}
          <div class="ov-card ov-spark-card">
            <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap;">
              <h3 class="ov-section-title" style="margin-top:0;">Score Trend</h3>
              <span style="font-size:11px;color:var(--muted);">
                {snapshots.length} snapshots · latest {snapshots[snapshots.length - 1].overall}%
              </span>
            </div>
            <svg class="ov-sparkline" viewBox="0 0 220 48" preserveAspectRatio="none" role="img" aria-label="Score history sparkline">
              <polyline points={sparkPoints} fill="none" stroke="var(--ok)" stroke-width="2" stroke-linejoin="round" stroke-linecap="round" />
            </svg>
          </div>
        {/if}

        <div>
          <h3 class="ov-section-title">How Well Can We See What's Happening? (MELT)</h3>
          <div class="ov-melt-grid">
            {#each meltCards as c (c.k)}
              <div class="ov-card">
                <div style="display:flex;justify-content:space-between;align-items:center;">
                  <strong>{c.k} · {pillarName(c.k)}</strong>
                  <span class="pill {c.pctVer >= 60 ? 'ok' : c.pctVer > 0 ? 'warn' : ''}">{c.m.verified} / {c.m.total} live</span>
                </div>
                <div style="font-size:12px;color:var(--muted);margin-top:4px;">{meltQuestion(c.k)}</div>
                <div class="ov-bar">
                  <div class="ov-bar-ver" style="width:{c.pctVer}%;"></div>
                  <div class="ov-bar-cfg" style="width:{c.pctCfg}%;"></div>
                </div>
                <div style="display:flex;justify-content:space-between;align-items:center;margin-top:6px;font-size:11px;color:var(--muted);">
                  <span>{c.m.verified} verified · {c.m.configured} configured</span>
                  <button style="padding:2px 7px;font-size:11px;" onclick={() => { drawerOpen = true; drawerTab = 'gaps'; filterPillar = c.k; }}>
                    Inspect &rarr;
                  </button>
                </div>
              </div>
            {/each}
          </div>
        </div>

        <div class="ov-two-col">
          <div class="ov-card">
            <h3 class="ov-section-title" style="margin-top:0;">System at a Glance</h3>
            <div style="display:flex;flex-direction:column;gap:8px;font-size:12px;">
              <div><strong>{overviewSummary.apps.length}</strong> application service{overviewSummary.apps.length === 1 ? '' : 's'}: <span style="color:var(--muted);">{overviewSummary.apps.map((n) => displayLabel(n)).slice(0, 8).join(', ')}{overviewSummary.apps.length > 8 ? ` +${overviewSummary.apps.length - 8} more` : ''}</span></div>
              <div><strong>{overviewSummary.workloads.length}</strong> running container workloads / databases</div>
              <div>
                <strong>{overviewSummary.hosts.length}</strong> physical / cluster server{overviewSummary.hosts.length === 1 ? '' : 's'}:
                {#if overviewSummary.hosts.length}
                  <div style="display:flex;gap:5px;flex-wrap:wrap;margin-top:4px;">
                    {#each overviewSummary.hosts as h (h.id)}
                      <span class="pill infra">{h.label}{h.ip ? ` (${h.ip})` : ''}</span>
                    {/each}
                  </div>
                {:else}
                  <span style="color:var(--muted);">none attached yet</span>
                {/if}
              </div>
              <div><strong>{overviewSummary.entrypoints.length}</strong> external ingress / gateway entrypoint{overviewSummary.entrypoints.length === 1 ? '' : 's'}</div>
            </div>
          </div>

          <div class="ov-card">
            <h3 class="ov-section-title" style="margin-top:0;">Observability Tools Already Installed</h3>
            {#if meltStackNodes.length}
              <div style="display:flex;flex-direction:column;gap:6px;">
                {#each meltStackNodes as c (c.id)}
                  <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;font-size:12px;">
                    <span><strong>{c.label}</strong></span>
                    <span class="pill ok">{c.obs?.evidence?.melt_component || 'Observability'}</span>
                  </div>
                {/each}
              </div>
            {:else}
              <div style="font-size:12px;color:var(--muted);">
                No OpenTelemetry Collector or monitoring backend detected in the attached repos yet. Attach your GitOps/observability manifests in <strong>Project Setup</strong> to map your telemetry pipeline.
              </div>
            {/if}
          </div>
        </div>

        {#if journeys.length}
          <div>
            <h3 class="ov-section-title">Key User Journeys ({journeys.length})</h3>
            <div class="ov-journey-list">
              {#each journeys as j (j.id)}
                <div class="ov-card" style="display:flex;justify-content:space-between;align-items:center;gap:12px;flex-wrap:wrap;">
                  <div>
                    <strong style="font-size:13px;">{j.name}</strong>
                    <div style="font-size:12px;color:var(--muted);margin-top:3px;">
                      {(j.steps || []).map(stepDisplay).join(' → ')}
                    </div>
                  </div>
                  <button onclick={() => { selectedJourneyId = j.id; activeLayer = 'app'; }}>
                    View Journey Map &rarr;
                  </button>
                </div>
              {/each}
            </div>
          </div>
        {/if}

        <div>
          <h3 class="ov-section-title">What Should We Fix First? (Top Priorities)</h3>
          <div style="display:flex;flex-direction:column;gap:8px;">
            {#each overviewSummary.topActions as g (g.id)}
              <div class="ov-card" style="display:flex;justify-content:space-between;align-items:flex-start;gap:12px;flex-wrap:wrap;">
                <div style="flex:1;min-width:240px;">
                  <div style="display:flex;gap:5px;align-items:center;flex-wrap:wrap;">
                    <span class="pill {g.priority === 'P0' ? 'danger' : g.priority === 'P1' ? 'warn' : ''}">{g.priority || 'P2'}</span>
                    <span class="pill {g.layer}">{g.layer}</span>
                    {#if g.quick_win}<span class="pill ok">Quick Win</span>{/if}
                    <span class="pill {statusClass(g.status)}">{g.status}</span>
                  </div>
                  <div style="font-weight:600;font-size:13px;margin-top:5px;">{g.title} <span style="font-weight:400;color:var(--muted);">on {g.target_id}</span></div>
                  <div style="font-size:12px;color:var(--muted);margin-top:3px;">{plainWhy(g.rule_id)}</div>
                </div>
                <div style="display:flex;gap:6px;">
                  <button class={g.status === 'implemented' ? 'active' : ''} disabled={busy === g.id || readOnly} onclick={() => triggerVerify(g.id)}>
                    {busy === g.id ? 'Checking...' : g.status === 'implemented' ? 'Verify Live' : 'Verify'}
                  </button>
                  <button disabled={busy === 'fix:' + g.id || readOnly} onclick={() => openFixModal(g)}>
                    {busy === 'fix:' + g.id ? 'Running...' : 'Try Agent Fix'}
                  </button>
                </div>
              </div>
            {/each}
          </div>
        </div>
      </div>
    {:else}
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div
      bind:this={canvasWrapEl}
      class={panning ? 'canvas-wrap panning' : 'canvas-wrap'}
      onpointerdown={onCanvasPointerDown}
      onwheel={onWheel}
    >
      <div class="canvas-toolbar">
        <div class="topbar-group">
          <input
            type="search"
            placeholder="Find component..."
            style="width:155px;"
            bind:value={searchQuery}
          />
          {#if (activeLayer === 'app' || activeLayer === 'network' || activeLayer === 'unified') && journeys.length}
            <select bind:value={selectedJourneyId}>
              <option value="">All Journeys</option>
              {#each journeys as j (j.id)}
                <option value={j.id}>Journey: {j.name}</option>
              {/each}
            </select>
          {/if}
          {#if activeLayer === 'network'}
            <button
              class={netSubMode === 'journey' ? 'active' : ''}
              disabled={!journeys.length}
              onclick={() => (netSubMode = 'journey')}
            >
              Journey Hops
            </button>
            <button
              class={netSubMode === 'host_flows' ? 'active' : ''}
              onclick={() => (netSubMode = 'host_flows')}
            >
              Infra Host-to-Host
            </button>
          {/if}
          {#if policyCount > 0 && (activeLayer === 'network' || activeLayer === 'unified')}
            <button class={showPolicies ? 'active' : ''} onclick={() => (showPolicies = !showPolicies)}>
              {showPolicies ? 'Hide' : 'Show'} Policies ({policyCount})
            </button>
          {/if}
          {#if composeCount > 0 && hasK8s && (activeLayer === 'infra' || activeLayer === 'unified')}
            <button class={showCompose ? 'active' : ''} onclick={() => (showCompose = !showCompose)}>
              {showCompose ? 'Hide' : 'Show'} Dev Compose ({composeCount})
            </button>
          {/if}
          {#if meltStackNodes.length && (activeLayer === 'infra' || activeLayer === 'unified')}
            <button
              class={showTelemetryFlow ? 'active' : ''}
              onclick={() => (showTelemetryFlow = !showTelemetryFlow)}
              title="Show OTel / telemetry export wires to collectors and trace/log backends"
            >
              {showTelemetryFlow ? 'Hide' : 'Show'} OTel Flow
            </button>
          {/if}
          {#if blastNodeId}
            <button class="active" onclick={() => (blastNodeId = '')}>
              Clear Blast Radius ({blastJourneys.length} journeys)
            </button>
          {/if}
          <button onclick={() => (plainLabels = !plainLabels)}>
            Labels: {plainLabels ? 'Plain' : 'Technical'}
          </button>
          {#if activeJourney && (activeLayer === 'app' || activeLayer === 'network')}
            <span class="pill app journey-crumb" title={activeJourney.steps.map(stepDisplay).join(' → ')}>
              {activeJourney.steps.map(stepDisplay).join(' → ')}
            </span>
          {/if}
        </div>
        {#if toast}
          <span class="pill warn">{toast}</span>
        {/if}
      </div>

      <div class="stage" style="transform: translate({panX}px, {panY}px) scale({scale});">
        {#each layoutBands as band (band.title)}
          <div class="lane-band" style="top:{band.top}px;height:{band.height}px;width:{band.width}px;">
            <span class="lane-label">{band.title}</span>
          </div>
        {/each}

        <svg class="edges-svg">
          <defs>
            <marker id="arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse">
              <path d="M 0 1 L 9 5 L 0 9 z" fill="context-stroke" />
            </marker>
          </defs>
          {#each visibleEdges as e (e.id)}
            {#if layout.get(e.from) && layout.get(e.to)}
              <path
                d={edgePath(e)}
                fill="none"
                stroke={hoveredGapTarget === e.id || selectedEdgeId === e.id
                  ? 'var(--warn)'
                  : e.relation === 'telemetry_flow'
                    ? 'var(--ok)'
                    : isJourneyEdge(e)
                      ? 'var(--app)'
                      : edgeHasOpenGap(e)
                        ? 'var(--danger)'
                        : e.relation === 'runs_on'
                          ? 'var(--infra)'
                          : 'var(--network)'}
                stroke-width={hoveredGapTarget === e.id || selectedEdgeId === e.id || isJourneyEdge(e) ? 3.2 : 1.8}
                stroke-dasharray={edgeHasOpenGap(e) || e.relation === 'runs_on' || e.relation === 'telemetry_flow' ? '6 4' : undefined}
                marker-end="url(#arrow)"
                opacity={(blastRadiusSet && (!blastRadiusSet.has(e.from) || !blastRadiusSet.has(e.to))) || (journeySpotlight && activeLayer === 'unified' && !isJourneyEdge(e)) ? 0.14 : 0.9}
                class="edge-hit"
                onclick={() => { selectedEdgeId = e.id; selectedNodeId = null; drawerTab = 'inspector'; drawerOpen = true; }}
              />
            {/if}
          {/each}
        </svg>

        {#each visibleNodes as n (n.id)}
          <!-- svelte-ignore a11y_no_static_element_interactions -->
          <!-- svelte-ignore a11y_click_events_have_key_events -->
          <div
            class={nodeClasses(n)}
            style="left:{layout.get(n.id).x}px;top:{layout.get(n.id).y}px;width:{layout.get(n.id).w}px;cursor:{diagramLocked ? 'pointer' : 'grab'};"
            onpointerdown={(e) => onNodePointerDown(e, n)}
            onclick={() => { selectedNodeId = n.id; selectedEdgeId = null; drawerTab = 'inspector'; drawerOpen = true; }}
          >
            <div class="node-head">
              <span class="node-title" title={n.id}>{displayLabel(n)}</span>
              {#if nodeOpenGapCount(n.id) > 0}
                <span class="pill warn">{nodeOpenGapCount(n.id)} gap{nodeOpenGapCount(n.id) > 1 ? 's' : ''}</span>
              {:else}
                <span class="pill ok">OK</span>
              {/if}
            </div>
            <div class="node-sub">
              <span>{n.kind || n.layer}</span>
              {#if n.ip}
                <span class="pill" style="font-family:var(--mono);">{n.ip}</span>
              {/if}
              {#if n.ports?.length}
                <span class="pill" style="font-family:var(--mono);">:{n.ports.join(', :')}</span>
              {/if}
              {#if n.runtime_type === 'host'}
                <span class="pill infra">{n.platform}</span>
              {/if}
              {#if n.runtime_type === 'collector'}
                <span class="pill ok">{n.obs?.evidence?.melt_component || 'collector'}</span>
              {:else}
                <span class="melt-chips">
                  {#each ['M', 'E', 'L', 'T'] as k (k)}
                    {#if nodeMelts.get(n.id)[k].state !== 'na'}
                      <span
                        class="melt-chip {nodeMelts.get(n.id)[k].state}"
                        title="{pillarName(k)}: {nodeMelts.get(n.id)[k].state} — {nodeMelts.get(n.id)[k].detail}"
                      >{k}</span>
                    {/if}
                  {/each}
                </span>
              {/if}
              {#if n.discovered_in_runtime}
                <span class="pill warn">runtime</span>
              {/if}
              {#if n.spof}
                <span class="pill danger" title="Single Point of Failure: backs {n.upstream_journeys?.length || 0} journey(s) with an open high/critical gap">SPOF</span>
              {/if}
              {#if n.host_placement}
                <span>@ {n.host_placement}</span>
              {/if}
              {#if liveTelemetry?.by_node?.[n.id]?.cpu_percent != null}
                <span class="pill {liveTelemetry.by_node[n.id].cpu_percent > 85 ? 'danger' : liveTelemetry.by_node[n.id].cpu_percent > 65 ? 'warn' : 'ok'}" style="font-family:var(--mono);">
                  CPU {liveTelemetry.by_node[n.id].cpu_percent}%{#if liveTelemetry.by_node[n.id].mem_percent != null} · Mem {liveTelemetry.by_node[n.id].mem_percent}%{/if}
                </span>
              {:else if liveTelemetry?.by_node?.[n.id]?.cpu_millicores != null || liveTelemetry?.by_node?.[n.id]?.mem_mib != null}
                <span class="pill ok" style="font-family:var(--mono);">
                  {#if liveTelemetry.by_node[n.id].cpu_millicores != null}{liveTelemetry.by_node[n.id].cpu_millicores}m{/if}{#if liveTelemetry.by_node[n.id].cpu_millicores != null && liveTelemetry.by_node[n.id].mem_mib != null} · {/if}{#if liveTelemetry.by_node[n.id].mem_mib != null}{Math.round(liveTelemetry.by_node[n.id].mem_mib)}Mi{/if}
                </span>
              {/if}
            </div>
          </div>
        {/each}
      </div>

      <div class="canvas-footer">
        <div class="canvas-controls">
          <button onclick={() => zoomAt(1.15)} title="Zoom in">+</button>
          <button onclick={() => zoomAt(0.87)} title="Zoom out">-</button>
          <button onclick={resetView}>Fit Map</button>
          <button
            onclick={restoreLayout}
            disabled={Object.keys(dragOffsets).length === 0}
            title="Restore all dragged nodes to their original auto-layout positions"
          >
            Restore
          </button>
          <button
            class={diagramLocked ? 'active' : ''}
            onclick={() => (diagramLocked = !diagramLocked)}
            title={diagramLocked ? 'Unlock diagram to drag nodes' : 'Lock diagram to prevent accidental node dragging'}
          >
            {diagramLocked ? 'Locked' : 'Lock'}
          </button>
        </div>

        <div class="canvas-legend">
          <span style="color:var(--app);">── Journey / link</span>
          <span style="color:var(--danger);">- - Visibility gap</span>
          <span style="color:var(--infra);">- - Runs on server/pod</span>
          <span style="color:var(--ok);">- - OTel flow</span>
        </div>
      </div>
    </div>
    {/if}

    {#if drawerOpen}
    <aside class="drawer">
      <button
        class="drawer-edge-toggle open"
        onclick={() => (drawerOpen = false)}
        title="Hide right sidebar"
        aria-label="Hide right sidebar"
      >
        &rsaquo;
      </button>
      <div class="drawer-tabs">
        <button class={drawerTab === 'chat' ? 'active' : ''} onclick={() => (drawerTab = 'chat')}>
          Chat
        </button>
        <button class={drawerTab === 'inspector' ? 'active' : ''} onclick={() => (drawerTab = 'inspector')}>
          Inspector
        </button>
        <button class={drawerTab === 'gaps' ? 'active' : ''} onclick={() => (drawerTab = 'gaps')}>
          Gaps ({filteredGaps.length})
        </button>
      </div>

      {#if drawerTab === 'gaps' && selectedGap}
        <div class="selected-gap-dock">
          <div class="selected-gap-dock-head">
            <span class="selected-gap-dock-kicker">Selected Gap</span>
            <div style="display:flex;gap:4px;align-items:center;">
              <button
                class="btn-link compact"
                onclick={() => (showGapDetailModal = true)}
                title="Open full gap details, receipt, PR, and diff in a popup"
              >
                Expand &#8599;
              </button>
              <button
                class="selected-gap-dock-close"
                onclick={() => { selectedGapId = null; showGapDetailModal = false; }}
                title="Close selected gap"
                aria-label="Close selected gap"
              >
                &times;
              </button>
            </div>
          </div>
          <div style="font-weight:600;margin-top:5px;line-height:1.35;">{selectedGap.title}</div>
          <div style="font-size:11px;color:var(--muted);margin-top:2px;font-family:var(--mono);word-break:break-all;">{selectedGap.id}</div>

          {#if selectedGapAction}
            <div style="margin-top:8px;">
              {#if selectedGapAction.kind === 'branch'}
                <div style="display:flex;align-items:center;justify-content:space-between;gap:6px;flex-wrap:wrap;">
                  <span class="pill ok">{selectedGapAction.badge}</span>
                  <div style="display:flex;gap:4px;flex-wrap:wrap;">
                    <button
                      class="btn-link compact ok"
                      disabled={busy === 'pr:' + selectedGap.id || readOnly}
                      onclick={() => openPRForGap(selectedGap)}
                    >
                      {busy === 'pr:' + selectedGap.id ? 'Pushing...' : 'Push & Open PR'}
                    </button>
                    <button style="padding:2px 7px;font-size:11px;" onclick={() => copyText(selectedGapAction.diffCmd, 'Diff command')}>Copy Diff</button>
                    <button style="padding:2px 7px;font-size:11px;" onclick={() => copyText(selectedGapAction.mergeCmd, 'Merge command')}>Copy Merge</button>
                  </div>
                </div>
                <div style="font-size:11px;color:var(--muted);margin-top:4px;font-family:var(--mono);word-break:break-all;">
                  {selectedGapAction.branch}
                </div>
              {:else if selectedGapAction.url}
                <div style="display:flex;align-items:center;gap:6px;flex-wrap:wrap;">
                  <a
                    class="btn-link compact {selectedGapAction.kind === 'pr' || selectedGapAction.kind === 'compare' ? 'ok' : ''}"
                    href={selectedGapAction.url}
                    target="_blank"
                    rel="noreferrer"
                  >
                    {selectedGapAction.label} &#8599;
                  </a>
                  <button style="padding:2px 7px;font-size:11px;" onclick={() => copyText(selectedGapAction.url, 'Link')}>Copy URL</button>
                </div>
              {/if}
            </div>
          {/if}

          {#if selectedGap.status === 'needs_human' && selectedGap.recommendation}
            <div style="margin-top:8px;">
              <span class="pill warn">Human Handoff &rarr; {selectedGap.recommendation.target_team}</span>
              <p style="margin:6px 0 4px;"><strong>Impact:</strong> {selectedGap.recommendation.impact}</p>
              <pre class="code">{selectedGap.recommendation.exact_action}</pre>
            </div>
          {/if}

          {#if selectedGap.verification_receipt}
            <div style="margin-top:8px;">
              {#if selectedGap.verification_receipt.status === 'pass'}
                <span class="pill ok">Verified Live</span>
              {:else}
                <span class="pill danger">Last Check Failed</span>
              {/if}
              <div style="font-size:11px;color:var(--muted);margin-top:4px;line-height:1.4;">
                {selectedGap.verification_receipt.method} · {selectedGap.verification_receipt.evidence_output}
              </div>
            </div>
          {/if}
        </div>
      {/if}

      <div class="drawer-scroll">
        {#if drawerTab === 'chat'}
          <div class="chat-wrap">
            <div style="display:flex;align-items:center;gap:6px;margin-bottom:8px;">
              <span style="font-size:11px;color:var(--muted);white-space:nowrap;">Model:</span>
              <select
                style="flex:1;min-width:0;"
                value={selectedModel}
                onchange={(e) => saveSelectedModel(e.currentTarget.value)}
                disabled={busy === 'chat'}
              >
                <option value="">pi default ({defaultModel || 'auto'})</option>
                {#each availableModels as m (m.id)}
                  <option value={m.id}>{m.provider} / {m.model}{m.context ? ` (${m.context})` : ''}</option>
                {/each}
              </select>
              <button
                onclick={clearChat}
                disabled={busy === 'chat' || !chatMessages.length}
                title="Clear chat history to reset context window (keeps Project Notes & diagram)"
              >
                Clear
              </button>
            </div>
            <div class="chat-messages" bind:this={chatScrollEl}>
              {#if !chatMessages.length && busy !== 'chat'}
                <div class="chat-msg assistant" style="color:var(--muted);">
                  Ask me to add repos (app, GitOps, infra), define User Journeys (e.g. "Add new job", "Add CV"), map server placement, or trigger discovery/verification. Every change updates the live diagram.
                </div>
              {/if}
              {#each chatMessages as m (m.id)}
                <div class="chat-msg {m.role}">
                  <div style="font-size:10px;color:var(--muted);margin-bottom:3px;">{m.role === 'user' ? 'You' : 'o11y-chat (pi)'}</div>
                  <div>{m.content}</div>
                  {#if m.actions?.length}
                    <div style="display:flex;flex-wrap:wrap;gap:4px;margin-top:6px;">
                      {#each m.actions as a}
                        <span class="pill ok">✓ {a.type}{a.path ? ': ' + a.path : a.journey?.name ? ': ' + a.journey.name : ''}</span>
                      {/each}
                    </div>
                  {/if}
                </div>
              {/each}
              {#if busy === 'chat'}
                <div class="chat-msg assistant thinking">
                  <div style="display:flex;align-items:center;gap:7px;font-weight:600;">
                    <span class="pulse-dot"></span>
                    <span>o11y-chat ({selectedModel || defaultModel || 'pi'}) exploring... ({chatElapsed}s)</span>
                  </div>
                  {#if chatLiveLines.length}
                    <div class="chat-live-log">{chatLiveLines.join('\n')}</div>
                  {/if}
                </div>
              {/if}
            </div>
            <div class="chat-input-row">
              <input
                style="flex:1;"
                placeholder="Add repo, journey, placement, or ask to discover..."
                bind:value={chatInput}
                onkeydown={(e) => { if (e.key === 'Enter') sendChat(); }}
                disabled={busy === 'chat'}
              />
              <button disabled={busy === 'chat' || !chatInput.trim() || readOnly} onclick={sendChat}>
                {busy === 'chat' ? '...' : 'Send'}
              </button>
            </div>
          </div>
        {:else if drawerTab === 'inspector'}
          {#if selectedNode}
            <div class="insp-section-head">
              <span>Identity &amp; Topology</span>
              <span class="pill {selectedNode.layer}">{selectedNode.layer}</span>
            </div>
            <div class="card">
              <div style="display:flex;justify-content:space-between;align-items:flex-start;gap:6px;">
                <strong style="font-size:13.5px;">{selectedNode.label}</strong>
                {#if selectedNode.spof}
                  <span class="pill danger" title="Shared component backing multiple journeys with an open high/critical gap">SPOF</span>
                {/if}
              </div>
              <div style="color:var(--muted);font-size:11px;margin-top:3px;font-family:var(--mono);word-break:break-all;">
                {selectedNode.id}
              </div>
              <div style="margin-top:6px;display:flex;gap:5px;flex-wrap:wrap;">
                {#if selectedNode.kind}<span class="pill">{selectedNode.kind}</span>{/if}
                {#if selectedNode.platform}<span class="pill">{selectedNode.platform}</span>{/if}
                {#if selectedNode.namespace}<span class="pill">ns: {selectedNode.namespace}</span>{/if}
                {#if selectedNode.ip}<span class="pill" style="font-family:var(--mono);">{selectedNode.ip}</span>{/if}
                {#if selectedNode.ports?.length}<span class="pill" style="font-family:var(--mono);">:{selectedNode.ports.join(', :')}</span>{/if}
                {#if selectedNode.blast_radius > 0}<span class="pill warn">Blast: {selectedNode.blast_radius}</span>{/if}
              </div>
              {#if selectedNode.host_placement}
                <div style="margin-top:6px;font-size:11.5px;">Runs on server: <strong>{selectedNode.host_placement}</strong></div>
              {/if}
              {#if selectedNode.runs_on?.length}
                <div style="margin-top:4px;font-size:11.5px;color:var(--muted);">Linked infra: {selectedNode.runs_on.join(', ')}</div>
              {/if}
              {#if selectedNode.upstream_journeys?.length}
                <div style="margin-top:4px;font-size:11.5px;color:var(--muted);">Journeys: {selectedNode.upstream_journeys.join(', ')}</div>
              {/if}
              {#if selectedNode.source_files?.length}
                <div style="margin-top:4px;font-size:10.5px;color:var(--muted);font-family:var(--mono);word-break:break-all;">{selectedNode.source_files[0]}</div>
              {/if}
              <div style="margin-top:8px;display:flex;gap:6px;flex-wrap:wrap;align-items:center;">
                <button
                  class={blastNodeId === selectedNode.id ? 'active' : ''}
                  onclick={() => (blastNodeId = blastNodeId === selectedNode.id ? '' : selectedNode.id)}
                >
                  {blastNodeId === selectedNode.id ? 'Clear Blast Radius' : 'Highlight Blast Radius'}
                </button>
                {#if blastNodeId === selectedNode.id && blastJourneys.length}
                  <span class="pill danger">Impacts {blastJourneys.length} journey{blastJourneys.length > 1 ? 's' : ''}</span>
                {/if}
              </div>
            </div>

            {#if liveTelemetry?.by_node?.[selectedNode.id]}
              <div class="insp-section-head">
                <span>Live Telemetry &amp; Links</span>
                <button style="padding:1px 6px;font-size:10px;" onclick={loadLiveTelemetry}>Refresh</button>
              </div>
              <div class="card" style="border-color:var(--brand-border);">
                {#if liveTelemetry.by_node[selectedNode.id].cpu_percent != null || liveTelemetry.by_node[selectedNode.id].mem_percent != null}
                  <div style="display:flex;gap:6px;flex-wrap:wrap;">
                    {#if liveTelemetry.by_node[selectedNode.id].cpu_percent != null}
                      <span class="pill {liveTelemetry.by_node[selectedNode.id].cpu_percent > 85 ? 'danger' : liveTelemetry.by_node[selectedNode.id].cpu_percent > 65 ? 'warn' : 'ok'}" style="font-family:var(--mono);">CPU: {liveTelemetry.by_node[selectedNode.id].cpu_percent}%</span>
                    {/if}
                    {#if liveTelemetry.by_node[selectedNode.id].mem_percent != null}
                      <span class="pill {liveTelemetry.by_node[selectedNode.id].mem_percent > 85 ? 'danger' : liveTelemetry.by_node[selectedNode.id].mem_percent > 70 ? 'warn' : 'ok'}" style="font-family:var(--mono);">Memory: {liveTelemetry.by_node[selectedNode.id].mem_percent}%</span>
                    {/if}
                  </div>
                {/if}
                {#if liveTelemetry.by_node[selectedNode.id].cpu_millicores != null || liveTelemetry.by_node[selectedNode.id].mem_mib != null}
                  <div style="display:flex;gap:6px;flex-wrap:wrap;">
                    {#if liveTelemetry.by_node[selectedNode.id].cpu_millicores != null}
                      <span class="pill ok" style="font-family:var(--mono);">Pod CPU: {liveTelemetry.by_node[selectedNode.id].cpu_millicores}m</span>
                    {/if}
                    {#if liveTelemetry.by_node[selectedNode.id].mem_mib != null}
                      <span class="pill ok" style="font-family:var(--mono);">Pod Mem: {Math.round(liveTelemetry.by_node[selectedNode.id].mem_mib)} MiB</span>
                    {/if}
                  </div>
                {/if}
                {#if liveTelemetry.by_node[selectedNode.id].existing_alerts?.length}
                  <div style="margin-top:8px;">
                    <div style="font-size:10px;color:var(--muted);text-transform:uppercase;letter-spacing:0.05em;font-weight:700;">Existing Alert Rules ({liveTelemetry.by_node[selectedNode.id].existing_alerts.length})</div>
                    <div style="display:flex;flex-direction:column;gap:4px;margin-top:4px;">
                      {#each liveTelemetry.by_node[selectedNode.id].existing_alerts as al (al.name)}
                        <div style="display:flex;justify-content:space-between;align-items:center;gap:6px;font-size:11px;">
                          <span style="font-family:var(--mono);word-break:break-all;">{al.name}</span>
                          <span class="pill {al.state === 'firing' ? 'danger' : al.state === 'pending' ? 'warn' : 'ok'}">{al.state === 'firing' ? 'FIRING' : 'OK'}</span>
                        </div>
                      {/each}
                    </div>
                  </div>
                {/if}
                {#if liveTelemetry.by_node[selectedNode.id].links?.length}
                  <div style="display:flex;gap:6px;flex-wrap:wrap;margin-top:8px;">
                    {#each liveTelemetry.by_node[selectedNode.id].links as lnk (lnk.url)}
                      <a class="btn-link compact" href={lnk.url} target="_blank" rel="noreferrer">{lnk.label} &#8599;</a>
                    {/each}
                  </div>
                {/if}
              </div>
            {/if}

            <div class="insp-section-head">
              <span>Observability Coverage (MELT)</span>
            </div>
            {#if selectedNode.runtime_type === 'collector'}
              <div class="card">
                <div style="display:flex;gap:6px;align-items:center;flex-wrap:wrap;">
                  <span class="pill ok">{selectedNode.obs?.evidence?.melt_component || 'Observability'}</span>
                  {#if selectedNode.namespace}<span class="pill">ns: {selectedNode.namespace}</span>{/if}
                </div>
              </div>
            {:else}
              <div class="card">
                {#if selectedNode.obs?.evidence?.otel_sampling === 'missing_sampling_ratio'}
                  <div style="margin-bottom:8px;">
                    <span class="pill warn">OTel wired without explicit sampling ratio</span>
                  </div>
                {/if}
                <div style="display:flex;flex-direction:column;gap:6px;">
                  {#each ['M', 'E', 'L', 'T'] as k (k)}
                    <div style="display:flex;justify-content:space-between;align-items:flex-start;gap:8px;font-size:11px;">
                      <div>
                        <strong>{k} · {pillarName(k)}</strong>
                        <div style="color:var(--muted);margin-top:1px;">{nodeMelts.get(selectedNode.id)[k].detail}</div>
                      </div>
                      <span class="pill {nodeMelts.get(selectedNode.id)[k].state === 'verified' ? 'ok' : nodeMelts.get(selectedNode.id)[k].state === 'configured' ? 'warn' : nodeMelts.get(selectedNode.id)[k].state === 'missing' ? 'danger' : ''}">
                        {nodeMelts.get(selectedNode.id)[k].state}
                      </span>
                    </div>
                  {/each}
                </div>
              </div>
            {/if}

            {#if selectedNodeOpenGaps.length > 0}
              <div class="insp-section-head">
                <span>Action Needed ({selectedNodeOpenGaps.length})</span>
              </div>
              {#each selectedNodeOpenGaps as g (g.id)}
                <div class="gap-card" onclick={() => { selectedGapId = g.id; drawerTab = 'gaps'; drawerOpen = true; }}>
                  <div style="display:flex;justify-content:space-between;align-items:flex-start;gap:6px;">
                    <strong>{g.title}</strong>
                    <span class="pill {statusClass(g.status)}">{g.status}</span>
                  </div>
                  <div class="gap-actions">
                    <button disabled={busy === g.id || readOnly} onclick={(e) => { e.stopPropagation(); triggerVerify(g.id); }}>Verify</button>
                    <button disabled={busy === 'fix:' + g.id || readOnly} onclick={(e) => { e.stopPropagation(); openFixModal(g); }}>Try Agent Fix</button>
                  </div>
                </div>
              {/each}
            {/if}

            {#if selectedNodeResolvedGaps.length > 0}
              <details class="insp-details">
                <summary>
                  <span>Resolved Checks ({selectedNodeResolvedGaps.length})</span>
                  <span class="pill ok">Verified</span>
                </summary>
                <div class="insp-details-body">
                  {#each selectedNodeResolvedGaps as g (g.id)}
                    <div class="gap-card" onclick={() => { selectedGapId = g.id; drawerTab = 'gaps'; drawerOpen = true; }}>
                      <div style="display:flex;justify-content:space-between;align-items:flex-start;gap:6px;">
                        <strong>{g.title}</strong>
                        <span class="pill ok">resolved</span>
                      </div>
                      <div class="gap-actions">
                        <button disabled={busy === g.id || readOnly} onclick={(e) => { e.stopPropagation(); triggerVerify(g.id); }}>Re-Verify</button>
                      </div>
                    </div>
                  {/each}
                </div>
              </details>
            {/if}
          {:else if selectedEdge}
            <div class="card">
              <strong>{selectedEdge.from} &rarr; {selectedEdge.to}</strong>
              <div style="color:var(--muted);font-size:11px;margin-top:4px;">
                {selectedEdge.layer} · {selectedEdge.protocol || selectedEdge.relation} · TLS: {selectedEdge.tls || 'unknown'}
              </div>
            </div>
            {#each gapsByTarget.get(selectedEdge.id) || [] as g (g.id)}
              <div class="gap-card" onclick={() => { selectedGapId = g.id; drawerTab = 'gaps'; drawerOpen = true; }}>
                <div style="display:flex;justify-content:space-between;gap:6px;">
                  <strong>{g.title}</strong>
                  <span class="pill {statusClass(g.status)}">{g.status}</span>
                </div>
                <div class="gap-actions">
                  <button disabled={busy === g.id || readOnly} onclick={(e) => { e.stopPropagation(); triggerVerify(g.id); }}>Verify</button>
                  <button disabled={busy === 'fix:' + g.id || g.status === 'resolved' || readOnly} onclick={(e) => { e.stopPropagation(); openFixModal(g); }}>Try Agent Fix</button>
                </div>
              </div>
            {/each}
          {:else}
            <div class="card" style="color:var(--muted);">
              Click any node or wire on the diagram to inspect its MELT signals, backing servers/pods, network hops, and gaps.
            </div>
            {#if meltStackNodes.length}
              <div class="card">
                <strong style="font-size:12px;">Observability Stack Detected ({meltStackNodes.length})</strong>
                <div style="display:flex;flex-direction:column;gap:6px;margin-top:8px;">
                  {#each meltStackNodes as c (c.id)}
                    <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;font-size:11px;">
                      <button style="padding:2px 6px;font-size:11px;" onclick={() => { selectedNodeId = c.id; }}>
                        {c.label}
                      </button>
                      <span class="pill ok">{c.obs?.evidence?.melt_component || 'Observability'}</span>
                    </div>
                  {/each}
                </div>
              </div>
            {/if}
          {/if}
        {:else}
          <div class="melt-bar">
            <button
              class={filterPillar === '' ? 'melt-tile active' : 'melt-tile'}
              onclick={() => (filterPillar = '')}
              title="Show all MELT gaps"
            >
              <span class="melt-tile-head">
                <span class="melt-tile-label">All</span>
              </span>
              <span class="melt-tile-val">{allGaps.length}</span>
            </button>
            {#each ['M', 'E', 'L', 'T'] as k (k)}
              <button
                class={filterPillar === k ? 'melt-tile active' : 'melt-tile'}
                onclick={() => (filterPillar = filterPillar === k ? '' : k)}
                title="{meltOverview[k].label}: {meltOverview[k].verified} verified, {meltOverview[k].configured} configured, {meltOverview[k].total} total"
              >
                <span class="melt-tile-head">
                  <span class="melt-tile-label">{k}</span>
                  {#if meltOverview[k].total > 0}
                    <span class="melt-tile-dot {meltOverview[k].verified === meltOverview[k].total ? 'ok' : meltOverview[k].verified === 0 ? 'danger' : 'warn'}"></span>
                  {/if}
                </span>
                <span class="melt-tile-val">{meltOverview[k].verified}/{meltOverview[k].total}</span>
                <span class="melt-tile-meter">
                  <span
                    class="melt-tile-fill {meltOverview[k].verified === meltOverview[k].total ? 'ok' : meltOverview[k].verified === 0 ? 'danger' : 'warn'}"
                    style="width:{meltOverview[k].total > 0 ? (meltOverview[k].verified === 0 ? 100 : Math.round((meltOverview[k].verified / meltOverview[k].total) * 100)) : 0}%;opacity:{meltOverview[k].verified === 0 ? 0.35 : 1};"
                  ></span>
                </span>
              </button>
            {/each}
          </div>

          <div class="filter-bar">
            <select bind:value={filterLayer} aria-label="Filter by layer">
              <option value="">All Layers</option>
              <option value="app">App</option>
              <option value="infra">Infra</option>
              <option value="network">Network</option>
            </select>
            <select bind:value={filterStatus} aria-label="Filter by status">
              <option value="">All Statuses</option>
              <option value="open">open</option>
              <option value="agent_in_progress">agent_in_progress</option>
              <option value="needs_human">needs_human</option>
              <option value="implemented">implemented</option>
              <option value="resolved">resolved</option>
              <option value="regression">regression</option>
            </select>
            <button
              class={quickWinsOnly ? 'active' : ''}
              onclick={() => (quickWinsOnly = !quickWinsOnly)}
              title="Show only fast, single-file in-repo Quick Wins"
            >
              Quick Wins
            </button>
          </div>
          {#if hasActiveGapFilters}
            <div class="filter-meta">
              <span>Showing {filteredGaps.length} of {allGaps.length} gaps</span>
              <button class="filter-reset" onclick={resetGapFilters}>Reset filters</button>
            </div>
          {/if}

          {#if busy.startsWith('fix:') || fixStatusBanner}
            <div class="card" style="border-color:{busy.startsWith('fix:') ? 'var(--app)' : fixStatusBanner.startsWith('Fix error:') ? 'var(--danger)' : 'var(--ok)'};">
              <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;">
                <div style="display:flex;align-items:center;gap:6px;">
                  {#if busy.startsWith('fix:')}<span class="pulse-dot"></span>{/if}
                  <strong style="font-size:12px;">
                    {busy.startsWith('fix:') ? `Agent Fix running (${fixElapsed}s)` : 'Agent Fix Status'}
                  </strong>
                </div>
                <div style="display:flex;gap:6px;">
                  <button onclick={openFixDetails} title="Reopen the Agent Fix modal with live progress and results">
                    Open Fix Details
                  </button>
                  {#if !busy.startsWith('fix:')}
                    <button onclick={() => { fixStatusBanner = ''; lastFixResult = null; }}>Dismiss</button>
                  {/if}
                </div>
              </div>
              <div style="margin-top:5px;font-size:11px;color:var(--muted);">{fixStatusBanner}</div>
              {#if fixLiveLines.length}
                <div class="chat-log" style="margin-top:6px;">{fixLiveLines.join('\n')}</div>
              {/if}
              {#if lastFixResult?.summary}
                <div style="margin-top:5px;font-size:11px;">{lastFixResult.summary}</div>
              {/if}
              {#if lastFixResult?.repo_path}
                <div style="margin-top:4px;font-size:11px;color:var(--muted);">Repo: <code>{lastFixResult.repo_path}</code></div>
              {/if}
              {#if lastFixResult?.diff_stat}
                <pre class="code" style="margin-top:6px;">{lastFixResult.diff_stat}</pre>
              {/if}
              {#if lastFixResult?.pr_url?.startsWith('branch:')}
                <pre class="code" style="margin-top:6px;">git -C {lastFixResult.repo_path || '.'} diff HEAD..{lastFixResult.pr_url.slice(7)}
git -C {lastFixResult.repo_path || '.'} merge {lastFixResult.pr_url.slice(7)}</pre>
              {/if}
            </div>
          {/if}

          {#each filteredGaps as g (g.id)}
            <!-- svelte-ignore a11y_no_static_element_interactions -->
            <div
              class={selectedGapId === g.id ? 'gap-card selected' : 'gap-card'}
              onmouseenter={() => (hoveredGapTarget = g.target_id)}
              onmouseleave={() => (hoveredGapTarget = null)}
              onclick={() => (selectedGapId = g.id)}
              ondblclick={() => { selectedGapId = g.id; showGapDetailModal = true; }}
            >
              <div style="display:flex;justify-content:space-between;gap:6px;align-items:center;flex-wrap:wrap;">
                <div style="display:flex;gap:4px;align-items:center;">
                  {#if g.priority}
                    <span class="pill {g.priority === 'P0' ? 'danger' : g.priority === 'P1' ? 'warn' : ''}">{g.priority}</span>
                  {/if}
                  <span class="pill" title={pillarName(gapMeltPillar(g))}>{gapMeltPillar(g)}</span>
                  <span class="pill {g.layer}">{g.layer}</span>
                  {#if g.quick_win}
                    <span class="pill ok">Quick Win</span>
                  {/if}
                </div>
                <span class="pill {statusClass(g.status)}">{g.status}</span>
              </div>
              <div style="margin-top:5px;font-weight:600;">{g.title}</div>
              <div style="font-size:11px;color:var(--muted);margin-top:2px;">
                {g.target_id}
                {#if g.status === 'implemented'} · <span style="color:var(--warn);">Configured in code/IaC — click Verify</span>{/if}
              </div>
              <div class="gap-actions">
                <button class={g.status === 'implemented' ? 'active' : ''} disabled={busy === g.id || readOnly} onclick={(e) => { e.stopPropagation(); triggerVerify(g.id); }}>
                  {busy === g.id ? 'Checking...' : g.status === 'implemented' ? 'Verify Live' : 'Verify'}
                </button>
                <button disabled={busy === 'fix:' + g.id || g.status === 'resolved' || readOnly} onclick={(e) => { e.stopPropagation(); openFixModal(g); }}>
                  {busy === 'fix:' + g.id ? 'Running pi...' : 'Try Agent Fix'}
                </button>
                {#if agentActionLink(g)?.url}
                  <a
                    class="btn-link compact {agentActionLink(g).kind === 'pr' || agentActionLink(g).kind === 'compare' ? 'ok' : ''}"
                    href={agentActionLink(g).url}
                    target="_blank"
                    rel="noreferrer"
                    title={agentActionLink(g).url}
                    onclick={(e) => e.stopPropagation()}
                  >
                    {agentActionLink(g).label} &#8599;
                  </a>
                {:else if agentActionLink(g)?.kind === 'branch'}
                  <button
                    class="btn-link compact ok"
                    onclick={(e) => { e.stopPropagation(); selectedGapId = g.id; showGapDetailModal = true; }}
                    title={agentActionLink(g).branch}
                  >
                    Branch Fix
                  </button>
                {/if}
              </div>
            </div>
          {/each}
        {/if}
      </div>
    </aside>
    {:else}
    <button
      class="drawer-edge-toggle closed"
      onclick={() => (drawerOpen = true)}
      title="Show right sidebar"
      aria-label="Show right sidebar"
    >
      &lsaquo;
    </button>
    {/if}
  </div>
  </div>
</div>

{#if showGapDetailModal && selectedGap}
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div class="modal-backdrop" onclick={() => (showGapDetailModal = false)}>
    <div class="modal modal-wide" onclick={(e) => e.stopPropagation()}>
      <div style="display:flex;justify-content:space-between;align-items:flex-start;gap:12px;flex-wrap:wrap;">
        <div style="flex:1;min-width:240px;">
          <div style="display:flex;gap:5px;align-items:center;flex-wrap:wrap;">
            {#if selectedGap.priority}
              <span class="pill {selectedGap.priority === 'P0' ? 'danger' : selectedGap.priority === 'P1' ? 'warn' : ''}">{selectedGap.priority}</span>
            {/if}
            <span class="pill">{gapMeltPillar(selectedGap)} · {pillarName(gapMeltPillar(selectedGap))}</span>
            <span class="pill {selectedGap.layer}">{selectedGap.layer}</span>
            {#if selectedGap.quick_win}<span class="pill ok">Quick Win</span>{/if}
            <span class="pill {statusClass(selectedGap.status)}">{selectedGap.status}</span>
          </div>
          <h3 style="margin:8px 0 4px;font-size:17px;">{selectedGap.title}</h3>
          <div style="font-size:11px;color:var(--muted);font-family:var(--mono);">
            {selectedGap.id} · Target: {selectedGap.target_id}
            {#if selectedGap.evidence_file} · Evidence: {selectedGap.evidence_file}{/if}
            {#if selectedGap.updated_at} · Updated: {selectedGap.updated_at}{/if}
          </div>
        </div>
        <div style="display:flex;gap:6px;flex-wrap:wrap;align-items:center;">
          {#if selectedGapAction?.url}
            <a
              class="btn-link {selectedGapAction.kind === 'pr' || selectedGapAction.kind === 'compare' ? 'ok' : ''}"
              href={selectedGapAction.url}
              target="_blank"
              rel="noreferrer"
            >
              {selectedGapAction.label} &#8599;
            </a>
          {:else if selectedGapAction?.kind === 'branch'}
            <button
              class="btn-link ok"
              disabled={busy === 'pr:' + selectedGap.id || readOnly}
              onclick={() => openPRForGap(selectedGap)}
            >
              {busy === 'pr:' + selectedGap.id ? 'Pushing & Opening PR...' : 'Push & Open PR'}
            </button>
          {/if}
          <button disabled={busy === selectedGap.id || readOnly} onclick={() => triggerVerify(selectedGap.id)}>
            {busy === selectedGap.id ? 'Checking...' : 'Verify Live'}
          </button>
          <button onclick={() => copyFixPrompt(selectedGap)} title="Copy a ready-to-paste fix prompt for Cursor, Claude, or ChatGPT">
            Copy Prompt
          </button>
          <button
            class="active"
            disabled={busy === 'fix:' + selectedGap.id || selectedGap.status === 'resolved' || readOnly}
            onclick={() => { showGapDetailModal = false; openFixModal(selectedGap); }}
          >
            Try Agent Fix
          </button>
          <button onclick={() => (showGapDetailModal = false)}>Close</button>
        </div>
      </div>

      <div class="card">
        <strong style="font-size:12px;">Why This Matters</strong>
        <p style="margin:6px 0 0;font-size:12px;color:var(--muted);line-height:1.5;">
          {plainWhy(selectedGap.rule_id)}
        </p>
      </div>

      {#if selectedGapAction}
        <div class="card" style="border-color:{selectedGapAction.kind === 'pr' || selectedGapAction.kind === 'compare' || selectedGapAction.kind === 'branch' ? 'var(--ok)' : 'var(--brand-border)'};">
          <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap;">
            <div style="display:flex;align-items:center;gap:6px;">
              <strong style="font-size:12px;">Agent Action</strong>
              <span class="pill {selectedGapAction.kind === 'pr' || selectedGapAction.kind === 'compare' || selectedGapAction.kind === 'branch' ? 'ok' : ''}">{selectedGapAction.badge}</span>
            </div>
            {#if selectedGapAction.kind === 'branch'}
              <div style="display:flex;gap:6px;flex-wrap:wrap;">
                <button
                  class="btn-link compact ok"
                  disabled={busy === 'pr:' + selectedGap.id || busy === 'discard:' + selectedGap.id || readOnly}
                  onclick={() => openPRForGap(selectedGap)}
                >
                  {busy === 'pr:' + selectedGap.id ? 'Pushing & Opening PR...' : 'Push & Open PR'}
                </button>
                <button onclick={() => copyText(selectedGapAction.diffCmd, 'Diff command')}>Copy Diff</button>
                <button onclick={() => copyText(selectedGapAction.mergeCmd, 'Merge command')}>Copy Merge</button>
                <button
                  class="btn-danger-ghost"
                  disabled={busy === 'pr:' + selectedGap.id || busy === 'discard:' + selectedGap.id || readOnly}
                  onclick={() => discardBranchForGap(selectedGap)}
                  title="Delete the local o11y/fix-* branch and reset this gap to open"
                >
                  {busy === 'discard:' + selectedGap.id ? 'Discarding...' : 'Discard Branch'}
                </button>
              </div>
            {:else if selectedGapAction.url}
              <div style="display:flex;gap:6px;align-items:center;">
                <a
                  class="btn-link compact {selectedGapAction.kind === 'pr' || selectedGapAction.kind === 'compare' ? 'ok' : ''}"
                  href={selectedGapAction.url}
                  target="_blank"
                  rel="noreferrer"
                >
                  {selectedGapAction.label} &#8599;
                </a>
                <button onclick={() => copyText(selectedGapAction.url, 'Link')}>Copy URL</button>
              </div>
            {/if}
          </div>
          {#if selectedGapAction.kind === 'branch'}
            <div style="font-size:12px;color:var(--muted);margin-top:6px;">
              Committed on local branch <code>{selectedGapAction.branch}</code>:
            </div>
            <pre class="code" style="margin-top:6px;">{selectedGapAction.diffCmd}
{selectedGapAction.mergeCmd}</pre>
            {#if pushLiveLines.length > 0}
              <div class="fix-log" style="margin-top:8px;">{pushLiveLines.join('\n')}</div>
            {/if}
            {#if pushError}
              <div style="margin-top:6px;font-size:12px;color:var(--danger);">{pushError}</div>
            {/if}
          {:else if selectedGapAction.url}
            <div style="margin-top:6px;">
              <a href={selectedGapAction.url} target="_blank" rel="noreferrer" style="color:var(--app);font-size:12px;font-family:var(--mono);word-break:break-all;">
                {selectedGapAction.url}
              </a>
            </div>
          {/if}
        </div>
      {/if}

      {#if selectedGap.status === 'needs_human' && selectedGap.recommendation}
        <div class="card" style="border-color:var(--warn);">
          <div style="display:flex;justify-content:space-between;gap:8px;align-items:center;flex-wrap:wrap;">
            <span class="pill warn">Human Handoff &rarr; {selectedGap.recommendation.target_team}</span>
            <button onclick={() => copyText(`[${selectedGap.recommendation.target_team}] ${selectedGap.title}\nImpact: ${selectedGap.recommendation.impact}\nAction:\n${selectedGap.recommendation.exact_action}`, 'Human handoff')}>
              Copy Handoff
            </button>
          </div>
          <p style="margin:8px 0 6px;font-size:12px;"><strong>Impact:</strong> {selectedGap.recommendation.impact}</p>
          <pre class="code">{selectedGap.recommendation.exact_action}</pre>
        </div>
      {/if}

      {#if selectedGap.verification_receipt}
        <div class="card" style="border-color:{selectedGap.verification_receipt.status === 'pass' ? 'var(--ok)' : 'var(--danger)'};">
          <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;">
            <strong style="font-size:12px;">Runtime Verification Receipt</strong>
            <span class="pill {selectedGap.verification_receipt.status === 'pass' ? 'ok' : 'danger'}">
              {selectedGap.verification_receipt.status === 'pass' ? 'PASS' : 'FAILED'}
            </span>
          </div>
          <div style="font-size:12px;color:var(--muted);margin-top:6px;">
            Method: <code>{selectedGap.verification_receipt.method}</code> · Checked: <code>{selectedGap.verification_receipt.checked_at}</code>
          </div>
          <div style="font-size:12px;margin-top:4px;">{selectedGap.verification_receipt.evidence_output}</div>
          <pre class="code" style="margin-top:8px;">{JSON.stringify(selectedGap.verification_receipt, null, 2)}</pre>
        </div>
      {:else}
        <div class="card" style="color:var(--muted);font-size:12px;">
          No runtime verification receipt recorded yet. Click <strong>Verify Live</strong> or <strong>Sync</strong> in the top bar to test this check against your live stack.
        </div>
      {/if}

      {#if gapDiffLoading}
        <div class="card" style="font-size:12px;color:var(--muted);">Loading git diff…</div>
      {:else if gapDetailDiffFiles.length > 0}
        <div class="card">
          <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap;">
            <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap;">
              <strong style="font-size:12px;">Changes ({gapDetailDiffFiles.length} {gapDetailDiffFiles.length === 1 ? 'file' : 'files'})</strong>
              {#if gapDiffData?.commit_sha}
                <span class="pill" style="font-family:var(--mono);">{gapDiffData.commit_sha}</span>
              {/if}
              {#if gapDiffData?.branch}
                <span style="font-size:11px;color:var(--muted);font-family:var(--mono);">{gapDiffData.branch}</span>
              {/if}
            </div>
            <button style="padding:2px 8px;font-size:11px;" onclick={() => copyText(gapDetailDiffPatch, 'Unified diff')}>Copy Diff</button>
          </div>
          <div class="gh-diff-wrap">
            {#each gapDetailDiffFiles as f (f.file)}
              <div class="gh-diff-file">
                <div class="gh-diff-header">
                  <div style="display:flex;align-items:center;gap:8px;min-width:0;">
                    <span class="gh-diff-filename">{f.file}</span>
                    <span class="pill" style="font-size:10px;">{f.status}</span>
                  </div>
                  <div class="gh-diff-stats">
                    <span class="stat-add">+{f.additions}</span>
                    <span class="stat-del">-{f.deletions}</span>
                  </div>
                </div>
                <div class="gh-diff-scroll">
                  <table class="gh-diff-table">
                    <tbody>
                      {#each f.hunks as h, hi (hi)}
                        <tr class="row-hunk">
                          <td class="ln">…</td>
                          <td class="ln">…</td>
                          <td class="sign"></td>
                          <td class="code">{h.header}</td>
                        </tr>
                        {#each h.rows as r, ri (ri)}
                          <tr class={r.type === 'add' ? 'row-add' : r.type === 'del' ? 'row-del' : ''}>
                            <td class="ln">{r.oldNum}</td>
                            <td class="ln">{r.newNum}</td>
                            <td class="sign">{r.sign}</td>
                            <td class="code">{r.text}</td>
                          </tr>
                        {/each}
                      {/each}
                    </tbody>
                  </table>
                </div>
              </div>
            {/each}
          </div>
        </div>
      {:else if lastFixResult && lastFixResult.gap_id === selectedGap.id && lastFixResult.diff_stat}
        <div class="card">
          <strong style="font-size:12px;">Latest Agent Fix Summary</strong>
          {#if lastFixResult.summary}
            <div style="font-size:12px;margin-top:6px;">{lastFixResult.summary}</div>
          {/if}
          <pre class="code" style="margin-top:8px;">{lastFixResult.diff_stat}</pre>
        </div>
      {/if}
    </div>
  </div>
{/if}

{#if showWizardModal}
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div class="modal-backdrop" onclick={() => (showWizardModal = false)}>
    <div class="modal modal-wide" onclick={(e) => e.stopPropagation()}>
      <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;">
        <div>
          <strong style="font-size:15px;">New Project Onboarding</strong>
          <div style="font-size:11px;color:var(--muted);">Attach repos (local path or Git URL), dump context, and pick your target observability stack.</div>
        </div>
        <button onclick={() => (showWizardModal = false)}>Close</button>
      </div>

      <div class="wizard-steps">
        <button class={wizardStep === 1 ? 'wizard-step active' : wizardStep > 1 ? 'wizard-step done' : 'wizard-step'} onclick={() => (wizardStep = 1)}>
          1. Project &amp; Stack
        </button>
        <button class={wizardStep === 2 ? 'wizard-step active' : wizardStep > 2 ? 'wizard-step done' : 'wizard-step'} onclick={() => (wizardStep = 2)}>
          2. Repos &amp; Context
        </button>
        <button class={wizardStep === 3 ? 'wizard-step active' : 'wizard-step'} onclick={() => (wizardStep = 3)}>
          3. Runtime &amp; MCPs
        </button>
      </div>

      {#if wizardStep === 1}
        {#if integStatus && integStatus.active_agent !== 'none'}
          <div class="card" style="border-color:var(--brand-border);background:var(--brand-soft);">
            <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap;">
              <strong style="font-size:12.5px;color:var(--brand-text);">Autofill with AI Architect ({integStatus.active_agent} detected)</strong>
              <span class="pill ok">Fastest</span>
            </div>
            <div style="font-size:11.5px;color:var(--muted);margin-top:4px;">
              Skip the manual forms — paste repo paths/URLs, cluster notes, or your target stack in plain English and let the AI Architect attach sources, run discovery, and build the diagram for you.
            </div>
            <textarea
              rows="3"
              style="margin-top:8px;"
              placeholder="Optional: paste your repo URLs/paths, stack (e.g. VictoriaMetrics + Grafana or Datadog), and architecture notes..."
              bind:value={wizAIDump}
            ></textarea>
            <div style="display:flex;justify-content:flex-end;margin-top:8px;">
              <button class="active" disabled={busy === 'wizard' || !wizName.trim()} onclick={startProjectWithAI}>
                {busy === 'wizard' ? 'Starting AI Architect...' : wizAIDump.trim() ? 'Create & Autofill with AI →' : 'Create & Chat with AI Architect →'}
              </button>
            </div>
          </div>
        {/if}

        <div class="card">
          <strong style="font-size:12px;">Project Name</strong>
          <input style="width:100%;margin-top:6px;" placeholder="e.g. checkout-platform" bind:value={wizName} />
          <div style="margin-top:12px;">
            <strong style="font-size:12px;">Target Observability Stack (OpenTelemetry-first)</strong>
            <div class="stack-grid">
              {#each [
                { id: 'VictoriaMetrics + Grafana', desc: 'VictoriaMetrics, VictoriaLogs, VictoriaTraces + Grafana' },
                { id: 'Prometheus + Grafana', desc: 'Prometheus, Alertmanager, Loki, Tempo + Grafana' },
                { id: 'Datadog', desc: 'Datadog APM, Infrastructure, Logs & Monitors via OTel' },
                { id: 'OpenTelemetry Generic', desc: 'Vendor-agnostic OTLP collector + MELT signals' },
              ] as st (st.id)}
                <button class={wizStack === st.id ? 'stack-chip active' : 'stack-chip'} onclick={() => (wizStack = st.id)}>
                  <div style="font-weight:600;font-size:12px;">{st.id}</div>
                  <div style="font-size:11px;color:var(--muted);margin-top:2px;">{st.desc}</div>
                </button>
              {/each}
            </div>
          </div>
        </div>
      {:else if wizardStep === 2}
        <div class="card">
          <div style="display:flex;justify-content:space-between;align-items:center;">
            <strong style="font-size:12px;">Repositories &amp; IaC Sources (local folder or Git URL)</strong>
            <button style="padding:2px 8px;font-size:11px;" onclick={() => (wizSources = [...wizSources, { role: 'gitops', path: '' }])}>+ Add Source</button>
          </div>
          <div style="display:flex;flex-direction:column;gap:6px;margin-top:8px;">
            {#each wizSources as src, i (i)}
              <div style="display:flex;gap:6px;align-items:center;">
                <select bind:value={src.role} style="width:130px;">
                  <option value="app">app repo</option>
                  <option value="gitops">gitops repo</option>
                  <option value="infra">infra repo</option>
                  <option value="k8s_dump">k8s_dump JSON</option>
                  <option value="prom_targets">prom_targets JSON</option>
                </select>
                <input
                  style="flex:1;"
                  placeholder="https://github.com/org/repo  or  /path/to/local/repo"
                  bind:value={src.path}
                />
                {#if wizSources.length > 1}
                  <button onclick={() => (wizSources = wizSources.filter((_, idx) => idx !== i))}>&times;</button>
                {/if}
              </div>
            {/each}
          </div>
          <div style="margin-top:12px;">
            <strong style="font-size:12px;">Context Dump (architecture notes, journeys, team ownership)</strong>
            <textarea
              rows="5"
              style="margin-top:6px;"
              placeholder="Paste anything code alone won't show: prod namespace, ingress/DNS flow, team ownership, external SaaS APIs, or known blind spots..."
              bind:value={wizNotes}
            ></textarea>
          </div>
        </div>
      {:else}
        <div class="card">
          <strong style="font-size:12px;">Read-Only Runtime Endpoints (Optional — skip to start with static discovery)</strong>
          <div style="display:grid;grid-template-columns:1fr 1fr;gap:6px;margin-top:8px;">
            <input placeholder="K8s namespace (e.g. prod)" bind:value={wizK8sNs} />
            <input placeholder="Metrics URL (Prometheus / VictoriaMetrics)" bind:value={wizPromURL} />
            <input placeholder="Logs URL (VictoriaLogs / Loki)" bind:value={wizLogsURL} />
            <input placeholder="Traces URL (VictoriaTraces / Jaeger)" bind:value={wizTracesURL} />
            <input placeholder="Alerts URL (vmalert / Prom rules)" bind:value={wizAlertsURL} />
            <input placeholder="Grafana Browser URL (https://...)" bind:value={wizGrafanaURL} />
            <input placeholder="Datadog Site (e.g. datadoghq.com)" bind:value={wizDatadogSite} />
          </div>
        </div>

        <div class="card">
          <div style="display:flex;justify-content:space-between;align-items:center;">
            <strong style="font-size:12px;">Detected MCP Connectors (Datadog / Grafana / AWS / GCP)</strong>
            <button style="padding:2px 8px;font-size:11px;" onclick={() => { showWizardModal = false; openIntegrations(); }}>Configure MCPs</button>
          </div>
          {#if integStatus?.mcp_servers?.length}
            <div style="display:flex;gap:6px;flex-wrap:wrap;margin-top:8px;">
              {#each integStatus.mcp_servers as m (m.name)}
                <button
                  class={wizMCPs.includes(m.name) ? 'active' : ''}
                  onclick={() => toggleWizMCP(m.name)}
                >
                  {wizMCPs.includes(m.name) ? '✓ ' : ''}{m.name} ({m.category})
                </button>
              {/each}
            </div>
          {:else}
            <div style="font-size:11.5px;color:var(--muted);margin-top:6px;">
              No MCP servers detected yet. Open <strong>Integrations</strong> anytime for 1-click Datadog, Grafana, AWS, and GCP read-only MCP templates.
            </div>
          {/if}
        </div>
      {/if}

      <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;">
        <div>
          {#if wizardStep > 1}
            <button onclick={() => (wizardStep -= 1)}>&larr; Back</button>
          {/if}
        </div>
        <div style="display:flex;gap:6px;">
          {#if wizardStep < 3}
            <button class="active" disabled={wizardStep === 1 && !wizName.trim()} onclick={() => (wizardStep += 1)}>
              Next &rarr;
            </button>
          {:else}
            <button class="active" disabled={busy === 'wizard' || !wizName.trim()} onclick={submitWizard}>
              {busy === 'wizard' ? 'Cloning & Discovering...' : 'Discover & Map Project'}
            </button>
          {/if}
        </div>
      </div>
    </div>
  </div>
{/if}

{#if showIntegrationsModal}
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div class="modal-backdrop" onclick={() => (showIntegrationsModal = false)}>
    <div class="modal modal-wide" onclick={(e) => e.stopPropagation()}>
      <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;">
        <div>
          <strong style="font-size:15px;">Settings &amp; Integrations</strong>
          <div style="font-size:11px;color:var(--muted);">Auto-detected local agents, Git/PR auth, read-only runtime connections, and MCP connectors. Secrets are never stored in SQLite.</div>
        </div>
        <div style="display:flex;gap:6px;">
          <button onclick={loadIntegrations}>Refresh</button>
          <button onclick={() => (showIntegrationsModal = false)}>Close</button>
        </div>
      </div>

      {#if integStatus}
        <div class="card">
          <div style="display:flex;justify-content:space-between;align-items:center;">
            <strong style="font-size:12px;">AI Coding Agents (Auto-Detected BYOA)</strong>
            <span class="pill {integStatus.active_agent !== 'none' ? 'ok' : 'warn'}">
              {integStatus.active_agent !== 'none' ? `Active: ${integStatus.active_agent}` : 'Manual Prompt Mode'}
            </span>
          </div>
          <div class="integ-grid">
            {#each integStatus.agents as a (a.name)}
              <div class="integ-item">
                <div style="display:flex;justify-content:space-between;align-items:center;">
                  <strong style="font-size:12px;">{a.label}</strong>
                  <span class="pill {a.installed ? 'ok' : ''}">{a.installed ? 'Installed' : 'Not found'}</span>
                </div>
                {#if a.installed}
                  <div style="font-size:10.5px;color:var(--muted);font-family:var(--mono);word-break:break-all;">{a.path}</div>
                {:else}
                  <div style="display:flex;justify-content:space-between;align-items:center;gap:6px;margin-top:2px;">
                    <code style="font-size:10.5px;color:var(--muted);">{a.install}</code>
                    <button style="padding:2px 6px;font-size:10.5px;" onclick={() => copyText(a.install, 'Install command')}>Copy</button>
                  </div>
                {/if}
              </div>
            {/each}
          </div>
          <div style="font-size:11px;color:var(--muted);margin-top:8px;">
            Built-in OTel/sampling/PII fix prompts are embedded in the binary — works even without local <code>.agents/skills/</code>, or use <strong>Copy Prompt</strong> on any gap if no agent CLI is installed.
          </div>
        </div>

        <div class="card">
          <strong style="font-size:12px;">Git / PR Providers &amp; Kubernetes</strong>
          <div class="integ-grid">
            {#each integStatus.git_providers as gp (gp.name)}
              <div class="integ-item">
                <div style="display:flex;justify-content:space-between;align-items:center;">
                  <strong style="font-size:12px;">{gp.label}</strong>
                  <span class="pill {gp.configured ? 'ok' : 'warn'}">{gp.configured ? 'Ready' : 'Not set'}</span>
                </div>
                <div style="font-size:11px;color:var(--muted);">{gp.detail}</div>
              </div>
            {/each}
            <div class="integ-item">
              <div style="display:flex;justify-content:space-between;align-items:center;">
                <strong style="font-size:12px;">Kubernetes (kubectl)</strong>
                <span class="pill {integStatus.kubernetes?.installed ? 'ok' : ''}">{integStatus.kubernetes?.installed ? 'Installed' : 'Not found'}</span>
              </div>
              <div style="font-size:11px;color:var(--muted);">
                {integStatus.kubernetes?.context ? `Context: ${integStatus.kubernetes.context}` : 'No active kube context'}
              </div>
              {#if integStatus.kubernetes?.installed}
                <div style="display:flex;align-items:center;gap:6px;margin-top:4px;">
                  <button style="padding:2px 7px;font-size:11px;" onclick={() => testRuntimeIntegration('k8s', '', runtimeNs)}>
                    {integTestResults.k8s?.loading ? 'Testing...' : 'Test Read-Only'}
                  </button>
                  {#if integTestResults.k8s && !integTestResults.k8s.loading}
                    <span style="font-size:11px;color:{integTestResults.k8s.ok ? 'var(--ok)' : 'var(--danger)'};">{integTestResults.k8s.detail}</span>
                  {/if}
                </div>
              {/if}
            </div>
            <div class="integ-item">
              <div style="display:flex;justify-content:space-between;align-items:center;">
                <strong style="font-size:12px;">Metrics Endpoint Test</strong>
                <button style="padding:2px 7px;font-size:11px;" disabled={!runtimePromURL} onclick={() => testRuntimeIntegration('prom', runtimePromURL)}>
                  {integTestResults.prom?.loading ? 'Testing...' : 'Test'}
                </button>
              </div>
              <div style="font-size:11px;color:var(--muted);font-family:var(--mono);word-break:break-all;">{runtimePromURL || 'Set in Project Setup → Live Runtime Sync'}</div>
              {#if integTestResults.prom && !integTestResults.prom.loading}
                <div style="font-size:11px;color:{integTestResults.prom.ok ? 'var(--ok)' : 'var(--danger)'};">{integTestResults.prom.detail}</div>
              {/if}
            </div>
          </div>
        </div>

        <div class="card">
          <div style="display:flex;justify-content:space-between;align-items:center;flex-wrap:wrap;gap:6px;">
            <strong style="font-size:12px;">MCP Discovery Connectors ({integStatus.mcp_servers?.length || 0} detected)</strong>
            <div style="display:flex;align-items:center;gap:6px;">
              {#if integStatus.mcp_servers?.length && integStatus.active_agent !== 'none' && !readOnly}
                <button class="active" style="padding:3px 9px;font-size:11px;" onclick={discoverViaMCP}>
                  Discover via MCP &rarr;
                </button>
              {/if}
              {#if integStatus.mcp_config_paths?.length}
                <span style="font-size:10.5px;color:var(--muted);font-family:var(--mono);">{integStatus.mcp_config_paths[0]}</span>
              {/if}
            </div>
          </div>
          {#if integStatus.mcp_servers?.length}
            <div style="display:flex;gap:6px;flex-wrap:wrap;margin-top:8px;">
              {#each integStatus.mcp_servers as m (m.name)}
                <span class="pill ok" title="{m.mode}: {m.target} ({m.source})">{m.name} · {m.category}</span>
              {/each}
            </div>
          {/if}
          <div style="font-size:11px;color:var(--muted);margin-top:8px;">
            Add read-only MCP servers to <code>~/.pi/agent/mcp.json</code> or <code>.o11y-blueprint/mcp.json</code> to discover cloud &amp; vendor resources (Datadog, Grafana, AWS, GCP):
          </div>
          <div class="integ-grid">
            {#each integStatus.mcp_templates || [] as tpl (tpl.id)}
              <div class="integ-item">
                <div style="display:flex;justify-content:space-between;align-items:center;gap:6px;">
                  <strong style="font-size:12px;">{tpl.name}</strong>
                  <button style="padding:2px 7px;font-size:11px;" onclick={() => copyText(tpl.snippet, tpl.name + ' config')}>Copy MCP JSON</button>
                </div>
                <div style="font-size:11px;color:var(--muted);">{tpl.description}</div>
                <div style="font-size:10.5px;color:var(--muted);font-family:var(--mono);">Env: {tpl.env_vars.join(', ')}</div>
              </div>
            {/each}
          </div>
        </div>
      {:else}
        <div class="card" style="color:var(--muted);font-size:12px;">Loading environment &amp; integration status...</div>
      {/if}
    </div>
  </div>
{/if}

{#if showGenerateModal}
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <div class="modal-backdrop" onclick={() => (showGenerateModal = false)}>
    <div class="modal modal-wide" onclick={(e) => e.stopPropagation()}>
      <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap;">
        <div>
          <strong style="font-size:15px;">Generate Alerts &amp; Dashboards (OTel-First)</strong>
          <div style="font-size:11px;color:var(--muted);">Derived directly from your discovered services, user journeys, workloads, and ingress endpoints.</div>
        </div>
        <button onclick={() => (showGenerateModal = false)}>Close</button>
      </div>

      <div class="wizard-steps">
        <button class={genTarget === 'prom' ? 'wizard-step active' : 'wizard-step'} onclick={() => loadGeneratedArtifact('prom')}>
          Prometheus / VictoriaMetrics Alerts
        </button>
        <button class={genTarget === 'grafana' ? 'wizard-step active' : 'wizard-step'} onclick={() => loadGeneratedArtifact('grafana')}>
          Grafana Dashboard JSON
        </button>
        <button class={genTarget === 'datadog' ? 'wizard-step active' : 'wizard-step'} onclick={() => loadGeneratedArtifact('datadog')}>
          Datadog Monitors &amp; Dashboard
        </button>
      </div>

      {#if genLoading}
        <div class="card" style="font-size:12px;color:var(--muted);">Generating {genTarget} bundle...</div>
      {:else if genArtifact}
        <div class="card">
          <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;flex-wrap:wrap;">
            <div>
              <strong style="font-size:12px;font-family:var(--mono);">{genArtifact.filename}</strong>
              <div style="font-size:11px;color:var(--muted);margin-top:2px;">{genArtifact.summary}</div>
            </div>
            <div style="display:flex;gap:6px;">
              <button onclick={() => copyText(genArtifact.content, genArtifact.filename)}>Copy</button>
              <button class="active" onclick={downloadGeneratedArtifact}>Download {genArtifact.format.toUpperCase()}</button>
            </div>
          </div>
          <pre class="code" style="margin-top:10px;max-height:420px;overflow:auto;">{genArtifact.content}</pre>
        </div>
      {/if}
    </div>
  </div>
{/if}

{#if showProjectModal}
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div class="modal-backdrop" onclick={() => (showProjectModal = false)}>
    <div class="modal" onclick={(e) => e.stopPropagation()}>
      <div style="display:flex;justify-content:space-between;align-items:center;">
        <strong>Project Context &amp; Multi-Repo Setup</strong>
        <button onclick={() => (showProjectModal = false)}>Close</button>
      </div>

      <div style="display:flex;gap:6px;">
        <input style="flex:1;" placeholder="New project name (e.g. checkout-platform)" bind:value={newProjName} />
        <button disabled={busy === 'proj' || !newProjName.trim()} onclick={createProject}>Create / Switch</button>
      </div>

      <div class="card">
        <strong>Attached Sources ({project?.sources?.length || 0})</strong>
        <div style="display:flex;flex-direction:column;gap:6px;margin-top:8px;">
          {#each project?.sources || [] as s (s.id)}
            <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;">
              <div><span class="pill {s.role === 'app' ? 'app' : s.role === 'gitops' ? 'network' : 'infra'}">{s.role}</span> <span style="font-family:var(--mono);font-size:11px;">{s.path}</span></div>
              <button onclick={() => removeSource(s.id)}>Remove</button>
            </div>
          {/each}
        </div>
        <div style="display:flex;gap:6px;margin-top:10px;">
          <select bind:value={newSourceRole}>
            <option value="app">app repo</option>
            <option value="gitops">gitops repo</option>
            <option value="infra">infra repo</option>
            <option value="k8s_dump">k8s_dump JSON</option>
            <option value="prom_targets">prom_targets JSON</option>
          </select>
          <input style="flex:1;" placeholder="/path/to/infra-repo/hosts" bind:value={newSourcePath} />
          <button disabled={busy === 'src' || !newSourcePath.trim()} onclick={addSource}>Add</button>
        </div>
      </div>

      <div class="card">
        <strong>Live Runtime Sync (Strictly Read-Only)</strong>
        <div style="font-size:11px;color:var(--muted);margin-top:4px;">
          Captures live Pod→Server placement via local <code>kubectl get</code> and scrape targets from Prometheus/VictoriaMetrics (supports <code>http://...</code> or <code>k8s://namespace/service:port</code>).
        </div>
        <div style="display:flex;flex-direction:column;gap:6px;margin-top:8px;">
          <div style="display:flex;gap:6px;">
            <input style="width:150px;" placeholder="K8s namespace" bind:value={runtimeNs} />
            <input style="flex:1;" placeholder="Metrics: k8s://monitoring/victoriametrics:8428" bind:value={runtimePromURL} />
          </div>
          <div style="display:flex;gap:6px;">
            <input style="flex:1;" placeholder="Logs: k8s://observability/victorialogs:9428" bind:value={runtimeLogsURL} />
            <input style="flex:1;" placeholder="Traces: k8s://observability/victoria-traces:10428" bind:value={runtimeTracesURL} />
            <button disabled={busy === 'sync' || (!runtimeNs.trim() && !runtimePromURL.trim() && !runtimeLogsURL.trim() && !runtimeTracesURL.trim())} onclick={syncRuntime}>
              {busy === 'sync' ? 'Syncing...' : 'Sync & Verify'}
            </button>
          </div>
          <div style="display:flex;gap:6px;margin-top:4px;">
            <input style="flex:1;" placeholder="Alerts/vmalert: k8s://monitoring/vmalert:8880" bind:value={runtimeAlertsURL} />
            <input style="flex:1;" placeholder="Grafana URL: https://grafana.example.com" bind:value={runtimeGrafanaURL} />
            <input style="width:130px;" placeholder="Datadog site" bind:value={runtimeDatadogSite} />
            <button disabled={busy === 'links'} onclick={saveMonitoringLinks}>
              {busy === 'links' ? 'Saving...' : 'Save Links'}
            </button>
          </div>
        </div>
        {#if runtimeSyncMsg}
          <div style="font-size:11px;color:var(--muted);margin-top:6px;">{runtimeSyncMsg}</div>
        {/if}
      </div>

      <div class="card">
        <strong>Project Context Notes (fed to discovery &amp; chat)</strong>
        <textarea rows="4" style="margin-top:6px;" placeholder="Describe user journeys, where K8s/GitOps manifests live, which team owns what..." bind:value={notesDraft}></textarea>
        <div style="display:flex;justify-content:space-between;gap:8px;margin-top:8px;">
          <button disabled={busy === 'notes'} onclick={saveNotes}>Save Notes</button>
          <div style="display:flex;gap:6px;">
            <button disabled={busy === 'probe'} onclick={() => runProjectDiscovery(false)}>
              {busy === 'probe' ? 'Discovering...' : 'Run Discovery'}
            </button>
            <button disabled={busy === 'probe'} onclick={() => runProjectDiscovery(true)}>
              Deep Discovery (pi)
            </button>
          </div>
        </div>
      </div>
    </div>
  </div>
{/if}

{#if showFixModal && fixTargetGap}
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div class="modal-backdrop" onclick={closeFixModal}>
    <div class="modal modal-wide" onclick={(e) => e.stopPropagation()}>
      <div style="display:flex;justify-content:space-between;align-items:flex-start;gap:10px;flex-wrap:wrap;">
        <div style="flex:1;min-width:240px;">
          <div style="display:flex;gap:5px;align-items:center;flex-wrap:wrap;">
            <span class="pill {fixTargetGap.priority === 'P0' ? 'danger' : fixTargetGap.priority === 'P1' ? 'warn' : ''}">{fixTargetGap.priority || 'P2'}</span>
            <span class="pill {fixTargetGap.layer}">{fixTargetGap.layer}</span>
            {#if fixTargetGap.quick_win}<span class="pill ok">Quick Win</span>{/if}
            <span class="pill {statusClass(fixTargetGap.status)}">{fixTargetGap.status}</span>
          </div>
          <strong style="font-size:15px;display:block;margin-top:6px;">{fixTargetGap.title}</strong>
          <div style="font-size:11px;color:var(--muted);margin-top:3px;">
            Target: <code>{fixTargetGap.target_id}</code>
            {#if fixTargetGap.evidence_file} · Evidence: <code>{fixTargetGap.evidence_file}</code>{/if}
          </div>
        </div>
        <button onclick={closeFixModal}>Close</button>
      </div>

      <div style="display:flex;gap:8px;align-items:flex-end;flex-wrap:wrap;">
        <label style="display:flex;flex-direction:column;gap:3px;font-size:11px;color:var(--muted);flex:1;min-width:180px;">
          Model
          <select bind:value={fixModelChoice} disabled={busy.startsWith('fix:')}>
            <option value="">pi default ({defaultModel || 'auto'})</option>
            {#each availableModels as m (m.id)}
              <option value={m.id}>{m.provider} / {m.model}{m.context ? ` (${m.context})` : ''}</option>
            {/each}
          </select>
        </label>
        <label style="display:flex;flex-direction:column;gap:3px;font-size:11px;color:var(--muted);flex:1;min-width:180px;">
          Target Repo
          <select bind:value={fixRepoChoice} disabled={busy.startsWith('fix:')}>
            <option value="">Auto (detect from gap)</option>
            {#each fixRepoOptions as p (p)}
              <option value={p}>{p}</option>
            {/each}
          </select>
        </label>
        <button
          class="active"
          disabled={busy.startsWith('fix:') || readOnly}
          onclick={() => runAgentFix(fixTargetGap.id, fixModelChoice, fixRepoChoice)}
          title="Run the agent fix in an isolated git worktree"
        >
          {busy.startsWith('fix:') ? `Running (${fixElapsed}s)` : 'Run Agent Fix'}
        </button>
      </div>

      <div class="fix-steps">
        {#each fixSteps as s, i (s)}
          <div class="fix-step {fixStepClass(i)}">
            <span class="fix-step-dot">{i + 1}</span>
            <span>{fixStepLabels[i]}</span>
          </div>
        {/each}
      </div>
      {#if fixStage === 'error'}
        <div class="fix-banner error">Fix failed — see the log below and the sidebar status banner.</div>
      {/if}

      {#if busy.startsWith('fix:') || fixLiveLines.length}
        <div style="display:flex;justify-content:space-between;align-items:center;gap:8px;">
          <strong style="font-size:12px;">Live Stream Log</strong>
          {#if !busy.startsWith('fix:')}
            <button onclick={() => (fixLogOpen = !fixLogOpen)}>{fixLogOpen ? 'Hide' : 'Show'} Log</button>
          {/if}
        </div>
        {#if busy.startsWith('fix:') || fixLogOpen}
          <div class="fix-log" bind:this={fixLogEl}>{fixLiveLines.join('\n')}</div>
        {/if}
      {/if}

      {#if fixResultForModal}
        <div class="fix-result {fixResultForModal.status === 'needs_human' ? 'warn' : 'ok'}">
          <div class="fix-banner {fixResultForModal.status === 'needs_human' ? 'warn' : 'ok'}">
            {fixResultForModal.status === 'needs_human' ? 'Human Handoff Needed' : 'Fix Verified & Committed'}
          </div>
          {#if fixResultForModal.summary}
            <div style="font-size:12px;">{fixResultForModal.summary}</div>
          {/if}
          {#if fixResultForModal.repo_path}
            <div style="font-size:11px;color:var(--muted);">Repo: <code>{fixResultForModal.repo_path}</code></div>
          {/if}

          {#if fixBranchName}
            <div style="font-size:12px;">
              Committed on branch <code>{fixBranchName}</code> (your current branch was not modified):
            </div>
            <pre class="code">{fixDiffCmd}
{fixMergeCmd}</pre>
            <div style="display:flex;gap:6px;flex-wrap:wrap;">
              <button
                class="btn-link compact ok"
                disabled={busy === 'pr:' + fixTargetGap.id || readOnly}
                onclick={() => openPRForGap(fixTargetGap)}
              >
                {busy === 'pr:' + fixTargetGap.id ? 'Pushing & Opening PR...' : 'Push & Open PR'}
              </button>
              <button onclick={() => copyText(fixDiffCmd, 'Diff command')}>Copy Diff Command</button>
              <button onclick={() => copyText(fixMergeCmd, 'Merge command')}>Copy Merge Command</button>
            </div>
          {:else if fixResultForModal.pr_url}
            <div style="font-size:12px;">
              <span class="pill warn">Draft PR:</span>
              <a href={fixResultForModal.pr_url} target="_blank" rel="noreferrer" style="color:var(--app);">{fixResultForModal.pr_url}</a>
            </div>
          {/if}

          {#if fixDiffFiles.length > 0}
            <div class="gh-diff-wrap">
              {#each fixDiffFiles as f (f.file)}
                <div class="gh-diff-file">
                  <div class="gh-diff-header">
                    <div style="display:flex;align-items:center;gap:8px;min-width:0;">
                      <span class="gh-diff-filename">{f.file}</span>
                      <span class="pill" style="font-size:10px;">{f.status}</span>
                    </div>
                    <div class="gh-diff-stats">
                      <span class="stat-add">+{f.additions}</span>
                      <span class="stat-del">-{f.deletions}</span>
                    </div>
                  </div>
                  <div class="gh-diff-scroll">
                    <table class="gh-diff-table">
                      <tbody>
                        {#each f.hunks as h, hi (hi)}
                          <tr class="row-hunk">
                            <td class="ln">…</td>
                            <td class="ln">…</td>
                            <td class="sign"></td>
                            <td class="code">{h.header}</td>
                          </tr>
                          {#each h.rows as r, ri (ri)}
                            <tr class={r.type === 'add' ? 'row-add' : r.type === 'del' ? 'row-del' : ''}>
                              <td class="ln">{r.oldNum}</td>
                              <td class="ln">{r.newNum}</td>
                              <td class="sign">{r.sign}</td>
                              <td class="code">{r.text}</td>
                            </tr>
                          {/each}
                        {/each}
                      </tbody>
                    </table>
                  </div>
                </div>
              {/each}
            </div>
          {:else if fixResultForModal.diff_stat}
            <pre class="code">{fixResultForModal.diff_stat}</pre>
          {/if}

          {#if fixResultForModal.status === 'needs_human' && fixResultForModal.recommendation}
            <div class="card" style="margin-top:8px;">
              <span class="pill warn">Human Handoff &rarr; {fixResultForModal.recommendation.target_team}</span>
              <p style="margin:6px 0 4px;font-size:12px;"><strong>Impact:</strong> {fixResultForModal.recommendation.impact}</p>
              <pre class="code">{fixResultForModal.recommendation.exact_action}</pre>
            </div>
          {/if}
        </div>
      {/if}
    </div>
  </div>
{/if}
