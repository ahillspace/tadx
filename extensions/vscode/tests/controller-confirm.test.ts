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
