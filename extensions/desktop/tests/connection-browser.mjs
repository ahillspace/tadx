// Exercise the shipped browser module with an isolated profile and a disposable loopback service.
import assert from 'node:assert/strict';
import {createHash, webcrypto} from 'node:crypto';
import {EventEmitter, once} from 'node:events';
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
  const css = await readFile(new URL('../pane.css', import.meta.url));
  const prompt = new EventEmitter();
  let pairedKey;
  const requests = [];
  const server = createServer(async (req, res) => {
    try {
      if (req.method === 'GET' && req.url === '/') {
        res.writeHead(200, {'Content-Type': 'text/html'});
        return res.end('<!doctype html><link rel="stylesheet" href="pane.css"><main><section id="directory"><button id="reload">Reload Inventory</button></section><section id="detail"></section></main>');
      }
      if (req.method === 'GET' && req.url === '/pane.css') {
        res.writeHead(200, {'Content-Type': 'text/css'});
        return res.end(css);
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
      if (doc.method === 'connect') {
        const candidate = await webcrypto.subtle.importKey('raw', Buffer.from(doc.params.key, 'base64url'), {name: 'ECDSA', namedCurve: 'P-256'}, false, ['verify']);
        assert.equal(await webcrypto.subtle.verify(algorithm, candidate, signature, bytes), true);
        const fingerprint = createHash('sha256').update(bytes).digest('hex').slice(0, 8).toUpperCase();
        const allowed = await new Promise(resolve => { prompt.emit('open', {code: fingerprint.slice(0, 4) + '-' + fingerprint.slice(4), resolve}); });
        if (allowed) pairedKey = candidate;
        res.writeHead(allowed ? 200 : 400, {'Content-Type': 'application/json'});
        return res.end(JSON.stringify(allowed ? {status: 'connected'} : {error: 'Connection canceled.'}));
      }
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
  await pairedProfile.addInitScript(() => Object.defineProperty(navigator, 'platform', {get: () => 'Win32'}));
  await pairedProfile.grantPermissions(['clipboard-read','clipboard-write'], {origin});
  const first = await pairedProfile.newPage();
  const second = await pairedProfile.newPage();
  await Promise.all([first.goto(origin), second.goto(origin)]);

  // Simultaneous first use in two Desktop windows must lead to one pairing command.
  await Promise.all([first, second].map(page => assert.rejects(invoke(page, 'roots'), /Connect the pane/)));
  const command = await first.locator('#pairing code').textContent();
  assert.equal(await second.locator('#pairing code').textContent(), command);
  await first.getByText('Connect with a command').click();
  for (const width of [350, 850]) {
    await first.setViewportSize({width, height: 640});
    await first.getByRole('button', {name: 'Copy command'}).click();
    await first.getByText('Command copied.', {exact: true}).waitFor();
    assert.equal(await first.evaluate(() => navigator.clipboard.readText()), command);
  }
  // Qt may deny the asynchronous clipboard API. Exercise the real
  // selection-based copy, then the keyboard fallback if both APIs are denied.
  await first.evaluate(async () => {
    await navigator.clipboard.writeText('Previous clipboard contents');
    Object.defineProperty(navigator.clipboard, 'writeText', {value: async () => { throw new Error('Unavailable'); }});
  });
  await first.getByRole('button', {name: 'Copy command'}).click();
  assert.equal(await first.evaluate(() => navigator.clipboard.readText()), command);
  await first.evaluate(() => { document.execCommand = () => false; });
  await first.getByRole('button', {name: 'Copy command'}).click();
  await first.getByText('Copy the selected command using your keyboard.').waitFor();
  assert.equal(await first.evaluate(() => getSelection().toString()), command);
  // An expired pairing can also surface while a selection was open.
  await first.evaluate(() => document.body.classList.add('with-detail'));
  for (const width of [900, 680, 620, 619, 400, 320, 350, 621, 870]) {
    await first.setViewportSize({width, height: 640});
    const dimensions = await first.evaluate(() => {
      const pane = document.getElementById('directory');
      const pre = document.querySelector('#pairing pre');
      return {pane: pane.clientWidth, width: innerWidth, text: pre.scrollWidth, box: pre.clientWidth, height: pre.clientHeight, full: pre.scrollHeight};
    });
    assert.equal(dimensions.width, width);
    assert.equal(dimensions.pane, width);
    assert.ok(dimensions.text <= dimensions.box);
    assert.ok(dimensions.full <= dimensions.height + 1);
  }
  assert.match(command, /^& \(\(Get-Content .*installation\.json.*\.executable\)/);
  const match = / desktop pair --key ([A-Za-z0-9_-]+)$/.exec(command);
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
  await assert.rejects(invoke(unpaired, 'roots'), /Connect the pane/);
  assert.notEqual((await unpaired.locator('#pairing code').textContent()).slice(-87), match[1]);
  assert.equal(requests.at(-1).authenticated, false);

  await assert.rejects(invoke(second, 'confirm', {ticket: 'fixture-ticket'}), /Fixture submission unavailable/);
  assert.deepEqual(await invoke(first, 'roots'), {sites: [], workspaces: []});
  const submissions = requests.filter(r => r.doc.method === 'confirm');
  assert.equal(submissions.length, 1);
  assert.equal(submissions[0].authenticated, true);
  assert.deepEqual(submissions[0].doc.params, {ticket: 'fixture-ticket'});
  assert.equal(new Set(requests.map(r => r.doc.nonce)).size, requests.length);

  // A fresh profile connects through the native approval path, without
  // opening the manual command, and immediately reloads the inventory.
  assert.equal(await unpaired.locator('#pairing details').getAttribute('open'), null);
  await unpaired.evaluate(() => document.getElementById('reload').onclick = async () => {
    document.body.dataset.result = JSON.stringify(await (await import('./connection.js')).request('roots'));
  });
  for (const approved of [false, true]) {
    const opened = once(prompt, 'open', {signal: AbortSignal.timeout(5000)});
    await unpaired.getByRole('button', {name: 'Connect to TADX'}).click();
    await unpaired.locator('#pairing strong').waitFor();
    const code = await unpaired.locator('#pairing strong').textContent();
    const [dialog] = await opened;
    assert.equal(dialog.code, code);
    dialog.resolve(approved);
    if (!approved) await unpaired.getByText('Connection canceled.').waitFor();
  }
  await unpaired.waitForFunction(() => document.body.dataset.result === '{"sites":[],"workspaces":[]}');
  assert.equal(await unpaired.locator('#pairing').count(), 0);
  assert.deepEqual(await invoke(unpaired, 'roots'), {sites: [], workspaces: []});
  // Navigation can cancel a preview before it reaches the helper.
  await assert.rejects(unpaired.evaluate(async () => (await import('./connection.js')).request('lineage', {}, AbortSignal.abort())), /abort/i);
  assert.ok(requests.every(r => r.doc.method !== 'lineage'));
});
