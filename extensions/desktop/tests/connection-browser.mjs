// Exercise the shipped browser module with an isolated profile and a disposable loopback service.
import assert from 'node:assert/strict';
import {webcrypto} from 'node:crypto';
import {once} from 'node:events';
import {readFile} from 'node:fs/promises';
import {createServer} from 'node:http';
import {createRequire} from 'node:module';
import test from 'node:test';

const {chromium} = createRequire(new URL('../../vscode/package.json', import.meta.url))('playwright');
const algorithm = {name: 'ECDSA', hash: 'SHA-256'};

function invoke(page, method, params = {}) {
  return page.evaluate(async ({method, params}) => {
    const {request} = await import('./connection.js');
    return request(method, params);
  }, {method, params});
}

test('Chromium persists the paired key, signs each request, and reports a failed submission once', async t => {
  const module = await readFile(new URL('../connection.js', import.meta.url));
  let pairedKey;
  const requests = [];
  const server = createServer(async (req, res) => {
    try {
      if (req.method === 'GET' && req.url === '/') {
        res.writeHead(200, {'Content-Type': 'text/html'});
        return res.end('<!doctype html><main id="directory"></main>');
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
      const signature = Buffer.from(req.headers['x-tadx-proof'] || '', 'base64url');
      const authenticated = !!pairedKey && await webcrypto.subtle.verify(algorithm, pairedKey, signature, bytes);
      requests.push({bytes, signature, doc, authenticated});
      if (!authenticated) {
        res.writeHead(401, {'Content-Type': 'text/plain'});
        return res.end('Pair this pane.');
      }
      if (doc.method === 'roots') {
        res.writeHead(200, {'Content-Type': 'application/json'});
        return res.end(JSON.stringify({sites: [], workspaces: []}));
      }
      res.writeHead(503, {'Content-Type': 'application/json'});
      res.end(JSON.stringify({error: 'Fixture submission unavailable.'}));
    } catch (error) {
      res.writeHead(500);
      res.end(error.message);
    }
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  t.after(() => new Promise(resolve => { server.close(resolve); server.closeAllConnections(); }));
  const origin = 'http://127.0.0.1:' + server.address().port;
  const browser = await chromium.launch({executablePath: process.env.CHROMIUM_PATH || undefined});
  t.after(() => browser.close());
  const pairedProfile = await browser.newContext();
  const first = await pairedProfile.newPage();
  const second = await pairedProfile.newPage();
  await Promise.all([first.goto(origin), second.goto(origin)]);

  // Simultaneous first use in two Desktop windows must lead to one pairing command.
  await Promise.all([first, second].map(page => assert.rejects(invoke(page, 'roots'), /requires pairing/)));
  const command = await first.locator('#pairing input').inputValue();
  assert.equal(await second.locator('#pairing input').inputValue(), command);
  const match = /^tadx desktop pair --key ([A-Za-z0-9_-]+)$/.exec(command);
  assert.ok(match, 'The pane must expose its public pairing command.');
  const rawKey = Buffer.from(match[1], 'base64url');
  assert.equal(rawKey.length, 65);
  assert.equal(rawKey[0], 4);
  pairedKey = await webcrypto.subtle.importKey('raw', rawKey, {name: 'ECDSA', namedCurve: 'P-256'}, false, ['verify']);

  // Verify the signatures made before enrollment against the key displayed for enrollment.
  assert.equal(requests.length, 2);
  for (const {bytes, signature, authenticated} of requests) {
    assert.equal(authenticated, false);
    assert.equal(await webcrypto.subtle.verify(algorithm, pairedKey, signature, bytes), true);
  }
  await first.reload();
  for (const page of [first, second]) {
    assert.deepEqual(await invoke(page, 'roots'), {sites: [], workspaces: []});
    assert.equal(await page.locator('#pairing').count(), 0);
  }
  assert.deepEqual(requests.map(r => r.authenticated), [false, false, true, true]);

  // A separate profile opening the real module cannot authenticate with its own new key.
  const unpairedProfile = await browser.newContext();
  const unpaired = await unpairedProfile.newPage();
  await unpaired.goto(origin);
  await assert.rejects(invoke(unpaired, 'roots'), /requires pairing/);
  assert.notEqual(await unpaired.locator('#pairing input').inputValue(), command);
  assert.equal(requests.at(-1).authenticated, false);

  await assert.rejects(invoke(second, 'confirm', {ticket: 'fixture-ticket'}), /Fixture submission unavailable/);
  assert.deepEqual(await invoke(first, 'roots'), {sites: [], workspaces: []});
  const submissions = requests.filter(r => r.doc.method === 'confirm');
  assert.equal(submissions.length, 1);
  assert.equal(submissions[0].authenticated, true);
  assert.deepEqual(submissions[0].doc.params, {ticket: 'fixture-ticket'});
  assert.equal(new Set(requests.map(r => r.doc.nonce)).size, requests.length);
});
