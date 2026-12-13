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
    if (!['index.html', 'pane.js', 'artifacts.js', 'fields.js', 'pane.css', 'projects.js', 'projects.css'].includes(file)) {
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
    observation: '2026-12-08T12:00:00Z',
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
    sourceSite: 'retail',
    sourceEnvironment: 'Retail authoring',
    actions: ['upload', 'openPayload', 'openMetadata', 'reveal', 'move', 'delete']
  };
  const flags = {previewOnly: false, failure: false};
  const workspaces = [folder, {id: 'spare', name: 'Spare'}];
  const call = (method, params) => {
    log.push([method, params]);
    if (method === 'roots') return {sites: [site, ...Array.from({length: flags.extraSites || 0}, (_, i) =>
      ({id: `other-${i}`, name: `Other site ${i}`}))], workspaces};
    if (method === 'createWorkspace') {
      workspaces.push({name: params.name, id: params.name});
      return {name: params.name};
    }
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
    if (method === 'preview' && (flags.renameAndRemap || flags.bindingFailure)) {
      if (flags.renameAndRemap && !params.publishName) return {groups: [{kind: 'workbook', count: 1, state: 'failed',
        problem: 'nameConflict', message: 'A workbook with this name already exists.'}]};
      const mapped = params.datasourceBindings?.[0]?.targetLuid === 'r-orders';
      const orders = {name: 'Orders', luid: 'r-orders', project: 'Weekly'};
      return {ticket: mapped ? 'mapped-ticket' : 'original-ticket', groups: [{kind: 'workbook', count: 1,
        state: 'preview', dependencies: [{source: 'orders_internal_table', name: 'Orders', status: mapped ? 'mapped' : 'missing',
          candidates: [orders], target: mapped ? orders : undefined}]}]};
    }
    if (method === 'searchDatasources') return {items: [{name: params.name, luid: 'r-exact', project: 'Weekly'}]};
    if (method === 'preview')
      return {
        ticket: flags.previewOnly ? undefined : 'example-ticket',
        restriction: flags.previewOnly ? 'Site consent is disabled.' : undefined,
        groups: [{kind: 'workbook', count: params.keys.length, state: 'preview', result: {intent: params.action}}]
      };
    if (method === 'confirm' && flags.bindingFailure && params.ticket === 'original-ticket') {
      return {groups: [{kind: 'workbook', count: 1, state: 'pending', watching: true, operationId: 'op-missing-source'}]};
    }
    if (method === 'confirm')
      return {groups: [{kind: 'workbook', count: 1, state: 'pending', watching: true, operationId: 'op-example'}]};
    if (method === 'download') {
      const kinds = params.keys.map(key => key === remote.key ? 'workbook' : 'datasource');
      return {groups: kinds.map(kind => ({kind, count: 1, state: 'pending', watching: true, operationId: 'op-' + kind}))};
    }
    if (method === 'inspect') {
      if (params.id === 'op-missing-source') return {state: 'failed', problem: flags.bindingFailure,
        message: 'Tableau could not resolve a workbook data source.'};
      if (params.id === 'op-datasource') return {state: 'failed', message: 'The data source is unavailable.'};
      if (params.id === 'op-workbook') return {state: 'succeeded', items: [{
        state: 'succeeded', luid: 'r-sales', path: local.path, workspace: folder.id, name: remote.name
      }]};
      return {state: 'succeeded'};
    }
    if (method === 'open' && params.action === 'openMetadata')
      return {kind: 'workbook', project: 'Trading', site: 'Retail', tableauId: 'r-sales', sources: ['Orders'], file: 'sales.twb',
        server: 'https://example.org', portability: 'source-site-bound', dependenciesAcquired: true};
    if (method === 'open') return {message: 'Sent the workbook to Tableau Desktop.'};
    if (method === 'localLineage') return {root: 'root', complete: true, nodes: [
      {id: 'root', name: 'Weekly sales', kind: 'workbook'},
      {id: 'linked', name: 'Orders', kind: 'datasource'},
      {id: 'upstream', name: 'Regional Orders', kind: 'datasource'}
    ], edges: [
      {from: 'linked', to: 'root', relationship: 'upstream'},
      {from: 'upstream', to: 'linked', relationship: 'upstream'}
    ]};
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
    if (method === 'details') return {groups: [{name: 'Orders', fields: [
      {name: 'Product Name', table: 'Products', role: 'dimension', dataType: 'string'},
      {name: 'Margin', table: 'Orders', role: 'measure', type: 'CalculatedField', dataType: 'real',
        formula: 'SUM([Profit]) / SUM([Sales])', description: 'Profit as a share of sales', references: ['Profit', 'Sales']},
      {name: 'Private notes', folder: 'Reference', role: 'dimension', dataType: 'string', hidden: true}
    ]}]};
    throw new Error('unexpected ' + method);
  };
  return {log, flags, call};
}
async function visit(t, width, flags = {}) {
  const f = fixture();
  Object.assign(f.flags, flags);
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
  const projects = p.getByRole('tree', {name: 'Destination project'});
  await projects.getByRole('button', {name: 'Expand Trading'}).click();
  await projects.getByRole('treeitem', {name: 'Trading / Weekly'}).click();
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

test('a publish conflict can be renamed and a data source remap requires a new preview', async t => {
  const {p, log} = await visit(t, 355, {renameAndRemap: true});
  await p.getByRole('button', {name: 'Expand Authoring', exact: true}).click();
  await p.getByRole('button', {name: 'Expand Workbooks', exact: true}).click();
  await p.getByRole('button', {name: 'Weekly sales', exact: true}).click();
  await p.getByRole('button', {name: 'Upload…'}).click();
  await p.getByLabel('Destination site').selectOption('retail');
  const projects = p.getByRole('tree', {name: 'Destination project'});
  await p.getByRole('searchbox', {name: 'Filter projects'}).fill('weekly');
  await projects.getByRole('treeitem', {name: 'Trading / Weekly'}).click();
  await p.getByRole('button', {name: 'Preview', exact: true}).click();
  await p.getByRole('button', {name: 'Change publish name'}).click();
  await p.getByRole('textbox', {name: 'Publish as'}).fill('Weekly sales v2');
  await p.getByRole('button', {name: 'Preview', exact: true}).click();
  const confirm = p.getByRole('button', {name: 'Confirm upload'});
  await confirm.waitFor();
  await p.getByRole('button', {name: 'Map data sources', exact: true}).click();
  await p.getByLabel('Destination data source for Orders').selectOption('r-orders');
  assert.equal(await confirm.isEnabled(), false);
  assert.equal(await p.locator('#detail').evaluate(node => node.scrollWidth <= node.clientWidth), true);
  assert.ok(!log.some(([method]) => method === 'confirm'));
  await p.getByRole('button', {name: 'Update preview'}).click();
  await p.getByText('Mapped to Orders.', {exact: true}).waitFor();
  const actual = log.filter(([method]) => method === 'preview').at(-1)[1];
  assert.equal(actual.publishName, 'Weekly sales v2');
  assert.deepEqual(actual.datasourceBindings, [{source: 'orders_internal_table', targetLuid: 'r-orders'}]);
  await confirm.click();
  assert.deepEqual(log.filter(([method]) => method === 'confirm'), [['confirm', {ticket: 'mapped-ticket'}]]);
  await p.getByRole('heading', {name: 'Weekly sales v2', exact: true}).waitFor();
});

test('a binding failure opens recovery with the published name and searches only destination data sources', async t => {
  const {p, log} = await visit(t, 355, {bindingFailure: 'datasourceUnmapped'});
  await p.getByRole('button', {name: 'Expand Authoring', exact: true}).click();
  await p.getByRole('button', {name: 'Expand Workbooks', exact: true}).click();
  await p.getByRole('button', {name: 'Weekly sales', exact: true}).click();
  await p.getByRole('button', {name: 'Upload…'}).click();
  await p.getByLabel('Destination site').selectOption('retail');
  await p.getByRole('searchbox', {name: 'Filter projects'}).fill('weekly');
  await p.getByRole('treeitem', {name: 'Trading / Weekly'}).click();
  await p.getByRole('button', {name: 'Preview', exact: true}).click();
  const original = p.getByRole('button', {name: 'Confirm upload'});
  await original.waitFor();
  assert.equal(await p.getByRole('button', {name: 'Refresh destination inventory'}).count(), 0);
  assert.equal(await p.getByLabel('Destination data source for Orders').isVisible(), false);
  assert.ok(!log.some(([method]) => method === 'confirm'));
  await original.click();
  await p.getByText('Tableau could not resolve a workbook data source.').waitFor();
  await p.getByRole('button', {name: 'Review data source mappings'}).click();
  const filter = p.getByRole('searchbox', {name: 'Find a destination for Orders'});
  await filter.waitFor();
  assert.equal(await filter.inputValue(), 'Orders');
  assert.doesNotMatch(await p.locator('#detail').innerText(), /orders_internal_table/);
  assert.deepEqual(log.filter(([method]) => method === 'confirm'), [['confirm', {ticket: 'original-ticket'}]]);
  await filter.fill('Renamed Orders');
  await p.getByRole('button', {name: 'Find exact name on Tableau'}).click();
  const matches = p.getByLabel('Destination data source for Orders');
  await matches.getByRole('option', {name: /Renamed Orders/}).waitFor();
  assert.deepEqual(log.find(([method]) => method === 'searchDatasources'), ['searchDatasources', {id: 'retail', name: 'Renamed Orders'}]);
  assert.ok(!log.some(([method]) => method === 'refresh'));
});

test('bulk downloads run without preview and show named success and failure automatically', async t => {
  const {p, log} = await visit(t, 350);
  await p.getByRole('button', {name: 'Retail', exact: true}).click();
  await p.getByRole('button', {name: 'Download multiple items'}).click();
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
  assert.ok(!log.some(([method]) => method === 'preview' || method === 'confirm'));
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

test('expanding a workspace near the end of the inventory preserves the visible scroll position', async t => {
  const {p} = await visit(t, 500, {extraSites: 75});
  const directory = p.locator('#directory');
  const toggle = p.getByRole('button', {name: 'Expand Authoring', exact: true});
  await toggle.scrollIntoViewIfNeeded();
  const before = await directory.evaluate(node => node.scrollTop);
  assert.ok(before > 600);
  await toggle.click();
  await p.getByRole('button', {name: 'Expand Workbooks', exact: true}).waitFor();
  const after = await directory.evaluate(node => node.scrollTop);
  assert.ok(Math.abs(after - before) <= 20, `scroll changed from ${before} to ${after}`);
});

test('a named workspace can be created and opened from inventory', async t => {
  const {p, log} = await visit(t, 350);
  await p.getByRole('button', {name: 'New workspace', exact: true}).click();
  await p.getByRole('textbox', {name: 'Workspace name'}).fill('Sales review');
  await p.getByRole('button', {name: 'Create workspace', exact: true}).click();
  await p.getByRole('heading', {name: 'Sales review', exact: true}).waitFor();
  assert.deepEqual(log.filter(([method]) => method === 'createWorkspace'), [['createWorkspace', {name: 'Sales review'}]]);
});

test('action pills stay legible at Windows and Mac type sizes', async t => {
  for (const [platform, points] of [['Win32', 10], ['MacIntel', 12]]) {
    const {p} = await visit(t, 350);
    await p.addInitScript(value => Object.defineProperty(navigator, 'platform', {get: () => value}), platform);
    await p.reload();
    await p.getByRole('button', {name: 'Retail', exact: true}).click();
    const metrics = await p.getByRole('button', {name: 'Download multiple items'}).evaluate(button => {
      const css = getComputedStyle(button);
      return {
        height: button.getBoundingClientRect().height, radius: css.borderRadius,
        size: parseFloat(css.fontSize),
      };
    });
    assert.equal(metrics.height, 24);
    assert.ok(parseFloat(metrics.radius) >= metrics.height / 2);
    assert.ok(Math.abs(metrics.size - points * 96 / 72) < 0.01);
    await p.setViewportSize({width: 205, height: 600});
    assert.ok(await p.getByRole('button', {name: 'Download multiple items'}).evaluate(node => node.scrollWidth <= node.clientWidth));
    assert.ok(await p.locator('#detail').evaluate(node => node.scrollWidth <= node.clientWidth));
  }
});

test('site workbook shows lineage immediately and download preview preserves the chosen options', async t => {
  const {p, log, flags} = await visit(t, 350);
  await p.getByRole('button', {name: 'Expand Retail', exact: true}).click();
  await p.getByLabel('Filter items', {exact: true}).fill('Weekly sales');
  await p.getByRole('button', {name: 'Weekly sales', exact: true}).click();
  const detail = p.locator('#detail');
  await detail.getByText('r-sales', {exact: true}).waitFor();
  await detail.getByText('https://example.org', {exact: true}).waitFor();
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
  await detail.getByRole('button', {name: 'Download…'}).click();
  await p.getByLabel('Destination workspace').selectOption('spare');
  await p.getByRole('checkbox', {name: 'Include extracts'}).uncheck();
  await p.getByRole('checkbox', {name: 'Include referenced published data sources'}).check();
  await detail.getByRole('button', {name: 'Preview', exact: true}).click();
  await detail.getByText('Include extracts', {exact: true}).waitFor();
  await detail.getByText('Include referenced published data sources', {exact: true}).waitFor();
  await detail.getByRole('button', {name: 'Back to options'}).click();
  assert.equal(await p.getByLabel('Destination workspace').inputValue(), 'spare');
  assert.equal(await p.getByRole('checkbox', {name: 'Include extracts'}).isChecked(), false);
  assert.equal(await p.getByRole('checkbox', {name: 'Include referenced published data sources'}).isChecked(), true);
  assert.equal(log.some(([name]) => name === 'download'), false);
  await detail.getByRole('button', {name: 'Back to item'}).click();
  await graph.waitFor();
  flags.failure = true;
  await p.getByRole('button', {name: 'Inventory', exact: true}).click();
  await p.getByRole('button', {name: 'Weekly sales', exact: true}).click();
  await detail.getByRole('alert').filter({hasText: 'Lineage is unavailable'}).waitFor();
  flags.failure = false;
  await detail.getByRole('button', {name: 'Retry lineage'}).click();
  await graph.waitFor();
});

test('site Details shows grouped fields, calculated indicators and field descriptions', async t => {
  const {p, log} = await visit(t, 340);
  await p.getByRole('button', {name: 'Expand Retail', exact: true}).click();
  await p.getByLabel('Filter items', {exact: true}).fill('Weekly sales');
  await p.getByRole('button', {name: 'Weekly sales', exact: true}).click();
  const detail = p.locator('#detail');
  await detail.getByRole('button', {name: 'Details', exact: true}).click();
  await detail.getByRole('heading', {name: 'Fields', exact: true}).waitFor();
  assert.deepEqual(log.at(-1), ['details', {id: 'retail', key: 'remote-sales'}]);
  await detail.getByText('Margin', {exact: true}).click();
  await detail.getByText('SUM([Profit]) / SUM([Sales])', {exact: true}).waitFor();
  await detail.getByText('Profit as a share of sales', {exact: true}).waitFor();
  await detail.getByText('Calculated field', {exact: true}).waitFor();
  await detail.getByLabel('Filter fields').fill('private');
  await detail.getByText('Private notes', {exact: true}).waitFor();
  assert.equal(await detail.getByText('Product Name', {exact: true}).isVisible(), false);
  assert.ok(await detail.evaluate(n => n.scrollWidth <= n.clientWidth));
});

test('local metadata opens in the pane and returns to the selected workbook', async t => {
  const {p, log} = await visit(t, 350);
  await p.getByRole('button', {name: 'Expand Authoring'}).click();
  await p.getByRole('button', {name: 'Expand Workbooks'}).click();
  await p.getByRole('button', {name: 'Weekly sales', exact: true}).click();
  const detail = p.locator('#detail');
  const lineage = detail.getByRole('region', {name: 'Lineage', exact: true});
  await lineage.getByText('Source site', {exact: true}).waitFor();
  await lineage.getByText('retail', {exact: true}).waitFor();
  await lineage.getByRole('figure', {name: 'Lineage diagram'}).getByText('Regional Orders').waitFor();
  await p.getByRole('button', {name: 'Open metadata'}).click();
  await p.getByRole('heading', {name: 'Published data sources'}).waitFor();
  assert.match(await p.locator('#detail').innerText(), /Orders/);
  await detail.getByText('https://example.org', {exact: true}).waitFor();
  assert.deepEqual(log.at(-1), ['open', {action: 'openMetadata', source: 'workspace', id: 'authoring', keys: ['local-sales']}]);
  await p.getByRole('button', {name: 'Back to item'}).click();
  await p.getByRole('button', {name: 'Reveal folder'}).waitFor();
});
