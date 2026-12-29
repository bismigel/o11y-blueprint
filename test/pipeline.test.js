import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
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
  const gap='network:net-ingress-checkout-gateway:tls_expiry_alert';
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

test('an actual scoped alert change resolves its gap without granting unrelated coverage', async t=>{
  const {temp,root,path,merged}=await setup(t);
  run('all',root);
  const before=await merged();
  const baseline=join(temp,'before.json');
  await cp(path('blueprint.json'),baseline);
  const tls='network:net-ingress-checkout-gateway:tls_expiry_alert';
  await writeFile(join(root,'prometheus','tls.yaml'),[
    'groups:',
    '- name: platform-probes',
    '  rules:',
    '  - alert: CheckoutCertificateExpiring',
    '    expr: probe_ssl_earliest_cert_expiry - time() < 1209600',
    '    labels: {service: checkout-gateway}',
  ].join('\n'));
  run('all',root,'--baseline',baseline);
  const after=await merged();
  assert.equal(node(after,'network','net-ingress-checkout-gateway').obs.evidence.tls_expiry_alert,'prometheus/tls.yaml:4');
  assert.equal(node(after,'network','net-service-payments-api').obs.tls_expiry_alert,false);
  assert.ok(after.scores.delta.resolved_gaps.includes(tls));
  assert.ok(after.scores.layers.network>before.scores.layers.network);
  assert.ok(after.scores.delta.improved_nodes.includes('net-ingress-checkout-gateway'));
  assert.ok(after.scores.overall>=before.scores.overall); // Overall is rounded to a whole point.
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
      assert.ok(p.targets.some(t=>t.legendFormat===n.id));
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
