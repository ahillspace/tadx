import assert from 'node:assert/strict';
import test from 'node:test';
import type * as VSCode from 'vscode';
import { Inventory } from '../src/inventory.js';
import { PanelManager, type PanelArtifact, type PanelSnapshot } from '../src/panels.js';

function panelHarness() {
  const panels = new Map<string, { title: string }>();
  const messages = new Map<string, Record<string, unknown>[]>();
  const receivers = new Map<string, (message: unknown) => Promise<void>>();
  const uri = { toString: () => 'fixture:/media' };
  const api = {
    Uri: { joinPath: () => uri }, ViewColumn: { Active: 1 },
    window: { createWebviewPanel: (kind: string) => {
      const sent: Record<string, unknown>[] = [];
      messages.set(kind, sent);
      const panel = { title: '', reveal() {}, dispose() {}, onDidDispose() {}, webview: {
        cspSource: 'fixture:', html: '', asWebviewUri: () => uri,
        postMessage: (message: Record<string, unknown>) => { sent.push(message); return Promise.resolve(true); },
        onDidReceiveMessage: (listener: (message: unknown) => Promise<void>) => {
          receivers.set(kind, listener); return { dispose() {} };
        },
      } };
      panels.set(kind, panel);
      return panel;
    } },
  } as unknown as typeof VSCode;
  const requests: unknown[] = [];
  const manager = new PanelManager(api, uri as VSCode.Uri, request => { requests.push(request); });
  return { manager, panels, messages, receivers, requests };
}

function largeSnapshot(): PanelSnapshot {
  const artifacts: PanelArtifact[] = Array.from({ length: 10_000 }, (_, index) => ({
    key: `row-${index}`, name: `Workbook ${index}`, kind: 'workbook', sourceKind: 'sites',
    sourceId: index % 2 ? 'other' : 'selected', location: 'Department/Operations',
    actions: ['download', 'openRemote'], metadata: [{ label: 'Observation', value: 'Synthetic cached inventory' }],
  }));
  artifacts[0]!.relatedKeys = ['row-2'];
  return { sources: { sites: [{ id: 'selected', label: 'Selected' }, { id: 'other', label: 'Other' }], workspaces: [] }, artifacts };
}

test('panels receive only their selected inventory projection and busy updates carry no rows', async () => {
  const { manager, messages, receivers } = panelHarness();
  const snapshot = largeSnapshot();
  manager.update(snapshot);
  manager.showArtifact('row-0');
  manager.showInventory('sites', 'selected');
  await receivers.get('tadx.inventory')!({ type: 'ready' });
  manager.showOperation({ title: 'Download', state: 'pending', summary: 'Accepted operation', details: 'Retained result '.repeat(10_000) });
  manager.showArtifact('row-0');
  manager.showInventory('sites', 'selected');
  const latest = (view: string): Record<string, unknown> => messages.get(`tadx.${view}`)!.at(-1)!;
  const rows = (view: string): PanelArtifact[] => (latest(view).snapshot as PanelSnapshot).artifacts;
  assert.equal(rows('artifact').length, 2);
  assert.deepEqual(rows('artifact').map(row => row.key), ['row-0', 'row-2']);
  assert.equal(rows('inventory').length, 5_000);
  assert.equal(rows('inventory').every(row => row.sourceId === 'selected'), true);
  assert.equal(rows('operation').length, 0);
  assert.equal('operation' in latest('artifact'), false);
  assert.equal('operation' in latest('inventory'), false);
  assert.equal('artifactKey' in latest('operation'), false);
  assert.equal('inventorySource' in latest('operation'), false);

  manager.update({ ...snapshot, busy: true });
  const status = ['artifact', 'inventory', 'operation'].map(latest);
  const bytes = status.reduce((sum, value) => sum + Buffer.byteLength(JSON.stringify(value)), 0);
  console.log(`Busy-only update across three panels: ${bytes} bytes`);
  assert.equal(status.every(value => value.type === 'status' && value.busy === true && !('snapshot' in value)), true);
  assert.ok(bytes < 1_000, `busy update transferred ${bytes} bytes`);
  manager.dispose();
});

test('projected views still validate actions against the full current host inventory', async () => {
  const { manager, receivers, messages, requests } = panelHarness();
  const snapshot = largeSnapshot();
  manager.update(snapshot);
  manager.showInventory('sites', 'selected');
  const receive = receivers.get('tadx.inventory')!;
  await receive({ type: 'ready' });
  await receive({ type: 'action', action: 'selectSource', sourceKind: 'sites', sourceId: 'other' });
  const message = messages.get('tadx.inventory')!.at(-1)!;
  assert.equal((message.snapshot as PanelSnapshot).artifacts.every(row => row.sourceId === 'other'), true);
  assert.deepEqual(requests, [{ action: 'selectSource', sourceKind: 'sites', sourceId: 'other' }]);
  manager.update({ ...snapshot, artifacts: snapshot.artifacts.filter(row => row.key !== 'row-1') });
  await receive({ type: 'action', action: 'download', keys: ['row-1'] });
  assert.equal(requests.length, 1);
  assert.equal(messages.get('tadx.inventory')!.at(-1)!.type, 'error');
  manager.dispose();
});

test('Bulk Actions publishes the latest source and rows once on ready, then reveals immediately', async () => {
  const { manager, messages, receivers } = panelHarness();
  const snapshot = largeSnapshot();
  manager.update(snapshot);
  manager.showInventory('sites', 'selected');
  const sent = messages.get('tadx.inventory')!;
  const receive = receivers.get('tadx.inventory')!;
  manager.showInventory('sites', 'other');
  manager.update({ ...snapshot, artifacts: snapshot.artifacts.slice(0, 2) });
  assert.equal(sent.length, 0);
  await receive({ type: 'ready', sourceKind: 'sites', sourceId: 'selected' });
  assert.equal(sent.length, 1);
  assert.deepEqual(sent[0]!.inventorySource, { sourceKind: 'sites', sourceId: 'other' });
  assert.deepEqual((sent[0]!.snapshot as PanelSnapshot).artifacts, [snapshot.artifacts[1]]);

  manager.showInventory('sites', 'selected');
  assert.equal(sent.length, 2);
  assert.equal(sent[1]!.reveal, true);
  assert.deepEqual((sent[1]!.snapshot as PanelSnapshot).artifacts, [snapshot.artifacts[0]]);
  await receive({ type: 'ready', sourceKind: 'sites', sourceId: 'other' });
  assert.equal(sent.length, 3);
  assert.deepEqual(sent[2]!.inventorySource, { sourceKind: 'sites', sourceId: 'selected' });
  manager.dispose();
});

test('artifact tab and details follow the exact key through rename and removal', () => {
  const { manager, panels, messages } = panelHarness();
  const snapshot = largeSnapshot();
  const selected = snapshot.artifacts[0]!;
  manager.update(snapshot);
  manager.showArtifact(selected.key);
  const panel = panels.get('tadx.artifact')!;
  const sent = messages.get('tadx.artifact')!;
  assert.equal(panel.title, selected.name);
  const renamed = { ...selected, name: 'Renamed' };
  manager.update({ ...snapshot, artifacts: [renamed] });
  assert.equal(panel.title, renamed.name);
  assert.deepEqual((sent.at(-1)!.snapshot as PanelSnapshot).artifacts, [renamed]);
  manager.update({ ...snapshot, artifacts: [] });
  assert.equal(panel.title, 'Artifact unavailable');
  assert.equal(sent.at(-1)!.artifactKey, selected.key);
  assert.deepEqual((sent.at(-1)!.snapshot as PanelSnapshot).artifacts, []);
  manager.dispose();
});

test('Bulk Actions projects the loaded site after discovery recovers', async t => {
  const { manager, messages, receivers } = panelHarness();
  let unavailable = false;
  const inventory = new Inventory({
    environments: async () => {
      if (unavailable) throw new Error('Discovery failed');
      return [{ alias: 'first', default: true }, { alias: 'chosen', default: false }];
    },
    siteInventory: async environment => ({ environment, projects: [], complete: true, warnings: [],
      artifacts: [{ id: 'book', kind: 'workbook', name: environment, projectId: 'project' }],
      cache: { status: 'current', complete: true, stale: false, coverage: [], warnings: [] } }),
    workspaces: async () => [],
    workspaceInventory: async () => assert.fail('Unexpected workspace read'),
  }, { site: 'chosen' });
  t.after(() => { manager.dispose(); inventory.dispose(); });
  inventory.onChange(() => manager.update(inventory.snapshot()));
  await inventory.refresh();
  manager.showInventory('sites', 'chosen');
  await receivers.get('tadx.inventory')!({ type: 'ready' });
  const latest = () => messages.get('tadx.inventory')!.filter(message => message.type === 'state').at(-1)!;
  unavailable = true;
  await inventory.refresh();
  assert.deepEqual((latest().snapshot as PanelSnapshot).artifacts, []);
  unavailable = false;
  await inventory.refresh();
  assert.deepEqual(latest().inventorySource, { sourceKind: 'sites', sourceId: 'chosen' });
  assert.deepEqual((latest().snapshot as PanelSnapshot).artifacts.map(row => row.sourceId), ['chosen']);
});

test('Bulk Actions can switch to an empty mode without requesting an inventory read', async () => {
  const { manager, messages, receivers, requests } = panelHarness();
  const workspace = { id: 'work', label: 'Work' };
  manager.update({ sources: { sites: [], workspaces: [workspace] }, artifacts: [] });
  manager.showInventory('workspaces', workspace.id);
  const receive = receivers.get('tadx.inventory')!;
  await receive({ type: 'ready' });
  await receive({ type: 'selectMode', sourceKind: 'sites' });
  const latest = () => messages.get('tadx.inventory')!.at(-1)!;
  assert.deepEqual(latest().inventorySource, { sourceKind: 'sites', sourceId: undefined });
  assert.deepEqual(requests, []);

  const snapshot = largeSnapshot();
  snapshot.sources.sites[1]!.selected = true;
  snapshot.sources.workspaces.push(workspace);
  manager.update(snapshot);
  assert.deepEqual(latest().inventorySource, { sourceKind: 'sites', sourceId: 'other' });
  assert.equal((latest().snapshot as PanelSnapshot).artifacts[0]!.sourceId, 'other');
  manager.dispose();
});
