import http from 'node:http';
import { openWorkspace } from './store/sqlite.js';
import { emptyOverrides, record } from './schema.js';

const MAX_BODY = 16 * 1024;

export async function serveWorkspace({ port = 4173, dbPath } = {}) {
  const host = process.env.O11Y_LISTEN_HOST || '127.0.0.1';
  if (!['127.0.0.1', '0.0.0.0'].includes(host)) throw new Error('invalid listen host');
  if (!Number.isInteger(port) || port < 0 || port > 65535) throw new Error('invalid port');
  const store = openWorkspace(dbPath);
  const server = http.createServer(async (req, res) => {
    const send = (status, value, type = 'application/json; charset=utf-8') => {
      if (res.writableEnded || res.destroyed) return;
      res.writeHead(status, { 'Content-Type': type, 'X-Content-Type-Options': 'nosiff', 'Cache-Control': 'no-store', 'Referrer-Policy':'no-referrer', 'X-Frame-Options':'DENY' });
      res.end(type.startsWith('application/json') ? JSON.stringify(value) : value);
    };
    try {
      const address = server.address();
      const authority = req.headers.host;
      const allowed = new Set([`localhost:${address.port}`, `127.0.0.1:${address.port}`]);
      if (address.port === 80) { allowed.add('localhost'); allowed.add('127.0.0.1'); }
      if (!allowed.has(authority)) return send(403, { error: 'invalid host' });
      const url = new URL(req.url, `http://${authority}`);
      if (req.method === 'GET' && url.pathname === '/api/blueprint') {
        const state = store.getBlueprint();
        return state ? send(200, {...state.blueprint,work_items:state.work_items}) : send(404, { error: 'workspace is empty' });
      }
      if (req.method === 'GET' && url.pathname === '/api/history') return send(200, store.getHistory());
      if (req.method === 'GET' && url.pathname === '/') {
        const state = store.getBlueprint();
        if (!state) return send(200, '<!doctype html><html lang="en"><meta charset="utf-8"><title>Empty workspace</title><h1>Workspace is empty</h1><p>Run <code>workspace ingest /path/to/app</code>, then reload this page.</p>', 'text/html; charset=utf-8');
        const { renderViewer } = await import('./viewer/build.js');
        const html = await renderViewer({...state.blueprint,work_items:state.work_items}, emptyOverrides(), { server: true });
        return send(200, html, 'text/html; charset=utf-8');
      }
      const task = /^\/api\/work-items\/([^/]+)$/.exec(url.pathname);
      const pin = /^\/api\/nodes\/([^/]+)\/pin$/.exec(url.pathname);
      if (req.method !== 'PATCH' || (!task && !pin)) return send(404, { error: 'not found' });
      if (req.headers.origin !== undefined && req.headers.origin !== `http://${authority}`) return send(403, { error: 'invalid origin' });
      if (!/^application\/json(?:\s*;\s*charset=utf-8)?$/i.test(req.headers['content-type'] || '')) return send(415, { error: 'JSON required' });
      if (Number(req.headers['content-length']) > MAX_BODY) { req.resume(); return send(413, { error: 'body too large' }); }
      let size = 0, tooLarge = false;
      const chunks = [];
      for await (const chunk of req) {
        size += chunk.length;
        if (size > MAX_BODY) { tooLarge = true; continue; }
        chunks.push(chunk);
      }
      if (tooLarge) return send(413, { error: 'body too large' });
      let body;
      try { body = JSON.parse(Buffer.concat(chunks).toString('utf8')); } catch { return send(400, { error: 'invalid JSON' }); }
      if (!record(body)) return send(400, { error: 'invalid body' });
      let id;
      try { id = decodeURIComponent((task || pin)[1]); } catch { return send(400, { error: 'invalid identifier' }); }
      try {
        if (task) return send(200, store.updateTask(id, body));
        if (Object.keys(body).length !== 1 || !Object.hasOwn(body, 'pos') || !record(body.pos) || Object.keys(body.pos).some(k => !['x', 'y', 'w', 'h'].includes(k))) return send(400, { error: 'invalid body' });
        return send(200, store.pinNode(id, body.pos));
      } catch (e) { return send(e.code === 'NOT_FOUND' ? 404 : 400, { error: e.code === 'NOT_FOUND' ? 'not found' : 'invalid update' }); }
    } catch { send(500, { error: 'internal error' }); }
  });
  server.requestTimeout = 15000;
  server.headersTimeout = 10000;
  server.timeout = 15000;
  server.on('close', () => store.close());
  try {
    await new Promise((resolve, reject) => {
      server.once('error', reject);
      server.listen(port, host, () => { server.removeListener('error', reject); resolve(); });
    });
  } catch (e) { store.close(); throw e; }
  console.log(`http://127.0.0.1:${server.address().port}/`);
  return server;
}
