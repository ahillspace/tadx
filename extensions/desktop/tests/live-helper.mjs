// node extensions/desktop/tests/live-helper.mjs [path/to/built/tadx]
// Uses the VS Code extension's existing Playwright dev dependency.
import assert from 'node:assert/strict';
import {execFile, spawn} from 'node:child_process';
import {createHash} from 'node:crypto';
import {mkdir, mkdtemp, readFile, rm, writeFile} from 'node:fs/promises';
import {createRequire} from 'node:module';
import {createServer} from 'node:net';
import {tmpdir} from 'node:os';
import {join, resolve} from 'node:path';
import {setTimeout as delay} from 'node:timers/promises';
import {fileURLToPath} from 'node:url';
import {promisify} from 'node:util';

const {chromium} = createRequire(new URL('../../vscode/package.json', import.meta.url))('playwright');
const exec = promisify(execFile);
const repository = fileURLToPath(new URL('../../../', import.meta.url));

async function assertPortAvailable(port) {
  const probe = createServer();
  await new Promise((accept, reject) => {
    probe.once('error', () => reject(new Error('The Desktop helper port is in use. Run this test when it is free.')));
    probe.listen({host: '127.0.0.1', port, exclusive: true}, accept);
  });
  await new Promise((accept, reject) => probe.close(error => error ? reject(error) : accept()));
}

async function fixtureWorkbook(workspace) {
  const directory = join(workspace, 'artifacts', 'workbook', 'fixture');
  const payload = '<workbook/>\n';
  await mkdir(directory, {recursive: true});
  await writeFile(join(directory, 'Weekly.twb'), payload);
  await writeFile(join(directory, 'view.md'), '# Weekly\n');
  await writeFile(join(directory, 'metadata.json'), JSON.stringify({
    kind: 'workbook',
    name: 'Weekly',
    tableau_id: 'wb-fixture',
    source_server_origin: 'https://tableau.example.test',
    source_site_luid: 'site-fixture',
    source_environment: 'Fixture site',
    source_site: 'fixture',
    source_project_name: 'Example',
    source_project_id: 'project-fixture',
    pulled_at: '2026-01-01T00:00:00Z',
    portability: 'source-site-bound',
    published_datasources: [{luid: 'orders-fixture', name: 'Orders', source_site: 'fixture'}],
    canonical_payload: 'Weekly.twb',
    local_baseline_fingerprint: 'sha256:' + createHash('sha256').update(payload).digest('hex')
  }));
}

async function acceptDirectory() {
  const base = await mkdtemp(join(tmpdir(), 'tadx-desktop-accept-'));
  const config = join(base, 'config.json');
  const repo = join(base, 'repository');
  const binary =
      process.argv[2] ? resolve(process.argv[2]) : join(base, process.platform === 'win32' ? 'tadx.exe' : 'tadx');
  const allow = new Set(['PATH', 'PATHEXT', 'SYSTEMROOT', 'WINDIR', 'TEMP', 'TMP', 'TMPDIR', 'LANG', 'LC_ALL']);
  const env = Object.fromEntries(Object.entries(process.env).filter(([name]) => allow.has(name.toUpperCase())));
  Object.assign(env, {
    HOME: base,
    USERPROFILE: base,
    XDG_CONFIG_HOME: join(base, 'config'),
    XDG_CACHE_HOME: join(base, 'cache'),
    APPDATA: join(base, 'appdata'),
    LOCALAPPDATA: join(base, 'localappdata'),
    TADX_GUIDANCE_NOTICE: '0',
    TADX_NO_UPDATE_NOTIFIER: '1'
  });
  const cli = async (...args) => {
    const result = await exec(
        binary, ['--config', config, ...args, '--json', '--full'],
        {cwd: base, env, windowsHide: true, timeout: 20_000});
    const doc = JSON.parse(result.stdout);
    assert.ok(!doc.error, args.slice(0, 2).join(' '));
    return doc;
  };

  let helper, stopped, browser, installed = false;
  try {
    if (!process.argv[2])
      await exec('go', ['build', '-trimpath', '-o', binary, './cmd/tadx'], {cwd: repository, timeout: 180_000});
    await mkdir(repo);
    await writeFile(config, '{"version":1}\n');
    await cli('env', 'add', 'Fixture site', '--url', 'https://tableau.example.test', '--site', 'fixture');
    for (const name of ['Authoring', 'Delivery']) await cli('workspace', 'create', name, '--path', join(base, name));
    await fixtureWorkbook(join(base, 'Authoring'));
    const rows = async name => (await cli('workspace', 'status', '--workspace', name, '--all')).artifacts.artifacts;
    assert.equal((await rows('Authoring'))[0]?.state, 'clean');

    const setup = await cli(
        'desktop', 'install', '--no-startup', '--repository', repo, '--author-email',
        ['fixture', 'example.invalid'].join('@'));
    installed = true;
    assert.equal(setup.login_startup, false);
    const manifest = await readFile(join(repo, 'Extensions', setup.manifest), 'utf8');
    const url = new URL(manifest.match(/<url>([^<]+)<\/url>/)?.[1]);
    assert.equal(url.hostname, 'localhost');
    assert.equal(url.protocol, 'http:');
    assert.ok(url.port);
    assert.ok(/^#tadx=[A-Za-z0-9_-]{43}$/.test(url.hash), 'The installer must authorize fresh Tableau profiles.');
    await assertPortAvailable(Number(url.port));
    helper =
        spawn(binary, ['--config', config, 'desktop', 'serve'], {cwd: base, env, windowsHide: true, stdio: 'ignore'});
    stopped = new Promise(resolve => {
      helper.once('error', error => resolve({error}));
      helper.once('exit', (code, signal) => resolve({code, signal}));
    });
    await Promise.race([
      stopped.then(result => {
        throw new Error('The fixture helper did not start: ' + JSON.stringify(result));
      }),
      (async () => {
        for (let i = 0; i < 50; i++) {
          try {
            const response = await fetch(url, {signal: AbortSignal.timeout(500)});
            if (response.ok)
              return;
          } catch { /* The listener is still starting. */
          }
          await delay(100);
        }
        throw new Error('The fixture helper did not serve the manifest URL.');
      })()
    ]);

    browser = await chromium.launch({executablePath: process.env.CHROMIUM_PATH || undefined});
    const errors = [];
    async function openProfile(location) {
      const context = await browser.newContext({viewport: {width: 350, height: 680}});
      // Exercise only this helper. No third-party assets or remote Tableau calls.
      await context.route(
          '**/*', route => new URL(route.request().url()).origin === url.origin ? route.continue() : route.abort());
      const page = await context.newPage();
      page.setDefaultTimeout(10_000);
      page.on('pageerror', error => errors.push(error.message));
      await page.goto(location);
      return page;
    }
    const panes = await Promise.all(Array.from({length: 5}, () => openProfile(url.href)));
    for (const pane of panes) {
      await pane.getByRole('button', {name: 'Fixture site', exact: true}).waitFor();
      assert.equal(await pane.getByRole('button', {name: 'Connect to TADX', exact: true}).count(), 0);
    }
    const outside = await openProfile(url.origin);
    await outside.getByText('Open the installed TADX Workspace Extension from Tableau Desktop.', {exact: true}).waitFor();
    assert.equal(await outside.getByRole('button', {name: 'Fixture site', exact: true}).count(), 0);
    const [page] = panes;
    const button = name => page.getByRole('button', {name, exact: true});
    await button('New workspace').click();
    await page.getByRole('textbox', {name: 'Workspace name'}).fill('-Review');
    await button('Create workspace').click();
    await page.getByRole('heading', {name: '-Review', exact: true}).waitFor();
    assert.equal((await cli('workspace', 'list', '--all')).workspaces.some(workspace => workspace.name === '-Review'), true);
    await button('Inventory').click();
    await button('Expand Authoring').click();
    await button('Expand Workbooks').click();
    await button('Weekly').click();
    const lineage = page.getByRole('region', {name: 'Lineage', exact: true});
    await lineage.getByText('Source site', {exact: true}).waitFor();
    await lineage.getByText('fixture', {exact: true}).waitFor();
    const related = lineage.getByRole('figure', {name: 'Lineage diagram'}).getByText('Orders');
    await related.waitFor().catch(async error => {
      throw new Error('The managed workbook did not show its saved relationship. ' +
          await page.locator('#detail').innerText(), {cause: error});
    });
    await button('Move local…').click();
    await page.getByLabel('Destination workspace').selectOption('Delivery');
    await button('Preview').click();
    await button('Confirm move').waitFor();
    assert.equal((await rows('Delivery')).length, 0);
    assert.equal((await rows('Authoring')).length, 1);
    await button('Confirm move').click();
    await page.getByText('Moved · Delivery', {exact: true}).waitFor();
    assert.equal((await rows('Delivery'))[0]?.name, 'Weekly');
    assert.equal((await rows('Authoring')).length, 0);
    await page.reload();
    await button('Expand Delivery').click();
    await button('Expand Workbooks').click();
    await button('Weekly').waitFor();
    assert.equal(await page.getByRole('button', {name: 'Connect to TADX', exact: true}).count(), 0);
    await panes[4].reload();
    await panes[4].getByRole('button', {name: 'Fixture site', exact: true}).waitFor();
    assert.deepEqual(errors, []);
    console.log(
        'Live helper acceptance passed: five independent profiles, rejected ordinary browser access, inventory, workspace creation, lineage, confirmed move, and reload.');
  } finally {
    try {
      await browser?.close();
      if (installed)
        await cli('desktop', 'uninstall');
    } finally {
      if (helper) {
        helper.kill();
        await stopped;
      }
      await rm(base, {recursive: true, force: true, maxRetries: 5, retryDelay: 200});
    }
  }
}
await acceptDirectory();
