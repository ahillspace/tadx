import assert from 'node:assert/strict';
import test, { type TestContext } from 'node:test';
import { controllerHost } from './controller-host.js';
import { pickFirst } from './controller-pick.js';

async function uploadHost(t: TestContext) {
  const calls: string[] = [];
  const workspace = { name: 'work', default: true, available: true, manifestValid: true };
  const scenario = { statusPending: undefined as Promise<void> | undefined, failure: '', empty: false, afterRefresh: '', confirm: false };
  const host = controllerHost({
    window: {
      createQuickPick: pickFirst,
      showWarningMessage: async () => scenario.confirm ? 'Run' : 'Cancel',
      showInformationMessage: async (message: string) => { calls.push(message); return 'Refresh Site Cache'; },
    },
    client: {
      checkCompatibility: async () => ({ version: 'fixture', issues: [], capabilities: new Map() }),
      environments: async () => ['dev', 'other'].map(alias => ({ alias, default: false })),
      workspaces: async () => [workspace],
      workspaceInventory: async () => ({ workspace, scanComplete: true, moreAvailable: false, warnings: [],
        artifacts: [{ kind: 'flow', name: 'Sample', id: 'flow', path: 'flows/sample', state: 'clean' }] }),
      refreshCache: async () => {
        calls.push('refresh');
        scenario.empty = false;
        scenario.failure = scenario.afterRefresh;
        return {};
      },
      mutationStatus: async environment => { calls.push('consent'); return { sites: [{ environment, enabled: true }] }; },
      previewUpload: async request => {
        calls.push('preview ' + request.projectId);
        if (scenario.failure === 'preview') throw new Error('Preview failed.');
        return {};
      },
      upload: async request => {
        calls.push('submit ' + request.projectId);
        return { status: 'accepted', operation_id: 'receipt' };
      },
    },
    runner: async (_, args) => {
      const kind = args[1]!;
      calls.push(kind);
      if (kind === 'status') await scenario.statusPending;
      if (scenario.failure === 'uninitialized') {
        if (kind === 'status') return { exitCode: 0, stdout: JSON.stringify({ status: 'uninitialized' }), stderr: '' };
        return { exitCode: 1, stdout: JSON.stringify({ error: { id: 'cache.uninitialized', summary: 'No cache.' } }), stderr: '' };
      }
      if (scenario.failure === kind) throw new Error(kind + ' failed.');
      const document = kind === 'status' ? { status: 'current', generation: { complete: true, stale: false } }
        : { page: { more_available: false }, source: { mode: 'cache', coverage: 'complete', stale: false },
          [kind + 's']: kind === 'project' && !scenario.empty ? [{ luid: 'p1', name: 'Project', parent_luid: '' }] : [] };
      return { exitCode: 0, stdout: JSON.stringify(document), stderr: '' };
    },
  });
  t.after(() => host.controller.dispose());
  host.controller.panels.showOperation = () => {};
  await host.controller.ready;
  const key = host.controller.getSnapshot().artifacts[0]!.key;
  return { ...host, calls, scenario, upload: () => host.command('upload', key) };
}

const read = ['status', 'project', 'workbook', 'datasource', 'flow'];
const refresh = [...read, 'No destination projects are cached for this site.', 'refresh', ...read];

for (const failure of ['status', 'project']) {
  test('upload reports a failed ' + failure + ' read with or without prior projects', async t => {
    const { controller, upload, scenario, calls, errors } = await uploadHost(t);
    scenario.failure = failure;
    await upload();
    assert.deepEqual(calls, read);
    assert.match(errors[0]!, new RegExp(failure + ' failed'));
    scenario.failure = '';
    await controller.inventory.loadSite('dev', true);
    calls.length = 0;
    scenario.failure = failure;
    await upload();
    assert.deepEqual(calls, read);
    assert.match(errors[1]!, new RegExp(failure + ' failed'));
  });
}

test('upload offers refresh when the CLI reports an uninitialized cache', async t => {
  const { upload, scenario, calls, errors } = await uploadHost(t);
  scenario.failure = 'uninitialized';
  await upload();
  assert.deepEqual(calls, [...refresh, 'consent', 'preview p1']);
  assert.deepEqual(errors, []);
});

test('a superseded upload read cannot select projects from a competing refresh', async t => {
  const { controller, upload, scenario, calls, errors } = await uploadHost(t);
  let release!: () => void;
  scenario.statusPending = new Promise<void>(resolve => { release = resolve; });
  const pending = upload();
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(calls, read);
  scenario.statusPending = undefined;
  await controller.inventory.loadSite('dev', true);
  release();
  await pending;
  assert.deepEqual(calls, [...read, ...read]);
  assert.match(errors[0]!, /superseded/);
});

test('upload uses the refresh reread and reports its failure before preview', async t => {
  const { upload, scenario, calls, errors } = await uploadHost(t);
  scenario.empty = true;
  scenario.afterRefresh = 'project';
  await upload();
  assert.deepEqual(calls, refresh);
  assert.match(errors[0]!, /project failed/);
  calls.length = 0;
  scenario.failure = '';
  scenario.empty = true;
  scenario.afterRefresh = 'flow';
  await upload();
  assert.deepEqual(calls, [...refresh, 'consent', 'preview p1']);
  assert.equal(errors.length, 1);
});

for (const outcome of ['decline', 'preview', 'accept']) {
  test('upload reads inventory once on ' + outcome, async t => {
    const { controller, upload, scenario, calls, errors } = await uploadHost(t);
    scenario.failure = outcome;
    scenario.confirm = outcome === 'accept';
    await upload();
    assert.deepEqual(calls, [...read, 'consent', 'preview p1', ...(scenario.confirm ? ['submit p1'] : [])]);
    assert.deepEqual(errors, outcome === 'preview' ? ['Preview failed.'] : []);
    if (scenario.confirm) assert.equal(controller.operations.entries[0]?.operationId, 'receipt');
  });
}
