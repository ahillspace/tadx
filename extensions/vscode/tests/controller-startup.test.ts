import assert from 'node:assert/strict';
import test from 'node:test';
import { setImmediate } from 'node:timers/promises';
import { controllerHost } from './controller-host.js';

test('Reload Inventory joins startup discovery and a later reload reads everything again', async t => {
  const reads: string[] = [];
  const workspace = { name: 'work', available: true, default: true, manifestValid: true };
  let release!: () => void;
  const pending = new Promise<void>(resolve => { release = resolve; });
  const { controller, command } = controllerHost({ client: {
    checkCompatibility: async () => { reads.push('compatibility'); return { version: 'fixture', issues: [], capabilities: new Map() }; },
    environments: async () => { reads.push('sites'); await pending; return [{ alias: 'dev', default: true }]; },
    workspaces: async () => { reads.push('workspaces'); return [workspace]; },
    siteInventory: async environment => {
      reads.push('cache');
      return { environment, projects: [], artifacts: [], complete: true, warnings: [],
        cache: { status: 'current', complete: true, stale: false, coverage: [], warnings: [] } };
    },
    workspaceInventory: async () => {
      reads.push('scan');
      return { workspace, artifacts: [], scanComplete: true, moreAvailable: false, warnings: [] };
    },
  } });
  t.after(() => controller.dispose());
  let done = false;
  const reload = command('refresh').then(() => { done = true; });
  await setImmediate();
  assert.equal(done, false);
  release();
  await Promise.all([reload, controller.ready]);
  const pass = ['compatibility', 'sites', 'workspaces', 'cache', 'scan'];
  assert.deepEqual(reads, pass);
  await command('refresh');
  assert.deepEqual(reads, [...pass, ...pass]);
});

test('Show Output reveals diagnostics during discovery while inventory commands still wait', async t => {
  let release!: () => void;
  const pending = new Promise<void>(resolve => { release = resolve; });
  let prompts = 0;
  const host = controllerHost({
    client: { environments: async () => { await pending; return []; } },
    window: { showInputBox: async () => { prompts++; } },
  });
  t.after(() => host.controller.dispose());
  await setImmediate();
  assert.equal(host.lines.length, 1);
  const output = host.command('showOutput');
  const filter = host.command('filter');
  await setImmediate();
  assert.equal(host.shows, 1);
  assert.equal(prompts, 0);
  release();
  await Promise.all([output, filter, host.controller.ready]);
  assert.equal(host.shows, 1);
  assert.equal(prompts, 1);
});

test('startup commands retain workspace trust checks and are released on disposal', async () => {
  const host = controllerHost({ workspace: { isTrusted: false } });
  await host.command('showOutput');
  await host.command('refresh');
  assert.equal(host.shows, 0);
  assert.equal(host.information.length, 2);
  assert.equal(host.lines.length, 0);
  host.controller.dispose();
  await assert.rejects(host.command('showOutput'), /No registered command/);
  await assert.rejects(host.command('refresh'), /No registered command/);
});
