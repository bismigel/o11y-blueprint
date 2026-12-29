#!/usr/bin/env node
import { join, resolve } from 'node:path';
import { lstat, stat, writeFile } from 'node:fs/promises';
import { scan } from './scanner/index.js';
import { merge } from './merge.js';
import { score } from './scorer/index.js';
import { buildViewer } from './viewer/build.js';
import { exportGrafana } from './exporters/grafana.js';
import { probeHttp, probeKubernetes, probeSummary } from './probe.js';
import { linkIdentity } from './connectivity.js';
import { emptyOverrides, readJSON, validateBlueprint, validateOverrides, validateProbeStore, writeJSON } from './schema.js';

const HELP = `Usage: node cli.js <command>
  scan [repo] [sources]             Refresh blueprint.generated.json only
  merge [repo] [--baseline FILE]    Apply overrides and preserve last layout
  score [repo] [--write] [--baseline FILE] [--min-score N]
  build [repo]                      Write the offline report.html
  export grafana BLUEPRINT [-o DIR] Write native Canvas dashboards
  all [repo] [sources] [--baseline FILE] [--min-score N]
  workspace init [blueprint.json]  Initialize a Node.js 22 SQLite workspace
  workspace ingest REPO [sources]  Ingest a repo into the current workspace
  tasks list|update|export [args]   Manage the self-verifying checklist
  serve [--port 4173] [--db FILE]    Serve the workspace on localhost
  sources: --iac PATH (repeatable), --k8s-dump FILE, --prom-targets FILE
  probe [repo] --list              List grounded connections; no live requests
  probe [repo] --link ID --target URL
  probe [repo] --link ID --kube-context CTX --namespace NS --service NAME
                                   Explicit read-only check from this machine
Defaults: repo = current directory; artifacts = .o11y-blueprint/.`;

function options(args, allowed) {
  const pos = [], opts = {};
  while (args.length) {
    const a = args.shift();
    if (!a.startsWith('-')) { pos.push(a); continue; }
    if (!allowed.includes(a) || (a!=='--iac' && Object.hasOwn(opts,a))) throw new Error(`unexpected or duplicate option: ${a}`);
    if (['--write','--list','--spof-only'].includes(a)) { opts[a] = true; continue; }
    const value = args.shift();
    if (!value || value.startsWith('-')) throw new Error(`missing value for ${a}`);
    if(a==='--iac')(opts[a] ??= []).push(value);
    else opts[a] = value;
  }
  return { pos, opts };
}

async function main([cmd, ...args]) {
  if (!cmd || ['-h','--help','help'].includes(cmd)) { console.log(HELP); return; }
  if (['workspace','tasks','serve'].includes(cmd)) {
    if (Number(process.versions.node.split('.')[0]) < 22) throw new Error('Workspace Mode requires Node.js 22+ with node:sqlite; Quick Scan still supports Node.js 18+.');
    await (await import('./workspace.js')).workspaceCommand([cmd,...args],options);
    return;
  }
  if (cmd === 'export') {
    const {pos,opts} = options(args,['-o']);
    if (pos.length !== 2 || pos[0] !== 'grafana') throw new Error('expected: export grafana BLUEPRINT [-o DIR]');
    const file = resolve(pos[1]);
    const bp = validateBlueprint(await readJSON(file));
    if (!bp.scores) throw new Error('run score --write before export');
    const output = resolve(opts['-o'] ?? join(file,'..','grafana'));
    for (const path of await exportGrafana(bp,output)) console.log(path);
    return;
  }
  const sources = ['--iac','--k8s-dump','--prom-targets'];
  const allowed = {
    scan:sources, merge:['--baseline'], score:['--write','--baseline','--min-score'], build:[],
    all:['--baseline','--min-score',...sources], probe:['--list','--link','--target','--kube-context','--namespace','--service'],
  };
  if (!Object.hasOwn(allowed,cmd)) throw new Error(`unknown command: ${cmd}`);
  const {pos,opts} = options(args,allowed[cmd]);
  if (pos.length > 1) throw new Error('expected at most one repository directory');
  const root = resolve(pos[0] ?? '.');
  if (!(await stat(root)).isDirectory()) throw new Error(`not a repository directory: ${root}`);
  const dir = join(root,'.o11y-blueprint');
  const art = await lstat(dir).catch(err => { if (err.code !== 'ENOENT') throw err; });
  if (art && !art.isDirectory()) throw new Error(`not a real directory: ${dir}`);
  const path = (name) => join(dir,name);
  const generated = path('blueprint.generated.json'), merged = path('blueprint.json');
  const overridePath = path('blueprint.overrides.json'), probePath = path('blueprint.probes.json');
  if (cmd === 'probe') {
    const bp = validateBlueprint(await readJSON(merged));
    if (!bp.connectivity) throw new Error('run all first to build connectivity links');
    const links = bp.connectivity.links;
    if (opts['--list']) {
      if (Object.keys(opts).length !== 1) throw new Error('--list cannot be combined with a live check');
      if (!links.length) console.log('No grounded connections available to probe.');
      for (const l of links) console.log(`${l.id} · ${l.from} → ${l.to}${l.endpoint ? ` · ${l.endpoint.host}` : ''}`);
      return;
    }
    const link = links.find(l => l.id === opts['--link']);
    if (!link) throw new Error('provide a known --link ID (see probe --list)');
    const target = opts['--target'], kube = [opts['--kube-context'],opts['--namespace'],opts['--service']];
    if ((target && kube.some(Boolean)) || (!target && !kube.every(Boolean))) {
      throw new Error('supply either an explicit --target URL, or --kube-context, --namespace and --service together');
    }
    const probes = validateProbeStore(await readJSON(probePath,{version:'1.0',links:{}}));
    const observation = target ? await probeHttp(target) : await probeKubernetes(...kube);
    probes.links[link.id] = { ...observation, link_identity:linkIdentity(link) };
    await writeJSON(probePath,probes);
    console.log(probeSummary(observation));
    console.log(`Saved ${probePath}; run all to attach this observation to the report. Monitoring readiness is unchanged.`);
    return;
  }
  const baseline = opts['--baseline'] ? validateBlueprint(await readJSON(resolve(opts['--baseline']))) : null;
  if (baseline && !baseline.scores) throw new Error('--baseline must refer to a scored blueprint');
  const minimum = opts['--min-score'] === undefined ? null : Number(opts['--min-score']);
  if (minimum !== null && (!Number.isFinite(minimum) || minimum < 0 || minimum > 100)) throw new Error('--min-score must be between 0 and 100');
  let bp;
  if (cmd === 'scan' || cmd === 'all') {
    const result = validateBlueprint(await scan(root,{iac:opts['--iac'],k8sDump:opts['--k8s-dump'],promTargets:opts['--prom-targets']}));
    await writeJSON(generated,result);
    await writeFile(path('.gitignore'), '*\n!.gitignore\n!blueprint.overrides.json\n', { flag: 'wx' })
      .catch(err => { if (err.code !== 'EEXIST') throw err; });
    console.log(generated);
  }
  if (['merge','score','build','all'].includes(cmd)) {
    const overrides = validateOverrides(await readJSON(overridePath,emptyOverrides()));
    if (cmd === 'merge' || cmd === 'all') {
      const previous = await readJSON(merged,null);
      const probes = validateProbeStore(await readJSON(probePath,{version:'1.0',links:{}}));
      bp = merge(await readJSON(generated),overrides,previous,baseline,probes.links);
      if (cmd === 'merge') {
        if (baseline) bp = score(bp,baseline);
        await writeJSON(merged,bp);
        console.log(merged);
      }
    }
    if (cmd === 'score' || cmd === 'all') {
      bp ??= await readJSON(merged);
      const previousDelta = bp.scores?.delta;
      bp = score(bp,baseline);
      if (!baseline && previousDelta) bp.scores.delta = previousDelta;
      if (cmd === 'all' || opts['--write']) await writeJSON(merged,bp);
      const layerScore = l => bp.scores.assessed[l] ? bp.scores.layers[l] : 'not assessed';
      console.log(`Overall ${Object.values(bp.scores.assessed).some(Boolean) ? bp.scores.overall : 'not assessed'} | App ${layerScore('app')} | Infra ${layerScore('infra')} | Connectivity ${layerScore('network')}`);
      if (bp.scores.delta) console.log(`Delta: ${JSON.stringify(bp.scores.delta)}`);
      for (const g of bp.gaps.filter(g => !g.dismissed).slice(0,3)) console.log(`${g.severity}: ${g.id} — ${g.title}`);
      if (minimum !== null && bp.scores.overall < minimum) {
        console.error(`Score ${bp.scores.overall} is below minimum ${minimum}`); process.exitCode = 2;
      }
    }
    if (cmd === 'build' || cmd === 'all') {
      bp = validateBlueprint(bp ?? await readJSON(merged));
      if (!bp.scores) throw new Error('run score --write before build');
      await buildViewer(bp,overrides,path('report.html'));
      console.log(path('report.html'));
    }
    if (cmd === 'all') for (const file of await exportGrafana(bp,path('grafana'))) console.log(file);
  }
}

main(process.argv.slice(2)).catch(err => {
  console.error(`o11y-blueprint: ${err.message}`);
  process.exitCode = 1;
});
