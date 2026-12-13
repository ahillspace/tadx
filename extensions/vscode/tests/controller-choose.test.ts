import assert from 'node:assert/strict';
import { mkdir, mkdtemp, readFile, rm, symlink, unlink, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { TadxClient, type CommandRunner } from '../src/cli.js';
import { controllerHost } from './controller-host.js';

test('Choose Executable recovers from blank settings and follows the selected link across upgrades', async t => {
  const root = await mkdtemp(join(tmpdir(), 'tadx-choose-'));
  t.after(() => rm(root, { recursive: true, force: true }));
  const current = join(root, 'current');
  const picked = join(current, 'tadx');
  for (const version of ['v1', 'v2']) {
    await mkdir(join(root, version));
    await writeFile(join(root, version, 'tadx'), version);
  }
  await symlink(join(root, 'v1'), current, 'junction');
  const probes: string[] = [];
  const runner: CommandRunner = async (path, args) => {
    probes.push(args.join(' '));
    const document = args[0] === 'version' ? { version: await readFile(path, 'utf8') }
      : { page: { more_available: false }, capabilities: [] };
    return { stdout: JSON.stringify(document), stderr: '', exitCode: 0 };
  };
  const host = controllerHost({ executable: '', runner, window: {
    showOpenDialog: async () => [{ fsPath: picked }],
    showWarningMessage: async () => 'Use Supported Features',
  } });
  t.after(() => host.controller.dispose());
  await host.controller.ready;
  assert.match(host.errors.join(' '), /choose an existing executable/i);
  assert.deepEqual(probes, []);
  await host.command('chooseExecutable');
  assert.deepEqual(probes, ['version --full --json', 'capability list --all --full --json']);
  const saved = host.settings.get('executablePath');
  assert.equal(saved, picked);
  await unlink(current);
  await symlink(join(root, 'v2'), current, 'junction');
  await unlink(join(root, 'v1', 'tadx'));
  assert.equal((await new TadxClient(saved, { runner }).checkCompatibility()).version, 'v2');
});

test('Choose Executable leaves settings unchanged after cancellation or incomplete discovery', async t => {
  let complete = true;
  const host = controllerHost({ executable: '  ', runner: async (_, args) => ({
    stdout: JSON.stringify(args[0] === 'version' ? { version: 'dev' } : { page: { more_available: !complete }, capabilities: [] }),
    stderr: '', exitCode: 0,
  }), window: { showOpenDialog: async () => [{ fsPath: join(tmpdir(), 'tadx') }] } });
  t.after(() => host.controller.dispose());
  await host.controller.ready;
  await host.command('chooseExecutable');
  assert.match(host.warnings.join(' '), /limited support/);
  assert.equal(host.settings.get('executablePath'), '  ');
  complete = false;
  await host.command('chooseExecutable');
  assert.match(host.errors.join(' '), /complete capability metadata/);
  assert.equal(host.settings.get('executablePath'), '  ');
});
