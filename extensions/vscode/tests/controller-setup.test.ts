import assert from 'node:assert/strict';
import test from 'node:test';
import release from '../cli-release.json';
import { cliRequirements } from '../src/compatibility.js';
import { controllerHost } from './controller-host.js';

const target = '/fixture/bin/tadx';

function setupHost(executable: string, failure?: 'discovery' | 'settings' | 'decline') {
  let installs = 0;
  const calls: string[] = [], details: string[] = [];
  const host = controllerHost({
    executable,
    setup: {
      prepareInstall: async release => ({ action: 'install', executablePath: target, installDirectory: '/fixture/bin', release }),
      prepareUpdate: async (_configured, release) => ({ action: 'update', executablePath: target, installDirectory: '/fixture/bin', release, currentVersion: '0.9.0' }),
      execute: async plan => {
        installs++;
        return { executablePath: plan.executablePath, version: plan.release.version, managed: true };
      },
    },
    window: {
      showQuickPick: async () => [],
      showWarningMessage: async (_title: string, options: { detail?: string }, accept: string) => {
        if (typeof options === 'string') return;
        if (options.detail) {
          details.push(options.detail);
          if (failure === 'decline') return;
        }
        return accept;
      },
    },
    runner: async (path, args) => {
      if (installs) calls.push(`${path} ${args[0]}`);
      const page = { more_available: false };
      const capabilities = cliRequirements.filter(item => installs || item.id !== 'env.profile.list')
        .map(({ id }) => ({ id, implementation_state: 'implemented', supports_preview: true, supports_batch: true }));
      const result = args[0] === 'version' ? { version: installs ? release.version : '0.9.0' }
        : args[0] === 'capability' ? installs && failure === 'discovery' ? {} : { page, capabilities }
        : { page, environments: [], workspaces: [] };
      return { stdout: JSON.stringify(result), stderr: '', exitCode: 0 };
    },
  });
  if (failure === 'settings') host.workspace.getConfiguration = () => ({
    get: () => executable, update: async () => { throw new Error('Settings read-only'); },
  });
  return { ...host, calls, details, installs: () => installs };
}

for (const executable of ['tadx', target]) {
  test(`managed update refreshes the active ${executable} capabilities once before reading inventory`, async t => {
    const host = setupHost(executable);
    t.after(() => host.controller.dispose());
    await host.controller.ready;
    assert.match(host.controller.getCompatibility()!.issues.join(), /env\.profile\.list/);
    await host.command('updateCli');
    assert.deepEqual(host.errors, []);
    assert.equal(host.controller.getCompatibility()?.version, release.version);
    assert.deepEqual(host.calls, ['version', 'capability', 'env', 'workspace'].map(arg => `${executable} ${arg}`));
    assert.equal(host.settings.get('executablePath'), target);
  });
}

test('install discloses portable Guidance before consent with terminal integration disabled', async t => {
  const host = setupHost('custom', 'decline');
  t.after(() => host.controller.dispose());
  await host.command('installCli');
  assert.deepEqual(host.errors, []);
  assert.equal(host.installs(), 0);
  assert.match(host.details[0]!, /if no .*\.agents\/skills.*\nPATH changes: disabled\. Shell completion changes: disabled/i);
});

for (const failure of ['discovery', 'settings'] as const) {
  test(`install preserves the installed CLI after ${failure} failure`, async t => {
    const host = setupHost('custom', failure);
    t.after(() => host.controller.dispose());
    await host.command('installCli');
    assert.equal(host.installs(), 1);
    assert.deepEqual(host.calls, [`${target} version`, `${target} capability`]);
    assert.equal(host.controller.getCompatibility()?.version, '0.9.0');
    assert.equal(host.settings.get('executablePath'), 'custom');
    const error = host.errors[0]!;
    assert.ok(error.includes(release.version) && error.includes(target), error);
    assert.match(error, failure === 'discovery' ? /compatibility/i : /Settings read-only/);
    assert.match(error, /Choose TADX Executable/);
    assert.ok(host.lines.includes(error));
  });
}
