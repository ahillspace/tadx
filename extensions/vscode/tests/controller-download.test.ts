import assert from 'node:assert/strict';
import test from 'node:test';
import { TadxError } from '../src/cli.js';
import { controllerHost } from './controller-host.js';
import { pickFirst } from './controller-pick.js';

const submitted = ['preview workbook', 'submit workbook', 'scan work'];
for (const { outcome, expected, error, bulk } of [
  { outcome: 'declined confirmation', expected: ['preview workbook'] },
  { outcome: 'canceled preview', expected: ['preview workbook'] },
  { outcome: 'preview error', expected: ['preview workbook'], error: 'Preview failed.' },
  { outcome: 'accepted submission', expected: submitted },
  { outcome: 'timeout', expected: submitted, error: 'Timed out.' },
  { outcome: 'mixed failure', bulk: true, expected: ['preview workbook', 'preview flow', 'submit workbook', 'submit flow', 'scan work'] },
  { outcome: 'cancel after first', bulk: true, expected: ['preview workbook', 'preview flow', 'submit workbook', 'scan work'] },
]) {
  test('download workspace scans - ' + outcome, async t => {
    const calls: string[] = [];
    const workspace = { name: 'work', default: true, available: true, manifestValid: true };
    const host = controllerHost({
      window: {
        createQuickPick: pickFirst,
        showQuickPick: async () => [],
        showWarningMessage: async () => outcome === 'declined confirmation' ? 'Cancel' : 'Run',
      },
      client: {
        environments: async () => [{ alias: 'dev', default: true }],
        workspaces: async () => [workspace],
        workspaceInventory: async name => {
          calls.push('scan ' + name);
          return { workspace, artifacts: [], scanComplete: true, moreAvailable: false, warnings: [] };
        },
        siteInventory: async environment => ({ environment, projects: [], complete: true, warnings: [],
          cache: { status: 'current', complete: true, stale: false, coverage: [], warnings: [] },
          artifacts: [{ kind: 'workbook', name: 'Report', id: 'w', projectId: 'p' }, { kind: 'flow', name: 'Flow', id: 'f', projectId: 'p' }] }),
        previewDownload: async request => {
          calls.push('preview ' + request.kind);
          if (outcome === 'preview error') throw new Error('Preview failed.');
          if (outcome === 'canceled preview') host.controller.operations.cancel();
          return { status: 'preview' };
        },
        download: async request => {
          calls.push('submit ' + request.kind);
          if (outcome === 'timeout') throw new TadxError('Timed out.', 'timeout');
          if (outcome === 'cancel after first') host.controller.operations.cancel();
          return { status: request.kind === 'flow' ? 'failed' : 'started', operation_id: request.kind };
        },
      },
    });
    t.after(() => host.controller.dispose());
    await host.controller.ready;
    assert.deepEqual(calls, ['scan work']);
    calls.length = 0;
    const keys = host.controller.getSnapshot().artifacts.map(row => row.key);
    if (bulk) await host.controller.panels['onRequest']({ action: 'download', keys });
    else await host.command('download', keys[0]);
    assert.deepEqual(calls, expected);
    assert.deepEqual(host.errors, error ? [error] : []);
  });
}

test('workspace save failures warn without losing an accepted download in Activity', async t => {
  const warnings: string[] = [];
  const host = controllerHost({
    window: { showWarningMessage: async (message: string) => {
      if (message.includes('select Run')) return 'Run';
      if (message.includes('Activity')) assert.equal(host.controller.operations.entries[0]?.operationId, 'receipt');
      warnings.push(message);
    } },
    client: {
      previewDownload: async () => ({ status: 'preview' }),
      download: async () => ({ status: 'started', operation_id: 'receipt' }),
    },
  });
  t.after(() => host.controller.dispose());
  await host.controller.ready;
  t.mock.method(host.state, 'set', () => { throw new Error('Storage unavailable'); });
  await host.controller.operations.download({ environment: 'dev', workspace: 'work', overwrite: false,
    items: [{ kind: 'flow', id: 'f' }] });
  assert.equal(host.controller.operations.entries[0]?.operationId, 'receipt');
  assert.equal(host.controller.operations.entries[0]?.state, 'pending');
  assert.equal(warnings.filter(text => /selection/i.test(text)).length, 1);
  assert.equal(warnings.filter(text => /operation.*Activity.*reload/i.test(text)).length, 1);
});
