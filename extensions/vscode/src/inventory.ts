import type { TadxClient } from './cli.js';
import { isArtifactKind, localArtifactKey, remoteArtifactKey, type EnvironmentProfile, type LocalArtifact, type Project, type RemoteArtifact, type SiteInventory, type Workspace, type WorkspaceInventory } from './model.js';
import type { PanelAction, PanelArtifact, PanelSnapshot } from './panels.js';

export type ArtifactSelection = { actions: PanelAction[] } & (
  | { location: 'remote'; environment: EnvironmentProfile; artifact: RemoteArtifact }
  | { location: 'local'; workspace: Workspace; artifact: LocalArtifact });

type InventoryClient = Pick<TadxClient, 'environments' | 'workspaces' | 'siteInventory' | 'workspaceInventory'>;

/** Owns selection and loaded snapshots. Reading inventory never refreshes the remote cache. */
export class Inventory {
  environments: EnvironmentProfile[] = [];
  workspaces: Workspace[] = [];
  readonly sites = new Map<string, SiteInventory>();
  readonly locals = new Map<string, WorkspaceInventory>();
  readonly errors = new Map<string, string>();
  selectedSite?: string;
  selectedWorkspace?: string;
  busy = false;
  filter = '';
  private generation = 0;
  private abort = new AbortController();
  private disposed = false;
  private readonly loading = new Map<string, { promise: Promise<boolean>; controller: AbortController }>();
  private readonly listeners = new Set<() => void>();
  private projection?: {
    environments: EnvironmentProfile[];
    workspaces: Workspace[];
    sites: Map<string, SiteInventory>;
    locals: Map<string, WorkspaceInventory>;
    artifacts: PanelArtifact[];
    selections: Map<string, ArtifactSelection>;
  };

  constructor(private readonly client: InventoryClient, selected?: { site?: string; workspace?: string }) {
    this.selectedSite = selected?.site;
    this.selectedWorkspace = selected?.workspace;
  }

  onChange(listener: () => void): { dispose(): void } {
    this.listeners.add(listener);
    return { dispose: () => this.listeners.delete(listener) };
  }
  changed(): void { for (const listener of this.listeners) listener(); }
  dispose(): void {
    this.disposed = true;
    this.generation++;
    this.abort.abort();
    this.loading.clear();
    this.busy = false;
    this.listeners.clear();
  }

  async refresh(): Promise<void> {
    if (this.disposed) return;
    const generation = ++this.generation;
    this.abort.abort();
    this.abort = new AbortController();
    this.loading.clear();
    this.busy = true;
    this.changed();
    const results = await Promise.allSettled([this.client.environments(this.abort.signal), this.client.workspaces(this.abort.signal)]);
    if (generation !== this.generation) return;
    this.errors.clear();
    this.sites.clear();
    this.locals.clear();
    const [environments, workspaces] = results;
    const reads: Promise<boolean>[] = [];
    if (environments.status === 'rejected') {
      this.environments = [];
      this.errors.set('sites', message(environments.reason));
    } else {
      this.environments = environments.value;
      if (!this.environments.some(item => item.alias === this.selectedSite)) {
        this.selectedSite = this.environments.find(item => item.default)?.alias ?? (this.environments.length === 1 ? this.environments[0]?.alias : undefined);
      }
      if (this.selectedSite) reads.push(this.loadSite(this.selectedSite));
    }
    if (workspaces.status === 'rejected') {
      this.workspaces = [];
      this.errors.set('workspaces', message(workspaces.reason));
    } else {
      this.workspaces = workspaces.value;
      if (!this.workspaces.some(item => item.name === this.selectedWorkspace)) {
        this.selectedWorkspace = this.workspaces.find(item => item.default)?.name ?? this.workspaces.find(item => item.available && item.manifestValid)?.name;
      }
      if (this.selectedWorkspace) reads.push(this.loadWorkspace(this.selectedWorkspace));
    }
    await Promise.allSettled(reads);
    if (generation !== this.generation) return;
    this.busy = false;
    this.changed();
  }

  selectSite(alias: string): Promise<boolean> {
    if (!this.environments.some(item => item.alias === alias)) throw new Error('The selected environment is no longer configured. Reload the inventory.');
    this.selectedSite = alias;
    this.changed();
    return this.loadSite(alias);
  }
  selectWorkspace(name: string): Promise<boolean> {
    if (!this.workspaces.some(item => item.name === name)) throw new Error('The selected workspace is no longer registered. Reload the inventory.');
    this.selectedWorkspace = name;
    this.changed();
    return this.loadWorkspace(name);
  }
  async reloadSite(alias: string): Promise<SiteInventory> {
    const current = await this.loadSite(alias, true);
    const site = this.sites.get(alias);
    if (!current || !site) {
      throw new Error(this.errors.get(`site:${alias}`) ?? 'The site inventory read was superseded. Try again.');
    }
    return site;
  }
  loadSite(alias: string, reload = false): Promise<boolean> {
    const key = `site:${alias}`;
    if (!reload && this.sites.has(alias) && !this.loading.has(key)) return Promise.resolve(true);
    return this.load(key, reload, async signal => {
      const inventory = await this.client.siteInventory(alias, signal);
      return () => this.sites.set(alias, inventory);
    }, () => this.sites.delete(alias));
  }
  loadWorkspace(name: string, reload = false): Promise<boolean> {
    const key = `workspace:${name}`;
    if (!reload && this.locals.has(name) && !this.loading.has(key)) return Promise.resolve(true);
    return this.load(key, reload, async signal => {
      const inventory = await this.client.workspaceInventory(name, signal);
      return () => this.locals.set(name, inventory);
    }, () => this.locals.delete(name));
  }
  private load(key: string, reload: boolean, read: (signal: AbortSignal) => Promise<() => unknown>, onFailure: () => void): Promise<boolean> {
    if (this.disposed) return Promise.resolve(false);
    const existing = this.loading.get(key);
    if (existing && !reload) return existing.promise;
    existing?.controller.abort();
    const generation = this.generation;
    const controller = new AbortController();
    const signal = AbortSignal.any([this.abort.signal, controller.signal]);
    // Only the latest read for this source may publish, including when an old client ignores cancellation.
    const current = (): boolean => generation === this.generation && this.loading.get(key)?.promise === pending;
    const pending = read(signal).then(commit => {
      if (!current()) return false;
      commit();
      this.errors.delete(key);
      return true;
    }, error => {
      if (current()) {
        onFailure();
        this.errors.set(key, message(error));
      }
      return false;
    }).finally(() => {
      if (current()) {
        this.loading.delete(key);
        this.changed();
      }
    });
    this.loading.set(key, { promise: pending, controller });
    return pending;
  }

  selection(key: string): ArtifactSelection | undefined {
    return this.projectArtifacts().selections.get(key);
  }

  transferSelection(keys: readonly string[], location: 'remote'): Extract<ArtifactSelection, { location: 'remote' }>[];
  transferSelection(keys: readonly string[], location: 'local'): Extract<ArtifactSelection, { location: 'local' }>[];
  transferSelection(keys: readonly string[], location: 'local' | 'remote'): ArtifactSelection[] {
    if (keys.length < 1 || keys.length > 100 || new Set(keys).size !== keys.length) throw new Error('Select 1 to 100 unique artifacts.');
    const projection = this.projectArtifacts();
    const selections = keys.map(key => {
      const selected = projection.selections.get(key);
      if (!selected) throw new Error('The selected artifact is unavailable. Reload the inventory and select it again.');
      return selected;
    });
    const source = (item: ArtifactSelection): string => item.location === 'remote' ? item.environment.alias : item.workspace.name;
    if (selections.some(item => item.location !== location || source(item) !== source(selections[0]!))) throw new Error('Select artifacts from one source.');
    for (const item of selections) {
      if (!isArtifactKind(item.artifact.kind)) throw new Error('Transfers support workbooks, datasources, and flows.');
      if (item.location === 'local' && (!item.artifact.path || !['clean', 'dirty'].includes(item.artifact.state))) throw new Error('Only valid local artifacts can be uploaded.');
    }
    return selections;
  }

  private projectArtifacts() {
    const previous = this.projection;
    if (previous && previous.environments === this.environments && previous.workspaces === this.workspaces
      && sameEntries(previous.sites, this.sites) && sameEntries(previous.locals, this.locals)) return previous;
    const artifacts: PanelArtifact[] = [];
    const selections = new Map<string, ArtifactSelection>();
    for (const environment of this.environments) {
      const inventory = this.sites.get(environment.alias);
      if (!inventory) continue;
      const paths = projectPaths(inventory.projects);
      for (const artifact of inventory.artifacts) {
        const key = remoteArtifactKey(environment.alias, artifact);
        const actions: PanelAction[] = artifact.webpageUrl ? ['download', 'openRemote'] : ['download'];
        selections.set(key, { location: 'remote', environment, artifact, actions });
        const stale = artifact.source?.stale || inventory.cache.stale;
        artifacts.push({
          key, name: artifact.name, kind: artifact.kind,
          sourceKind: 'sites', sourceId: environment.alias,
          location: artifact.projectPath ?? paths.get(artifact.projectId) ?? `Unknown project (${artifact.projectId || 'none'})`,
          state: stale ? 'Cached, stale' : 'Cached', description: artifact.description, updatedAt: artifact.updatedAt,
          artifactId: artifact.id, actions,
          metadata: [{ label: 'Environment', value: environment.alias }, { label: 'Observation', value: artifact.source?.observedAt ?? inventory.cache.generatedAt ?? 'Unknown' },
            { label: 'Local copies', value: 'Not correlated. Cached inventory does not expose authoritative site identity.' }],
        });
      }
    }
    for (const workspace of this.workspaces) {
      const inventory = this.locals.get(workspace.name);
      if (!inventory) continue;
      for (const artifact of inventory.artifacts) {
        const key = localArtifactKey(workspace.name, artifact);
        const manageable = !!artifact.path && ['clean', 'dirty'].includes(artifact.state);
        const actions: PanelAction[] = [];
        if (manageable) {
          if (isArtifactKind(artifact.kind)) actions.push('upload');
          actions.push('move', 'delete', 'reveal', 'openMetadata');
        }
        if (manageable && artifact.canonicalPath) actions.push('openPayload');
        selections.set(key, { location: 'local', workspace: inventory.workspace, artifact, actions });
        const metadata = [{ label: 'Workspace', value: workspace.name },
          { label: 'Baseline', value: artifact.state === 'clean' ? 'Unchanged since download. Remote equality is unknown.' : artifact.state === 'dirty' ? 'Changed since download. Remote equality is unknown.' : artifact.reason ?? artifact.state }];
        if (artifact.source?.serverOrigin) metadata.push({ label: 'Source server', value: artifact.source.serverOrigin });
        if (artifact.source?.siteLuid) metadata.push({ label: 'Source site ID', value: artifact.source.siteLuid });
        if (artifact.source?.environment) metadata.push({ label: 'Source environment', value: artifact.source.environment });
        if (artifact.source?.site !== undefined) metadata.push({ label: 'Source site', value: artifact.source.site || 'Default site' });
        artifacts.push({ key, name: artifact.name || artifact.path || 'Unidentified artifact', kind: artifact.kind,
          sourceKind: 'workspaces', sourceId: workspace.name, location: workspace.name, path: artifact.path,
          state: localStateLabel(artifact.state), artifactId: artifact.id, description: artifact.diagnostic ?? artifact.reason, actions, metadata });
      }
    }
    this.projection = { environments: this.environments, workspaces: this.workspaces, sites: new Map(this.sites), locals: new Map(this.locals), artifacts, selections };
    return this.projection;
  }

  private pending(key: string, selected: boolean): boolean {
    // A new refresh clears in-flight reads before it rediscovers the selected sources.
    return this.loading.has(key) || (this.busy && selected && !this.errors.has(key));
  }

  snapshot(operationBusy = false): PanelSnapshot {
    const { artifacts } = this.projectArtifacts();
    return {
      sources: {
        sites: this.environments.map(environment => {
          const inventory = this.sites.get(environment.alias);
          const key = `site:${environment.alias}`;
          const selected = environment.alias === this.selectedSite;
          return { id: environment.alias, selected, label: environment.alias + (environment.default ? ' (default)' : ''),
            description: environment.serverUrl, status: this.errors.has(key) ? 'Unavailable' : inventory ? cacheLabel(inventory) : 'Not loaded',
            pending: !inventory && this.pending(key, selected),
            complete: inventory?.complete, warnings: inventory?.warnings };
        }),
        workspaces: this.workspaces.map(workspace => {
          const inventory = this.locals.get(workspace.name);
          const key = `workspace:${workspace.name}`;
          const unavailable = !workspace.available || !workspace.manifestValid || this.errors.has(key);
          const complete = inventory ? inventory.scanComplete && !inventory.moreAvailable : undefined;
          const selected = workspace.name === this.selectedWorkspace;
          return { id: workspace.name, selected, label: workspace.name + (workspace.default ? ' (default)' : ''),
            status: unavailable ? 'Unavailable' : inventory ? complete ? 'Scanned' : 'Partial scan' : 'Not loaded',
            pending: !inventory && this.pending(key, selected),
            complete,
            warnings: inventory?.warnings ?? workspace.violations };
        }),
      }, artifacts, busy: this.busy || operationBusy, errors: [...this.errors.values()],
    };
  }
}

function sameEntries<T>(left: ReadonlyMap<string, T>, right: ReadonlyMap<string, T>): boolean {
  return left.size === right.size && [...left].every(([key, value]) => right.get(key) === value);
}

export function projectPaths(projects: readonly Project[]): Map<string, string> {
  const byId = new Map(projects.map(project => [project.id, project]));
  const paths = new Map<string, string>();
  for (const project of projects) {
    const names: string[] = [];
    const visited = new Set<string>();
    let current: Project | undefined = project;
    while (current) {
      if (visited.has(current.id)) { names.unshift('[cyclic hierarchy]'); break; }
      visited.add(current.id);
      names.unshift(current.name);
      if (!current.parentId) break;
      const parent = byId.get(current.parentId);
      if (!parent) { names.unshift(`[unknown parent ${current.parentId}]`); break; }
      current = parent;
    }
    paths.set(project.id, names.join('/'));
  }
  return paths;
}

export function cacheLabel(inventory: SiteInventory): string {
  if (inventory.cache.status === 'uninitialized') return 'Cache not initialized';
  return [inventory.cache.stale ? 'Stale cache' : 'Cached', ...(!inventory.complete ? ['partial'] : [])].join(', ');
}
export function localStateLabel(state: string): string {
  return state === 'clean' ? 'Unchanged locally' : state === 'dirty' ? 'Changed locally' : state;
}
export function message(error: unknown): string { return error instanceof Error ? error.message : 'TADX could not complete the request.'; }
