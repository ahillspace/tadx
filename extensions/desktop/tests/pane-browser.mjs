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
    if (!['index.html', 'pane.js', 'pane.css'].includes(file)) {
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
    actions: ['download']
  };
  const other = {
    key: 'remote-orders',
    luid: 'r-orders',
    name: 'Orders',
    kind: 'datasource',
    project: 'weekly',
    state: 'Cached',
    actions: ['download', 'openRemote']
  };
  const local = {
    key: 'local-sales',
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
      return {groups: [{kind: 'workbook', count: 1, state: 'pending', operationId: 'op-example'}]};
    if (method === 'inspect') return {status: 'succeeded'};
    if (method === 'open') return {message: 'Opened the selected file in the system preview.'};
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
  await p.getByRole('button', {name: 'Open payload'}).click();
  await p.getByText('Opened the selected file in the system preview.', {exact: true}).waitFor();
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
  await p.getByText('op-example', {exact: true}).waitFor();
  assert.deepEqual(log.filter(([m]) => m === 'confirm'), [['confirm', {ticket: 'example-ticket'}]]);
  await p.reload();
  await p.getByRole('button', {name: 'Activity', exact: true}).click();
  await p.getByRole('button', {name: 'Check Operation'}).click();
  await p.getByText('succeeded', {exact: true}).first().waitFor();
  assert.deepEqual(log.at(-1), ['inspect', {id: 'op-example'}]);
});

test('site bulk download retains explicit selections through filtering and supports a read-only preview', async t => {
  const {p, log, flags} = await visit(t, 350);
  flags.previewOnly = true;
  await p.getByRole('button', {name: 'Retail', exact: true}).click();
  await p.getByRole('button', {name: 'Bulk Actions'}).click();
  await p.getByLabel('Weekly sales', {exact: true}).check();
  await p.getByRole('searchbox', {name: 'Filter items'}).fill('Orders');
  await p.getByLabel('Orders', {exact: true}).check();
  await p.getByRole('button', {name: 'Continue', exact: true}).click();
  await p.getByLabel('Destination workspace').selectOption('authoring');
  await p.getByRole('button', {name: 'Preview', exact: true}).click();
  await p.getByText('Site consent is disabled.').waitFor();
  assert.equal(await p.getByRole('button', {name: 'Confirm download'}).count(), 0);
  const params = log.find(([method]) => method === 'preview')[1];
  assert.deepEqual(params.keys, ['remote-sales', 'remote-orders']);
  assert.equal(params.workspace, 'authoring');
  assert.equal(params.includeExtract, true);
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
  assert.equal(await p.getByText('No managed items.').count(), 0);
  flags.failure = false;
  await p.getByRole('button', {name: 'Reload Inventory'}).click();
  await p.getByRole('button', {name: 'Expand Workbooks'}).waitFor();
  await p.getByRole('button', {name: 'Retail', exact: true}).click();
  assert.equal(log.some(([m]) => m === 'refresh'), false);
  await p.getByRole('button', {name: 'Refresh Site Cache'}).click();
  await p.getByText('Site cache refreshed.').waitFor();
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
  await p.getByRole('button', {name: 'Refresh Site Cache'}).waitFor();
  assert.deepEqual(log.map(([method]) => method), ['roots', 'inventory']);
});

test('Tableau action buttons keep their dimensions at the documented Windows and Mac type sizes', async t => {
  for (const [platform, points] of [['Win32', 10], ['MacIntel', 12]]) {
    const {p} = await visit(t, 350);
    await p.addInitScript(value => Object.defineProperty(navigator, 'platform', {get: () => value}), platform);
    await p.reload();
    await p.getByRole('button', {name: 'Retail', exact: true}).click();
    const metrics = await p.getByRole('button', {name: 'Bulk Actions'}).evaluate(button => {
      const css = getComputedStyle(button);
      return {
        height: button.getBoundingClientRect().height, radius: css.borderRadius,
        minWidth: css.minWidth, padding: css.paddingInlineStart, size: parseFloat(css.fontSize),
      };
    });
    assert.equal(metrics.height, 24);
    assert.equal(metrics.radius, '1px');
    assert.equal(metrics.minWidth, '84px');
    assert.equal(metrics.padding, '24px');
    assert.ok(Math.abs(metrics.size - points * 96 / 72) < 0.01);
  }
});
