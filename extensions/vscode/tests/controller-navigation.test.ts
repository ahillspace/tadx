import assert from 'node:assert/strict';
import test from 'node:test';
import { setImmediate } from 'node:timers/promises';
import type { PanelSnapshot } from '../src/panels.js';
import { controllerHost } from './controller-host.js';

for (const navigation of ['site command', 'workspace command', 'panel selection']) {
  test(`late site open preserves a newer Bulk Actions ${navigation}`, async t => {
    let release!: () => void;
    const pending = new Promise<void>(resolve => { release = resolve; });
    const workspace = { name: 'work', default: true, available: true, manifestValid: true };
    const reads: string[] = [];
    const states: { inventorySource: { sourceId: string }; snapshot: PanelSnapshot; reveal: boolean }[] = [];
    let receive!: (message: unknown) => Promise<void>;
    let panels = 0;
    const { command, controller, errors } = controllerHost({
      window: { createWebviewPanel: () => {
        panels++;
        return { dispose() {}, reveal() {}, onDidDispose() {}, webview: {
          cspSource: 'fixture:', asWebviewUri: () => 'fixture:/media',
          postMessage(message: typeof states[number] & { type: string }) { if (message.type === 'state') states.push(message); },
          onDidReceiveMessage(listener: typeof receive) { receive = listener; return { dispose() {} }; },
        } };
      } },
      client: {
        environments: async () => [{ alias: 'slow', default: false }, { alias: 'cached', default: true }],
        siteInventory: async environment => {
          reads.push(environment);
          if (environment === 'slow') await pending;
          return { environment, projects: [], complete: true, warnings: [],
            artifacts: [{ id: 'book', kind: 'workbook', name: environment, projectId: 'project' }],
            cache: { status: 'current', complete: true, stale: false, coverage: [], warnings: [] } };
        },
        workspaces: async () => [workspace],
        workspaceInventory: async () => ({ workspace, scanComplete: true, moreAvailable: false, warnings: [],
          artifacts: [{ id: 'local', kind: 'workbook', name: 'Local', state: 'clean', path: 'Local' }] }),
      },
    });
    t.after(() => controller.dispose());
    await command('openInventory');
    await receive({ type: 'ready' });
    const slow = command('openInventory', { type: 'site', source: 'slow' });
    await setImmediate();
    assert.deepEqual(reads, ['cached', 'slow']);
    if (navigation === 'workspace command') await command('openWorkspaceBulkActions');
    else if (navigation === 'site command') await command('openInventory', { type: 'site', source: 'cached' });
    else await receive({ type: 'action', action: 'selectSource', sourceKind: 'sites', sourceId: 'cached' });

    const source = navigation === 'workspace command' ? 'work' : 'cached';
    const checked = states.at(-1)!.snapshot.artifacts[0]!;
    assert.equal(checked.sourceId, source);
    const before = states.length;
    release();
    await slow;
    assert.equal(controller.inventory.sites.has('slow'), true);
    assert.equal(navigation === 'workspace command' ? controller.inventory.selectedWorkspace : controller.inventory.selectedSite, source);
    assert.equal(panels, 1);
    assert.deepEqual(errors, []);
    assert.ok(states.length > before);
    for (const state of states.slice(before)) {
      assert.equal(state.inventorySource.sourceId, source);
      assert.equal(state.reveal, false);
      assert.deepEqual(state.snapshot.artifacts, [checked]);
    }

    await command('openInventory', { type: 'site', source: 'missing' });
    assert.match(errors[0] ?? '', /no longer configured/);
    assert.equal(states.at(-1)!.inventorySource.sourceId, source);
  });
}
