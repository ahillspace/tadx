import assert from 'node:assert/strict';
import { mkdir, mkdtemp, realpath, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import test, { type TestContext } from 'node:test';
import { localArtifactKey, type RemoteArtifact } from '../src/model.js';
import { controllerHost } from './controller-host.js';

const serverUrl = 'https://tableau.example.test';
const webpageUrl = serverUrl + '/#/datasources/42';
const remote: RemoteArtifact[] = [
  { id: '1', kind: 'workbook', name: 'Report', projectId: 'p' },
  { id: '42', kind: 'datasource', name: 'Data', projectId: 'p', webpageUrl },
  { id: '2', kind: 'flow', name: 'Flow', projectId: 'p' },
];

function remoteHost(artifacts: RemoteArtifact[], openExternal: (url: URL) => Promise<boolean>, choose = true) {
  const picks: string[][] = [];
  const host = controllerHost({
    client: {
      environments: async () => [{ alias: 'dev', default: true, serverUrl }],
      siteInventory: async environment => ({ environment, projects: [], artifacts, complete: true, warnings: [],
        cache: { status: 'current', complete: true, stale: false, coverage: [], warnings: [] } }),
    },
    window: { showQuickPick: async (items: { label: string }[]) => {
      picks.push(items.map(item => item.label));
      return choose ? items[0] : undefined;
    } },
    env: { openExternal },
  });
  return { ...host, picks };
}

test('Open in Tableau offers only linked artifacts and cancellation preserves all download choices', async t => {
  const opened: string[] = [];
  const rows = [...remote];
  const host = remoteHost(rows, async url => { opened.push(url.href); return true; }, false);
  t.after(() => host.controller.dispose());
  await host.command('openRemote');
  await host.command('download');
  assert.deepEqual(host.picks, [['Data'], ['Report', 'Data', 'Flow']]);
  rows.splice(1, 1);
  await host.command('refresh');
  await host.command('openRemote');
  assert.deepEqual(host.picks[2], []);
  assert.deepEqual(opened, []);
  assert.deepEqual(host.errors, []);
});

test('Open in Tableau reports a failed browser launch once and still checks URL origin', async t => {
  const opened: string[] = [];
  const linked = { ...remote[1]! };
  const host = remoteHost([linked], async url => {
    opened.push(url.href);
    if (opened.length === 3) throw new Error('Launch rejected');
    return opened.length === 1;
  });
  t.after(() => host.controller.dispose());
  await host.command('openRemote');
  assert.deepEqual(host.errors, []);
  await host.command('openRemote');
  assert.equal(host.errors.length, 1);
  assert.match(host.errors[0]!, /browser/);
  await host.command('openRemote');
  assert.equal(host.errors[1], 'Launch rejected');
  linked.webpageUrl = 'https://other.example.test/path';
  await host.command('refresh');
  await host.command('openRemote');
  assert.match(host.errors[2]!, /does not belong/);
  assert.deepEqual(opened, [webpageUrl, webpageUrl, webpageUrl]);
});

async function localHost(t: TestContext) {
  const root = await realpath(await mkdtemp(path.join(tmpdir(), 'tadx-open-')));
  t.after(() => rm(root, { recursive: true, force: true }));
  const workspace = { name: 'work', root, available: true, default: true, manifestValid: true };
  const folder = path.join(root, 'copy');
  await mkdir(folder);
  await writeFile(path.join(folder, 'payload.json'), '{}');
  await writeFile(path.join(folder, 'metadata.json'), '{}');
  const copy = { kind: 'pulse-definition', name: 'Copy', id: '1', path: 'copy', canonicalPath: 'copy/payload.json', state: 'dirty' };
  const invalid = { ...copy, name: 'Invalid', id: '2', path: 'missing', state: 'invalid' };
  const calls: string[][] = [], picks: string[][] = [];
  let inFolder = true;
  const host = controllerHost({
    client: {
      workspaces: async () => [workspace],
      workspaceInventory: async () => ({ workspace, artifacts: [invalid, { ...copy }], scanComplete: true, moreAvailable: false, warnings: [] }),
    },
    window: { showQuickPick: async (items: { label: string }[]) => {
      picks.push(items.map(item => item.label));
      return items[0];
    } },
    workspace: { getWorkspaceFolder: () => inFolder ? workspace : undefined },
    commands: { executeCommand: async (id: string, uri: { fsPath: string }) => calls.push([id, uri.fsPath]) },
  });
  t.after(() => host.controller.dispose());
  return { host, copy, invalid, folder, calls, picks, closeFolder: () => { inFolder = false; } };
}

test('Local pickers and direct commands honor the current actions, including after a rescan', async t => {
  const { host, copy, invalid, picks, calls, folder } = await localHost(t);
  for (const action of ['openPayload', 'openMetadata']) {
    if (action === 'openMetadata') {
      copy.state = 'clean';
      await host.command('refresh');
    }
    await host.command(action);
    await host.command(action, { key: localArtifactKey('work', invalid) });
  }
  assert.deepEqual(picks, [['Copy'], ['Copy']]);
  const key = localArtifactKey('work', copy);
  copy.state = 'invalid';
  await host.command('refresh');
  await host.command('openPayload', key);
  assert.equal(host.errors.length, 3);
  for (const error of host.errors) assert.match(error, /unavailable/);
  assert.deepEqual(calls, [
    ['vscode.open', path.join(folder, 'payload.json')],
    ['vscode.open', path.join(folder, 'metadata.json')],
  ]);
});

test('Reveal selects a folder in Explorer or explains how to open an external folder', async t => {
  const { host, copy, folder, calls, closeFolder } = await localHost(t);
  const key = localArtifactKey('work', copy);
  await host.command('reveal', key);
  closeFolder();
  await host.command('reveal', key);
  assert.equal(host.information.length, 1);
  assert.match(host.information[0]!, /Open Folder/);
  assert.ok(host.information[0]!.includes(folder));
  assert.deepEqual(calls, [['revealInExplorer', folder]]);
  assert.deepEqual(host.errors, []);
  await rm(folder, { recursive: true });
  await host.command('reveal', key);
  assert.equal(host.errors.length, 1);
  assert.equal(host.information.length, 1);
  assert.equal(calls.length, 1);
});
