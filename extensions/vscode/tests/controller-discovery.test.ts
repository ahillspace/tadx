import assert from 'node:assert/strict';
import test from 'node:test';
import { controllerHost } from './controller-host.js';

test('failed workspace discovery blocks selection and bulk actions without losing the choice on restart', async t => {
  const selection = { site: undefined, workspace: 'review' };
  const state = new Map<string, unknown>([['selection', selection]]);
  const workspaces = ['work', 'review'].map(name => ({ name, default: name === 'work', available: true, manifestValid: true }));
  let failed = false;
  const scans: string[] = [];
  const start = () => controllerHost({ state, client: {
    workspaces: async () => {
      if (failed) throw new Error('Workspace listing failed.');
      return workspaces;
    },
    workspaceInventory: async name => {
      scans.push(name);
      return { workspace: workspaces.find(item => item.name === name)!, artifacts: [], scanComplete: true, moreAvailable: false, warnings: [] };
    },
  } });
  const host = start();
  await host.controller.ready;
  failed = true;
  await host.command('refresh');
  await host.command('chooseWorkspace');
  await host.command('openWorkspaceBulkActions');
  assert.deepEqual(scans, ['review']);
  assert.deepEqual(host.controller.getSnapshot().sources.workspaces, []);
  assert.deepEqual(state.get('selection'), selection);
  assert.deepEqual(host.information, []);
  assert.equal(host.errors.length, 2);
  for (const error of host.errors) assert.match(error, /Workspace listing failed.*reload inventory/i);
  host.controller.dispose();

  const restarted = start();
  t.after(() => restarted.controller.dispose());
  await restarted.controller.ready;
  failed = false;
  await restarted.command('refresh');
  assert.deepEqual(scans, ['review', 'review']);
  assert.deepEqual(state.get('selection'), selection);
  workspaces.pop();
  await restarted.command('refresh');
  assert.equal(scans.at(-1), 'work');
  assert.deepEqual(state.get('selection'), { site: undefined, workspace: 'work' });
  workspaces.pop();
  await restarted.command('refresh');
  await restarted.command('chooseWorkspace');
  assert.match(restarted.information[0] ?? '', /Create or register/);
  assert.deepEqual(state.get('selection'), { site: undefined, workspace: undefined });
});

test('failed site discovery blocks upload and cache refresh before opening a site picker', async t => {
  const workspace = { name: 'work', default: true, available: true, manifestValid: true };
  let picks = 0;
  const host = controllerHost({
    window: { createQuickPick: () => { picks++; throw new Error('Unexpected site picker'); } },
    client: {
      environments: async () => { throw new Error('Site listing failed.'); },
      workspaces: async () => [workspace],
      workspaceInventory: async () => ({ workspace, scanComplete: true, moreAvailable: false, warnings: [],
        artifacts: [{ kind: 'flow', name: 'Sample', id: 'flow', path: 'flows/sample', state: 'clean' }] }),
    },
  });
  t.after(() => host.controller.dispose());
  await host.controller.ready;
  await host.command('upload', host.controller.getSnapshot().artifacts[0]!.key);
  await host.command('refreshCache');
  assert.equal(picks, 0);
  assert.equal(host.errors.length, 2);
  for (const error of host.errors) assert.match(error, /Site listing failed.*reload inventory/i);
});
