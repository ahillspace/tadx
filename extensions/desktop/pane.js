import {request} from './connection.js';
import {icon, kind, lineageDiagram} from './artifacts.js';
import {projectPicker} from './projects.js';
import {fieldBrowser} from './fields.js';

const $ = id => document.getElementById(id);
const actions = {
  download: 'Download…',
  lineage: 'Details',
  upload: 'Upload…',
  openRemote: 'Open in Tableau',
  openPayload: /^Win/i.test(navigator.platform) ? 'Show file in Explorer' : 'Preview file',
  openMetadata: 'Open metadata',
  reveal: 'Reveal folder',
  move: 'Move local…',
  delete: 'Delete local…',
};
const verbs = {
  download: 'Download',
  upload: 'Upload',
  move: 'Move',
  delete: 'Delete'
};
function el(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text !== undefined) node.textContent = text;
  return node;
}
function button(label, click, className) {
  const node = el('button', className, label);
  node.type = 'button';
  node.addEventListener('click', click);
  return node;
}
function iconButton(label, symbol, click) {
  const node = button('', click, 'icon-button');
  node.title = label;
  node.setAttribute('aria-label', label);
  node.append(icon(symbol));
  return node;
}
function band(title) {
  return el('h3', 'band', title);
}
function message(text, error = false) {
  const node = el('p', error ? 'message error' : 'message', text);
  node.setAttribute('role', error ? 'alert' : 'status');
  return node;
}
function group(...buttons) {
  const node = el('div', 'actions');
  node.append(...buttons);
  return node;
}
function heading(title, subtitle, symbol) {
  const h = el('div', 'heading');
  const label = el('h2', '', title);
  label.tabIndex = -1;
  if (symbol) label.prepend(icon(symbol));
  h.append(label);
  if (subtitle) h.append(el('p', '', subtitle));
  return h;
}
function props(values) {
  const dl = el('dl', 'properties');
  for (const [label, value] of values) {
    if (value !== undefined && value !== null && value !== '') dl.append(el('dt', '', label), el('dd', '', value));
  }
  return dl;
}
function field(label, control) {
  const node = el('label', 'field');
  node.append(el('span', '', label), control);
  return node;
}
function picker(label, choices, value, change, placeholder = true) {
  const select = el('select');
  select.setAttribute('aria-label', label);
  if (placeholder) select.append(new Option('Select…', ''));
  for (const [id, text] of choices) select.append(new Option(text, id));
  select.value = value || '';
  select.onchange = () => change(select.value);
  return field(label, select);
}
function check(label, value, change) {
  const node = el('label', 'check');
  const box = el('input');
  box.type = 'checkbox';
  box.setAttribute('aria-label', label);
  box.checked = value;
  box.onchange = () => change(box.checked);
  node.append(box, el('span', '', label));
  return node;
}
function filterBox(label, value, change) {
  const input = el('input');
  input.type = 'search';
  input.placeholder = label;
  input.setAttribute('aria-label', label);
  input.value = value;
  input.oninput = () => change(input.value);
  return input;
}
function errorText(error) {
  return error instanceof Error ? error.message : String(error);
}
function scopeKey(source, id) {
  return JSON.stringify([source, id]);
}
function rowKey(source, id, ...parts) {
  return JSON.stringify([source, id, ...parts]);
}
const sorted = (a, b) => a.name.localeCompare(b.name) || a.id.localeCompare(b.id);
const state = {
  roots: null,
  rootError: '',
  loading: false,
  cache: new Map(),
  expanded: new Set(),
  limits: new Map(),
  inventoryScroll: 0,
  selection: null,
  view: {type: 'item'},
  busy: false,
};
const receiptKey = 'tadx.desktop.transfers.v2';
function storedReceipts() {
  try {
    // Older panes stored only IDs. Inspect those receipts for any recorded names.
    const saved = JSON.parse(localStorage.getItem(receiptKey) ??
        localStorage.getItem('tadx.desktop.operation-ids.v1') ?? '[]');
    if (!Array.isArray(saved)) return [];
    return saved.slice(0, 100).flatMap(value => {
      const r = typeof value === 'string' ? {id: value} : value;
      if (!r || typeof r !== 'object') return [];
      const tracked = typeof r.id === 'string' && r.id.length > 0 && r.id.length <= 128;
      if (!tracked && !(r.key && ['failed', 'skipped', 'unknown'].includes(r.status?.state))) return [];
      return [{key: tracked ? r.id : r.key, id: tracked ? r.id : undefined, action: r.action,
        kind: r.kind, destination: r.destination, workspace: r.workspace,
        selection: Array.isArray(r.selection) ? r.selection.filter(i => typeof i?.name === 'string').slice(0, 100) : [],
        status: tracked ? {state: 'pending'} : r.status, restored: tracked, watching: tracked}];
    });
  } catch {
    return [];
  }
}
let receipts = storedReceipts();
let watchTimer;
let checkingTransfers = false;
function scheduleTransfers(delay = 1000) {
  if (!watchTimer && !checkingTransfers && receipts.some(entry => entry.watching)) {
    watchTimer = setTimeout(checkTransfers, delay);
  }
}
async function checkTransfers() {
  watchTimer = undefined;
  if (!state.roots || state.busy) {
    scheduleTransfers(2500);
    return;
  }
  checkingTransfers = true;
  const workspaces = new Set();
  let changed = false;
  try {
    for (const entry of receipts.filter(r => r.watching)) {
      try {
        const status = await request('inspect', {id: entry.id});
        if (entry.restored || entry.checkError || JSON.stringify(entry.status) !== JSON.stringify(status)) changed = true;
        entry.status = status;
        entry.action ||= status.action;
        entry.kind ||= status.kind;
        entry.workspace ||= status.items?.find(i => i.workspace)?.workspace;
        entry.watching = Boolean(status.watching);
        entry.restored = false;
        entry.checkError = '';
        entry.failures = 0;
        if (!entry.watching && entry.action === 'download' && entry.workspace &&
            ['succeeded', 'partial'].includes(status.state)) workspaces.add(entry.workspace);
      } catch (err) {
        // Keep the accepted receipt and last known status. A check never repeats a transfer.
        const detail = errorText(err);
        if (entry.checkError !== detail || entry.failures === 2) changed = true;
        entry.checkError = detail;
        entry.failures = (entry.failures || 0) + 1;
        entry.watching = entry.failures < 3;
      }
    }
    for (const id of workspaces) await refreshWorkspace(id);
    if (changed && ['activity', 'result'].includes(state.view.type) && !state.busy) renderDetail();
  } finally {
    checkingTransfers = false;
    scheduleTransfers(2500);
  }
}
async function refreshWorkspace(id) {
  if (!rootFor('workspace', id)) return;
  state.cache.delete(scopeKey('workspace', id));
  await load('workspace', id);
}
function recordTransfers(editor, result) {
  const p = editor.params;
  const destination = rootFor('workspace', p.workspace)?.name || rootFor('site', p.environment)?.name ||
      (p.source === 'workspace' ? rootFor('workspace', p.id)?.name : undefined);
  const entries = result.groups.map(status => ({
    key: status.operationId || crypto.randomUUID(), id: status.operationId, action: p.action, kind: status.kind,
    workspace: p.workspace, destination,
    selection: editor.items.filter(i => i.kind === status.kind)
        .map(i => ({name: p.publishName?.trim() || i.name, selector: p.action === 'download' ? i.luid : i.path})),
    status, watching: Boolean(status.operationId && status.watching)
  }));
  if (p.action === 'download' || p.action === 'upload') {
    // Another Tableau window may have submitted transfers since this pane opened.
    const known = new Set(receipts.map(r => r.key));
    receipts = [...entries, ...storedReceipts().filter(r => !known.has(r.key)), ...receipts].slice(0, 100);
    try {
      // Accepted work is always checked against the CLI record. A group that
      // never received a receipt can retain its submission failure or skipped state.
      const saved = receipts.map(({key, id, action, kind, workspace, destination, selection, status}) => ({
        key, id, action, kind, workspace, destination, selection,
        status: id ? undefined : {state: status.state, message: status.message}
      }));
      localStorage.setItem(receiptKey, JSON.stringify(saved));
    } catch { /* The helper retains accepted operations. */ }
    $('activity').hidden = !receipts.length;
    scheduleTransfers();
  }
  return entries;
}
async function finishSubmission(editor, result) {
  const entries = recordTransfers(editor, result);
  showView({type: 'result', action: editor.params.action, entries, editor});
  const {action, id, workspace} = editor.params;
  if (action === 'move' || action === 'delete') await refreshWorkspace(id);
  if (workspace && (action === 'move' ||
      (action === 'download' && entries.some(r => !r.watching && ['succeeded', 'partial'].includes(r.status.state))))) {
    await refreshWorkspace(workspace);
  }
}
const rootsFor = source => state.roots?.[source === 'site' ? 'sites' : 'workspaces'] || [];
const rootFor = (source, id) => rootsFor(source).find(root => root.id === id);
const cached = (source, id) => state.cache.get(scopeKey(source, id));
function selected() {
  const sel = state.selection;
  if (!sel) return {};
  const root = rootFor(sel.source, sel.id);
  const entry = cached(sel.source, sel.id);
  const item = sel.key ? entry?.data?.items.find(i => i.key === sel.key) : undefined;
  return {...sel, root, entry, item};
}
async function load(source, id, refresh = false) {
  const key = scopeKey(source, id);
  let entry = state.cache.get(key);
  if (entry && !refresh) return entry.pending;
  entry = {};
  state.cache.set(key, entry);
  entry.pending = (async () => {
    try {
      entry.data = await request(refresh ? 'refresh' : 'inventory', refresh ? {id} : {source, id});
      entry.tree = directoryTree(entry.data);
    } catch (e) {
      entry.error = errorText(e);
    }
    // A reload can discard this request while it's pending.
    if (state.cache.get(key) === entry) {
      renderTree();
      if (!state.busy) renderDetail();
    }
  })();
  return entry.pending;
}
async function reload() {
  if (state.loading || state.busy) return;
  state.view.controller?.abort();
  state.loading = true;
  state.rootError = '';
  const loaded = [...state.cache.keys()].map(key => JSON.parse(key));
  state.cache.clear();
  state.roots = null;
  state.view = {type: 'item'};
  $('reload').disabled = true;
  renderTree();
  renderDetail();
  try {
    state.roots = await request('roots', {});
    const sel = state.selection;
    if (!sel || !rootFor(sel.source, sel.id)) {
      state.selection = null;
      document.body.classList.remove('with-detail');
    }
    await Promise.all(loaded.filter(([source, id]) => rootFor(source, id) && !rootFor(source, id).problem)
                          .map(([source, id]) => load(source, id)));
  } catch (e) {
    state.rootError = errorText(e);
    document.body.classList.remove('with-detail');
  } finally {
    state.loading = false;
    $('reload').disabled = false;
    $('activity').hidden = !state.roots || !receipts.length;
    renderTree();
    renderDetail();
  }
}
function directoryTree(data) {
  const root = {children: []};
  const projects = new Map(data.projects.map(p => [p.id, {...p, type: 'project', children: []}]));
  const groups = new Map();
  for (const project of projects.values()) (projects.get(project.parent) || root).children.push(project);
  for (const item of data.items) {
    const key = JSON.stringify([item.project || '', item.kind]);
    let g = groups.get(key);
    if (!g) {
      g = {type: 'kind', id: key, name: kind[item.kind]?.[1] || item.kind, symbol: item.kind, children: []};
      groups.set(key, g);
      (projects.get(item.project) || root).children.push(g);
    }
    g.children.push({type: 'item', id: item.key, name: item.name, item});
  }
  for (const parent of [root, ...projects.values(), ...groups.values()]) {
    parent.children.sort((a, b) => Number(b.type === 'project') - Number(a.type === 'project') || sorted(a, b));
  }
  return root.children;
}
function filtered(nodes, query) {
  if (!query) return nodes;
  const visible = [];
  for (const n of nodes) {
    const hay =
        [n.name, n.item?.path, n.item?.luid, n.type === 'project' && n.id].filter(Boolean).join(' ').toLowerCase();
    if (hay.includes(query))
      visible.push(n);
    else if (n.children) {
      const children = filtered(n.children, query);
      if (children.length) visible.push({...n, children});
    }
  }
  return visible;
}
function select(source, id, itemKey) {
  state.selection = {source, id, key: itemKey};
  showView({type: 'item'});
  renderTree();
}
function treeRow(label, symbol, key, onChoose, toggle, expanded, note, active) {
  const row = el('div', 'tree-row' + (active ? ' selected' : ''));
  const text = button('', onChoose, 'row-name');
  text.dataset.key = key;
  text.setAttribute('aria-label', label);
  text.title = label;
  text.append(icon(symbol), el('span', 'label', label));
  if (active) text.setAttribute('aria-current', 'true');
  if (note) text.append(el('span', 'row-note', note));
  if (toggle) {
    const disclosure = iconButton((expanded ? 'Collapse ' : 'Expand ') + label, 'chevron', toggle);
    disclosure.className = 'toggle';
    disclosure.dataset.toggle = key;
    disclosure.setAttribute('aria-expanded', String(expanded));
    row.append(disclosure);
  } else
    row.append(el('span', 'indent'));
  row.append(text);
  return row;
}
function renderTree() {
  const directory = $('directory');
  const list = $('sources');
  if (directory.clientHeight && list.firstElementChild) state.inventoryScroll = directory.scrollTop;
  const prior = document.activeElement?.dataset;
  const query = $('filter').value.trim().toLowerCase();
  list.replaceChildren();
  const status = $('roots-status');
  status.textContent = state.rootError ||
      (!state.roots && state.loading ? 'Loading inventory…' : (state.roots?.warnings || []).join('\n'));
  status.hidden = !status.textContent;
  if (!state.roots) return;
  function setExpanded(key, open) {
    if (open)
      state.expanded.add(key);
    else
      state.expanded.delete(key);
    renderTree();
  }
  function childrenInto(container, nodes, source, id, parentKey) {
    const limit = state.limits.get(parentKey) || 100;
    for (const n of nodes.slice(0, limit)) {
      if (n.item) {
        const key = rowKey(source, id, 'item', n.item.key);
        const sel = state.selection;
        container.append(treeRow(
            n.name, n.item.kind, key, () => select(source, id, n.item.key), null, false, '',
            sel?.source === source && sel.id === id && sel.key === n.item.key));
      } else {
        const key = rowKey(source, id, n.type, n.id);
        const open = state.expanded.has(key) || (query && !state.expanded.has('closed:' + key));
        const toggle = () => {
          if (query && open)
            state.expanded.add('closed:' + key);
          else
            state.expanded.delete('closed:' + key);
          setExpanded(key, !open);
        };
        container.append(treeRow(n.name, n.symbol || 'folder', key, toggle, toggle, Boolean(open), '', false));
        if (open) {
          const children = el('div', 'children');
          childrenInto(children, n.children, source, id, key);
          container.append(children);
        }
      }
    }
    if (nodes.length > limit)
      container.append(button('Show more', () => {
        state.limits.set(parentKey, limit + 100);
        renderTree();
      }));
  }
  for (const [source, title] of [['site', 'Sites'], ['workspace', 'Local workspaces']]) {
    const head = el('div', 'band');
    head.append(el('h2', '', title));
    if (source === 'workspace') head.append(button('New workspace', () => showView({type: 'newWorkspace', name: ''}), 'workspace-create'));
    list.append(head);
    const group = el('div', 'group');
    list.append(group);
    const roots = rootsFor(source);
    if (!roots.length && !state.roots.warnings?.length) {
      group.append(message(source === 'site' ? 'No configured sites.' : 'No registered workspaces.'));
    }
    for (const root of roots) {
      const {id} = root;
      const key = rowKey(source, id);
      const entry = cached(source, id);
      const children = filtered(entry?.tree || [], query);
      const autoOpen = Boolean(query && children.length && !state.expanded.has('closed:' + key));
      const open = state.expanded.has(key) || autoOpen;
      const toggle = () => {
        if (query && open)
          state.expanded.add('closed:' + key);
        else
          state.expanded.delete('closed:' + key);
        if (!open && !root.problem && !entry) void load(source, id);
        setExpanded(key, !open);
      };
      const sel = state.selection;
      const rootChosen = sel?.source === source && sel.id === id && !sel.key;
      group.append(treeRow(
          root.name, source, key, () => select(source, id), toggle, open,
          root.problem     ? 'Unavailable' :
              root.default ? 'Default' :
                             '',
          rootChosen));
      if (!open) continue;
      const nest = el('div', 'children');
      group.append(nest);
      if (root.problem || entry?.error)
        nest.append(message(root.problem || entry.error, true));
      else if (!entry?.data)
        nest.append(message('Loading inventory…'));
      else {
        for (const warning of entry.data.warnings || []) nest.append(message(warning));
        if (!children.length && (query || !entry.data.warnings?.length)) {
          nest.append(message(
              query                 ? 'No matching items.' :
                  source === 'site' ? 'No items in the saved site inventory.' :
                                      'This workspace has no items.'));
        }
        childrenInto(nest, children, source, id, key);
      }
    }
  }
  if (prior?.key || prior?.toggle) {
    const attr = prior.key ? 'data-key' : 'data-toggle';
    list.querySelector('[' + attr + '="' + CSS.escape(prior.key || prior.toggle) + '"]')?.focus({preventScroll: true});
  }
  directory.scrollTop = state.inventoryScroll;
}
function showView(view) {
  const directory = $('directory');
  if (directory.clientHeight) state.inventoryScroll = directory.scrollTop;
  state.view.controller?.abort();
  state.view = view;
  document.body.classList.add('with-detail');
  renderDetail();
  $('detail').scrollTop = 0;
  $('detail').querySelector('h2')?.focus({preventScroll: true});
}
function directoryBack() {
  state.view.controller?.abort();
  document.body.classList.remove('with-detail');
  state.view = {type: 'item'};
  renderDetail();
  const selected = $('sources').querySelector('.selected .row-name');
  $('directory').scrollTop = state.inventoryScroll;
  (selected || $('filter')).focus({preventScroll: true});
}
function navigateBack(label, click, className) {
  const back = button('', click, className);
  back.append(icon('chevron'), document.createTextNode(label));
  return back;
}
function projectPath(projects, id) {
  const path = [];
  const seen = new Set();
  let project = projects.get(id);
  while (project && !seen.has(project.id)) {
    seen.add(project.id);
    path.push(project.name);
    project = projects.get(project.parent);
  }
  return path.reverse().join(' / ');
}
async function operation(label, fn) {
  if (state.busy) return;
  const view = state.view;
  state.busy = true;
  view.error = '';
  view.progress = label;
  $('directory').inert = true;
  renderDetail();
  try {
    await fn();
  } catch (e) {
    state.view.error = errorText(e);
  } finally {
    view.progress = '';
    state.busy = false;
    $('directory').inert = false;
    renderTree();
    renderDetail();
    $('detail').querySelector('h2')?.focus({preventScroll: true});
  }
}
function renderItem(target, view) {
  const {source, id, key, root, entry, item} = selected();
  if (!root) {
    if (state.roots) target.append(message('No item selected.'));
    return;
  }
  if (key && !item) {
    target.append(heading(root.name));
    if (entry?.error)
      target.append(message(entry.error, true));
    else
      target.append(message(!entry?.data ? 'Loading inventory…' : 'This item is no longer in the inventory.'));
    return;
  }
  if (!item) {
    target.append(heading(root.name, source === 'site' ? 'Tableau site' : 'Local workspace', source));
    if (source === 'site' && root.site && root.site !== root.name) target.append(props([['Site', root.site]]));
    if (root.problem) target.append(message(root.problem, true));
    const buttons = [];
    if (source === 'site' && !root.problem) {
      buttons.push(button('Refresh from Tableau', () => operation('Refreshing site inventory…', async () => {
        await load(source, id, true);
        const refreshed = cached(source, id);
        if (refreshed.error) throw new Error(refreshed.error);
        view.notice = 'Site inventory refreshed.';
      })));
    }
    if (!root.problem) {
      buttons.push(button(source === 'site' ? 'Download multiple items' : 'Upload multiple items', async () => {
        showView({type: 'bulk', source, id, keys: new Set(), filter: '', page: 0});
        await load(source, id);
      }));
    }
    if (entry?.error) target.append(message(entry.error, true));
    for (const warning of entry?.data?.warnings || []) target.append(message(warning));
    if (buttons.length) target.append(group(...buttons));
  } else {
    const projects = new Map(entry.data.projects.map(p => [p.id, p]));
    target.append(heading(item.name, kind[item.kind]?.[0] || item.kind, item.kind));
    const buttons = [];
    for (const action of Object.keys(actions)) {
      if (!item.actions?.includes(action)) continue;
      if (action === 'lineage' && !['workbook', 'datasource'].includes(item.kind)) continue;
      const label = action === 'openPayload' && item.kind === 'workbook' ? 'Open workbook' : actions[action];
      const control = button(label, () => {
        if (Object.hasOwn(verbs, action)) {
          startEdit(action, source, id, [item]);
        } else if (action === 'lineage') {
          showSiteDetails(item, id);
        } else if (action === 'openMetadata') {
          showMetadata(item, id);
        } else {
          operation('Opening…', async () => {
            const result = await request('open', {source, id, action, keys: [item.key]});
            view.notice = result.message;
          });
        }
      });
      if (action === 'download' || label === 'Open workbook') control.classList.add('primary');
      buttons.push(control);
    }
    if (buttons.length) target.append(group(...buttons));
    const showLocalLineage = source === 'workspace' && item.actions?.includes('openMetadata');
    const provenance = item.sourceSite ? ['Source site', item.sourceSite] : ['Source environment', item.sourceEnvironment];
    const details = source === 'site' ?
        [['Site', root.site || 'Default site'], ['Environment', root.name], ['Server', root.server],
         ['Project', projectPath(projects, item.project)], ['Tableau ID', item.luid], ['Updated', displayDate(item.updated)],
         ['Inventory status', item.state], ['Last observed', displayDate(item.observation)]] :
        [['Workspace', root.name], ...(showLocalLineage ? [] : [provenance]),
         ['Local changes', item.state === 'dirty' ? 'Modified since download' : undefined]];
    target.append(props(details));
    if (item.detail && source === 'site') target.append(message(item.detail));
    if (showLocalLineage) renderItemLineage(target, view, 'localLineage', id, item, provenance);
    if (source === 'site' && item.actions?.includes('lineage')) renderItemLineage(target, view, 'lineage', id, item);
    if (item.state === 'missing') target.append(message('The file is missing from this workspace.'));
    if (item.state === 'invalid') target.append(message('TADX could not read this item. Check its files in the workspace.'));
  }
  if (view.notice) target.append(message(view.notice));
}

function renderItemLineage(target, view, method, id, item, provenance) {
  const section = el('section');
  const title = band('Lineage');
  title.id = 'item-lineage-heading';
  section.setAttribute('aria-labelledby', title.id);
  section.append(title);
  if (provenance?.[1]) section.append(props([provenance]));
  target.append(section);
  if (!view.lineage) {
    const lineage = view.lineage = {};
    view.controller = new AbortController();
    void request(method, {id, key: item.key}, view.controller.signal).then(graph => {
      lineage.graph = graph;
    }, error => {
      lineage.error = errorText(error);
    }).finally(() => {
      if (state.view === view && view.lineage === lineage) renderDetail();
    });
  }
  const {graph, error} = view.lineage;
  if (graph) {
    const diagram = lineageDiagram(graph);
    if (diagram) section.append(diagram);
    else if (graph.complete) section.append(message(method === 'lineage' ? 'Tableau reported no related items.' :
        'No related items were recorded.'));
    if (graph.notice || !graph.complete) section.append(message(graph.notice || 'Some relationships could not be loaded.'));
  } else if (error) {
    section.append(message(error, true), group(button('Retry lineage', () => {
      view.lineage = undefined;
      renderDetail();
    })));
  } else section.append(message(method === 'lineage' ? 'Reading lineage from Tableau…' : 'Reading saved lineage…'));
}
function displayDate(value) {
  if (!value) return '';
  const date = new Date(value);
  if (Number.isNaN(date.valueOf())) return '';
  const options = {dateStyle: 'medium'};
  if (/^\d{4}-\d{2}-\d{2}$/.test(value)) options.timeZone = 'UTC';
  return date.toLocaleDateString(undefined, options);
}

async function showSiteDetails(item, id) {
  const v = {type: 'siteDetails', item, id, controller: new AbortController()};
  showView(v);
  try {
    v.details = await request('details', {id, key: item.key}, v.controller.signal);
  } catch (e) {
    v.error = errorText(e);
  }
  if (state.view === v) renderDetail();
}

function renderSiteDetails(target, v) {
  target.append(heading(v.item.name, kind[v.item.kind]?.[0], v.item.kind), band('Fields'));
  if (!v.details) {
    if (v.error) target.append(group(button('Retry details', () => showSiteDetails(v.item, v.id))));
    else target.append(message('Reading field details from Tableau…'));
    return;
  }
  if (v.details.notice) target.append(message(v.details.notice));
  if (!v.details.groups.some(group => group.fields.length)) {
    target.append(message('Tableau returned no fields.'));
    return;
  }
  v.fieldBrowser ??= fieldBrowser(v.details.groups, v.item.kind === 'workbook', props);
  target.append(v.fieldBrowser);
}

function renderDownloadChoices(target, editor) {
  const p = editor.params;
  const yesNo = value => value ? 'Yes' : 'No';
  const options = [['Destination workspace', rootFor('workspace', p.workspace)?.name || 'Choose a workspace'],
    ['Replace existing local files', yesNo(p.overwrite)]];
  if ('includeExtract' in p) options.push(['Include extracts', yesNo(p.includeExtract)],
      ['Include referenced published data sources', yesNo(p.includePds)]);
  target.append(band('Download choices'), props(options), group(downloadButton(editor)));
}

function downloadButton(editor) {
  const control = button('Download', () => operation('Starting download…', async () => {
    await finishSubmission(editor, await request('download', editor.params));
  }), 'primary');
  const workspace = rootFor('workspace', editor.params.workspace);
  control.disabled = !workspace || Boolean(workspace.problem);
  return control;
}

async function showMetadata(item, id) {
  const v = {type: 'metadata', item};
  showView(v);
  try {
    v.metadata = await request('open', {action: 'openMetadata', source: 'workspace', id, keys: [item.key]});
  } catch (e) {
    v.error = errorText(e);
  }
  if (state.view === v) renderDetail();
}

function renderMetadata(target, v) {
  target.append(heading(v.item.name, 'Metadata', 'metadata'));
  const m = v.metadata;
  if (!m) {
    if (!v.error) target.append(message('Reading metadata…'));
    return;
  }
  target.append(props([
    ['Type', kind[m.kind]?.[0] || m.kind], ['Source site', m.site], ['Source environment', m.environment],
    ['Source server', m.server], ['Project', m.project], ['Tableau ID', m.tableauId], ['Downloaded', displayDate(m.downloaded)],
    ['File', m.file], ['File type', m.fileType], ['Lineage for', kind[m.resource]?.[0]],
  ]));
  const portability = {'source-site-bound': 'Uses published data sources on the source site',
    'self-contained': 'Self-contained'};
  const dependencies = typeof m.dependenciesAcquired === 'boolean' ? (m.dependenciesAcquired ? 'Yes' : 'No') : undefined;
  if (m.portability || dependencies !== undefined || m.composition) {
    target.append(band('Content'), props([
      ['Portability', portability[m.portability] || m.portability], ['Downloaded dependencies', dependencies],
      ['Composition', m.composition],
    ]));
  }
  for (const [label, sources] of [['Published data sources', m.sources], ['Parent data sources', m.parentSources]]) {
    if (sources?.length) {
      target.append(band(label));
      const list = el('ul', 'metadata-sources');
      for (const name of sources) list.append(el('li', '', name));
      target.append(list);
    }
  }
  if (m.lineageStatus || m.nodeCount !== undefined) {
    const status = {complete: 'Complete', partial: 'Partial', unavailable: 'Unavailable'};
    const direction = {upstream: 'Inputs', downstream: 'Used by', both: 'Inputs and used by'};
    target.append(band('Saved lineage'), props([
      ['Status', status[m.lineageStatus] || m.lineageStatus], ['Direction', direction[m.lineageDirection]],
      ['Depth', m.lineageDepth], ['Items', m.nodeCount], ['Relationships', m.edgeCount],
      ['Includes fields', typeof m.includesFields === 'boolean' ? (m.includesFields ? 'Yes' : 'No') : undefined],
    ]));
  }
}

function bulkView(target, v) {
  const source = rootFor(v.source, v.id);
  target.append(heading(v.source === 'site' ? 'Select items to download' : 'Select items to upload', source.name));
  const entry = cached(v.source, v.id);
  if (entry?.error) {
    target.append(message(entry.error, true));
    return;
  }
  if (!entry?.data) {
    target.append(message('Loading inventory…'));
    return;
  }
  const action = v.source === 'site' ? 'download' : 'upload';
  const data = entry.data;
  const available = data.items.filter(i => i.actions.includes(action));
  const body = el('div', 'form-body');
  target.append(body);
  const q = filterBox('Filter items', v.filter, val => {
    v.filter = val;
    v.page = 0;
    update();
  });
  const count = el('p', 'subtext');
  const rows = el('ul', 'bulk-list');
  const pages = el('div', 'pages');
  const next = button('Continue', () => startEdit(action, v.source, v.id, available.filter(i => v.keys.has(i.key)), v));
  const projects = new Map(data.projects.map(p => [p.id, p]));
  function update() {
    const query = v.filter.trim().toLowerCase();
    const filtered = available.filter(
        i => [i.name, i.kind, i.path, i.project && projectPath(projects, i.project)]
                 .filter(Boolean)
                 .join(' ')
                 .toLowerCase()
                 .includes(query));
    const pageSize = 25;
    const total = Math.ceil(filtered.length / pageSize);
    v.page = Math.min(v.page, Math.max(0, total - 1));
    count.textContent = v.keys.size + ' of 100 selected';
    next.disabled = !v.keys.size;
    rows.replaceChildren();
    for (const item of filtered.slice(v.page * pageSize, (v.page + 1) * pageSize)) {
      const li = el('li');
      const row = check(item.name, v.keys.has(item.key), checked => {
        if (checked)
          v.keys.add(item.key);
        else
          v.keys.delete(item.key);
        count.textContent = v.keys.size + ' of 100 selected';
        next.disabled = !v.keys.size;
        for (const input of rows.querySelectorAll('input')) input.disabled = !input.checked && v.keys.size >= 100;
      });
      row.firstChild.disabled = !v.keys.has(item.key) && v.keys.size >= 100;
      row.firstChild.after(icon(item.kind));
      const where = v.source === 'site' ? projectPath(projects, item.project) : '';
      li.append(row, el('span', 'subtext', [kind[item.kind]?.[0] || item.kind, where].filter(Boolean).join(' · ')));
      rows.append(li);
    }
    if (!filtered.length)
      rows.append(el('li', 'message', query ? 'No matching items.' : 'No items are available for this transfer.'));
    pages.replaceChildren();
    if (total > 1) {
      const prev = button('Previous', () => {
        v.page--;
        update();
      });
      const more = button('Next', () => {
        v.page++;
        update();
      });
      prev.disabled = !v.page;
      more.disabled = v.page + 1 >= total;
      pages.append(prev, el('span', '', 'Page ' + (v.page + 1) + ' of ' + total), more);
    }
  }
  body.append(q, count, rows, pages);
  target.append(group(next));
  update();
}
function startEdit(action, source, id, items, bulk) {
  const params = {action, source, id, keys: items.map(i => i.key)};
  if (action === 'download' || action === 'upload') params.overwrite = false;
  if (action === 'download' || action === 'move') {
    const choices = rootsFor('workspace').filter(r => !r.problem && (action !== 'move' || r.id !== id));
    params.workspace = choices.find(r => r.default)?.id || (choices.length === 1 ? choices[0].id : '');
  }
  if (action === 'download' && items.some(i => i.kind === 'workbook')) {
    params.includeExtract = true;
    params.includePds = false;
  }
  if (action === 'delete' && items.some(i => i.state === 'dirty')) params.includeChanges = false;
  const editor = {type: 'edit', params, items, bulk};
  showView(editor);
}

function renderNewWorkspace(target, view) {
  target.append(heading('New workspace'));
  if (view.created) {
    const {name, warning} = view.created;
    target.append(message(warning || `Created ${name}. Reload the inventory to find it.`));
    target.append(group(button('Reload inventory', reload)));
    return;
  }
  const form = el('form');
  const fields = el('div', 'form-body');
  const input = el('input');
  input.type = 'text';
  input.maxLength = 128;
  input.required = true;
  input.setAttribute('aria-label', 'Workspace name');
  input.value = view.name;
  const create = el('button', 'primary', 'Create workspace');
  create.type = 'submit';
  create.disabled = !view.name.trim();
  input.oninput = () => {
    view.name = input.value;
    create.disabled = !view.name.trim();
  };
  fields.append(field('Workspace name', input));
  form.append(fields, group(create));
  form.onsubmit = event => {
    event.preventDefault();
    void operation('Creating workspace…', async () => {
      view.created = await request('createWorkspace', {name: view.name.trim()});
      const {name, warning} = view.created;
      state.roots = await request('roots', {});
      if (!rootFor('workspace', name)) return;
      state.expanded.add(rowKey('workspace', name));
      state.selection = {source: 'workspace', id: name};
      showView({type: 'item', notice: warning || 'Workspace created.'});
      await load('workspace', name);
    });
  };
  target.append(form);
}

function editView(target, v) {
  const p = v.params;
  const root = rootFor(p.source, p.id);
  const count = v.items.length === 1 ? v.items[0].name : v.items.length + ' items';
  target.append(heading(verbs[p.action], count + ' · ' + root.name));
  const body = el('div', 'form-body');
  target.append(body);
  let ready = true;
  if (p.action === 'download' || p.action === 'move') {
    const choices = rootsFor('workspace').filter(r => !r.problem && (p.action !== 'move' || r.id !== p.id));
    body.append(picker('Destination workspace', choices.map(r => [r.id, r.name]), p.workspace, id => {
      p.workspace = id;
      renderDetail();
    }));
    if (!choices.length) body.append(message('No destination workspace is available.'));
    ready = choices.some(r => r.id === p.workspace);
  }
  if (p.action === 'upload') {
    const choices = rootsFor('site').filter(r => !r.problem);
    body.append(picker('Destination site', choices.map(r => [r.id, r.name]), p.environment, id => {
      p.environment = id;
      p.project = '';
      delete p.datasourceBindings;
      v.projectPicker = {};
      if (id) void load('site', id);
      renderDetail();
    }));
    const entry = p.environment && cached('site', p.environment);
    const projects = entry?.data?.projects || [];
    const selectable = projects.filter(pr => !pr.unavailable);
    if (!choices.length) body.append(message('No destination site is available.'));
    if (entry?.error) body.append(message(entry.error, true));
    if (p.environment && !entry?.data && !entry?.error) body.append(message('Loading cached projects…'));
    if (entry?.data && !selectable.length) {
      body.append(message('No destination projects are cached.'));
      body.append(button(
          'Refresh from Tableau', () => operation('Refreshing site inventory…', () => load('site', p.environment, true))));
    }
    if (selectable.length) body.append(projectPicker({
      projects, selected: p.project, state: v.projectPicker ??= {}, disabled: state.busy,
      onSelect: id => { p.project = id; renderDetail(); },
    }));
    if (v.items.length === 1) {
      const name = el('input');
      name.type = 'text';
      name.setAttribute('aria-label', 'Publish as');
      name.placeholder = v.items[0].name;
      name.value = p.publishName || '';
      name.oninput = () => {
        if (name.value.trim()) p.publishName = name.value;
        else delete p.publishName;
      };
      body.append(field('Publish as', name));
    }
    body.append(picker(
        'Publish mode', [['create', 'Create new content'], ['overwrite', 'Overwrite matching content']],
        p.overwrite ? 'overwrite' : 'create', mode => {
          p.overwrite = mode === 'overwrite';
        }, false));
    ready = Boolean(p.environment) && selectable.some(pr => pr.id === p.project);
  }
  if (p.action === 'download') {
    body.append(check('Replace existing local files', p.overwrite, v => {
      p.overwrite = v;
    }));
    if ('includeExtract' in p)
      body.append(check('Include extracts', p.includeExtract, v => {
                    p.includeExtract = v;
                  }), check('Include referenced published data sources', p.includePds, v => {
                    p.includePds = v;
                  }));
  }
  if (p.action === 'delete' && 'includeChanges' in p) {
    body.append(check('Include local changes', p.includeChanges, value => {
      p.includeChanges = value;
      renderDetail();
    }));
    ready = p.includeChanges;
  }
  if (p.action === 'download') {
    const buttons = [downloadButton(v)];
    buttons.push(button('Preview', () => showView({type: 'downloadChoices', editor: v})));
    target.append(group(...buttons));
    return;
  }
  const preview = button('Preview', () => operation('Preparing preview…', async () => {
    const result = await request('preview', p);
    showView({type: 'preview', editor: v, result});
  }));
  preview.disabled = !ready;
  target.append(group(preview));
}

function transferView(target, entry) {
  const status = entry.status;
  const reported = status.items || [];
  const items = entry.selection.length ? entry.selection : reported;
  const labels = {
    download: ['Downloading…', 'Downloaded'], upload: ['Uploading…', 'Uploaded'],
    move: ['Moving…', 'Moved'], delete: ['Deleting…', 'Deleted']
  };
  const [inProgress, done] = labels[entry.action] || ['In progress…', 'Completed'];
  const stateText = {pending: inProgress, succeeded: done, partial: 'Partially completed',
    failed: 'Failed', skipped: 'Not started', unknown: 'Outcome unknown'};
  const distinct = items.length ? items : [{name: 'Previous transfer'}];
  const bySelector = new Map(reported.filter(r => r.selector).map(r => [r.selector, r]));
  for (const item of distinct) {
    const row = bySelector.get(item.selector) || (items === reported ? item :
        (distinct.length === 1 && reported.length === 1 && !reported[0].selector ? reported[0] : undefined));
    const card = el('article', 'receipt');
    const title = item.name || row?.name || kind[entry.kind]?.[0] || 'Item';
    const name = el('h3', '', title);
    if (entry.kind) name.prepend(icon(entry.kind), ' ');
    card.append(name);
    // An interrupted job's last snapshot may still contain unfinished rows.
    let stateName = row?.state || status.state;
    if (stateName === 'pending' && !entry.watching && status.state === 'unknown') stateName = 'unknown';
    if (!row && status.state === 'partial') stateName = 'unknown';
    const summary = entry.restored ? (entry.checkError ? 'Status unavailable' : 'Checking status…') :
        stateText[stateName] || 'Outcome unknown';
    card.append(el('p', '', [summary, entry.destination || entry.workspace].filter(Boolean).join(' · ')));
    if (row?.message || status.message) card.append(message(row?.message || status.message, stateName === 'failed'));
    if (!entry.checkError && stateName === 'failed' && entry.action === 'download') {
      card.append(el('p', 'subtext', 'Return to the item to review the download options.'));
    }
    if (entry.action === 'download' && row?.path && row.workspace === entry.workspace) {
      const local = cached('workspace', row.workspace)?.data?.items.find(i =>
          i.path === row.path && i.luid === row.luid && i.kind === entry.kind);
      const location = el('details');
      location.append(el('summary', '', 'File location'), el('p', 'subtext', row.path));
      card.append(location);
      if (local) {
        const controls = [];
        if (local.kind === 'workbook' && local.actions.includes('openPayload')) {
          controls.push(button('Open workbook', () => openTransferFile(local, row.workspace, 'openPayload')));
        }
        if (local.actions.includes('reveal')) controls.push(button('Reveal folder', () => openTransferFile(local, row.workspace, 'reveal')));
        if (controls.length) card.append(group(...controls));
      }
    }
    target.append(card);
  }
  if (entry.checkError) {
    target.append(message('Could not update this transfer. ' + entry.checkError, true));
    if (!entry.watching) target.append(group(button('Refresh status', () => {
      entry.failures = 0;
      entry.watching = true;
      entry.checkError = '';
      renderDetail();
      scheduleTransfers(0);
    })));
  }
}
function openTransferFile(item, workspace, action) {
  void operation('Opening…', async () => {
    const result = await request('open', {source: 'workspace', id: workspace, action, keys: [item.key]});
    state.view.notice = result.message;
  });
}
function renderDatasourceBindings(target, view, dependencies) {
  const {params} = view.editor;
  const destination = cached('site', params.environment)?.data;
  const projects = new Map((destination?.projects || []).map(project => [project.id, project]));
  const choiceLabel = item => [item.name, projectPath(projects, item.projectId) || item.project].filter(Boolean).join(' · ');
  const catalog = new Map((destination?.items || []).filter(item => item.kind === 'datasource' && item.luid)
      .map(item => [item.luid, choiceLabel({...item, projectId: item.project, project: ''})]));
  view.bindingDraft ??= new Map((params.datasourceBindings || []).map(binding => [binding.source, binding.targetLuid]));
  view.datasourceSearch ??= new Map();
  async function updatePreview() {
    const datasourceBindings = [...view.bindingDraft].map(([source, targetLuid]) => ({source, targetLuid}));
    const editor = {...view.editor, params: {...params, datasourceBindings}};
    const result = await request('preview', editor.params);
    showView({type: 'preview', editor, result, showMappings: true, datasourceSearch: view.datasourceSearch});
  }
  target.append(band('Published data sources'));
  for (const dependency of dependencies) {
    const section = el('div', 'binding-row');
    const name = dependency.name || 'Published data source';
    const searchState = view.datasourceSearch.get(dependency.source) || {query: dependency.name || ''};
    view.datasourceSearch.set(dependency.source, searchState);
    const descriptions = {
      mapped: dependency.target ? `Mapped to ${dependency.target.name}.` : 'An explicit mapping is selected.',
      available: dependency.target ? `Available on the destination as ${dependency.target.name}.` :
          'A matching data source is available on the destination.',
      missing: 'Choose the published copy on the destination site if you need to change this reference.',
      unknown: 'Tableau will verify this data source when you publish.',
    };
    section.append(el('h3', '', name), el('p', 'subtext', descriptions[dependency.status] || descriptions.unknown));
    const candidates = new Map([...(dependency.candidates || []), dependency.target, ...(searchState.result?.items || [])]
        .filter(candidate => candidate?.luid).map(candidate => [candidate.luid, candidate]));
    const labelCounts = new Map();
    for (const item of candidates.values()) {
      const label = choiceLabel(item);
      labelCounts.set(label, (labelCounts.get(label) || 0) + 1);
    }
    const suggestions = new Map([...candidates].map(([luid, item]) => {
      const label = choiceLabel(item);
      return [luid, labelCounts.get(label) > 1 && item.contentUrl ? `${label} · ${item.contentUrl}` : label];
    }));
    const label = `Destination data source for ${name}`;
    const select = el('select');
    select.setAttribute('aria-label', label);
    select.size = 4;
    const selected = () => view.bindingDraft.get(dependency.source) || '';
    const feedback = el('p', 'subtext');
    feedback.setAttribute('role', 'status');
    const filterOptions = value => {
      const query = value.trim().toLowerCase();
      const options = new Map(suggestions);
      if (selected() && !options.has(selected())) {
        options.set(selected(), catalog.get(selected()) || 'Selected data source');
      }
      let omitted = false;
      if (query || catalog.size <= 8) {
        for (const [id, label] of catalog) {
          if (options.has(id) || !label.toLowerCase().includes(query)) continue;
          if (options.size >= 24) { omitted = true; break; }
          options.set(id, label);
        }
      }
      select.replaceChildren(new Option('Use the workbook’s existing reference', ''));
      const matches = [...options].sort((left, right) => left[1].localeCompare(right[1]));
      for (const [id, text] of matches) select.append(new Option(text, id));
      select.value = selected();
      const liveResult = searchState.searched === value.trim() ? searchState.result : null;
      if (liveResult?.more) feedback.textContent = 'Tableau has more matches. Check the project before selecting a result.';
      else if (liveResult && !liveResult.items.length) feedback.textContent = 'Tableau found no data source with that exact name on this site.';
      else if (omitted) feedback.textContent = 'Narrow your search to see more specific matches.';
      else feedback.textContent = '';
      feedback.hidden = !feedback.textContent;
    };
    filterOptions(searchState.query);
    select.onchange = () => {
      if (select.value) view.bindingDraft.set(dependency.source, select.value);
      else view.bindingDraft.delete(dependency.source);
      view.bindingsChanged = true;
      target.querySelector('[data-update-preview]').hidden = false;
      const confirm = target.querySelector('[data-confirm-preview]');
      if (confirm) confirm.disabled = true;
    };
    const search = button('Find exact name on Tableau', () => operation('Finding published data sources…', async () => {
      const name = searchState.query.trim();
      searchState.result = await request('searchDatasources', {id: params.environment, name});
      searchState.searched = name;
    }));
    search.disabled = !searchState.query.trim();
    section.append(filterBox(`Find a destination for ${name}`, searchState.query, value => {
      searchState.query = value;
      search.disabled = !value.trim();
      filterOptions(value);
    }), group(search));
    section.append(field(label, select), feedback);
    target.append(section);
  }
  const update = button('Update preview', () => operation('Checking data source mappings…', updatePreview), 'primary');
  const actions = group(update);
  actions.dataset.updatePreview = '';
  actions.hidden = !view.bindingsChanged;
  target.append(actions);
}

function previewView(target, v) {
  const {params, items} = v.editor;
  target.append(heading(verbs[params.action] + ' preview'));
  const source = rootFor(params.source, params.id);
  const rows = [['Source', source.name], ['Items', items.map(i => i.name).join(', ')]];
  if (params.workspace) rows.push(['Destination', rootFor('workspace', params.workspace)?.name]);
  if (params.environment) {
    const site = rootFor('site', params.environment);
    const projects = cached('site', params.environment)?.data?.projects || [];
    rows.push(
        ['Destination site', site.name],
        ['Project', projectPath(new Map(projects.map(p => [p.id, p])), params.project)]);
  }
  if (params.action === 'delete') rows.push(['Workspace path', items[0]?.path]);
  if (params.action === 'upload')
    rows.push(['Publish mode', params.overwrite ? 'Overwrite matching content' : 'Create new content'],
        ['Requested name', params.publishName?.trim()]);
  if ('includeChanges' in params) rows.push(['Include local changes', params.includeChanges ? 'Yes' : 'No']);
  target.append(props(rows));
  for (const g of v.result.groups) {
    if (g.message) target.append(message(g.message, g.state === 'failed'));
    if (g.problem === 'nameConflict' && items.length === 1) target.append(group(button('Change publish name', () => {
      showView(v.editor);
      target.querySelector('[aria-label="Publish as"]')?.focus();
    })));
    const documents = g.result?.items?.map(i => i.result) || [g.result];
    for (const doc of documents) {
      if (doc?.plan?.target) {
        const plan = doc.plan;
        const name = plan.workbook_name || plan.datasource_name || plan.flow_name || plan.filename;
        if (name) target.append(props([['Publish as', name], ['Project', plan.target.project_path]]));
      }
      for (const warning of [...(doc?.warnings || []), ...(doc?.plan?.warnings || [])]) {
        if (typeof warning === 'string') target.append(message(warning));
      }
    }
  }
  const actions = [];
  if (params.action === 'upload' && items.length === 1 && items[0].kind === 'workbook') {
    const workbook = v.result.groups.find(g => g.kind === 'workbook');
    if (workbook?.dependencies?.length) {
      if (v.showMappings || params.datasourceBindings?.length) {
        renderDatasourceBindings(target, v, workbook.dependencies);
        if (workbook.dependenciesOmitted) target.append(message('Additional dependencies are outside this preview.'));
      } else {
        actions.push(button('Map data sources', () => {
          v.showMappings = true;
          renderDetail();
          target.querySelector('.binding-row input')?.focus();
        }));
      }
    }
  }
  if (v.result.restriction) target.append(message(v.result.restriction));
  if (v.result.ticket) {
    const confirm = button('Confirm ' + params.action, () => operation('Submitting…', async () => {
      const ticket = v.result.ticket;
      // A lost reply can follow an accepted write. A used ticket
      // cannot be resubmitted.
      v.result.ticket = '';
      const result = await request('confirm', {ticket});
      await finishSubmission(v.editor, result);
    }), 'primary');
    confirm.dataset.confirmPreview = '';
    confirm.disabled = Boolean(v.bindingsChanged);
    actions.unshift(confirm);
  }
  if (actions.length) target.append(group(...actions));
}
function renderDetail() {
  const target = $('detail');
  const v = state.view;
  const active = document.activeElement;
  const focusLabel = target.contains(active) && active.getAttribute('aria-label');
  const caret = focusLabel && active.type === 'search' ? active.selectionStart : null;
  target.replaceChildren();
  if (v.type === 'item' || v.type === 'activity' || v.type === 'newWorkspace') {
    target.append(navigateBack('Inventory', directoryBack, 'back'));
  } else {
    let parent = {type: 'item'};
    let label = 'Back to item';
    if (v.type === 'preview' || v.type === 'downloadChoices') {
      parent = v.editor;
      label = 'Back to options';
    } else if (v.type === 'edit' && v.bulk) {
      parent = v.bulk;
      label = 'Back to selection';
    }
    target.append(navigateBack(label, () => showView(parent), 'back-item'));
  }
  if (v.type === 'item') renderItem(target, v);
  if (v.type === 'siteDetails') renderSiteDetails(target, v);
  if (v.type === 'metadata') renderMetadata(target, v);
  if (v.type === 'newWorkspace') renderNewWorkspace(target, v);
  if (v.type === 'downloadChoices') {
    target.append(heading('Download preview'), props([['Items', v.editor.items.map(item => item.name).join(', ')]]));
    renderDownloadChoices(target, v.editor);
  }
  if (v.type === 'bulk') bulkView(target, v);
  if (v.type === 'edit') editView(target, v);
  if (v.type === 'preview') previewView(target, v);
  if (v.type === 'result' || v.type === 'activity') {
    target.append(heading(v.type === 'activity' ? 'Activity' : verbs[v.action]));
    const entries = v.type === 'activity' ? receipts : v.entries;
    if (!state.roots) return;
    for (const entry of entries) transferView(target, entry);
    if (v.action === 'upload' && v.editor?.items.length === 1) {
      const problem = entries.find(entry => entry.status.state === 'failed' && entry.status.problem)?.status.problem;
      if (['datasourceBinding', 'datasourceUnmapped', 'datasourceConnection'].includes(problem)) {
        target.append(group(button('Review data source mappings', () => operation('Checking upload options…', async () => {
          const result = await request('preview', v.editor.params);
          showView({type: 'preview', editor: v.editor, result, showMappings: true});
        }))));
      } else if (problem) {
        target.append(group(button('Review upload options', () => showView(v.editor))));
      }
    }
    if (!entries.length) target.append(message('No transfers yet.'));
    if (v.notice) target.append(message(v.notice));
  }
  if (v.error) target.append(message(v.error, true));
  if (state.busy) {
    target.setAttribute('aria-busy', 'true');
    if (v.progress) target.append(message(v.progress));
    target.querySelectorAll('button,input,select').forEach(b => b.disabled = true);
  } else {
    target.removeAttribute('aria-busy');
    if (focusLabel) {
      const field = target.querySelector('[aria-label="' + CSS.escape(focusLabel) + '"]');
      if (field && !field.disabled) {
        field.focus({preventScroll: true});
        if (typeof caret === 'number' && field.type === 'search') field.setSelectionRange(caret, caret);
      }
    }
  }
}
$('filter').oninput = () => {
  for (const key of state.expanded)
    if (key.startsWith('closed:')) state.expanded.delete(key);
  renderTree();
};
// Native tree navigation complements the separate, labeled expand and select buttons.
$('sources').addEventListener('keydown', event => {
  if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
  const row = event.target.closest('.tree-row');
  if (!row) return;
  const label = row.querySelector('.row-name');
  const toggle = row.querySelector('.toggle');
  const expanded = toggle?.getAttribute('aria-expanded') === 'true';
  let destination;
  switch (event.key) {
    case 'ArrowRight':
      if (toggle && !expanded) toggle.click();
      else if (expanded) destination = row.nextElementSibling?.querySelector('.row-name');
      break;
    case 'ArrowLeft':
      if (expanded) toggle.click();
      else destination = row.closest('.children')?.previousElementSibling?.querySelector('.row-name');
      break;
    case 'ArrowDown':
    case 'ArrowUp':
    case 'Home':
    case 'End': {
      const labels = [...$('sources').querySelectorAll('.row-name')];
      const index = labels.indexOf(label);
      if (event.key === 'Home') destination = labels[0];
      if (event.key === 'End') destination = labels.at(-1);
      if (event.key === 'ArrowDown') destination = labels[index + 1];
      if (event.key === 'ArrowUp') destination = labels[index - 1];
      break;
    }
    default: return;
  }
  event.preventDefault();
  destination?.focus();
});
$('reload').className = 'icon-button';
$('reload').append(icon('reload'));
$('reload').onclick = reload;
$('activity').className = 'icon-button';
$('activity').append(icon('activity'));
$('activity').hidden = true;
$('activity').onclick = () => showView({type: 'activity'});
document.documentElement.classList.toggle('mac', /Mac/.test(navigator.platform || ''));
void reload().then(() => scheduleTransfers());
