import { LAYERS, owns } from '../schema.js';
const norm = v => typeof v==='string' ? v.toLowerCase() : v;
const basename = v => String(v).split('/').pop().split(':')[0].toLowerCase();
const slugify = v => String(v).toLowerCase().replace(/[^a-z0-9]+/g,'-').replace(/^-+|-+$/g,'') || 'node';
export function identityOf(n={}){ const id=n.identity&&typeof n.identity==='object'&&!Array.isArray(n.identity)?n.identity:{}; return {
  name: id.name ?? n.service ?? slugify(n.label ?? n.id ?? ''),
  namespace: id.namespace ?? n.namespace,
  labels: {...(id.labels&&typeof id.labels==='object'?id.labels:{}), ...(n.labels&&typeof n.labels==='object'?n.labels:{})},
  images: Array.isArray(id.images)?id.images:(n.runtime?.containers??[]).map(c=>c?.image).filter(Boolean),
  hosts: Array.isArray(id.hosts)?id.hosts:(n._hosts??[]),
  selectors: id.selectors&&typeof id.selectors==='object'?id.selectors:{},
  backends: Array.isArray(id.backends)?id.backends:(n._backends??[]),
};}
const nsCompat=(a,b)=>!a||!b||a===b;
function unique(cands){ return cands.length===1?cands[0]:null; }
export function linkBlueprint(input, overrides={}) {
  if(!input||typeof input!=='object') throw new Error('linkBlueprint requires a blueprint');
  const bp=structuredClone(input);
  const ov=overrides&&typeof overrides==='object'?overrides:{};
  const nodeOv=id=>ov.nodes?.[id] ?? (ov.runs_on&&owns(ov.runs_on,id)?{runs_on:ov.runs_on[id]}:null);
  const edgeOv=id=>ov.edges?.[id] ?? (ov.network_via&&owns(ov.network_via,id)?{network_via:ov.network_via[id]}:null);
  // Collect nodes
  const byLayer={}, byId=new Map();
  for(const l of LAYERS){ byLayer[l]=bp.layers?.[l]?.nodes??[]; for(const n of byLayer[l]) byId.set(n.id,{node:n,layer:l,identity:identityOf(n)}); }
  const infra=byLayer.infra, net=byLayer.network, app=byLayer.app;
  // runs_on enrichment
  for(const a of app){
    const o=nodeOv(a.id);
    if(o && owns(o,'runs_on') && Array.isArray(o.runs_on)){ a.runs_on=[...new Set(o.runs_on.filter(id=>byId.get(id)?.layer==='infra'))]; a.runs_on_manual=true; continue; }
    if(a.runs_on_manual || a.runs_on?.length) continue; // preserve existing grounded runs_on
    const ai=identityOf(a); const appLabels=ai.labels;
    const appNames=new Set([ai.name, a.id, slugify(a.label??'')].filter(Boolean).map(norm));
    const scored=[];
    for(const c of infra){
      if(['template','external','host'].includes(c.runtime?.type)) continue;
      const ci=identityOf(c);
      if(!nsCompat(ai.namespace, ci.namespace)) continue;
      let score=0;
      const appVal=appLabels.app ?? appLabels['app.kubernetes.io/name'];
      if(appVal && (ci.labels.app===appVal || ci.labels['app.kubernetes.io/name']===appVal)) score+=3;
      else if(appVal && (ci.labels.app===ai.name || ci.labels['app.kubernetes.io/name']===ai.name)) score+=3;
      for(const img of ai.images) if(ci.images.some(i=>basename(i)===basename(img))) score+=3;
      if([ci.name,c.id,slugify(c.label??'')].some(v=>appNames.has(norm(v)))) score+=2;
      if(ci.labels.service===ai.name || ci.labels.name===ai.name) score+=2;
      if(score) scored.push({c,score});
    }
    if(!scored.length) continue;
    const max=Math.max(...scored.map(s=>s.score));
    const top=scored.filter(s=>s.score===max);
    if(top.length===1) a.runs_on=[top[0].c.id];
  }
  // network_via enrichment for app edges
  const inferVia=(edge, targetNode)=>{
    const out=[]; const ti=targetNode?identityOf(targetNode):null;
    const targetNames=new Set([ti?.name, targetNode?.id, targetNode?.service, slugify(targetNode?.label??'')].filter(Boolean).map(norm));
    const targetLabels=ti?.labels??{};
    const srcLabels=byId.get(edge.from)?identityOf(byId.get(edge.from).node).labels:{};
    const host=edge.endpoint?.host?.toLowerCase();
    for(const n of net){
      const ni=identityOf(n); if(ni.namespace && ti?.namespace && ni.namespace!==ti.namespace) continue;
      const sel=ni.selectors ?? n._selector ?? {};
      const selMatch=sel&&Object.keys(sel).length>0 && Object.entries(sel).every(([k,v])=>targetLabels[k]===v || (targetNode?._labels?.[k]===v));
      const nameMatch=(ni.name||n.service||'').toLowerCase() && [...targetNames].includes(norm(ni.name)) && (ni.namespace===ti?.namespace || !ni.namespace || !ti?.namespace);
      const hostMatch=host && (ni.hosts.map(h=>String(h).toLowerCase()).includes(host));
      const backendMatch=hostMatch && ni.backends.some(b=>targetNames.has(norm(b)));
      // Service: selector or name-in-namespace. Ingress/host: host+backend.
      if(n.kind==='service' && (selMatch || nameMatch)) out.push(n.id);
      else if(['ingress','gateway','httproute','proxy'].includes(n.kind) && (backendMatch || (hostMatch && selMatch) || (hostMatch && nameMatch))) out.push(n.id);
    }
    return [...new Set(out)];
  };
  for(const e of (bp.layers?.app?.edges??[])){
    const o=edgeOv(e.id);
    if(o && owns(o,'network_via') && Array.isArray(o.network_via)){ e.network_via=[...new Set(o.network_via.filter(id=>byId.get(id)?.layer==='network'))]; e.network_via_manual=true; continue; }
    if(e.network_via_manual || e.network_via?.length) continue;
    const via=inferVia(e, byId.get(e.to)?.node);
    if(via.length) e.network_via=via;
  }
  // Build arcs
  const arcs=[]; const seen=new Set();
  const addArc=(from,to,relation_type,layer,edge_id,evidence)=>{
    if(!byId.has(from)||!byId.has(to)||from===to) return;
    const id=`arc:${from}:${to}:${relation_type}:${edge_id??''}`;
    if(seen.has(id)) return; seen.add(id);
    arcs.push({id,from,to,relation_type,layer,...(edge_id?{edge_id}:{}),...(evidence?{evidence}:{})});
  };
  for(const l of LAYERS) for(const e of (bp.layers?.[l]?.edges??[])){
    if(e.relation==='policy_support') continue;
    if(l==='app' && e.relation==='routes_via'){
      for(const via of e.network_via??[]) addArc(e.from, via, 'routes_via','app',e.id, e.evidence);
      continue;
    }
    addArc(e.from,e.to, e.relation ?? (l==='app'?'calls':l==='network'?'routes_to':'depends_on'), l, e.id, e.evidence);
    // also via arcs for non-routes_via edges
    if(l==='app') for(const via of e.network_via??[]) addArc(e.from, via, 'routes_via','app',e.id, e.evidence);
  }
  for(const a of app) for(const t of a.runs_on??[]) addArc(a.id,t,'runs_on','app');
  for(const c of infra) for(const t of c.runs_on??[]) addArc(c.id,t,'runs_on','infra');
  // exposed_by: infra -> network
  for(const c of infra){
    const ci=identityOf(c);
    for(const n of net){
      const ni=identityOf(n); if(ni.namespace && ci.namespace && ni.namespace!==ci.namespace) continue;
      const sel=ni.selectors ?? n._selector ?? {};
      const selMatch=sel&&Object.keys(sel).length>0 && Object.entries(sel).every(([k,v])=>ci.labels[k]===v || c._labels?.[k]===v);
      const nameMatch=norm(ni.name||n.service||'') && [ci.name,c.id,c.service].some(v=>v&&norm(v)===norm(ni.name||n.service));
      if((n.kind==='service'&&(selMatch||nameMatch)) || (['ingress','gateway','httproute'].includes(n.kind)&&ni.backends.some(b=>norm(b)===norm(ci.name)||norm(b)===norm(c.service))))
        addArc(c.id,n.id,'exposed_by','infra');
    }
  }
  arcs.sort((a,b)=>a.id.localeCompare(b.id));
  bp.graph={arcs};
  return bp;
}
export default linkBlueprint;
