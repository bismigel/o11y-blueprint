import assert from 'node:assert/strict';
import { execFile, execFileSync, spawnSync } from 'node:child_process';
import { createServer } from 'node:http';
import { promisify } from 'node:util';
import { cp, mkdir, mkdtemp, readFile, rm, writeFile, readdir } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { Script } from 'node:vm';
import { test } from 'node:test';

const CLI = fileURLToPath(new URL('../skills/o11y-blueprint/scripts/cli.js',import.meta.url));
const FIXTURE = fileURLToPath(new URL('../examples/checkout-platform/',import.meta.url));
const LAYERS = ['app','infra','network'];
const json = async p => JSON.parse(await readFile(p,'utf8'));
const run = (...args) => execFileSync(process.execPath,[CLI,...args],{encoding:'utf8'});
const node = (b,l,id) => b.layers[l].nodes.find(n=>n.id===id);
const sample = join(FIXTURE,'.o11y-blueprint','blueprint.overrides.json');

async function setup(t) {
  const temp = await mkdtemp(join(tmpdir(),'o11y-blueprint-'));
  t.after(()=>rm(temp,{recursive:true,force:true}));
  const root=join(temp,'checkout-platform');
  await cp(FIXTURE,root,{recursive:true,filter:p=>p!==join(FIXTURE,'.o11y-blueprint')});
  const path=(p)=>join(root,'.o11y-blueprint',p);
  const generated=()=>json(path('blueprint.generated.json'));
  const merged=()=>json(path('blueprint.json'));
  return {temp,root,path,generated,merged};
}

test('scan has scoped file:line evidence and custom wrapper configuration', async t=>{
  const {root,generated}=await setup(t);
  run('scan',root);
  const b=await generated();
  const checkout=node(b,'app','checkout-api'), payments=node(b,'app','payments-api');
  const runtime=node(b,'infra','infra-deployment-checkout-api');
  const ingress=node(b,'network','net-ingress-checkout-gateway');
  assert.ok(node(b,'app','notification-worker'));
  assert.ok(checkout.runs_on.includes(runtime.id));
  assert.equal(checkout.obs.duration,true);
  assert.equal(checkout.obs.latency,true);
  assert.equal(checkout.obs.error_rate,true);
  assert.equal(payments.obs.latency,false);
  assert.equal(ingress.obs.access_logs,true);
  assert.equal(ingress.obs.tls_expiry_alert,false);
  assert.equal(node(b,'network','net-tf-aws-flow-log-checkout-vpc').obs.flow_logs,true);
  assert.equal(runtime.obs.readiness_probe,true);
  assert.equal(runtime.runtime.type,'workload');
  assert.equal(runtime.runtime.platform,'kubernetes');
  assert.equal(runtime.runtime.containers[0].name,'checkout-api');
  assert.equal(runtime.runtime.placement,undefined);
  assert.equal(runtime.obs.cpu_metrics,true);
  assert.equal(runtime.obs.memory_metrics,false);
  assert.equal(node(b,'infra','infra-deployment-payments-api').obs.cpu_metrics,false);
  assert.equal(b.layers.infra.edges.length,0);
  const edge=b.layers.app.edges.find(e=>e.from===checkout.id&&e.to===payments.id);
  assert.equal(edge.trace_propagated,true);
  assert.ok(edge.network_via.includes('net-service-payments-api'));
  assert.equal(b.layers.app.edges.find(e=>e.protocol==='postgres').trace_propagated,false);
  for(const l of LAYERS) for(const n of b.layers[l].nodes) for(const [key,v] of Object.entries(n.obs)) {
    if(v!==true)continue;
    const location=n.obs.evidence[key];
    assert.match(location,/^.+:[1-9]\d*$/);
    const [,path,line]=location.match(/^(.*):(\d+)$/);
    assert.ok((await readFile(join(root,path),'utf8')).split('\n')[Number(line)-1]?.trim(),location);
  }
  assert.match(payments.obs.evidence.logs,/^services\/payments-api\/index\.js:\d+$/);
  const c=join(root,'.o11y-blueprint.config.json'), options=await json(c);
  delete options.detectors.logs;
  await writeFile(c,JSON.stringify(options));
  run('scan',root);
  assert.equal(node(await generated(),'app','payments-api').obs.logs,false);
});

test('override persistence, stable unpinned layout, baseline diffs, and CI gate', async t=>{
  const {temp,root,path,generated,merged}=await setup(t);
  run('all',root);
  const before=await merged();
  const oldGeneration=await generated();
  const baseline=join(temp,'baseline.json');
  await cp(path('blueprint.json'),baseline);
  const overrides=await readFile(sample,'utf8');
  await writeFile(path('blueprint.overrides.json'),overrides);
  const route=join(root,'apps','catalog','index.mjs');
  await mkdir(join(root,'apps','catalog'),{recursive:true});
  await writeFile(route,`import express from 'express';\nconst app = express();\napp.get('/products', handler);\n`);
  run('scan',root);
  run('merge',root,'--baseline',baseline);
  run('score',root,'--write','--baseline',baseline);
  run('build',root);
  const after=await merged(), checkout=node(after,'app','checkout-api');
  const gap='network:edge-web-app-checkout-api-http:latency_metrics';
  assert.deepEqual(checkout.pos,{x:140,y:230,w:180,h:105});
  assert.equal(checkout.pinned,true);
  assert.equal(checkout.obs.slo_defined,true);
  assert.match(checkout.obs.reasons.slo_defined,/external/);
  assert.equal(node(await generated(),'app','checkout-api').obs.slo_defined,false);
  assert.deepEqual(node(before,'infra','infra-statefulset-pg-main').pos,node(after,'infra','infra-statefulset-pg-main').pos);
  assert.equal(node(after,'app','catalog').zone,'staging');
  assert.deepEqual((await generated()).layers.infra,oldGeneration.layers.infra);
  assert.equal(await readFile(path('blueprint.overrides.json'),'utf8'),overrides);
  assert.equal(after.gaps.find(g=>g.id===gap).dismissed,true);
  assert.ok(before.gaps.some(g=>g.id===gap&&!g.dismissed));
  assert.ok(after.scores.delta.resolved_gaps.includes(gap));
  assert.ok(after.scores.delta.resolved_gaps.includes('app:checkout-api:slo_defined'));
  assert.ok(after.scores.delta.changed_nodes.includes('checkout-api'));
  assert.ok(after.scores.delta.new_gaps.includes('app:catalog:logs'));
  assert.deepEqual(after.scores.delta.added_nodes,['catalog']);
  assert.equal(after.scores.delta.overall,after.scores.overall-before.scores.overall);
  assert.ok(after.scores.overall>before.scores.overall);
  const ci=spawnSync(process.execPath,[CLI,'score',root,'--min-score','100'],{encoding:'utf8'});
  assert.equal(ci.status,2);
  assert.match(ci.stderr,/below minimum/);
  assert.equal(spawnSync(process.execPath,[CLI,'score',root,'--min-score','0']).status,0);

  const unsafe=await json(path('blueprint.overrides.json'));
  unsafe.nodes['checkout-api'].reason='';
  await writeFile(path('blueprint.overrides.json'),JSON.stringify(unsafe));
  const rejected=spawnSync(process.execPath,[CLI,'merge',root],{encoding:'utf8'});
  assert.equal(rejected.status,1);
  assert.match(rejected.stderr,/reason/);
});

test('TLS alert scope follows a real HTTPS link, not unrelated Kubernetes resources', async t=>{
  const {temp,root,path,merged}=await setup(t);
  const web=join(root,'services','web-app','index.js');
  const code=await readFile(web,'utf8');
  assert.match(code,/http:\/\/checkout-api/);
  await writeFile(web,code.replace('http://checkout-api','https://checkout-api'));
  run('all',root);
  const before=await merged(), linkId='edge-web-app-checkout-api-http', tls='network:'+linkId+':tls_expiry_alert';
  const baseline=join(temp,'before.json');
  await cp(path('blueprint.json'),baseline);
  assert.equal(before.connectivity.links.find(l=>l.id===linkId).tls,'yes');
  assert.ok(before.gaps.some(g=>g.id===tls));
  assert.ok(!before.gaps.some(g=>g.id.startsWith('network:net-networkpolicy-')));
  assert.ok(!before.gaps.some(g=>g.id==='network:net-service-payments-api:tls_expiry_alert'));
  await writeFile(join(root,'prometheus','tls.yaml'),[
    'groups:',
    '- name: platform-probes',
    '  rules:',
    '  - alert: CheckoutCertificateExpiring',
    '    expr: probe_ssl_earliest_cert_expiry{o11y_link="edge-web-app-checkout-api-http"} - time() < 1209600',
  ].join('\n'));
  run('all',root,'--baseline',baseline);
  const after=await merged();
  assert.equal(after.connectivity.links.find(l=>l.id===linkId).obs.evidence.tls_expiry_alert,'prometheus/tls.yaml:5');
  assert.ok(after.scores.delta.resolved_gaps.includes(tls));
  assert.ok(after.scores.layers.network>before.scores.layers.network);
  assert.ok(after.scores.delta.changed_links.includes(linkId));
});

test('probe is opt-in, targeted, does not follow redirects, and never earns monitoring score', async t=>{
  const {root,path,merged}=await setup(t);
  const seen=[];
  const server=createServer((req,res)=>{
    seen.push([req.method,req.url]);
    res.writeHead(302,{Location:'/other'});
    res.end();
  });
  await new Promise((resolve,reject)=>{server.once('error',reject);server.listen(0,'127.0.0.1',resolve);});
  t.after(()=>new Promise(resolve=>server.close(resolve)));
  const url='http://127.0.0.1:'+server.address().port+'/operator-only';
  const id='edge-web-app-checkout-api-http';
  run('all',root);
  const before=await merged();
  assert.match(run('probe',root,'--list'),new RegExp(id));
  assert.deepEqual(seen,[]);
  assert.equal(before.connectivity.links.find(l=>l.id===id).live,undefined);
  const invalid=spawnSync(process.execPath,[CLI,'probe',root,'--link',id,'--target',url+'?token=no']);
  assert.equal(invalid.status,1);
  assert.deepEqual(seen,[]);
  const {stdout}=await promisify(execFile)(process.execPath,[CLI,'probe',root,'--link',id,'--target',url]);
  assert.match(stdout,/PASS HTTP reachability/);
  assert.deepEqual(seen,[['HEAD','/operator-only']]);
  const stored=await json(path('blueprint.probes.json'));
  assert.equal(stored.links[id].target,new URL(url).origin);
  assert.equal(stored.links[id].checks.find(c=>c.kind==='Endpoint health').status,'unknown');
  run('all',root);
  const after=await merged();
  assert.ok(after.connectivity.links.find(l=>l.id===id).live);
  assert.deepEqual(after.scores,before.scores);
  assert.deepEqual(after.gaps,before.gaps);

  // Missing kubectl must turn into unknown, not a synthetic pass or an external call.
  const kubernetes=await promisify(execFile)(process.execPath,[CLI,'probe',root,'--link',id,
    '--kube-context','approved-context','--namespace','checkout','--service','checkout-api'],{env:{...process.env,PATH:''}});
  assert.match(kubernetes.stdout,/UNKNOWN Service endpoints: kubectl is not installed/);
});

test('an app-only repo does not imply a running host, measured infrastructure, or tested paths', async t=>{
  const root=await mkdtemp(join(tmpdir(),'o11y-app-only-'));
  t.after(()=>rm(root,{recursive:true,force:true}));
  await writeFile(join(root,'index.js'),"const express = require('express');\nconst app = express();\napp.get('/health', handler);\n");
  await writeFile(join(root,'Dockerfile'),'FROM node:18-alpine AS builder\n');
  run('all',root);
  const model=await json(join(root,'.o11y-blueprint','blueprint.json'));
  const app=model.layers.app.nodes[0], template=model.layers.infra.nodes[0];
  assert.equal(template.runtime.type,'template');
  assert.deepEqual(app.built_from,[template.id]);
  assert.deepEqual(app.runs_on,[]);
  assert.equal(template.runtime.placement,undefined);
  assert.equal(model.scores.assessed.infra,0);
  assert.equal(model.scores.assessed.network,0);
  assert.equal(model.scores.overall,model.scores.layers.app);
  assert.deepEqual(model.connectivity.links,[]);
  assert.ok(model.gaps.every(g=>g.layer==='app'));
});


test('multi-source Quick Scan fuses real snapshots, weighs paths, and never opens SQLite', async t=>{
  const {root,path,merged}=await setup(t);
  await mkdir(path(''));
  await cp(sample,path('blueprint.overrides.json'));
  const args=['all',root,'--iac',join(root,'infra-repo'),'--k8s-dump',join(root,'k8s-dump.json'),'--prom-targets',join(root,'prom-targets.json')];
  const noSqlite=Number(process.versions.node.split('.')[0])>=22?['--no-experimental-sqlite']:[];
  const output=execFileSync(process.execPath,[...noSqlite,CLI,...args],{encoding:'utf8'});
  assert.match(output,/Overall/);
  const bp=await merged();
  assert.ok(bp.sources.iac_files>0);
  assert.ok(bp.layers.infra.nodes.some(n=>n.discovered_in_runtime));
  const states=new Set(bp.layers.infra.nodes.map(n=>n.scrape_status));
  assert.ok(states.has('up') && (states.has('down')||states.has('missing')));
  assert.ok(bp.gaps.some(g=>g.id.endsWith(':scrape_target')));
  const redis=bp.graph_metrics.nodes['infra-statefulset-redis-queue'];
  assert.deepEqual(redis.upstream_journeys,['checkout','send-receipt']);
  assert.equal(redis.spof,true);
  assert.ok(redis.blast_radius>1);
  assert.ok(bp.graph.arcs.some(a=>a.relation_type==='runs_on' && a.from==='checkout-api'));
  assert.ok(bp.graph.arcs.some(a=>a.relation_type==='exposed_by'));
  assert.ok(bp.graph.arcs.some(a=>a.relation_type==='routes_via'));
  assert.ok(bp.graph_metrics.blind_paths.some(p=>p.breaks.length>=2 && p.nodes.length>=2));
  assert.ok(bp.gaps.some(g=>g.id==='infra:infra-statefulset-redis-queue:shared_visibility_spof' && g.severity==='critical'));
  assert.ok(bp.gaps[0].impact>=bp.gaps[1].impact);
  assert.ok(!(await readdir(path(''))).includes('workspace.db'));
});

test('workspace reconciles, preserves other repos, and supports guarded HTTP persistence', async t=>{
  if (Number(process.versions.node.split('.')[0])<22){t.skip('Node.js 22 required for Workspace Mode');return;}
  const {root,temp}=await setup(t);
  const work=join(temp,'workspace'), second=join(temp,'other-repo');
  await mkdir(work);await mkdir(second);
  await writeFile(join(second,'index.js'),"const express=require('express');const app=express();app.get('/second',handler);");
  const local=(...args)=>execFileSync(process.execPath,['--disable-warning=ExperimentalWarning',CLI,...args],{cwd:work,encoding:'utf8'});
  const directDb=join(work,'.o11y-blueprint','workspace.db');
  local('workspace','init');
  local('workspace','ingest',root,'--iac',join(root,'infra-repo'),'--k8s-dump',join(root,'k8s-dump.json'),'--prom-targets',join(root,'prom-targets.json'));
  assert.equal((await readFile(directDb)).subarray(0,15).toString(),'SQLite format 3');
  const target='app:checkout-api:slo_defined';
  let tasks=JSON.parse(local('tasks','export','--format','json'));
  assert.ok(tasks.some(x=>x.gap_key===target));
  local('tasks','update',target,'--status','in_progress','--owner','Platform','--milestone','first pass');
  const ov=join(root,'.o11y-blueprint','blueprint.overrides.json');
  await mkdir(join(root,'.o11y-blueprint'),{recursive:true});
  await writeFile(ov,JSON.stringify({version:'1.0',nodes:{'checkout-api':{obs:{slo_defined:true},reason:'SLO verified by owner'}}}));
  const resolved=local('workspace','ingest',root);
  assert.match(resolved,/resolved: [1-9].*app:checkout-api:slo_defined/);
  assert.match(local('tasks','list','--status','resolved','--owner','Platform'),/app:checkout-api:slo_defined/);
  await writeFile(ov,JSON.stringify({version:'1.0'}));
  local('workspace','ingest',second);
  const reopened=local('workspace','ingest',root);
  assert.match(reopened,/regressions: [1-9].*app:checkout-api:slo_defined/);
  tasks=JSON.parse(local('tasks','export','--format','json'));
  const item=tasks.find(x=>x.gap_key===target);
  assert.equal(item.owner,'Platform');
  assert.equal(item.milestone,'first pass');
  assert.equal(item.regression,true);

  const {serveWorkspace}=await import('../skills/o11y-blueprint/scripts/server.js');
  const server=await serveWorkspace({port:0,dbPath:directDb});
  t.after(()=>new Promise(resolve=>server.close(resolve)));
  const base='http://127.0.0.1:'+server.address().port;
  const state=async()=>{const r=await fetch(base+'/api/blueprint');assert.equal(r.status,200);return r.json();};
  const bp=await state();
  assert.ok(bp.layers.app.nodes.some(n=>n.source_repo==='other-repo'));
  assert.ok(bp.layers.infra.nodes.some(n=>n.discovered_in_runtime)); // ingest reused the snapshot
  assert.doesNotMatch(JSON.stringify(bp),new RegExp(temp.replace(/[.*+?^$(){}|[\]\\]/g,'\\$&')));
  const endpoint='/api/work-items/'+encodeURIComponent(target);
  const mutate=(p,body,origin)=>fetch(base+p,{method:'PATCH',headers:{'Content-Type':'application/json',...(origin?{Origin:origin}:{})},body:JSON.stringify(body)});
  assert.equal((await mutate(endpoint,{owner:'unauthorized'},'https://example.invalid')).status,403);
  const patched=await mutate(endpoint,{status:'blocked',owner:'On-call'},base);
  assert.equal(patched.status,200);
  assert.equal((await patched.json()).owner,'On-call');
  assert.equal((await state()).work_items.find(x=>x.gap_key===target).status,'blocked');
  const pos={x:10,y:20,w:150,h:100};
  assert.equal((await mutate('/api/nodes/checkout-api/pin',{pos},base)).status,200);
  assert.deepEqual(node(await state(),'app','checkout-api').pos,pos);
  assert.equal((await mutate('/api/nodes/checkout-api/pin',{pos:{...pos,x:999}},base)).status,400);
  const history=await (await fetch(base+'/api/history')).json();
  assert.equal(history.length,4);
  const html=await (await fetch(base)).text();
  assert.match(html,/"server":true/);
  assert.match(html,/Save to workspace/);
  local('workspace','ingest',root);
  assert.deepEqual(node(await state(),'app','checkout-api').pos,pos);
});

test('report is offline and importable-shape Grafana dashboards preserve topology', async t=>{
  const {root,path,merged}=await setup(t);
  const overrides=await json(sample);
  const hostile='</script><img src=x onerror=alert(1)>';
  overrides.nodes['checkout-api'].description=hostile;
  await mkdir(path(''),{recursive:true});
  await writeFile(path('blueprint.overrides.json'),JSON.stringify(overrides));
  run('all',root);
  const b=await merged();
  const html=await readFile(path('report.html'),'utf8');
  const embedded=html.match(/<script id="viewer-data" type="application\/json">([\s\S]+?)<\/script>/)[1];
  assert.equal(JSON.parse(embedded).blueprint.project,b.project);
  assert.deepEqual(JSON.parse(embedded).overrides,{ edges:{}, ...overrides });
  assert.ok(!html.includes(hostile));
  assert.ok(html.includes('Export Overrides'));
  assert.doesNotMatch(html,/<(?:script|link|img)\b[^>]*(?:src|href)=/i);
  assert.doesNotMatch(html,/https?:\/\/(?:cdn\.|unpkg\.|fonts\.googleapis)/i);
  new Script(html.match(/<script>([\s\S]+)<\/script>/)[1]);
  assert.deepEqual((await readdir(path('grafana'))).sort(),['grafana-app.json','grafana-infra.json','grafana-network.json']);
  for(const layer of LAYERS){
    const d=await json(path(`grafana/grafana-${layer}.json`));
    const p=d.panels.find(p=>p.type==='canvas'), rootFrame=p.options.root;
    assert.equal(rootFrame.type,'frame');
    const names=new Set(rootFrame.elements.map(e=>e.name));
    const source=b.layers[layer];
    assert.equal(rootFrame.elements.filter(e=>e.type==='rectangle').length,source.nodes.length);
    assert.equal(rootFrame.elements.flatMap(e=>e.connections).length,source.edges.length);
    for(const e of rootFrame.elements.flatMap(e=>e.connections))assert.ok(names.has(e.targetName));
    for(const n of source.nodes){
      const e=rootFrame.elements.find(e=>e.name===n.id);
      assert.deepEqual(e.placement,{left:n.pos.x,top:n.pos.y,width:n.pos.w,height:n.pos.h});
      assert.equal(p.targets.some(t=>t.legendFormat===n.id),Object.hasOwn(b.scores.nodes,n.id));
      assert.equal(e.links.length,2);
    }
    assert.equal(p.datasource.uid,'${DS_PROMETHEUS}');
    assert.deepEqual(d.panels.filter(p=>p.type==='stat').map(p=>p.title),['Overall Score','Layer Score','Critical Gaps','Active Gaps']);
    assert.equal(d.templating.list[0].name,'DS_PROMETHEUS');
    const csv=d.panels.find(p=>p.type==='table').targets[0].csvContent;
    for(const g of b.gaps.filter(g=>g.layer===layer))assert.equal(csv.includes(g.id),!g.dismissed);
  }
  run('export','grafana',path('blueprint.json'),'-o',path('copy'));
  assert.deepEqual(await json(path('copy/grafana-app.json')),await json(path('grafana/grafana-app.json')));
});

test('host detection fuses NixOS, Ansible inventory, K8s Nodes, and Pod placement', async t => {
  const { root, path, merged } = await setup(t);
  const iacDir = join(root, '..', `iac-hosts-${Date.now()}`);
  await mkdir(join(iacDir, 'hosts', 'sitaw-amd'), { recursive: true });
  t.after(() => rm(iacDir, { recursive: true, force: true }));
  await writeFile(join(iacDir, 'hosts', 'sitaw-amd', 'default.nix'), '{\n  networking.hostName = "sitaw-amd";\n}\n');
  await writeFile(join(iacDir, 'inventory.yml'), 'all:\n  children:\n    edge:\n      hosts:\n        gw-opnsense:\n          ansible_host: 192.168.10.1\n');
  const dumpPath = join(iacDir, 'k8s-dump.json');
  await writeFile(dumpPath, JSON.stringify({
    apiVersion: 'v1', kind: 'List',
    items: [
      { apiVersion: 'v1', kind: 'Node', metadata: { name: 'sitaw-amd', labels: { 'node-role.kubernetes.io/worker': 'true' } } },
      { apiVersion: 'v1', kind: 'Node', metadata: { name: 'calamansi-intel', labels: { 'node-role.kubernetes.io/control-plane': 'true' } } },
      { apiVersion: 'apps/v1', kind: 'ReplicaSet', metadata: { name: 'checkout-api-6d9f8b', namespace: 'checkout', ownerReferences: [{ kind: 'Deployment', name: 'checkout-api' }] } },
      { apiVersion: 'v1', kind: 'Pod', metadata: { name: 'checkout-api-6d9f8b-xyz', namespace: 'checkout', ownerReferences: [{ kind: 'ReplicaSet', name: 'checkout-api-6d9f8b' }] }, spec: { nodeName: 'sitaw-amd' } },
      { apiVersion: 'v1', kind: 'Pod', metadata: { name: 'pg-main-0', namespace: 'checkout', ownerReferences: [{ kind: 'StatefulSet', name: 'pg-main' }] }, spec: { nodeName: 'calamansi-intel' } },
    ],
  }, null, 2));
  const promPath = join(iacDir, 'prom-targets.json');
  await writeFile(promPath, JSON.stringify([
    { labels: { job: 'node-exporter', node: 'sitaw-amd' }, health: 'up' },
  ]));
  run('all', root, '--iac', iacDir, '--k8s-dump', dumpPath, '--prom-targets', promPath);
  const bp = await merged();
  const infra = bp.layers.infra.nodes;
  const sitaw = infra.find(n => n.label === 'sitaw-amd');
  const calamansi = infra.find(n => n.label === 'calamansi-intel');
  const gw = infra.find(n => n.label === 'gw-opnsense');
  assert.ok(sitaw && sitaw.runtime?.type === 'host', 'NixOS + K8s Node should fuse into one host node');
  assert.equal(infra.filter(n => n.label === 'sitaw-amd').length, 1);
  assert.equal(sitaw.obs.scrape_target, true);
  assert.ok(calamansi && calamansi.runtime?.type === 'host');
  assert.ok(gw && gw.runtime?.type === 'host' && gw.runtime?.platform === 'ansible');
  const deploy = infra.find(n => n.id === 'infra-deployment-checkout-api');
  assert.equal(deploy.runtime?.placement?.label, 'sitaw-amd');
  assert.ok(deploy.runs_on.includes(sitaw.id));
  assert.ok(bp.layers.infra.edges.some(e => e.from === deploy.id && e.to === sitaw.id && e.relation === 'runs_on'));
  assert.ok(bp.graph.arcs.some(a => a.from === deploy.id && a.to === sitaw.id && a.relation_type === 'runs_on'));
});
