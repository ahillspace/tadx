import assert from 'node:assert/strict';
import test from 'node:test';
import { setImmediate } from 'node:timers/promises';
import type { DeleteRequest } from '../src/model.js';
import { controllerHost } from './controller-host.js';

for (const event of ['no change', 'Activity selection', 'late inspection', 'panel close']) {
  test(`delete approval applies only to the displayed preview after ${event}`, async t => {
    const workspace = { name: 'work', default: true, available: true, manifestValid: true };
    const artifact = 'artifacts/workbook/Book';
    const executed: DeleteRequest[] = [];
    const prompts: string[] = [];
    let approve!: () => void;
    let finish!: () => void;
    const { controller, command, operationPanel, errors, information } = controllerHost({
      client: {
        workspaces: async () => [workspace],
        workspaceInventory: async () => ({ workspace, scanComplete: true, moreAvailable: false, warnings: [],
          artifacts: [{ id: 'book', kind: 'workbook', name: 'Book', state: 'dirty', path: artifact }] }),
        previewDelete: async () => ({ status: 'preview' }),
        deleteArtifact: async request => { executed.push(request); return { status: 'deleted' }; },
        inspectOperation: () => new Promise(resolve => { finish = () => resolve({ status: 'running' }); }),
      },
      window: {
        showWarningMessage(message: string, first: unknown) {
          prompts.push(message);
          if (first !== 'Run') return 'Include local changes';
          return new Promise(resolve => { approve = () => resolve('Run'); });
        },
      },
    });
    t.after(() => controller.dispose());
    await controller.ready;
    const previous = { key: 'previous', title: 'Previous result', summary: 'Other artifact', startedAt: 'earlier', state: 'unknown' as const,
      operationId: event === 'late inspection' ? 'receipt' : undefined };
    controller.operations.entries.push(previous);
    const inspection = previous.operationId ? command('inspectOperation', previous.key) : undefined;
    await setImmediate();
    if (inspection) assert.equal(typeof finish, 'function');
    const deletion = command('delete', controller.getSnapshot().artifacts[0]!.key);
    await setImmediate();
    assert.equal(operationPanel.displayed?.state, 'preview');
    assert.equal(typeof approve, 'function');
    if (inspection) { finish(); await inspection; }
    else if (event === 'Activity selection') await command('inspectOperation', previous.key);
    else if (event === 'panel close') operationPanel.close();
    if (inspection || event === 'Activity selection') assert.equal(operationPanel.displayed?.title, previous.title);
    approve();
    await deletion;
    assert.deepEqual(executed, event === 'no change' ? [{ workspace: workspace.name, artifact, force: true }] : []);
    assert.equal(controller.operations.busy, false);
    if (event !== 'no change') assert.match(information[0]!, /preview was closed or replaced/);
    assert.equal(prompts.length, 2);
    assert.match(prompts[0]!, /contains local changes/);
    assert.ok(prompts[1]!.includes(`${workspace.name} / ${artifact}`));
    assert.match(prompts[1]!, /Local changes are also removed/);
    if (!inspection) { await command('inspectOperation', previous.key); assert.equal(operationPanel.displayed?.title, previous.title); }
    assert.deepEqual(errors, []);
  });
}

for (const [choice, expected] of [
  ['decline changes', ['preview', 'include changes']],
  ['cancel pending consent', ['preview', 'include changes']],
  ['cancel run', ['preview', 'include changes', 'forced preview', 'confirm']],
  ['run', ['preview', 'include changes', 'forced preview', 'confirm', 'forced delete']],
  ['clean', ['preview', 'confirm', 'delete']],
] as const) {
  test(`delete checks the CLI preview for extra files despite clean inventory: ${choice}`, async t => {
    const workspace = { name: 'work', default: true, available: true, manifestValid: true };
    const artifact = 'artifacts/workbook/Book';
    const dirty = choice !== 'clean';
    const calls: string[] = [];
    let include!: () => void;
    const { controller, command, operationPanel, errors } = controllerHost({
      client: {
        workspaces: async () => [workspace],
        workspaceInventory: async () => ({ workspace, scanComplete: true, moreAvailable: false, warnings: [],
          artifacts: [{ id: 'book', kind: 'workbook', name: 'Book', state: 'clean', path: artifact }] }),
        previewDelete: async request => {
          calls.push(request.force ? 'forced preview' : 'preview');
          return { plan: { dirty, force: !!request.force } };
        },
        deleteArtifact: async request => {
          calls.push(request.force ? 'forced delete' : 'delete');
          assert.deepEqual(request, { workspace: workspace.name, artifact, force: dirty });
          return { status: 'deleted' };
        },
      },
      window: {
        showWarningMessage(message: string, first: unknown) {
          if (first !== 'Run') {
            calls.push('include changes');
            if (choice === 'cancel pending consent') return new Promise(resolve => { include = () => resolve('Include local changes'); });
            return choice === 'decline changes' ? undefined : 'Include local changes';
          }
          calls.push('confirm');
          assert.equal(message.includes('Local changes are also removed.'), dirty);
          assert.deepEqual(JSON.parse(operationPanel.displayed!.details!), { plan: { dirty, force: dirty } });
          return choice === 'cancel run' ? 'Cancel' : 'Run';
        },
      },
    });
    t.after(() => controller.dispose());
    await controller.ready;
    const deletion = command('delete', controller.getSnapshot().artifacts[0]!.key);
    if (choice === 'cancel pending consent') {
      await setImmediate();
      controller.operations.cancel();
      await setImmediate();
      assert.equal(controller.operations.busy, false);
      include();
      await setImmediate();
    }
    await deletion;
    assert.deepEqual(calls, expected);
    assert.deepEqual(errors, []);
    assert.equal(controller.operations.busy, false);
  });
}
