// Run with the existing VS Code extension's Playwright dev dependency.
import assert from 'node:assert/strict';
import {once} from 'node:events';
import {readFile} from 'node:fs/promises';
import {createServer} from 'node:http';
import {createRequire} from 'node:module';
import {after, before, test} from 'node:test';

const {chromium} = createRequire(new URL('../../vscode/package.json', import.meta.url))('playwright');
let browser, server, origin;

before(async () => {
  server = createServer(async (req, res) => {
    const file = req.url === '/' ? 'index.html' : req.url.slice(1);
    if (file === 'connection.js') {
      res.writeHead(200, {'Content-Type': 'text/javascript'});
      return res.end('export const request = (method, params) => window.fixtureRequest(method, params);');
    }
    if (!['index.html', 'pane.js', 'artifacts.js', 'pane.css'].includes(file)) {
      res.writeHead(404);
      return res.end();
    }
    try {
      const data = await readFile(new URL('../' + file, import.meta.url));
      res.writeHead(200, {
        'Content-Type': file.endsWith('.js') ? 'text/javascript' :
            file.endsWith('.css')            ? 'text/css' :
                                               'text/html'
      });
      res.end(data);
    } catch {
      res.writeHead(404);
      res.end();
    }
  });
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  origin = 'http://127.0.0.1:' + server.address().port;
  browser = await chromium.launch({executablePath: process.env.CHROMIUM_PATH || undefined});
});
after(async () => {
  await browser?.close();
  server?.close();
});

function fixture() {
  const log = [];
  const site = {id: 'retail', name: 'Retail', server: 'https://example.org', site: 'retail'};
  const folder = {id: 'authoring', name: 'Authoring', default: true};
  const remote = {
    key: 'remote-sales',
    luid: 'r-sales',
    name: 'Weekly sales',
    kind: 'workbook',
    project: 'weekly',
    state: 'Cached',
    actions: ['download', 'lineage']
  };
  const other = {
    key: 'remote-orders',
    luid: 'r-orders',
    name: 'Orders',
    kind: 'datasource',
    project: 'weekly',
    state: 'Cached',
    actions: ['download', 'lineage', 'openRemote']
  };
  const local = {
    key: 'local-sales',
    luid: 'r-sales',
    name: 'Weekly sales',
    kind: 'workbook',
    state: 'dirty',
    path: 'artifacts/weekly-sales',
    file: 'sales.twb',
    actions: ['upload', 'openPayload', 'openMetadata', 'reveal', 'move', 'delete']
  };
  const flags = {previewOnly: false, failure: false};
  const call = (method, params) => {
    log.push([method, params]);
    if (method === 'roots') return {sites: [site], workspaces: [folder, {id: 'spare', name: 'Spare'}]};
    if (method === 'inventory' || method === 'refresh') {
      if (flags.failure) throw new Error('Workspace is unavailable.');
      if (params.source === 'site' || method === 'refresh') {
        return {
          projects: [{id: 'main', name: 'Trading'}, {id: 'weekly', parent: 'main', name: 'Weekly'}],
          items: [remote, other],
          warnings: []
        };
      }
      return {projects: [], items: [local], warnings: []};
    }
    if (method === 'preview')
      return {
        ticket: flags.previewOnly ? undefined : 'example-ticket',
        restriction: flags.previewOnly ? 'Site consent is disabled.' : undefined,
        groups: [{kind: 'workbook', count: params.keys.length, state: 'preview', result: {intent: params.action}}]
      };
    if (method === 'confirm')
      return {groups: [{kind: 'workbook', count: 1, state: 'pending', watching: true, operationId: 'op-example'}]};
    if (method === 'download') {
      const kinds = params.keys.map(key => key === remote.key ? 'workbook' : 'datasource');
      return {groups: kinds.map(kind => ({kind, count: 1, state: 'pending', watching: true, operationId: 'op-' + kind}))};
    }
    if (method === 'inspect') {
      if (params.id === 'op-datasource') return {state: 'failed', message: 'The data source is unavailable.'};
      if (params.id === 'op-workbook') return {state: 'succeeded', items: [{
        state: 'succeeded', luid: 'r-sales', path: local.path, workspace: folder.id, name: remote.name
      }]};
      return {state: 'succeeded'};
    }
    if (method === 'open' && params.action === 'openMetadata')
      return {kind: 'workbook', project: 'Trading', site: 'Retail', sources: ['Orders'], file: 'sales.twb'};
    if (method === 'open') return {message: 'Sent the workbook to Tableau Desktop.'};
    if (method === 'lineage') {
      if (flags.failure) throw new Error('Lineage is unavailable for this item.');
      return {root: 'root', complete: false, nodes: [
        {id: 'root', name: 'Weekly sales', kind: 'workbook'},
        {id: '1', name: 'Orders', kind: 'datasource'},
        {id: '2', name: 'Targets', kind: 'embedded_datasource'},
        {id: '3', name: 'Sales ledger', kind: 'table'}
      ], edges: [
        {from: '1', to: 'root', relationship: 'upstream'},
        {from: 'root', to: '2', relationship: 'contains'},
        {from: '3', to: 'root', relationship: 'upstream'}
      ]};
    }
    throw new Error('unexpected ' + method);
  };
  return {log, flags, call};
}
async function visit(t, width) {
  const f = fixture();
  const p = await browser.newPage({viewport: {width, height: 760}});
  p.setDefaultTimeout(2500);
  t.after(() => p.close());
  await p.exposeFunction('fixtureRequest', f.call);
  await p.goto(origin);
  await p.getByRole('heading', {name: 'Sites', exact: true}).waitFor();
  return {p, ...f};
}

test('docked tree selects an exact local item, opens its managed payload and returns to selection', async t => {
  const {p, log} = await visit(t, 350);
  assert.equal(await p.title(), 'TADX Workspace Extension');
  await p.getByRole('button', {name: 'Expand Authoring', exact: true}).click();
  await p.getByRole('button', {name: 'Expand Workbooks', exact: true}).click();
  await p.getByRole('button', {name: 'Weekly sales', exact: true}).click();
  await p.getByRole('heading', {name: 'Weekly sales'}).waitFor();
  assert.equal(await p.getByRole('button', {name: 'Download…'}).isVisible(), false);
  await p.getByRole('button', {name: 'Open workbook'}).click();
  await p.getByText('Sent the workbook to Tableau Desktop.', {exact: true}).waitFor();
  assert.deepEqual(
      log.at(-1), ['open', {source: 'workspace', id: 'authoring', action: 'openPayload', keys: ['local-sales']}]);
  await p.getByRole('button', {name: 'Inventory', exact: true}).click();
  assert.equal(
      await p.getByRole('button', {name: 'Weekly sales', exact: true}).evaluate(n => n === document.activeElement),
      true);
  assert.equal(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
});

test('upload previews a selected project by ID, confirms once, then restores its receipt after reloading', async t => {
  const {p, log} = await visit(t, 900);
  await p.getByRole('button', {name: 'Expand Authoring', exact: true}).click();
  await p.getByRole('button', {name: 'Expand Workbooks', exact: true}).click();
  await p.getByRole('button', {name: 'Weekly sales', exact: true}).click();
  await p.getByRole('button', {name: 'Upload…'}).click();
  await p.getByLabel('Destination site').selectOption('retail');
  await p.getByLabel('Destination project').selectOption({label: 'Trading / Weekly'});
  await p.getByRole('button', {name: 'Preview', exact: true}).click();
  assert.deepEqual(log.at(-1), [
    'preview', {
      action: 'upload',
      source: 'workspace',
      id: 'authoring',
      keys: ['local-sales'],
      environment: 'retail',
      project: 'weekly',
      overwrite: false
    }
  ]);
  await p.getByRole('button', {name: 'Confirm upload', exact: true}).click();
  await p.getByText('Uploading… · Retail', {exact: true}).waitFor();
  assert.equal(await p.getByText('op-example', {exact: true}).count(), 0);
  assert.deepEqual(log.filter(([m]) => m === 'confirm'), [['confirm', {ticket: 'example-ticket'}]]);
  await p.reload();
  await p.getByRole('button', {name: 'Activity', exact: true}).click();
  await p.getByText('Uploaded · Retail', {exact: true}).waitFor();
  await p.locator('#detail').getByRole('heading', {name: 'Weekly sales'}).waitFor();
  assert.ok(log.some(([method, p]) => method === 'inspect' && p.id === 'op-example'));
  assert.equal(await p.locator('#detail').getByText('op-example').count(), 0);
});

test('bulk downloads run without preview and show named success and failure automatically', async t => {
  const {p, log} = await visit(t, 350);
  await p.getByRole('button', {name: 'Retail', exact: true}).click();
  await p.getByRole('button', {name: 'Download several…'}).click();
  await p.getByLabel('Weekly sales', {exact: true}).check();
  await p.locator('#detail').getByRole('searchbox', {name: 'Filter items'}).fill('Orders');
  await p.getByLabel('Orders', {exact: true}).check();
  await p.getByRole('button', {name: 'Continue', exact: true}).click();
  await p.getByLabel('Destination workspace').selectOption('authoring');
  await p.getByRole('button', {name: 'Download', exact: true}).click();
  await p.getByText('Downloaded · Authoring', {exact: true}).waitFor();
  await p.getByText('Failed · Authoring', {exact: true}).waitFor();
  await p.getByText('The data source is unavailable.').waitFor();
  await p.getByRole('button', {name: 'Reveal folder'}).click();
  assert.deepEqual(log.at(-1), ['open', {source: 'workspace', id: 'authoring', action: 'reveal', keys: ['local-sales']}]);
  await p.getByRole('button', {name: 'Back to item'}).click();
  await p.getByRole('button', {name: 'Inventory', exact: true}).click();
  await p.getByRole('button', {name: 'Activity', exact: true}).click();
  await p.getByText('Downloaded · Authoring', {exact: true}).waitFor();
  assert.equal(await p.locator('#detail').getByRole('heading', {name: 'Orders'}).count(), 1);
  assert.equal(await p.getByText('op-workbook', {exact: true}).count(), 0);
  assert.ok(!log.some(([method]) => method === 'preview' || method === 'confirm'));
  const submissions = log.filter(([method]) => method === 'download');
  assert.equal(submissions.length, 1);
  const params = submissions[0][1];
  assert.deepEqual(params.keys, ['remote-sales', 'remote-orders']);
  assert.equal(params.workspace, 'authoring');
  assert.equal(params.includeExtract, true);
});

test('a single workbook downloads directly to the chosen workspace', async t => {
  const {p, log} = await visit(t, 350);
  await p.getByRole('button', {name: 'Expand Retail', exact: true}).click();
  await p.getByRole('button', {name: 'Expand Trading', exact: true}).click();
  await p.getByRole('button', {name: 'Expand Weekly', exact: true}).click();
  await p.getByRole('button', {name: 'Expand Workbooks', exact: true}).click();
  await p.getByRole('button', {name: 'Weekly sales', exact: true}).click();
  await p.getByRole('button', {name: 'Download…', exact: true}).click();
  await p.getByRole('button', {name: 'Download', exact: true}).click();
  await p.getByText('Downloaded · Authoring', {exact: true}).waitFor();
  await p.getByRole('button', {name: 'Open workbook'}).click();
  assert.deepEqual(log.at(-1), ['open', {source: 'workspace', id: 'authoring', action: 'openPayload', keys: ['local-sales']}]);
  assert.equal(log.filter(([method]) => method === 'download').length, 1);
  assert.ok(!log.some(([method]) => method === 'preview' || method === 'lineage' || method === 'confirm'));
});

test('changed local data needs acknowledgment and only the exact local copy is targeted', async t => {
  const {p, log} = await visit(t, 350);
  await p.getByRole('button', {name: 'Expand Authoring'}).click();
  await p.getByRole('button', {name: 'Expand Workbooks'}).click();
  await p.getByRole('button', {name: 'Weekly sales', exact: true}).click();
  await p.getByRole('button', {name: 'Delete local…'}).click();
  assert.equal(await p.getByRole('button', {name: 'Preview', exact: true}).isDisabled(), true);
  await p.getByLabel('Include local changes').check();
  await p.getByRole('button', {name: 'Preview', exact: true}).click();
  await p.getByRole('button', {name: 'Confirm delete'}).waitFor();
  assert.deepEqual(log.at(-1), [
    'preview', {action: 'delete', source: 'workspace', id: 'authoring', keys: ['local-sales'], includeChanges: true}
  ]);
  assert.equal(log.some(([method]) => method === 'confirm'), false);
});

test('failed workspace read and explicit cache refresh stay distinct from an empty directory', async t => {
  const {p, flags, log} = await visit(t, 360);
  flags.failure = true;
  await p.getByRole('button', {name: 'Expand Authoring'}).click();
  await p.getByRole('alert').filter({hasText: 'Workspace is unavailable.'}).waitFor();
  assert.equal(await p.getByText('This workspace has no items.').count(), 0);
  flags.failure = false;
  await p.getByRole('button', {name: 'Reload Inventory'}).click();
  await p.getByRole('button', {name: 'Expand Workbooks'}).waitFor();
  await p.getByRole('button', {name: 'Retail', exact: true}).click();
  assert.equal(log.some(([m]) => m === 'refresh'), false);
  await p.getByRole('button', {name: 'Refresh from Tableau'}).click();
  await p.getByText('Site inventory refreshed.').waitFor();
  assert.deepEqual(log.at(-1), ['refresh', {id: 'retail'}]);
});

test('keyboard users can expand, select and return to a source without switching sites', async t => {
  const {p, log} = await visit(t, 350);
  const source = p.getByRole('button', {name: 'Retail', exact: true});
  await source.focus();
  await p.keyboard.press('ArrowRight');
  const project = p.getByRole('button', {name: 'Trading', exact: true});
  await project.waitFor();
  await p.keyboard.press('ArrowRight');
  assert.equal(await project.evaluate(node => node === document.activeElement), true);
  await p.keyboard.press('ArrowLeft');
  assert.equal(await source.evaluate(node => node === document.activeElement), true);
  await p.keyboard.press('Enter');
  await p.getByRole('button', {name: 'Refresh from Tableau'}).waitFor();
  assert.deepEqual(log.map(([method]) => method), ['roots', 'inventory']);
});

test('action pills stay legible at Windows and Mac type sizes', async t => {
  for (const [platform, points] of [['Win32', 10], ['MacIntel', 12]]) {
    const {p} = await visit(t, 350);
    await p.addInitScript(value => Object.defineProperty(navigator, 'platform', {get: () => value}), platform);
    await p.reload();
    await p.getByRole('button', {name: 'Retail', exact: true}).click();
    const metrics = await p.getByRole('button', {name: 'Download several…'}).evaluate(button => {
      const css = getComputedStyle(button);
      return {
        height: button.getBoundingClientRect().height, radius: css.borderRadius,
        size: parseFloat(css.fontSize),
      };
    });
    assert.equal(metrics.height, 24);
    assert.ok(parseFloat(metrics.radius) >= metrics.height / 2);
    assert.ok(Math.abs(metrics.size - points * 96 / 72) < 0.01);
  }
});

test('workbook preview connects its sources, stays optional, and preserves download options when resizing', async t => {
  const {p, log, flags} = await visit(t, 350);
  await p.getByRole('button', {name: 'Expand Retail', exact: true}).click();
  await p.getByLabel('Filter items', {exact: true}).fill('Weekly sales');
  await p.getByRole('button', {name: 'Weekly sales', exact: true}).click();
  assert.equal(log.some(([name]) => name === 'lineage'), false);
  const detail = p.locator('#detail');
  assert.doesNotMatch(await detail.innerText(), /LUID|r-sales|Observed|Environment/);
  await detail.getByRole('button', {name: 'Download…'}).click();
  await p.getByLabel('Destination workspace').selectOption('spare');
  await detail.getByRole('button', {name: 'Preview', exact: true}).click();
  const graph = detail.getByRole('figure', {name: 'Lineage diagram'});
  await graph.getByRole('heading', {name: 'Data sources in this workbook'}).waitFor();
  assert.deepEqual(log.at(-1), ['lineage', {id: 'retail', key: 'remote-sales'}]);
  assert.match(await graph.innerText(), /Orders\s+Published data source/);
  assert.match(await graph.innerText(), /Targets\s+Embedded data source/);
  await graph.getByRole('heading', {name: 'Inputs'}).waitFor();
  await detail.getByText('Some relationships could not be loaded.').waitFor();
  for (const width of [340, 480, 619, 620, 710, 960, 619, 350]) {
    await p.setViewportSize({width, height: 690});
    assert.ok(await graph.isVisible());
    assert.ok(await detail.evaluate(n => n.scrollWidth <= n.clientWidth));
    assert.ok(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  }
  await detail.getByRole('button', {name: 'Back to download'}).click();
  assert.equal(await p.getByLabel('Destination workspace').inputValue(), 'spare');
  assert.equal(log.some(([name]) => name === 'download'), false);
  flags.failure = true;
  await detail.getByRole('button', {name: 'Preview', exact: true}).click();
  await detail.getByRole('alert').filter({hasText: 'Lineage is unavailable'}).waitFor();
  flags.failure = false;
  await detail.getByRole('button', {name: 'Retry preview'}).click();
  await graph.waitFor();
});

test('local metadata opens in the pane and returns to the selected workbook', async t => {
  const {p, log} = await visit(t, 350);
  await p.getByRole('button', {name: 'Expand Authoring'}).click();
  await p.getByRole('button', {name: 'Expand Workbooks'}).click();
  await p.getByRole('button', {name: 'Weekly sales', exact: true}).click();
  await p.getByRole('button', {name: 'Open metadata'}).click();
  await p.getByRole('heading', {name: 'Published data sources'}).waitFor();
  assert.match(await p.locator('#detail').innerText(), /Orders/);
  assert.deepEqual(log.at(-1), ['open', {action: 'openMetadata', source: 'workspace', id: 'authoring', keys: ['local-sales']}]);
  await p.getByRole('button', {name: 'Back to item'}).click();
  await p.getByRole('button', {name: 'Reveal folder'}).waitFor();
});
