import assert from 'node:assert/strict';
import { resolve } from 'node:path';
import test from 'node:test';
import { SetupError } from '../src/setup.js';
import { controllerHost } from './controller-host.js';

for (const retained of [true, false]) {
  test(`setup probes after installer termination is ${retained ? 'unconfirmed' : 'confirmed'}`, async t => {
    const calls: string[] = [];
    const host = controllerHost({
      setup: {
        prepareUpdate: async (executablePath, release) => {
          calls.push('update');
          return { action: 'update', executablePath, release, installDirectory: 'bin' };
        },
        prepareInstall: async () => { calls.push('install'); throw new SetupError('Already installed'); },
        inspect: async () => { calls.push('inspect'); throw new SetupError('Unavailable'); },
        execute: async () => {
          calls.push('execute');
          throw new SetupError('Installer interrupted', 'unknown', retained);
        },
      },
      runner: async (_, args) => {
        calls.push(args[0]!);
        const result = args[0] === 'version' ? { version: '1.0.0' } : { page: { more_available: false }, capabilities: [] };
        return { stdout: JSON.stringify(result), stderr: '', exitCode: 0 };
      },
      window: {
        showOpenDialog: async () => [{ fsPath: resolve('picked') }],
        showQuickPick: async () => [],
        showWarningMessage: async (_title: string, options: unknown, accept: string) => typeof options === 'string' ? undefined : accept,
      },
    });
    t.after(() => host.controller.dispose());
    await host.controller.ready;
    calls.length = 0;
    await host.command('updateCli');
    assert.deepEqual(calls, ['update', 'execute']);
    assert.deepEqual(host.errors, ['Installer interrupted']);
    calls.length = 0;
    for (const command of ['updateCli', 'installCli', 'cliStatus', 'chooseExecutable']) await host.command(command);
    if (retained) {
      assert.deepEqual(calls, []);
      assert.equal(host.errors.length, 5);
      for (const error of host.errors.slice(1)) assert.match(error, /stop the installer and its children before reloading/i);
      await host.command('showOutput');
      assert.equal(host.shows, 1);
    } else {
      assert.deepEqual(calls, ['update', 'execute', 'install', 'inspect', 'version', 'capability']);
    }
  });
}
