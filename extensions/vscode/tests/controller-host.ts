import { resolve } from 'node:path';
import { compileFunction } from 'node:vm';
import { buildSync } from 'esbuild';
import type { ExtensionContext } from 'vscode';
import type { PanelOperation } from '../src/panels.js';
import * as cli from '../src/cli.js';
import * as compatibility from '../src/compatibility.js';
import * as setup from '../src/setup.js';

// Each invocation gets its own host and client overrides, without changing shared module prototypes.
const bundle = buildSync({ entryPoints: [resolve(__dirname, '../src/controller.ts')], bundle: true, platform: 'node',
  format: 'cjs', external: ['vscode', '*/cli.js', '*/compatibility.js', '*/setup.js'], write: false });
const loadController = compileFunction(bundle.outputFiles[0]!.text, ['module', 'require']);

interface HostOptions {
  client?: Partial<cli.TadxClient>;
  runner?: cli.CommandRunner;
  setup?: Partial<setup.SetupService>;
  window?: Record<string, unknown>;
  workspace?: Record<string, unknown>;
  commands?: Record<string, unknown>;
  env?: Record<string, unknown>;
  state?: Map<string, unknown>;
  executable?: string;
}

export function controllerHost(options: HostOptions = {}) {
  const handlers = new Map<string, (arg?: unknown) => Promise<void>>();
  async function command(name: string, arg?: unknown): Promise<void> {
    const handler = handlers.get(`tadx.${name}`);
    if (!handler) throw new Error(`No registered command tadx.${name}`);
    await handler(arg);
  }
  const state = options.state ?? new Map<string, unknown>();
  const settings = new Map<string, unknown>();
  if (options.executable !== undefined) settings.set('executablePath', options.executable);
  const disposable = { dispose() {} };
  const workspace = {
    isTrusted: true,
    getConfiguration: () => ({
      get: (key: string, fallback: unknown) => settings.get(key) ?? fallback,
      update: async (key: string, value: unknown) => { settings.set(key, value); },
    }),
    onDidChangeConfiguration: () => disposable,
    ...options.workspace,
  };
  const lines: string[] = [], errors: string[] = [], warnings: string[] = [], information: string[] = [];
  const operationPanel: { displayed?: PanelOperation; close(): void } = { close() {} };
  let shows = 0;
  const vscode = {
    workspace, env: options.env ?? {},
    EventEmitter: class { fire() {} dispose() {} }, TreeItem: class {},
    ConfigurationTarget: { Global: 1 }, ProgressLocation: { Notification: 15 }, QuickInputButtons: { Back: {} },
    ViewColumn: { Active: 1 },
    Uri: { joinPath: (uri: URL) => uri, file: (fsPath: string) => ({ fsPath }), parse: (url: string) => new URL(url) },
    commands: {
      registerCommand(name: string, handler: (arg?: unknown) => Promise<void>) {
        handlers.set(name, handler);
        return { dispose: () => handlers.delete(name) };
      },
      ...options.commands,
    },
    window: {
      createOutputChannel: () => ({ ...disposable, appendLine: (line: string) => lines.push(line), show: () => shows++ }),
      createTreeView: () => disposable,
      createWebviewPanel(kind: string) {
        if (kind !== 'tadx.operation') throw new Error(`Unexpected panel ${kind}`);
        return {
          reveal() {}, dispose() { operationPanel.close(); },
          onDidDispose(listener: () => void) { operationPanel.close = () => { delete operationPanel.displayed; listener(); }; },
          webview: {
            cspSource: 'fixture:', asWebviewUri: () => 'fixture:/media',
            postMessage(message: { operation?: PanelOperation }) { if (message.operation) operationPanel.displayed = message.operation; },
            onDidReceiveMessage: () => disposable,
          },
        };
      },
      showErrorMessage: async (message: string) => { errors.push(message); },
      showWarningMessage: async (message: string) => { warnings.push(message); },
      showInformationMessage: async (message: string) => { information.push(message); },
      withProgress: (_options: unknown, task: (...args: unknown[]) => unknown) => task({}, { onCancellationRequested: () => disposable }),
      ...options.window,
    },
  };
  class Client extends cli.TadxClient {
    constructor(executable: string, config?: cli.ClientOptions) {
      super(executable, { ...config, runner: options.runner ?? (async () => { throw new Error('Unexpected CLI invocation'); }) });
      if (!options.runner) Object.assign(this, {
        checkCompatibility: async () => ({ version: 'fixture', issues: [], capabilities: new Map() }),
        environments: async () => [], workspaces: async () => [],
      });
      Object.assign(this, options.client);
    }
  }
  const module = { exports: {} };
  loadController(module, (name: string) => {
    switch (name) {
      case 'vscode': return vscode;
      case './cli.js': return { ...cli, TadxClient: Client };
      case './compatibility.js': return compatibility;
      case './setup.js': return { ...setup, SetupService: class { constructor() { Object.assign(this, options.setup); } } };
      default: return process.getBuiltinModule(name);
    }
  });
  const { Controller } = module.exports as typeof import('../src/controller.js');
  const controller = new Controller({
    extensionUri: { fsPath: 'fixture' },
    workspaceState: { get: (key: string) => state.get(key), update: async (key: string, value: unknown) => { state.set(key, value); } },
  } as unknown as ExtensionContext);
  return { controller, command, operationPanel, state, settings, workspace, lines, errors, warnings, information, get shows() { return shows; } };
}
