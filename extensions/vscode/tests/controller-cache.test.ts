import assert from 'node:assert/strict';
import test from 'node:test';
import { setImmediate } from 'node:timers/promises';
import { controllerHost } from './controller-host.js';

const dev = { type: 'site', source: 'dev' };
const environments = async () => [{ alias: 'dev', default: false }, { alias: 'other', default: false }];
const site = (environment: string) => ({ environment, projects: [], artifacts: [], complete: true, warnings: [],
  cache: { status: 'current', complete: true, stale: false, coverage: [], warnings: [] } });

test('native and panel cache refresh share collection and forced reread for one site only', async t => {
  const calls: string[] = [];
  let releaseRefresh!: () => void, releaseRead!: () => void;
  const collection = new Promise<void>(resolve => { releaseRefresh = resolve; });
  const read = new Promise<void>(resolve => { releaseRead = resolve; });
  let receive!: (message: unknown) => Promise<void>;
  const { controller, command, errors } = controllerHost({
    window: { createWebviewPanel: () => ({ dispose() {}, onDidDispose() {}, webview: {
      cspSource: 'fixture:', asWebviewUri: () => 'fixture:/media', postMessage() {},
      onDidReceiveMessage(listener: typeof receive) { receive = listener; return { dispose() {} }; },
    } }) },
    client: {
      environments,
      refreshCache: async alias => {
        calls.push('refresh ' + alias);
        if (alias === 'dev') await collection;
        return {};
      },
      siteInventory: async alias => {
        calls.push('read ' + alias);
        if (alias === 'dev' && calls.includes('refresh dev')) await read;
        return site(alias);
      },
    },
  });
  t.after(() => controller.dispose());
  await command('openInventory', dev);
  const first = command('refreshCache', dev);
  let joined = 0;
  const panel = receive({ type: 'action', action: 'refresh', sourceKind: 'sites', sourceId: 'dev' }).then(() => joined++);
  await command('refreshCache', { type: 'site', source: 'other' });
  assert.deepEqual(calls, ['read dev', 'refresh dev', 'refresh other', 'read other']);
  releaseRefresh();
  await setImmediate();
  const duringRead = command('refreshCache', dev).then(() => joined++);
  await setImmediate();
  assert.equal(joined, 0);
  releaseRead();
  await Promise.all([first, panel, duringRead]);
  assert.deepEqual(calls.slice(4), ['read dev']);
  await command('refreshCache', dev);
  assert.deepEqual(calls.slice(5), ['refresh dev', 'read dev']);
  assert.deepEqual(errors, []);
});

test('a failed or cancelled shared refresh skips the reread and permits retry', async t => {
  let cancel!: () => void;
  let attempts = 0, reads = 0, fail = true;
  const { controller, command, errors } = controllerHost({
    window: { withProgress: (_: unknown, task: (...args: unknown[]) => unknown) =>
      task({}, { onCancellationRequested(listener: () => void) { cancel = listener; return { dispose() {} }; } }) },
    client: {
      environments,
      refreshCache: async (_, signal) => {
        attempts++;
        if (fail) throw new Error('collection failed');
        if (attempts === 2) {
          await new Promise<void>(resolve => signal!.addEventListener('abort', () => resolve()));
          throw new Error('collection cancelled');
        }
        return {};
      },
      siteInventory: async alias => { reads++; return site(alias); },
    },
  });
  t.after(() => controller.dispose());
  await controller.ready;
  const refresh = () => command('refreshCache', dev);
  await Promise.all([refresh(), refresh()]);
  assert.equal(attempts, 1);
  assert.ok(errors.includes('collection failed'));
  fail = false;
  const pending = Promise.all([refresh(), refresh()]);
  await setImmediate();
  cancel();
  await pending;
  assert.ok(errors.includes('collection cancelled'));
  assert.equal(attempts, 2);
  assert.equal(reads, 0);
  await refresh();
  assert.equal(attempts, 3);
  assert.equal(reads, 1);
});
