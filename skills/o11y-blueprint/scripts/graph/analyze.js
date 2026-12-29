import { LAYERS, owns } from '../schema.js';
const tierW=t=>[3,2,1][t]??1;
function arcsOf(bp){
  if(Array.isArray(bp.graph?.arcs)&&bp.graph.arcs.length) return bp.graph.arcs;
  const arcs=[];
  for(const l of LAYERS) for(const e of bp.layers?.[l]?.edges??[]){
    if(e.relation==='policy_support') continue;
    if(l==='app'&&e.relation==='routes_via'){ for(const v of e.network_via??[]) arcs.push({id:`arc:${e.from}:${v}:routes_via:${e.id}`,from:e.from,to:v,relation_type:'routes_via',layer:'app',edge_id:e.id}); continue; }
    arcs.push({id:`arc:${e.from}:${e.to}:${e.relation??'depends_on'}:${e.id}`,from:e.from,to:e.to,relation_type:e.relation??'depends_on',layer:l,edge_id:e.id});
    if(l==='app') for(const v of e.network_via??[]) arcs.push({id:`arc:${e.from}:${v}:network_via:${e.id}`,from:e.from,to:v,relation_type:'network_via',layer:'app',edge_id:e.id});
  }
  for(const n of bp.layers?.app?.nodes??[]) for(const t of n.runs_on??[]) arcs.push({id:`arc:${n.id}:${t}:runs_on:`,from:n.id,to:t,relation_type:'runs_on',layer:'app'});
  return arcs;
}
export function analyzeGraph(bp, gaps = bp?.gaps ?? []) {
  const arcs=arcsOf(bp??{});
  const nodeLayer=new Map(); const nodesById=new Map();
  for(const l of LAYERS) for(const n of bp?.layers?.[l]?.nodes??[]){ nodeLayer.set(n.id,l); nodesById.set(n.id,n); }
  const adj=new Map(), rev=new Map();
  for(const a of arcs){ (adj.get(a.from)??adj.set(a.from,[]).get(a.from)).push(a); (rev.get(a.to)??rev.set(a.to,[]).get(a.to)).push(a); }
  for(const m of [adj,rev]) for(const v of m.values()) v.sort((x,y)=>x.id.localeCompare(y.id));
  const journeys=Array.isArray(bp?.journeys)?bp.journeys:[];
  // reachable per journey (forward from entrypoint, cycle-safe)
  const journeyReachable=new Map(); // journeyId -> Set nodes
  for(const j of journeys){
    const entry=j.steps?.[0]; const seen=new Set(); if(!entry) {journeyReachable.set(j.id,seen); continue;}
    const stack=[entry]; while(stack.length){ const id=stack.pop(); if(seen.has(id)) continue; seen.add(id); for(const a of adj.get(id)??[]) stack.push(a.to); }
    journeyReachable.set(j.id,seen);
  }
  // ancestors (reverse traversal)
  function ancestors(id){ const seen=new Set(); const stack=(rev.get(id)??[]).map(a=>a.from); while(stack.length){ const x=stack.pop(); if(x===id||seen.has(x)) continue; seen.add(x); for(const a of rev.get(x)??[]) stack.push(a.from);} return seen; }
  const activeGaps=(gaps??[]).filter(g=>g&&!g.dismissed);
  const gapsByTarget=new Map(); for(const g of activeGaps){ (gapsByTarget.get(g.target_id)??gapsByTarget.set(g.target_id,[]).get(g.target_id)).push(g); }
  const sevRank={critical:3,high:2,medium:1,low:0};
  const pickGap=list=>[...(list??[])].sort((a,b)=>(sevRank[b.severity]??0)-(sevRank[a.severity]??0)||String(a.id).localeCompare(String(b.id)))[0];
  const linksById=new Map((bp?.connectivity?.links??[]).map(l=>[l.id,l]));
  const edgeById=new Map(); for(const l of LAYERS) for(const e of bp?.layers?.[l]?.edges??[]) edgeById.set(e.id,e);
  function nodeBreak(id){
    const g=pickGap(gapsByTarget.get(id));
    // Only count node gaps that are independently assessed: gaps carry severity; critical/high preferred but any active gap counts.
    if(!g) return null;
    return {target_id:id, rule_id: g.id, title: g.title ?? `Missing observability on ${id}`};
  }
  function edgeBreak(arc){
    // Prefer an active gap on the edge.
    if(arc.edge_id){ const g=pickGap(gapsByTarget.get(arc.edge_id)); if(g) return {target_id:arc.edge_id, rule_id:g.id, title:g.title??`Broken connectivity on ${arc.edge_id}`}; }
    const link=arc.edge_id?linksById.get(arc.edge_id):undefined;
    if(link && (link.obs?.reachability_metrics===false || link.obs?.latency_metrics===false)) {
      // No evidence / inapplicable: connectivity links are grounded; missing signal = break.
      return {target_id:arc.edge_id??arc.id, rule_id:'connectivity_missing', title:`Missing connectivity signal on ${arc.edge_id??arc.id}`};
    }
    const e=arc.edge_id?edgeById.get(arc.edge_id):undefined;
    if(e && e.relation!=='routes_via' && e.trace_propagated!==true && e.evidence?.link){
      // Require grounded link evidence; unbound connections don't fabricate.
      const ev=e.evidence.link; const located=Array.isArray(ev)?ev.length>0:typeof ev==='string'&&/:[1-9]\d*$/.test(ev);
      if(located) return {target_id:e.id, rule_id:'trace_propagated', title:`Trace not propagated on ${e.id}`};
    }
    return null;
  }
  const nodes={};
  for(const [id,layer] of nodeLayer){
    const upJourneys=journeys.filter(j=>journeyReachable.get(j.id)?.has(id)).map(j=>j.id).sort();
    const fanIn=new Set((rev.get(id)??[]).map(a=>a.from)).size;
    const weightSum=upJourneys.reduce((s,jid)=>s+tierW(journeys.find(j=>j.id===jid)?.tier),0);
    const blast=Math.max(1, weightSum+fanIn);
    const upstreamApp=[...ancestors(id)].filter(x=>nodeLayer.get(x)==='app').sort();
    // SPOF
    let spof=false;
    if((layer==='infra'||layer==='network') && upJourneys.length>=2){
      const critical=activeGaps.some(g=>g.target_id===id && g.severity==='critical');
      const attached=[...(bp?.connectivity?.links??[])].some(l=>l.from===id||l.to===id);
      // Unsupported: if scores present and node has no relevant score, exclude.
      let relevant=true;
      if(bp?.scores){
        if(bp.scores.nodes && owns(bp.scores.nodes,id)) relevant=true;
        else if(layer==='network' && attached) relevant=true;
        else if(bp.scores.details && owns(bp.scores.details,id)) relevant=true;
        else relevant=false;
      }
      spof=relevant && (critical||attached);
    }
    nodes[id]={blast_radius:blast, fan_in:fanIn, upstream_journeys:upJourneys, upstream_app_nodes:upstreamApp, spof};
  }
  // Blind paths: DFS from entrypoint only, bounded.
  const blind_paths=[];
  function isLeaf(id){
    if((adj.get(id)??[]).length===0) return true;
    const n=nodesById.get(id);
    if(n?.runtime?.type==='datastore'||n?.runtime?.type==='external') return true;
    if(['datastore','external','database','postgres','redis','mongo','mysql','kafka','sqs','queue'].includes(n?.kind)) return true;
    return false;
  }
  for(const j of journeys){
    const entry=j.steps?.[0]; if(!entry||!nodeLayer.has(entry)) continue;
    let pathBudget=20, visitBudget=100, found=null;
    // DFS iterative recursion with deterministic sorted adjacency
    const dfs=(id,pathNodes,pathArcs,visited,assessments)=>{
      if(found||pathBudget<=0||visitBudget<=0) return;
      visitBudget--;
      const nb=nodeBreak(id); assessments.push(nb?{kind:'node',break:nb}:null);
      // Check leaf: if leaf and assessments has run >=2 consecutive, emit.
      if(isLeaf(id)){
        let run=[]; const runs=[];
        for(const a of assessments){ if(a) run.push(a.break); else { if(run.length) runs.push(run); run=[]; } }
        if(run.length) runs.push(run);
        const qual=runs.find(r=>r.length>=2);
        if(qual) found={id:`blind-${j.id}-${pathNodes.join('-')}`, journey_id:j.id, nodes:[...pathNodes], edges:[...pathArcs], breaks:qual};
        assessments.pop(); return;
      }
      for(const arc of adj.get(id)??[]){
        if(pathNodes.length>=8) break; // depth budget
        if(visited.has(arc.to)) continue;
        if(pathBudget<=0) break;
        pathBudget--;
        const eb=edgeBreak(arc);
        assessments.push(eb?{kind:'edge',break:eb}:null);
        pathNodes.push(arc.to); pathArcs.push(arc.id); visited.add(arc.to);
        dfs(arc.to,pathNodes,pathArcs,visited,assessments);
        visited.delete(arc.to); pathNodes.pop(); pathArcs.pop(); assessments.pop();
        if(found) return;
      }
      assessments.pop();
    };
    dfs(entry,[entry],[],new Set([entry]),[]);
    if(found) blind_paths.push(found);
  }
  blind_paths.sort((a,b)=>a.id.localeCompare(b.id));
  return {nodes, blind_paths};
}
export default analyzeGraph;
