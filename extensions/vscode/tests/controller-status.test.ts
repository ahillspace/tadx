import assert from 'node:assert/strict';
import test from 'node:test';
import { cliRequirements } from '../src/compatibility.js';
import { controllerHost } from './controller-host.js';

test('CLI Status only shows the last compatibility check for the inspected version', async t => {
  let version = '1.0.0';
  let discoveryFailed = false;
  let detail = '';
  const { controller, command } = controllerHost({
    setup: { inspect: async () => ({ executablePath: 'fixture', version, managed: true }) },
    window: { showQuickPick: async (items: { detail: string }[]) => { detail = items[0]!.detail; } },
    runner: async (_executable, args) => {
      const page = { more_available: false };
      const capabilities = cliRequirements.filter(item => version !== '1.0.0' || item.id !== 'flow.list')
        .map(({ id }) => ({ id, implementation_state: 'implemented', supports_preview: true, supports_batch: true }));
      const result = args[0] === 'version' ? { version }
        : args[0] === 'capability' ? discoveryFailed ? {} : { page, capabilities }
        : { page, environments: [], workspaces: [] };
      return { stdout: JSON.stringify(result), stderr: '', exitCode: 0 };
    },
  });
  t.after(() => controller.dispose());
  await controller.ready;
  await command('cliStatus');
  assert.match(detail, /flow\.list is unavailable/);

  version = '2.0.0';
  await command('cliStatus');
  assert.match(detail, /2\.0\.0/);
  assert.doesNotMatch(detail, /flow\.list/);
  assert.match(detail, /Reload Inventory/);

  await command('refresh');
  await command('cliStatus');
  assert.match(detail, /Last compatibility check.*all required commands available/i);

  discoveryFailed = true;
  await command('refresh');
  await command('cliStatus');
  assert.match(detail, /compatibility unverified.*Reload Inventory/i);
});
