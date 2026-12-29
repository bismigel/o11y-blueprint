import { lookup } from 'node:dns/promises';
import { request as httpRequest } from 'node:http';
import { request as httpsRequest } from 'node:https';
import { isIP } from 'node:net';
import { execFile } from 'node:child_process';
import { promisify } from 'node:util';
import { literalHost } from './connectivity.js';

const exec = promisify(execFile);
const TIMEOUT = 5000;
const check = (kind,status,detail) => ({ kind,status,detail });
const result = (target,vantage,checks) => ({ checked_at:new Date().toISOString(),target,vantage,checks });
const errorCode = (err) => typeof err?.code === 'string' && /^[A-Z0-9_]+$/.test(err.code) ? err.code : null;

export function validateTarget(raw) {
  let url;
  try { url = new URL(raw); } catch { throw new Error('--target must be an absolute http:// or https:// URL'); }
  if (!['http:','https:'].includes(url.protocol) || !literalHost(url.hostname) || url.username || url.password || url.search || url.hash || /[?#]/.test(raw)) {
    throw new Error('--target must be an HTTP(S) URL without credentials, query or fragment');
  }
  const host = url.hostname.toLowerCase().replace(/\.$/,'');
  if (/^(?:.*\.)?(?:example\.(?:com|org|net)|invalid)$/.test(host)) throw new Error('Refusing a reserved example hostname; supply a confirmed live target');
  return url;
}

async function bounded(promise) {
  let timer;
  try {
    return await Promise.race([promise,new Promise((_,reject) => {
      timer=setTimeout(()=>reject(Object.assign(new Error('timeout'),{code:'ETIMEDOUT'})),TIMEOUT);
    })]);
  } finally { clearTimeout(timer); }
}

// One HEAD against the operator-supplied URL. No redirects, credentials, retries or sweep.
// Reuse the address returned by the explicit system-resolver check for this one request.
function head(url,address) {
  return new Promise((resolve,reject)=>{
    const send = url.protocol==='https:' ? httpsRequest : httpRequest;
    const req = send(url,{
      method:'HEAD',agent:false,autoSelectFamily:false,rejectUnauthorized:true,headers:{ 'User-Agent':'o11y-blueprint/1.0' },
      lookup:(_host, options, cb) => options.all ? cb(null,[address]) : cb(null,address.address,address.family),
    },res=>{
      const cert = url.protocol==='https:' ? res.socket?.getPeerCertificate?.() : null;
      const code = res.statusCode;
      resolve({code,validTo:cert?.valid_to});
      res.destroy();
    });
    const timer = setTimeout(()=>req.destroy(Object.assign(new Error('timeout'),{code:'ETIMEDOUT'})),TIMEOUT);
    req.once('close',()=>clearTimeout(timer));
    req.once('error',reject);
    req.end();
  });
}

export async function probeHttp(raw) {
  const url = validateTarget(raw), host = url.hostname.replace(/^\[|\]$/g,''), ip = isIP(host);
  const checks = [];
  let address;
  try {
    address = ip ? { address:host,family:ip } : await bounded(lookup(host));
    checks.push(check('Name resolution',ip ? 'skipped' : 'pass',ip ? 'Literal IP; no name to resolve.' : 'Resolved by this machine’s system resolver.'));
  } catch (err) {
    const code = errorCode(err);
    checks.push(check('Name resolution',code==='ENOTFOUND' || code==='EAI_NONAME' ? 'fail' : 'unknown',code ? `System resolver returned ${code}.` : 'System resolver could not be checked.'));
    checks.push(check('HTTP', 'skipped', 'No resolved address.'));
    return result(url.origin,'Machine running the CLI',checks);
  }
  try {
    const before = performance.now();
    const {code,validTo} = await head(url,address);
    const ms = Math.round(performance.now()-before);
    checks.push(check('HTTP reachability', 'pass', `The endpoint responded to HEAD in ${ms} ms (HTTP ${code}). No redirect followed.`));
    checks.push(check('Endpoint health', code >= 200 && code < 300 ? 'pass' : code >= 500 ? 'fail' : 'unknown',
      code >= 200 && code < 300 ? `HTTP ${code} to HEAD.` : `HTTP ${code}; this response is not proof the application is healthy.`));
    if (url.protocol==='https:') {
      checks.push(check('TLS verification','pass','The certificate and hostname passed Node’s standard trust checks.'));
      const expiry = Date.parse(validTo);
      checks.push(check('Certificate expiry',Number.isFinite(expiry) ? 'pass' : 'unknown',Number.isFinite(expiry) ? `Verified peer certificate expires ${new Date(expiry).toISOString()}.` : 'No explicit expiry returned by the peer.'));
    }
  } catch (err) {
    const code = errorCode(err);
    if (code?.includes('CERT') || code?.includes('TLS') || ['DEPTH_ZERO_SELF_SIGNED_CERT','UNABLE_TO_VERIFY_LEAF_SIGNATURE','SELF_SIGNED_CERT_IN_CHAIN'].includes(code)) {
      checks.push(check('TLS verification','fail',`TLS could not be verified (${code}); validation was not bypassed.`));
      checks.push(check('HTTP reachability','skipped','No verified HTTPS connection.'));
    } else {
      const failed = ['ECONNREFUSED','ECONNRESET','EHOSTUNREACH','ENETUNREACH','ETIMEDOUT'].includes(code);
      checks.push(check('HTTP reachability',failed?'fail':'unknown',code ? `HEAD did not complete from this machine (${code}).` : 'HEAD could not be completed from this machine.'));
    }
  }
  // Paths may contain user IDs or sensitive values; retain the origin only.
  return result(url.origin,'Machine running the CLI',checks);
}

const kubeName = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/;
const contextName = /^[A-Za-z0-9][A-Za-z0-9_.:/@-]{0,200}$/;
export async function probeKubernetes(context,namespace,service) {
  if (!contextName.test(context) || !kubeName.test(namespace) || !kubeName.test(service)) {
    throw new Error('Supply an explicit kube context and valid namespace and Service names');
  }
  const vantage = `Kubernetes API · ${context}`, target = `${namespace}/${service}`;
  try {
    const { stdout } = await exec('kubectl',[
      '--context',context,'--namespace',namespace,'get','endpointslices',
      '--selector',`kubernetes.io/service-name=${service}`,'--output','json','--request-timeout=5s',
    ],{ timeout:TIMEOUT+1000,maxBuffer:1024*1024 });
    const data = JSON.parse(stdout);
    if (!Array.isArray(data?.items)) throw new Error('Unexpected API response');
    const endpoints = data.items.flatMap(slice => Array.isArray(slice.endpoints) ? slice.endpoints : []);
    const ready = endpoints.filter(e=>e?.conditions?.ready===true).length;
    const notReady = endpoints.filter(e=>e?.conditions?.ready===false).length;
    const status = ready ? 'pass' : notReady && notReady===endpoints.length ? 'fail' : 'unknown';
    return result(target,vantage,[check('Service endpoints',status,endpoints.length ?
      `${ready} marked ready, ${notReady} marked not ready, ${endpoints.length-ready-notReady} unspecified. This is API state, not a pod-to-pod test.` :
      'No EndpointSlice backends returned by this query. No reachability claim made.')]);
  } catch (err) {
    return result(target,vantage,[check('Service endpoints','unknown',err.code==='ENOENT' ? 'kubectl is not installed.' :
      'Could not read EndpointSlices in this context. Check access, context, and API availability.')]);
  }
}

export function probeSummary(p) {
  return [p.vantage + ' · ' + p.target, ...p.checks.map(c=>`${c.status.toUpperCase()} ${c.kind}: ${c.detail}`)].join('\n');
}
