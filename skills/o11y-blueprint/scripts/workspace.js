import { createHash } from 'node:crypto';
import { execFileSync } from 'node:child_process';
import { mkdir, realpath, stat, writeFile } from 'node:fs/promises';
import { basename, join, resolve } from 'node:path';
import { scan } from './scanner/index.js';
import { layout } from './scanner/layout.js';
import { merge } from './merge.js';
import { score } from './scorer/index.js';
import { linkBlueprint } from './graph/linker.js';
import { deriveConnectivity, linkIdentity } from './connectivity.js';
import { emptyOverrides, LAYERS, owns, readJSON, validateBlueprint, validateProbeStore } from './schema.js';
import { openWorkspace } from './store/sqlite.js';

const digest = str => createHash('sha256').update(str).digest('hex');
const severity = { critical:4, high:3, medium:2, low:1 };
const sourceFlags = ['--iac','--k8s-dump','--prom-targets'];
const priority = (a,b) => (b.blast_radius ?? 1)*(severity[b.severity] ?? 1) - (a.blast_radius ?? 1)*(severity[a.severity] ?? 1) || a.gap_key.localeCompare(b.gap_key);
function cleanHead(root) {
  try {
    const run = (...args) => execFileSync('git',['-C',root,...args],{encoding:'utf8',stdio:['ignore','pipe','ignore'],timeout:4000}).trim();
    if (run('status','--porcelain')) return null;
    const hash = run('rev-parse','HEAD');
    return /^[a-f0-9]{40,64}$/.test(hash) ? hash : null;
  } catch { return null; }
}

// Only manifestations from the same collector source key and resource ID are
// coalesced. Identical names in two independent projects are not identity.
export function fuseDocuments(documents, previous, pins={}, workspaceName='Workspace') {
  const layers = Object.fromEntries(LAYERS.map(l=>[l,{nodes:[],edges:[]}]));
  const out = {version:'1.0',project:workspaceName,journeys:[],layers,dismissed_gaps:{}};
  if (documents[0]?.blueprint?.weights) out.weights=documents[0].blueprint.weights;
  const byIdentity=new Map(), reserved=new Set(), collected=new Map(), nodeEpoch=new Map();
  const appIdsByName=new Map(), edgeUsed=new Set(), journeyUsed=new Set(), refs=new Map(), links=new Map();
  const availableId=(seen,id,doc)=>{
    if(!seen.has(id)){seen.add(id);return id;}
    let i=0,candidate;
    do {candidate=`${id}--${doc.id.slice(0,10)}${i?`-${i}`:''}`;i++;} while(seen.has(candidate));
    seen.add(candidate);return candidate;
  };
  for (const doc of documents) {
    const map=new Map();refs.set(doc.id,map);
    for (const layer of LAYERS) for (const n of doc.blueprint.layers[layer].nodes) {
      const identity=layer!=='app' && n.source_key ? `${layer}:${n.source_key}:${n.id}` : null;
      const known=identity && byIdentity.get(identity);
      const id=known || availableId(reserved,n.id,doc);
      if (identity) byIdentity.set(identity,id);
      map.set(n.id,id);
      const observedAt=doc.inputs?.observedAt ?? '';
      if(!collected.has(id) || observedAt >= nodeEpoch.get(id)){
        nodeEpoch.set(id,observedAt);
        collected.set(id,{node:{...structuredClone(n),id,source_repo:n.source_repo ?? doc.blueprint.project},doc,layer});
      }
      if(layer==='app'){
        const nm=n.identity?.name || n.service;
        const names=appIdsByName.get(nm) ?? new Set();names.add(id);appIdsByName.set(nm,names);
      }
    }
  }
  for (const [id,{node,doc,layer}] of collected){
    const map=refs.get(doc.id), translate=(ids=[])=>ids.map(id=>map.get(id)).filter(Boolean);
    node.runs_on=translate(node.runs_on);
    if(node.built_from)node.built_from=translate(node.built_from);
    if(owns(pins,id)){node.pinned=true;node.pos=structuredClone(pins[id]);}
    layers[layer].nodes.push(node);
  }
  for (const doc of documents){
    const model=doc.blueprint,map=refs.get(doc.id),edgeMap=new Map();
    const sourceLinks=new Map((model.connectivity?.links ?? []).map(l=>[l.id,l]));
    for (const layer of LAYERS) for (const e of model.layers[layer].edges){
      const id=availableId(edgeUsed,e.id,doc);edgeMap.set(e.id,id);
      const edge={...structuredClone(e),id,from:map.get(e.from),to:map.get(e.to),network_via:e.network_via.map(id=>map.get(id)).filter(Boolean)};
      // A previously external HTTP destination can become an identified App in
      // another ingest. Resolve an exact name only if there is one candidate.
      if(layer==='app' && ['http','https','grpc'].includes(e.protocol) && collected.get(edge.to)?.node.runtime?.type==='external'){
        const exact=appIdsByName.get(e.endpoint?.host);
        if(exact?.size===1 && !exact.has(edge.from))edge.to=[...exact][0];
      }
      layers[layer].edges.push(edge);
      const link=sourceLinks.get(e.id);
      if(link)links.set(id,link);
    }
    for (const j of model.journeys) out.journeys.push({...structuredClone(j),id:availableId(journeyUsed,j.id,doc),steps:j.steps.map(id=>map.get(id)).filter(Boolean),
      ...(j.step_notes ? {step_notes:Object.fromEntries(Object.entries(j.step_notes).filter(([id])=>map.has(id)).map(([id,note])=>[map.get(id),note]))} : {})});
    for (const [key,decision] of Object.entries(model.dismissed_gaps ?? {})){
      const [layer,target,rule]=key.split(':');
      const id=edgeMap.get(target) ?? map.get(target);
      if (id)out.dismissed_gaps[`${layer}:${id}:${rule}`]=decision;
    }
  }
  layout(layers,previous?.layers);
  const linked = linkBlueprint(out);
  linked.connectivity = deriveConnectivity(linked.layers);
  for (const l of linked.connectivity.links){
    const earlier=links.get(l.id);
    if (earlier?.obs)l.obs=structuredClone(earlier.obs);
    if(earlier?.live && earlier.live.link_identity===linkIdentity(l))l.live=structuredClone(earlier.live);
  }
  return validateBlueprint(linked);
}

function taskCsv(rows){
  const fields=['gap_key','title','layer','severity','blast_radius','status','owner','milestone','external_ref','plain_english_why','fix_snippet'];
  const cell=(raw)=>{
    const s=String(raw??'');
    const safe=/^[\x00-\x20]*[=+@-]|^[\t\r\n]/.test(s) ? "'"+s : s;
    return '"'+safe.replace(/"/g,'""')+'"';
  };
  return [fields.join(','),...rows.map(row=>fields.map(f=>cell(row[f])).join(','))].join('\n');
}

export async function workspaceCommand([cmd,sub,...args],parse) {
  const root=process.cwd(), art=join(root,'.o11y-blueprint');
  const dbPath=join(art,'workspace.db');
  if(cmd==='serve'){
    const {pos,opts}=parse(sub===undefined ? [] : [sub,...args],['--port','--db']);
    if(pos.length || (opts['--port']!==undefined && !/^\d+$/.test(opts['--port']))) throw new Error('expected: serve [--port 4173] [--db FILE]');
    const {serveWorkspace}=await import('./server.js');
    return await serveWorkspace({port:Number(opts['--port'] ?? 4173),dbPath:resolve(opts['--db'] ?? dbPath)});
  }
  if(!['init','ingest'].includes(sub) && cmd==='workspace')throw new Error('expected: workspace init [blueprint.json] | workspace ingest REPO [sources]');
  if(!['list','update','export'].includes(sub) && cmd==='tasks')throw new Error('expected: tasks list | update | export');
  if (cmd==='workspace') {
    await mkdir(art,{recursive:true,mode:0o700});
    await writeFile(join(art,'.gitignore'), '*\n!.gitignore\n!blueprint.overrides.json\n',{flag:'wx'})
      .catch(e=>{if(e.code!=='EEXIST')throw e;});
  }
  const store=openWorkspace(dbPath);
  try {
    if(cmd==='workspace' && sub==='init'){
      const {pos}=parse(args,[]);
      if(pos.length>1)throw new Error('expected: workspace init [blueprint.json]');
      if(pos[0]){
        const file=resolve(pos[0]), blueprint=validateBlueprint(await readJSON(file));
        const dirs=file.split(/[\\/]/), parent=dirs.at(-2)==='.o11y-blueprint' ? resolve(file,'../..') : null;
        const id=digest(parent ? await realpath(parent) : `seed:${file}`);
        const previous=store.getBlueprint()?.blueprint, documents=store.getDocuments();
        if(previous)throw new Error('seed an empty workspace only; use workspace ingest to add repos');
        documents.push({id,blueprint,inputs:{observedAt:new Date().toISOString()}});
        const fused=score(fuseDocuments(documents,null,store.getPins(),basename(root)));
        store.ingest({alldata:fused,sourceId:id,sourceBlueprint:blueprint,expectedSnapshot:null});
      }
      console.log(dbPath);return;
    }
    if(cmd==='workspace' && sub==='ingest'){
      const {pos,opts}=parse(args,sourceFlags);
      if(pos.length!==1)throw new Error('expected: workspace ingest REPO [sources]');
      const app=await realpath(resolve(pos[0]));
      if(!(await stat(app)).isDirectory())throw new Error('ingest requires a repository directory');
      const id=digest(app), docs=store.getDocuments(), index=docs.findIndex(d=>d.id===id), saved=docs[index]?.inputs ?? {};
      const history=store.getHistory(), previous=store.getBlueprint()?.blueprint ?? null;
      const inputs={observedAt:new Date().toISOString(),iac:opts['--iac']?.map(p=>resolve(p)) ?? saved.iac,
        k8sDump:opts['--k8s-dump'] ? resolve(opts['--k8s-dump']) : saved.k8sDump,
        promTargets:opts['--prom-targets'] ? resolve(opts['--prom-targets']) : saved.promTargets};
      const overrides=await readJSON(join(app,'.o11y-blueprint','blueprint.overrides.json'),emptyOverrides());
      const probes=validateProbeStore(await readJSON(join(app,'.o11y-blueprint','blueprint.probes.json'),{version:'1.0',links:{}}));
      const model=merge(await scan(app,inputs),overrides,docs[index]?.blueprint,null,probes.links);
      const current={id,blueprint:model,inputs};
      if(index<0)docs.push(current);else docs[index]=current;
      const bp=score(fuseDocuments(docs,previous,store.getPins(),basename(root)),previous?.scores?previous:null);
      const changes=store.ingest({alldata:bp,sourceId:id,sourceBlueprint:model,inputs,commit:cleanHead(app),expectedSnapshot:history.at(-1)?.id ?? null});
      console.log(`Readiness ${bp.scores.overall}${bp.scores.delta?.overall===undefined?'':` (${bp.scores.delta.overall>=0?'+':''}${bp.scores.delta.overall})`}`);
      console.log('SPOFs: '+(Object.entries(bp.graph_metrics.nodes).filter(([,m])=>m.spof).map(([id])=>id).join(', ')||'none detected'));
      const key=x=>typeof x==='string'?x:x.gap_key;
      for(const name of ['opened','resolved','regressions'])console.log(`${name}: ${changes[name].length}${changes[name].length?` · ${changes[name].map(key).join(', ')}`:''}`);
      return;
    }
    if(sub==='list'){
      const {pos,opts}=parse(args,['--status','--layer','--spof-only','--owner','--milestone']);
      if(pos.length)throw new Error('tasks list accepts filters only');
      const rows=store.listTasks({status:opts['--status'],layer:opts['--layer'],spofOnly:opts['--spof-only'],owner:opts['--owner'],milestone:opts['--milestone']}).sort(priority);
      if(!rows.length)console.log('No matching work items.');
      for(const t of rows)console.log(`[${t.status}] ${t.blast_radius} × ${t.severity} ${t.gap_key} — ${t.title}${t.owner?` · ${t.owner}`:''}${t.regression?' · regression':''}`);
    }else if(sub==='update'){
      const keys={'--status':'status','--owner':'owner','--milestone':'milestone','--ref':'external_ref','--reason':'dismiss_reason'};
      const {pos,opts}=parse(args,Object.keys(keys));
      if(pos.length!==1)throw new Error('tasks update requires one gap key');
      console.log(JSON.stringify(store.updateTask(pos[0],Object.fromEntries(Object.entries(opts).map(([k,v])=>[keys[k],v])))));
    }else{
      const {pos,opts}=parse(args,['--format']);
      if(pos.length || !['json','csv'].includes(opts['--format'] ?? 'json'))throw new Error('expected: tasks export [--format csv|json]');
      const items=store.listTasks({status:'open'}).sort(priority);
      console.log(opts['--format']==='csv'?taskCsv(items):JSON.stringify(items,null,2));
    }
  } finally { store.close(); }
}
