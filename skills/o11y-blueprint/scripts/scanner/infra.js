// Infra: K8s YAML, Docker Compose, Terraform. Evidence lives inside
// obs.evidence and is scoped to the owning resource block. Explicitly
// disabled probes / scrape settings are not credited.
import { slug, lineOf } from './app.js';
const KINDS = new Set(['Deployment', 'StatefulSet', 'CronJob', 'DaemonSet', 'Job']);
export function yamlDocs(content) {
  const lines = content.split('\n'); const docs = []; let start = 0;
  lines.forEach((ln, i) => {
    if (!/^---[ \t]*(?:#.*)?$/.test(ln)) return;
    if (i > start) docs.push({ start:start+1, text:lines.slice(start,i).join('\n') });
    start = i+1;
  });
  docs.push({ start:start+1, text:lines.slice(start).join('\n') });
  return docs.filter(d => d.text.trim());
}
function field(text, key) {
  const m = text.match(new RegExp(`(?:^ *|[,{] *)${key}:[ \\t]*["']?([^\\s#}"',]+)`, 'm'));
  return m?.[1] ?? null;
}
export function mapping(text,key) {
  const inline = text.match(new RegExp(`(?:^ *|[,{] *)${key}:[ \\t]*\\{([^{}]+)\\}`,'m'));
  if (inline) return Object.fromEntries([...inline[1].matchAll(/([\w./-]+):[ \t]*["']?([^\s,"']+)/g)].map(m => [m[1],m[2]]));
  const lines = text.split('\n');
  const at = lines.findIndex(l => l.trim() === key+':');
  if (at < 0) return {};
  const depth = lines[at].search(/\S/);
  const pairs = [];
  for (const l of lines.slice(at+1)) {
    if (!l.trim() || l.trim().startsWith('#')) continue;
    if (l.search(/\S/) <= depth) break;
    const m = l.match(/^[ \t]*([\w./-]+):[ \t]*['"]?([^\s'"]+)/);
    if (m) pairs.push([m[1],m[2]]);
  }
  return Object.fromEntries(pairs);
}
function evLine(text, start, re) { const i = text.search(re); return i >= 0 ? `${start + lineOf(text, i) - 1}` : null; }
function disabledNear(text, keyRe) {
  // key followed within 6 lines by disabled:true / enabled:false.
  const m = keyRe.exec(text); if (!m) return false;
  const tail = text.slice(m.index, m.index + 300).split('\n').slice(0, 6).join('\n');
  return /disabled:\s*true|enabled:\s*false|disable:\s*true/i.test(tail);
}
function k8sObs(doc) {
  const obs = { readiness_probe: false, liveness_probe: false, resource_limits: false, use_metrics: false };
  const evidence = {};
  const set = (k, re) => {
    const line = evLine(doc.text,doc.start,re);
    if (line && !disabledNear(doc.text,re)) { obs[k] = true; evidence[k] = line; }
  };
  set('readiness_probe', /^[ \t]*readinessProbe:[ \t]*(?:\{.*(?:httpGet|exec|tcpSocket|grpc):|(?:\r?\n)[ \t]*(?:httpGet|exec|tcpSocket|grpc):)/m);
  set('liveness_probe', /^[ \t]*livenessProbe:[ \t]*(?:\{.*(?:httpGet|exec|tcpSocket|grpc):|(?:\r?\n)[ \t]*(?:httpGet|exec|tcpSocket|grpc):)/m);
  set('resource_limits', /^[ \t]*limits:[ \t]*(?:\{[^}\n]*(?:cpu|memory):|\r?\n[ \t]+(?:cpu|memory):)/m);
  set('use_metrics', /^[ \t]*prometheus\.io\/scrape:[ \t]*["']?true\b/m);
  obs.evidence = evidence; return obs;
}
export const INFRA_METRICS = ['cpu_metrics','memory_metrics','restart_metrics','replica_metrics','availability_metrics','filesystem_metrics'];
function infraObs(base = {}) { const obs = { readiness_probe:false, liveness_probe:false, resource_limits:false, use_metrics:false, ...Object.fromEntries(INFRA_METRICS.map(k=>[k,false])), ...base, evidence:{} }; return obs; }
function parseContainers(text) {
  const lines = text.split('\n'), out = [];
  for (const [start, line] of lines.entries()) {
    const block = line.match(/^([ \t]*)containers:[ \t]*(?:#.*)?$/);
    if (!block) continue;
    const parentDepth = block[1].length;
    let itemDepth, item;
    const commit = () => { if (item?.name) out.push(item); item = null; };
    for (const ln of lines.slice(start+1)) {
      if (!ln.trim() || ln.trim().startsWith('#')) continue;
      const depth = ln.search(/\S/), list = ln.match(/^[ \t]*-[ \t]+(.*)$/);
      if (depth < parentDepth || (depth === parentDepth && !list)) break;
      if (list && (itemDepth === undefined || depth === itemDepth)) { commit();itemDepth=depth;item={}; }
      else if (depth <= (itemDepth ?? parentDepth)) break;
      if (!item || (!list && depth !== itemDepth+2)) continue;
      const part = (list?.[1] ?? ln.trim()).match(/^(name|image):[ \t]*["']?([^ \t#"']+)/);
      if (part && /^[\w./:@-]+$/.test(part[2])) item[part[1]]=part[2];
    }
    commit();
  }
  return out;
}
function makeNode({ id, label, description, service, kind, zone = 'default', path, obs, names = [], labels = {}, runtime }) {
  return { id, label, description, service, kind, zone, pos: { x: 0, y: 0, w: 180, h: 120 }, pinned: false, source_files: [path], runs_on: [], obs, _names: names, _labels: labels, ...(runtime ? { runtime } : {}) };
}
function k8sRuntime(doc, f, kind, name) {
  const src = `${f.path}:${doc.start + lineOf(doc.text, doc.text.search(/kind:/)) - 1}`;
  const containers = parseContainers(doc.text);
  const replicas = field(doc.text, 'replicas');
  const nodeName = doc.text.match(/^\s*nodeName:\s*['"]?([^\s'"]+)/m);
  const images = containers.map(c=>c.image||'').join(' ');
  const type = kind==='StatefulSet' && /(postgres|mysql|redis|mongo|mariadb)/i.test(images) ? 'datastore' : 'workload';
  return { type, platform:'kubernetes', containers, ...(replicas && /^\d+$/.test(replicas) ? {replicas:Number(replicas)} : {}), source: src, ...(nodeName && /^[a-zA-Z0-9][\w.-]*$/.test(nodeName[1]) ? {placement:{label:nodeName[1], source:`${f.path}:${doc.start+lineOf(doc.text, doc.text.search(/^\s*nodeName:/m))-1}`}} : {}) };
}
export function detectInfra(files, appServices = []) {
  const nodes = []; const seen = new Map();
  const add = (n) => {
    if (seen.has(n.id)) { const ex = seen.get(n.id); if (!ex.source_files.includes(n.source_files[0])) ex.source_files.push(n.source_files[0]); ex.source_files.sort(); for (const [k, v] of Object.entries(n.obs)) if (v === true && !ex.obs[k]) { ex.obs[k] = true; if (n.obs.evidence[k]) ex.obs.evidence[k] = n.obs.evidence[k]; } for (const [k, v] of Object.entries(n.obs.evidence)) if (!ex.obs.evidence[k]) ex.obs.evidence[k] = v; return; }
    seen.set(n.id, n); nodes.push(n);
  };
  for (const f of files) {
    if (/(?:^|\/)(?:Dockerfile|Containerfile)(?:\.[\w-]+)?$/i.test(f.path)) {
      const from = f.content.match(/^[ \t]*FROM[ \t]+(?:--platform=[^ \t]+[ \t]+)?([a-z0-9][\w./:@-]*)[ \t]*(?:\r?$|[ \t]+AS\b)/im);
      if (!from) continue;
      const [a,b] = f.path.split('/');
      const owner = ['services','apps'].includes(a) ? appServices.find(s=>s.id===slug(b)) : (appServices.length===1 && !f.path.includes('/') ? appServices[0] : undefined);
      const name = owner?.id ?? slug(f.path);
      add(makeNode({id:'infra-image-'+slug(f.path), label:'Container image · '+name, description:'Build definition, not evidence of a running container', service:name,
        kind:'image-build', zone:'Build definitions', path:f.path, obs:infraObs(), names:owner ? [owner.id] : [],
        runtime:{ type:'template', platform:'docker', containers:[], source:f.path+':'+lineOf(f.content,from.index), base_image:from[1] }}));
    }
    if (/\.(yaml|yml)$/i.test(f.path) && !/compose|docker-compose/i.test(f.path)) {
      for (const doc of yamlDocs(f.content)) {
        const kind = field(doc.text, 'kind'); if (!KINDS.has(kind)) continue;
        const name = field(doc.text, 'name'); if (!name) continue;
        const labels = {}; for (const m of doc.text.matchAll(/^\s{4}([A-Za-z0-9_.-]+):\s*['"]?([^\s'"]+)/gm)) labels[m[1]] = m[2];
        add(makeNode({ id: `infra-${kind.toLowerCase()}-${slug(name)}`, label: `${kind} ${name}`, description: `${kind} workload ${name}`, service: slug(name), kind: kind.toLowerCase(), zone: field(doc.text, 'topology\\.kubernetes\\.io/zone') || field(doc.text, 'zone') || 'default', path: f.path, obs: (() => { const o = k8sObs(doc); o.evidence = Object.fromEntries(Object.entries(o.evidence).map(([k, v]) => [k, `${f.path}:${v}`])); for (const k of INFRA_METRICS) if (!(k in o)) o[k]=false; return o; })(), names: [slug(name), name.toLowerCase()], labels, runtime: k8sRuntime(doc, f, kind, name) }));
      }
    }
    if (/compose|docker-compose/i.test(f.path) && /\.(ya?ml)$/i.test(f.path)) {
      const lines = f.content.split('\n');
      const svcStart = lines.findIndex(l => /^services:\s*$/.test(l));
      if (svcStart >= 0) {
        let end = lines.length;
        for (let i = svcStart + 1; i < lines.length; i++) if (/^\S/.test(lines[i]) && lines[i].trim()) { end = i; break; }
        const svcLines = lines.slice(svcStart + 1, end);
        svcLines.forEach((ln, j) => {
          const m = ln.match(/^ {2}([A-Za-z0-9_.-]+):\s*$/); if (!m) return;
          const next = svcLines.slice(j + 1); const be = next.findIndex(l => /^ {2}\S/.test(l));
          const block = (be >= 0 ? next.slice(0, be) : next).join('\n');
          const start = svcStart + 2 + j;
          const obs = infraObs();
          if (/healthcheck:[\s\S]{0,200}?test:\s*(?!\[\s*["']?NONE\b)\S/i.test(block) && !/healthcheck:[\s\S]{0,200}?(?:disable|disabled):\s*true/i.test(block)) { obs.readiness_probe = obs.liveness_probe = true; const l = evLine(block, start + 1, /healthcheck:/i); if (l) obs.evidence.readiness_probe = obs.evidence.liveness_probe = `${f.path}:${l}`; }
          if (/deploy:[\s\S]*?(resources:|limits:)|mem_limit:|cpus:/i.test(block)) { obs.resource_limits = true; const l = evLine(block, start + 1, /limits:|mem_limit:|cpus:/i); if (l) obs.evidence.resource_limits = `${f.path}:${l}`; }
          if (/prometheus\.io\/scrape\s*[:=]\s*['"]?true\b/i.test(block)) { obs.use_metrics = true; const l = evLine(block, start + 1, /prometheus\.io\/scrape/i); if (l) obs.evidence.use_metrics = `${f.path}:${l}`; }
          const img = block.match(/^\s+image:\s*['"]?([^\s'"]+)/m)?.[1]; const rep = block.match(/^\s+replicas:\s*(\d+)/m)?.[1];
          add(makeNode({ id: `infra-compose-${slug(m[1])}`, label: `compose ${m[1]}`, description: `Docker Compose service ${m[1]}`, service: slug(m[1]), kind: 'compose', path: f.path, obs, names: [slug(m[1]), m[1].toLowerCase()], runtime: { type:'workload', platform:'compose', containers: img ? [{name:m[1], image:img}] : [{name:m[1]}], ...(rep ? {replicas:Number(rep)} : {}), source: `${f.path}:${start}` } }));
        });
      }
    }
    if (/\.tf$/i.test(f.path)) {
      for (const m of f.content.matchAll(/resource\s+"(kubernetes_deployment|kubernetes_stateful_set|kubernetes_cron_job|kubernetes_daemon_set|aws_ecs_service|aws_eks_cluster|aws_instance|google_compute_instance|azurerm_linux_virtual_machine)"\s+"([^"]+)"/g)) {
        const rest = f.content.slice(m.index); let d = 0, end = rest.length;
        for (let i = 0; i < rest.length; i++) { if (rest[i] === '{') d++; if (rest[i] === '}') { d--; if (d === 0) { end = i + 1; break; } } }
        const block = rest.slice(0, end);
        const obs = infraObs();
        for (const [k, re] of [['readiness_probe', /\breadiness_probe\s*\{/], ['liveness_probe', /\bliveness_probe\s*\{/], ['resource_limits', /\blimits\s*=\s*\{/], ['use_metrics', /"prometheus\.io\/scrape"\s*=\s*"?true\b/i]]) {
          const i = block.search(re); if (i >= 0) { obs[k] = true; obs.evidence[k] = `${f.path}:${lineOf(f.content, m.index + i)}`; }
        }
        const isHost = /^(aws_instance|google_compute_instance|azurerm_linux_virtual_machine)$/.test(m[1]);
        const tfContainers=[]; for (const cm of block.matchAll(/container\s*\{([^}]*(?:\{[^}]*\}[^}]*)*)\}/gs)) { const nm=cm[1].match(/\bname\s*=\s*"([^"]+)"/)?.[1]; if(nm) tfContainers.push({name:nm, ...(cm[1].match(/\bimage\s*=\s*"([^"]+)"/)?.[1] ? {image:cm[1].match(/\bimage\s*=\s*"([^"]+)"/)[1]} : {})}); }
        add(makeNode({ id: `infra-tf-${slug(m[1])}-${slug(m[2])}`, label: `${m[1]} ${m[2]}`, description: `Terraform ${m[1]} ${m[2]}`, service: slug(m[2]), kind: slug(m[1]), path: f.path, obs, names: [slug(m[2]), m[2].toLowerCase()], runtime: { type: isHost ? 'host' : 'workload', platform:'terraform', containers: tfContainers, source: `${f.path}:${lineOf(f.content, m.index)}` } }));
      }
    }
    if (/\.nix$/i.test(f.path)) {
      const lines = f.content.split('\n');
      for (let i = 0; i < lines.length; i++) {
        const ln = lines[i].replace(/#.*$/, '');
        const m = ln.match(/\bnetworking\.hostName\s*=\s*"([a-zA-Z0-9][\w.-]*)"\s*;/);
        if (!m) continue;
        const hostName = m[1];
        add(makeNode({ id: `infra-host-${slug(hostName)}`, label: hostName, description: `NixOS host ${hostName}`, service: slug(hostName), kind: 'host', path: f.path, obs: infraObs(), names: [slug(hostName), hostName.toLowerCase()], runtime: { type: 'host', platform: 'nixos', containers: [], source: `${f.path}:${i + 1}` } }));
      }
    }
    if (/\.(ya?ml)$/i.test(f.path) && (/(?:^|\/)(?:inventory|hosts)(?:[-_.][^/]*)?\.ya?ml$/i.test(f.path) || /^\s*ansible_(?:host|connection):/m.test(f.content))) {
      const lines = f.content.split('\n');
      for (let i = 0; i < lines.length; i++) {
        const hm = lines[i].match(/^([ \t]*)hosts:[ \t]*(?:#.*)?$/);
        if (!hm) continue;
        const baseDepth = hm[1].length;
        let hostDepth;
        for (let j = i + 1; j < lines.length; j++) {
          const ln = lines[j];
          if (!ln.trim() || ln.trim().startsWith('#')) continue;
          const depth = ln.search(/\S/);
          if (depth <= baseDepth) break;
          if (hostDepth === undefined) hostDepth = depth;
          if (depth !== hostDepth) continue;
          const em = ln.match(/^[ \t]*([a-zA-Z0-9][\w.-]*):[ \t]*(?:\{.*\}|#.*)?$/);
          if (!em) continue;
          const hostName = em[1];
          let ansibleHost = null;
          for (let k = j + 1; k < lines.length; k++) {
            const sub = lines[k];
            if (!sub.trim() || sub.trim().startsWith('#')) continue;
            if (sub.search(/\S/) <= hostDepth) break;
            const ah = sub.match(/^[ \t]*ansible_host:[ \t]*['"]?([^\s'"#]+)/);
            if (ah) { ansibleHost = ah[1]; break; }
          }
          add(makeNode({ id: `infra-host-${slug(hostName)}`, label: hostName, description: ansibleHost ? `Ansible host ${hostName} (${ansibleHost})` : `Ansible host ${hostName}`, service: slug(hostName), kind: 'host', path: f.path, obs: infraObs(), names: [slug(hostName), hostName.toLowerCase(), ...(ansibleHost ? [ansibleHost] : [])], runtime: { type: 'host', platform: 'ansible', containers: [], source: `${f.path}:${j + 1}` } }));
        }
      }
    }
  }
  // ServiceMonitor selectors match a Service's metadata labels, then the pod selector.
  const matches = (pattern, labels) => Object.keys(pattern).length > 0 &&
    Object.entries(pattern).every(([k,v]) => labels[k] === v);
  const docs = files.filter(f => /\.(ya?ml)$/i.test(f.path)).flatMap(f => yamlDocs(f.content).map(doc => ({...doc,path:f.path})));
  const services = docs.filter(d => field(d.text,'kind') === 'Service');
  for (const monitor of docs.filter(d => field(d.text,'kind') === 'ServiceMonitor' && /^\s*endpoints:\s*(?:\[\s*\{|\n\s*-)/m.test(d.text))) {
    const explicit = mapping(monitor.text,'matchLabels');
    for (const svc of services.filter(s => matches(explicit,mapping(s.text,'labels')))) {
      for (const n of nodes.filter(n => matches(mapping(svc.text,'selector'),n._labels))) {
        if (n.obs.use_metrics) continue;
        n.obs.use_metrics = true;
        n.obs.evidence.use_metrics = monitor.path + ':' + evLine(monitor.text,monitor.start,/kind:[ \t]*ServiceMonitor/);
      }
    }
  }
  // Scope known usage metrics to literal selectors on that metric, not to
  // another expression, a resource request/limit, or an unbound dashboard string.
  const signals = {
    cpu_metrics:/^(?:container_cpu_usage_seconds_total|container_cpu_user_seconds_total|container_cpu_system_seconds_total|node_cpu_seconds_total)$/,
    memory_metrics:/^(?:container_memory_usage_bytes|container_memory_working_set_bytes|node_memory_MemAvailable_bytes|node_memory_MemTotal_bytes)$/,
    restart_metrics:/^kube_pod_container_status_restarts_total$/,
    replica_metrics:/^(?:kube_deployment_status_replicas|kube_deployment_status_replicas_available|kube_statefulset_status_replicas|kube_daemonset_status_number_ready)$/,
    availability_metrics:/^(?:kube_pod_status_ready|kube_pod_status_phase|up)$/,
    filesystem_metrics:/^node_filesystem_(?:avail|free|size)_bytes$/,
  };
  function credit(expr,f,offset) {
    for (const match of expr.matchAll(/\b([A-Za-z_]\w*)\s*\{([^{}]+)\}/g)) {
      const [,metric,selector]=match;
      const scoped=[...selector.matchAll(/\b(service|deployment|instance|job|container|app|workload|node|statefulset)\s*=\s*"([\w.-]+)(?::\d+)?"/g)];
      if (!scoped.length) continue;
      const matches=nodes.filter(n=>scoped.some(([,label,value])=>
        [n.id,n.service,...n._names,...(label==='container'?(n.runtime?.containers ?? []).map(c=>c.name):[])].includes(value)));
      if (matches.length !== 1) continue;
      const n=matches[0];
      if (metric.startsWith('node_') && n.runtime?.type!=='host') continue;
      if (metric.startsWith('container_') && n.runtime?.type==='host') continue;
      for (const [key,re] of Object.entries(signals)) if (!n.obs[key] && re.test(metric)) {
        n.obs[key]=true;n.obs.evidence[key]=f.path+':'+lineOf(f.content,offset+match.index);
      }
    }
  }
  for (const f of files) {
    if (/\.ya?ml$/i.test(f.path)) {
      const exprs=[...f.content.matchAll(/^[ \t]*(?:-[ \t]+)?expr:[ \t]*(.*)$/gm)];
      for(const entry of exprs){
        const start=entry.index+entry[0].length-entry[1].length;
        if (/^[|>][-+]?[ \t]*$/.test(entry[1])) {
          const body=f.content.slice(start+entry[1].length+1).split(/^\s*(?:labels|annotations|for|record|alert):|^\s*-\s+\w+:/m)[0];
          credit(body,f,start+entry[1].length+1);
        }else credit(entry[1],f,start);
      }
    } else if (/\.json$/i.test(f.path)) {
      let data;try{data=JSON.parse(f.content);}catch{continue;}
      const stack=[data];
      while(stack.length){
        const value=stack.pop();
        if(!value || typeof value!=='object')continue;
        if(typeof value.expr==='string'){
          const at=f.content.indexOf(JSON.stringify(value.expr));
          if(at>=0)credit(value.expr,f,at+1);
        }
        stack.push(...Object.values(value).filter(x=>x && typeof x==='object'));
      }
    }
  }
  return nodes;
}
export { field };
