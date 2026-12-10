// Exercise the shipped browser module in independent profiles over loopback.
import assert from 'node:assert/strict';
import {createHmac, randomBytes, timingSafeEqual} from 'node:crypto';
import {once} from 'node:events';
import {readFile} from 'node:fs/promises';
import {createServer} from 'node:http';
import {createRequire} from 'node:module';
import test from 'node:test';

const {chromium} = createRequire(new URL('../../vscode/package.json', import.meta.url))('playwright');
const inventory = {sites: [], workspaces: []};

function invoke(page, method, params = {}) {
  return page.evaluate(async ({method, params}) => {
    const {request} = await import('./connection.js');
    return request(method, params);
  }, {method, params});
}

test('five independent profiles use the installed authorization without pairing or repeating writes', async t => {
  const module = await readFile(new URL('../connection.js', import.meta.url));
  const key = randomBytes(32);
  const installFragment = '#tadx=' + key.toString('base64url');
  const requests = [];
  const server = createServer(async (req, res) => {
    if (req.method === 'GET' && req.url === '/') {
      res.writeHead(200, {'Content-Type': 'text/html'});
      return res.end('<!doctype html><main><section id="directory"></section></main>');
    }
    if (req.method === 'GET' && req.url === '/connection.js') {
      res.writeHead(200, {'Content-Type': 'text/javascript'});
      return res.end(module);
    }
    if (req.method !== 'POST' || req.url !== '/api') {
      res.writeHead(404);
      return res.end();
    }
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const bytes = Buffer.concat(chunks);
    const doc = JSON.parse(bytes.toString());
    const proof = Buffer.from(req.headers['x-tadx-install-proof'] || '', 'base64url');
    const expected = createHmac('sha256', key).update(bytes).digest();
    const authenticated = proof.length === expected.length && timingSafeEqual(proof, expected);
    const disclosedKey = bytes.includes(key.toString('base64url')) ||
        JSON.stringify(req.headers).includes(key.toString('base64url'));
    requests.push({doc, authenticated, disclosedKey});
    if (!authenticated) {
      res.writeHead(401, {'Content-Type': 'text/plain'});
      return res.end('The installed extension authorization is required.');
    }
    if (doc.method === 'roots') {
      res.writeHead(200, {'Content-Type': 'application/json'});
      return res.end(JSON.stringify(inventory));
    }
    res.writeHead(503, {'Content-Type': 'application/json'});
    return res.end(JSON.stringify({error: 'Fixture submission unavailable.'}));
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => new Promise(resolve => { server.close(resolve); server.closeAllConnections(); }));
  const origin = 'http://127.0.0.1:' + server.address().port;
  const browser = await chromium.launch({executablePath: process.env.CHROMIUM_PATH || undefined});
  t.after(() => browser.close());

  const pages = await Promise.all(Array.from({length: 5}, async () => {
    const profile = await browser.newContext();
    const page = await profile.newPage();
    await page.goto(origin + '/' + installFragment);
    return page;
  }));
  await Promise.all(pages.map(async page => assert.deepEqual(await invoke(page, 'roots'), inventory)));
  assert.equal(requests.length, 5);
  assert.ok(requests.every(request => request.authenticated));
  for (const page of pages) {
    assert.ok(!new URL(page.url()).hash, 'Persistence should remove the installation fragment.');
    assert.equal(await page.getByRole('button', {name: 'Connect to TADX'}).count(), 0);
  }
  await Promise.all(pages.map(async page => {
    await page.reload();
    assert.deepEqual(await invoke(page, 'roots'), inventory);
  }));

  const browserOnly = await (await browser.newContext()).newPage();
  await browserOnly.goto(origin);
  const before = requests.length;
  await assert.rejects(invoke(browserOnly, 'roots'), /Open the installed TADX Workspace Extension/);
  await browserOnly.goto(origin + '/#tadx=invalid');
  await assert.rejects(invoke(browserOnly, 'roots'), /Open the installed TADX Workspace Extension/);
  assert.equal(requests.length, before, 'An absent or malformed key must never make an API request.');

  // A well-formed key rejected by the helper must not replace valid stored authorization.
  const first = pages[0];
  await first.goto(origin + '/#tadx=' + randomBytes(32).toString('base64url'));
  await first.reload();
  await assert.rejects(invoke(first, 'roots'), /Open the installed TADX Workspace Extension/);
  assert.equal(requests.at(-1).authenticated, false);
  await first.goto(origin);
  await first.reload();
  assert.deepEqual(await invoke(first, 'roots'), inventory);

  const noStorage = await (await browser.newContext()).newPage();
  await noStorage.addInitScript(() => {
    Object.defineProperty(window, 'indexedDB', {get() { throw new Error('Storage unavailable'); }});
  });
  await noStorage.goto(origin + '/' + installFragment);
  assert.deepEqual(await invoke(noStorage, 'roots'), inventory);
  assert.ok(new URL(noStorage.url()).hash, 'Keep the fragment when persistence is unavailable.');
  await noStorage.reload();
  assert.deepEqual(await invoke(noStorage, 'roots'), inventory);

  await assert.rejects(invoke(first, 'confirm', {ticket: 'fixture-ticket'}), /Fixture submission unavailable/);
  const submissions = requests.filter(request => request.doc.method === 'confirm');
  assert.equal(submissions.length, 1);
  assert.equal(submissions[0].authenticated, true);
  assert.deepEqual(submissions[0].doc.params, {ticket: 'fixture-ticket'});
  await assert.rejects(first.evaluate(async () =>
    (await import('./connection.js')).request('lineage', {}, AbortSignal.abort())), /abort/i);
  assert.ok(requests.every(request => !request.disclosedKey && !['connect', 'lineage'].includes(request.doc.method)));
  assert.equal(new Set(requests.map(request => request.doc.nonce)).size, requests.length);
});
