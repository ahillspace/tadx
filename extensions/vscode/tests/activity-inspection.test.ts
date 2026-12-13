import assert from 'node:assert/strict';
import { setImmediate } from 'node:timers/promises';
import test from 'node:test';
import { TadxClient, TadxError } from '../src/cli.js';
import { Operations } from '../src/operations.js';
import type { PanelOperation } from '../src/panels.js';
import { controllerHost } from './controller-host.js';

test('checking a retained receipt displays the newly observed failure and preserves its evidence', async () => {
  const outcome = { operation_id: 'retained-operation', operation: 'workbook.publish', status: 'failed',
    error: { kind: 'operation', summary: 'The worker could not publish the workbook.' },
    tracking: { phase: 'finished', worker_alive: false } };
  const client = new TadxClient('tadx', { runner: async (_executable, args) => {
    assert.deepEqual(args, ['job', 'inspect', '--operation-id', 'retained-operation', '--full', '--json']);
    return { stdout: JSON.stringify(outcome), stderr: '', exitCode: 0 };
  } });
  const shown: unknown[] = [];
  const operations = new Operations(client, { confirm: async () => false, display: entry => shown.push(entry), changed: () => undefined });
  operations.restore([{ operationId: 'retained-operation', title: 'Upload workbook', startedAt: '2026-01-01T00:00:00Z' }]);
  const entry = operations.entries[0]!;
  assert.equal(entry.state, 'unknown');
  await operations.inspect(entry.key);
  assert.equal(entry.state, 'failed');
  assert.equal(entry.operationId, 'retained-operation');
  assert.deepEqual(entry.result, outcome);
  assert.equal(shown.length, 1);
  assert.match(JSON.stringify(shown[0]), /worker could not publish/);
  assert.equal(operations.receipts().length, 1);
});

test('Check Operation refreshes only for its own completed inspection and releases canceled checks', async t => {
  const receipts = [{ operationId: 'op-1', title: 'Download', startedAt: '2026-01-01' }];
  let reads = 0, refreshes = 0;
  let cancel!: () => void;
  let started!: () => void;
  const checking = new Promise<void>(resolve => { started = resolve; });
  const host = controllerHost({
    state: new Map([['operations', receipts]]),
    client: {
      checkCompatibility: async () => ({ version: 'fixture', issues: [], capabilities: new Map() }),
      environments: async () => { refreshes++; return []; }, workspaces: async () => [],
    },
    window: {
      withProgress: (_options: unknown, task: (...args: unknown[]) => unknown) => task({}, {
        onCancellationRequested(callback: () => void) { cancel = callback; return { dispose() {} }; },
      }),
    },
    runner: async (_executable, args, { signal }) => {
      assert.deepEqual(args, ['job', 'inspect', '--operation-id', 'op-1', '--full', '--json']);
      reads++;
      if (reads === 2) {
        started();
        assert.ok(signal);
        await new Promise<void>((_, reject) => {
          signal.addEventListener('abort', () => reject(new TadxError('Canceled', 'aborted')), { once: true });
        });
      }
      if (reads === 3) throw new Error('Read failed');
      return { stdout: JSON.stringify({ operation_id: 'op-1', status: reads === 1 ? 'succeeded' : 'partial' }), stderr: '', exitCode: 0 };
    },
  });
  t.after(() => host.controller.dispose());
  const displayed: PanelOperation[] = [];
  host.controller.panels.showOperation = operation => { displayed.push(operation); };
  await host.controller.ready;
  const entry = host.controller.operations.entries[0]!;
  const inspect = () => host.command('inspectOperation', entry.key);
  await inspect();
  assert.equal(entry.state, 'succeeded');
  assert.equal(refreshes, 2);
  const confirmed = structuredClone(entry);
  const pending = inspect();
  await checking;
  const cancelPending = cancel;
  await inspect();
  assert.equal(reads, 2);
  assert.equal(refreshes, 2);
  cancelPending();
  await pending;
  assert.deepEqual(host.errors, []);
  assert.deepEqual(entry, confirmed);
  assert.equal(displayed.length, 1);
  assert.equal(refreshes, 2);
  await inspect();
  assert.deepEqual(host.errors, ['Read failed']);
  assert.equal(entry.state, 'succeeded');
  assert.deepEqual(entry.result, confirmed.result);
  assert.equal(refreshes, 2);
  await inspect();
  assert.equal(entry.state, 'partial');
  assert.equal(refreshes, 3);
  assert.deepEqual(host.state.get('operations'), receipts);
});

test('disposing the controller cancels independent checks and ignores late success and failure', async () => {
  const receipts = ['op-1', 'op-2'].map(operationId => ({ operationId, title: 'Download', startedAt: '2026-01-01' }));
  const signals: AbortSignal[] = [];
  let finish!: () => void;
  const delayed = new Promise<void>(resolve => { finish = resolve; });
  const host = controllerHost({
    state: new Map([['operations', receipts]]),
    client: {
      inspectOperation: async (operationId, signal) => {
        assert.ok(signal);
        signals.push(signal);
        await delayed;
        if (operationId === 'op-2') throw new Error('Late failure');
        return { operation_id: operationId, status: 'succeeded' };
      },
    },
  });
  await host.controller.ready;
  let refreshes = 0;
  host.controller.inventory.refresh = async () => { refreshes++; };
  const entries = structuredClone(host.controller.operations.entries);
  const pending = entries.map(entry => host.command('inspectOperation', entry.key));
  await setImmediate();
  assert.deepEqual(signals.map(signal => signal.aborted), [false, false]);
  host.controller.dispose();
  finish();
  await Promise.all(pending);
  assert.deepEqual(signals.map(signal => signal.aborted), [true, true]);
  assert.deepEqual(host.controller.operations.entries, entries);
  assert.deepEqual(host.state.get('operations'), receipts);
  assert.equal(host.operationPanel.displayed, undefined);
  assert.deepEqual(host.errors, []);
  assert.equal(refreshes, 0);
});
