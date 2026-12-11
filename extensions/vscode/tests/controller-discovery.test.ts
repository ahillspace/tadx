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
