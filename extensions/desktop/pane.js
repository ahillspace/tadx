import {request} from './connection.js';

const $ = id => document.getElementById(id);
const kind = {
  workbook: ['Workbook', 'Workbooks'],
  datasource: ['Data source', 'Data sources'],
  flow: ['Flow', 'Flows'],
  'pulse-definition': ['Pulse definition', 'Pulse definitions'],
  lineage: ['Lineage', 'Lineage'],
};
const actions = {
  download: 'Download…',
  upload: 'Upload…',
  openRemote: 'Open in Tableau',
  openPayload: 'Open payload',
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
const shapes = {
  site: 'M2 2.5h13v12H2z M2 7h13 M5 5h.1 M8 5h.1 M5 10h7',
  workspace: 'M1.5 5V3h5l2 2h7v9h-14z M2 7h13',
  folder: 'M1.5 4h5l2 2h7v8h-14z',
  workbook: 'M2 2.5h11v12H2z M5 2.5v12 M14 5h2v10 M7.5 7H11 M7.5 10H11',
  datasource: 'M3 4.5c0-3 12-3 12 0s-12 3-12 0z M3 4.5v8c0 3 12 3 12 0v-8 M3 8.5c0 3 12 3 12 0',
  flow: 'M1 7h4v4H1z M12 2h4v4h-4z M12 12h4v4h-4z M5 9h3V4h4 M8 9v5h4',
  file: 'M4 2h7l3 3v11H4z M10 2v4h4 M6 10h6',
  reload: 'M14.5 6a6 6 0 1 0 .2 5 M14.5 2.5v4h-4',
  choose: 'M1 4h5l2 2h7v3 M1 4v10h7 M10 12h6 M13 9l3 3-3 3',
  activity: 'M9 2a7 7 0 1 0 0 14 7 7 0 1 0 0-14z M9 4v5l4 2',
  chevron: 'm6 3 6 6-6 6',
};
function icon(name) {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('viewBox', '0 0 18 18');
  svg.setAttribute('class', 'icon');
  svg.setAttribute('aria-hidden', 'true');
  const path = document.createElementNS(ns, 'path');
  path.setAttribute('d', shapes[name] ?? shapes.file);
  svg.append(path);
  return svg;
}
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
function heading(title, subtitle) {
  const h = el('div', 'heading');
  const label = el('h2', '', title);
  label.tabIndex = -1;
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
const localState = {
  clean: 'Unchanged locally',
  dirty: 'Changed locally',
  missing: 'Missing',
  invalid: 'Invalid'
};
const state = {
  roots: null,
  rootError: '',
  loading: false,
  cache: new Map(),
  expanded: new Set(),
  limits: new Map(),
  selection: null,
  view: {type: 'item'},
  busy: false,
};
const receiptKey = 'tadx.desktop.operation-ids.v1';
let receipts = [];
try {
  const stored = JSON.parse(localStorage.getItem(receiptKey) || '[]');
  if (Array.isArray(stored))
    receipts = stored.filter(id => typeof id === 'string' && id.length > 0 && id.length <= 256).slice(0, 100);
} catch { /* Host storage is optional. In-memory receipts remain available. */
}
function saveReceipts(groups) {
  const ids = groups.map(g => g.operationId).filter(id => typeof id === 'string' && id);
  receipts = [...new Set([...ids, ...receipts])].slice(0, 100);
  try {
    localStorage.setItem(receiptKey, JSON.stringify(receipts));
  } catch { /* The helper retains accepted operations. */
  }
  $('activity').hidden = !receipts.length;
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
      g = {type: 'kind', id: key, name: kind[item.kind]?.[1] || item.kind, children: []};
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
  const list = $('sources');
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
        container.append(treeRow(n.name, 'folder', key, toggle, toggle, Boolean(open), '', false));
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
    if (source === 'workspace') head.append(iconButton('Choose Workspace', 'choose', () => showView({type: 'choose'})));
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
                  source === 'site' ? 'No cached items.' :
                                      'No managed items.'));
        }
        childrenInto(nest, children, source, id, key);
      }
    }
  }
  if (prior?.key || prior?.toggle) {
    const attr = prior.key ? 'data-key' : 'data-toggle';
    list.querySelector('[' + attr + '="' + CSS.escape(prior.key || prior.toggle) + '"]')?.focus({preventScroll: true});
  }
}
function showView(view) {
  state.view = view;
  document.body.classList.add('with-detail');
  renderDetail();
  $('detail').scrollTop = 0;
  $('detail').querySelector('h2')?.focus({preventScroll: true});
}
function directoryBack() {
  document.body.classList.remove('with-detail');
  state.view = {type: 'item'};
  renderDetail();
  const selected = $('sources').querySelector('.selected .row-name');
  (selected || $('filter')).focus();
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
    target.append(heading(root.name, source === 'site' ? 'Configured site' : 'Registered workspace'), band('Details'));
    target.append(props(
        source === 'site' ? [['Server', root.server], ['Site', root.site || 'Default site']] :
                            [['Workspace', root.name], ['Availability', root.problem ? 'Unavailable' : 'Available']]));
    if (root.problem) target.append(message(root.problem, true));
    const buttons = [];
    if (source === 'site' && !root.problem) {
      buttons.push(button('Refresh Site Cache', () => operation('Refreshing site cache…', async () => {
        await load(source, id, true);
        const refreshed = cached(source, id);
        if (refreshed.error) throw new Error(refreshed.error);
        view.notice = 'Site cache refreshed.';
      })));
    }
    if (!root.problem) {
      buttons.push(button('Bulk Actions', async () => {
        showView({type: 'bulk', source, id, keys: new Set(), filter: '', page: 0});
        await load(source, id);
      }));
    }
    if (entry?.error) target.append(message(entry.error, true));
    for (const warning of entry?.data?.warnings || []) target.append(message(warning));
    if (buttons.length) target.append(band('Actions'), group(...buttons));
  } else {
    const projects = new Map(entry.data.projects.map(p => [p.id, p]));
    target.append(heading(item.name, kind[item.kind]?.[0] || item.kind), band('Details'));
    target.append(props(
        source === 'site' ?
            [
              ['Environment', root.name], ['Server', root.server], ['Site', root.site || 'Default site'],
              ['Project', projectPath(projects, item.project)], ['LUID', item.luid], ['State', item.state],
              ['Observed', item.observation], ['Updated', item.updated]
            ] :
            [
              ['Workspace', root.name], ['Path', item.path], ['File', item.file],
              ['State', localState[item.state] || item.state], ['LUID', item.luid], ['Source site', item.sourceSite],
              ['Source environment', item.sourceEnvironment], ['Source server', item.sourceServer],
              ['Source site ID', item.sourceSiteLuid]
            ]));
    if (item.detail) target.append(message(item.detail));
    const buttons = [];
    for (const action of Object.keys(actions)) {
      if (!item.actions?.includes(action)) continue;
      buttons.push(button(actions[action], () => {
        if (Object.hasOwn(verbs, action))
          startEdit(action, source, id, [item]);
        else
          operation('Opening…', async () => {
            const result = await request('open', {source, id, action, keys: [item.key]});
            view.notice = result.message;
          });
      }));
    }
    if (buttons.length) target.append(band('Actions'), group(...buttons));
  }
  if (view.notice) target.append(message(view.notice));
}
function bulkView(target, v) {
  const source = rootFor(v.source, v.id);
  target.append(heading('Bulk Actions', source.name));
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
      const where = v.source === 'site' ? projectPath(projects, item.project) : item.path;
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
    params.workspace = choices.find(r => r.default)?.id || '';
  }
  if (action === 'download' && items.some(i => i.kind === 'workbook')) {
    params.includeExtract = true;
    params.includePds = false;
  }
  if (action === 'delete' && items.some(i => i.state === 'dirty')) params.includeChanges = false;
  const editor = {type: 'edit', params, items, bulk};
  showView(editor);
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
      v.search = '';
      if (id) void load('site', id);
      renderDetail();
    }));
    const entry = p.environment && cached('site', p.environment);
    const projects = entry?.data?.projects || [];
    const byId = new Map(projects.map(pr => [pr.id, pr]));
    const paths = projects.filter(pr => !pr.unavailable)
                      .map(pr => [pr.id, projectPath(byId, pr.id)])
                      .sort((a, b) => a[1].localeCompare(b[1]) || a[0].localeCompare(b[0]));
    if (!choices.length) body.append(message('No destination site is available.'));
    if (entry?.error) body.append(message(entry.error, true));
    if (p.environment && !entry?.data && !entry?.error) body.append(message('Loading cached projects…'));
    if (entry?.data && !paths.length) {
      body.append(message('No destination projects are cached.'));
      body.append(button(
          'Refresh Site Cache', () => operation('Refreshing site cache…', () => load('site', p.environment, true))));
    }
    if (paths.length) {
      const project = picker('Destination project', [], p.project, id => {
        p.project = id;
        renderDetail();
      });
      const select = project.querySelector('select');
      function filterProjects() {
        select.replaceChildren(new Option('Select…', ''));
        const query = (v.search || '').toLowerCase();
        for (const [id, path] of paths) {
          if (id === p.project || path.toLowerCase().includes(query)) select.append(new Option(path, id));
        }
        select.value = p.project || '';
      }
      filterProjects();
      body.append(filterBox('Filter projects', v.search || '', value => {
                    v.search = value;
                    filterProjects();
                  }), project);
    }
    body.append(picker(
        'Publish mode', [['create', 'Create new content'], ['overwrite', 'Overwrite matching content']],
        p.overwrite ? 'overwrite' : 'create', mode => {
          p.overwrite = mode === 'overwrite';
        }, false));
    ready = Boolean(p.environment) && paths.some(([id]) => id === p.project);
  }
  if (p.action === 'download') {
    body.append(check('Replace existing local artifacts', p.overwrite, v => {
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
  const preview = button('Preview', () => operation('Preparing preview…', async () => {
    const result = await request('preview', p);
    showView({type: 'preview', editor: v, result});
  }));
  preview.disabled = !ready;
  target.append(group(preview));
}
function rawResult(target, result, open = false) {
  if (result == null) return;
  const detail = el('details');
  detail.open = open;
  detail.append(el('summary', '', 'CLI details'), el('pre', '', JSON.stringify(result, (key, value) => key === 'help' ? undefined : value, 2)));
  target.append(detail);
}
function presentGroup(target, g) {
  const card = el('article', 'receipt');
  const title = kind[g.kind]?.[g.count === 1 ? 0 : 1] || g.kind;
  card.append(el('h3', '', g.count + ' ' + title), el('p', '', g.state));
  if (g.message) card.append(message(g.message));
  const warnings = [g.result?.warnings, g.result?.plan?.warnings].filter(Array.isArray).flat();
  for (const warning of new Set(warnings)) {
    if (typeof warning === 'string') card.append(message(warning));
  }
  if (g.operationId)
    card.append(el('code', '', g.operationId), group(button('Check Operation', () => inspect(g.operationId))));
  rawResult(card, g.result);
  target.append(card);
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
        ['Project', projectPath(new Map(projects.map(p => [p.id, p])), params.project)],
        ['Project ID', params.project]);
  }
  if (params.action === 'delete') rows.push(['Workspace path', items[0]?.path]);
  if (params.action === 'upload')
    rows.push(['Publish mode', params.overwrite ? 'Overwrite matching content' : 'Create new content']);
  if (params.action === 'download') rows.push(['Replace local copy', params.overwrite ? 'Yes' : 'No']);
  if ('includeExtract' in params)
    rows.push(
        ['Include extracts', params.includeExtract ? 'Yes' : 'No'],
        ['Include published sources', params.includePds ? 'Yes' : 'No']);
  if ('includeChanges' in params) rows.push(['Include local changes', params.includeChanges ? 'Yes' : 'No']);
  target.append(props(rows));
  for (const g of v.result.groups) presentGroup(target, g);
  if (v.result.restriction) target.append(message(v.result.restriction));
  if (v.result.ticket) {
    const confirm = button('Confirm ' + params.action, () => operation('Submitting…', async () => {
      const ticket = v.result.ticket;
      // A lost reply can follow an accepted write. A used ticket
      // cannot be resubmitted.
      v.result.ticket = '';
      const result = await request('confirm', {ticket});
      saveReceipts(result.groups);
      showView({type: 'result', action: params.action, result});
      const updated = new Set();
      if (params.source === 'workspace') updated.add(params.id);
      if (params.workspace) updated.add(params.workspace);
      for (const id of updated) {
        state.cache.delete(scopeKey('workspace', id));
        await load('workspace', id);
      }
    }));
    target.append(group(confirm));
  }
}
function inspect(id) {
  void operation('Checking operation…', async () => {
    const result = await request('inspect', {id});
    showView({type: 'receipt', id, result});
  });
}
function renderDetail() {
  const target = $('detail');
  const v = state.view;
  const active = document.activeElement;
  const focusLabel = target.contains(active) && active.getAttribute('aria-label');
  const caret = focusLabel && active.type === 'search' ? active.selectionStart : null;
  target.replaceChildren();
  if (v.type === 'item' || v.type === 'activity' || v.type === 'choose') {
    target.append(navigateBack('Directory', directoryBack, 'back'));
  } else {
    let parent = {type: 'item'};
    let label = 'Back to item';
    if (v.type === 'preview') {
      parent = v.editor;
      label = 'Back to options';
    } else if (v.type === 'edit' && v.bulk) {
      parent = v.bulk;
      label = 'Back to selection';
    } else if (v.type === 'receipt') {
      parent = {type: 'activity'};
      label = 'Back to Activity';
    }
    target.append(navigateBack(label, () => showView(parent), 'back-item'));
  }
  if (v.type === 'item') renderItem(target, v);
  if (v.type === 'choose') {
    target.append(heading('Choose Workspace'));
    const choices = rootsFor('workspace').filter(r => !r.problem);
    target.append(group(...choices.map(r => button(r.name, () => {
      state.expanded.add(rowKey('workspace', r.id));
      select('workspace', r.id);
      void load('workspace', r.id);
    }))));
    if (!choices.length) target.append(message('No available workspace is registered.'));
  }
  if (v.type === 'bulk') bulkView(target, v);
  if (v.type === 'edit') editView(target, v);
  if (v.type === 'preview') previewView(target, v);
  if (v.type === 'result') {
    target.append(heading(verbs[v.action] + ' result'));
    for (const g of v.result.groups) presentGroup(target, g);
  }
  if (v.type === 'activity') {
    target.append(heading('Activity'));
    for (const id of receipts) {
      const entry = el('article', 'receipt');
      entry.append(el('code', '', id), group(button('Check Operation', () => inspect(id))));
      target.append(entry);
    }
    if (!receipts.length) target.append(message('No accepted operations.'));
  }
  if (v.type === 'receipt') {
    target.append(
        heading('Operation', v.id), message(v.result.status || v.result.state || 'Current operation details'));
    const entry = el('div', 'receipt');
    rawResult(entry, v.result, true);
    target.append(entry, group(button('Check Operation', () => inspect(v.id))));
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
$('activity').hidden = !receipts.length;
$('activity').onclick = () => showView({type: 'activity'});
document.documentElement.classList.toggle('mac', /Mac/.test(navigator.platform || ''));
void reload();
