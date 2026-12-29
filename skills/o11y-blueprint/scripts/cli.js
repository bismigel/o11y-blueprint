#!/usr/bin/env node
import { join, resolve } from 'node:path';
import { lstat, stat, writeFile } from 'node:fs/promises';
import { scan } from './scanner/index.js';
import { merge } from './merge.js';
import { score } from './scorer/index.js';
import { buildViewer } from './viewer/build.js';
import { exportGrafana } from './exporters/grafana.js';
import { emptyOverrides, readJSON, validateBlueprint, validateOverrides, writeJSON } from './schema.js';

const HELP = `Usage: node cli.js <command>
  scan [repo]                       Refresh blueprint.generated.json only
  merge [repo] [--baseline FILE]    Apply overrides and preserve last layout
  score [repo] [--write] [--baseline FILE] [--min-score N]
  build [repo]                      Write the offline report.html
  export grafana BLUEPRINT [-o DIR] Write native Canvas dashboards
  all [repo] [--baseline FILE] [--min-score N]
Defaults: repo = current directory; artifacts = .o11y-blueprint/.`;

function options(args, allowed) {
  const pos = [], opts = {};
  while (args.length) {
    const a = args.shift();
    if (!a.startsWith('-')) { pos.push(a); continue; }
    if (!allowed.includes(a) || Object.hasOwn(opts,a)) throw new Error(`unexpected or duplicate option: ${a}`);
    if (a === '--write') { opts[a] = true; continue; }
    const value = args.shift();
    if (!value || value.startsWith('-')) throw new Error(`missing value for ${a}`);
    opts[a] = value;
  }
  return { pos, opts };
}

async function main([cmd, ...args]) {
  if (!cmd || ['-h','--help','help'].includes(cmd)) { console.log(HELP); return; }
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
  const allowed = {
    scan:[], merge:['--baseline'], score:['--write','--baseline','--min-score'], build:[],
    all:['--baseline','--min-score'],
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
  const overridePath = path('blueprint.overrides.json');
  const baseline = opts['--baseline'] ? validateBlueprint(await readJSON(resolve(opts['--baseline']))) : null;
  if (baseline && !baseline.scores) throw new Error('--baseline must refer to a scored blueprint');
  const minimum = opts['--min-score'] === undefined ? null : Number(opts['--min-score']);
  if (minimum !== null && (!Number.isFinite(minimum) || minimum < 0 || minimum > 100)) throw new Error('--min-score must be between 0 and 100');
  let bp;
  if (cmd === 'scan' || cmd === 'all') {
    const result = validateBlueprint(await scan(root));
    await writeJSON(generated,result);
    await writeFile(path('.gitignore'), '*\n!.gitignore\n!blueprint.overrides.json\n', { flag: 'wx' })
      .catch(err => { if (err.code !== 'EEXIST') throw err; });
    console.log(generated);
  }
  if (['merge','score','build','all'].includes(cmd)) {
    const overrides = validateOverrides(await readJSON(overridePath,emptyOverrides()));
    if (cmd === 'merge' || cmd === 'all') {
      const previous = await readJSON(merged,null);
      bp = merge(await readJSON(generated),overrides,previous,baseline);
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
      console.log(`Overall ${bp.scores.overall} | App ${bp.scores.layers.app} | Infra ${bp.scores.layers.infra} | Network ${bp.scores.layers.network}`);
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
