import {icon} from './artifacts.js';

function projectNodes(projects) {
  const nodes = new Map(projects.map(project => [project.id, {...project, children: []}]));
  for (const node of nodes.values()) node.parent = nodes.get(node.parent);

  // A stale cache can contain a missing parent or a cycle. Keep every row
  // reachable and cut only the link that closes a cycle.
  const checked = new Set();
  for (const start of nodes.values()) {
    const chain = new Set();
    let node = start;
    while (node && !checked.has(node)) {
      chain.add(node);
      if (chain.has(node.parent)) node.parent = undefined;
      node = node.parent;
    }
    for (const visited of chain) checked.add(visited);
  }

  const roots = [];
  for (const node of nodes.values()) (node.parent?.children ?? roots).push(node);
  const compare = (a, b) => a.name.localeCompare(b.name) || a.id.localeCompare(b.id);
  roots.sort(compare);
  for (const node of nodes.values()) node.children.sort(compare);
  return {nodes, roots};
}

function projectPath(node) {
  const path = [];
  for (let current = node; current; current = current.parent) path.push(current.name);
  return path.reverse().join(' / ');
}

function filterProjects(nodes, query) {
  const included = new Set();
  const byPath = query.includes('/');
  for (const node of nodes.values()) {
    const name = byPath ? projectPath(node).replaceAll(/\s*\/\s*/g, '/') : node.name;
    if (!name.toLowerCase().includes(query)) continue;
    for (let current = node; current && !included.has(current); current = current.parent) included.add(current);
  }
  return included;
}

export function projectPicker({projects, selected, state, onSelect, disabled = false}) {
  const {nodes, roots} = projectNodes(projects);
  if (!state.expanded) {
    state.expanded = new Set();
    for (let parent = nodes.get(selected)?.parent; parent; parent = parent.parent) state.expanded.add(parent.id);
  }
  state.searchCollapsed ??= new Set();
  const field = document.createElement('fieldset');
  field.className = 'project-picker';
  field.disabled = disabled;
  const legend = document.createElement('legend');
  legend.textContent = 'Destination project';
  const filter = document.createElement('input');
  filter.type = 'search';
  filter.placeholder = 'Filter projects';
  filter.setAttribute('aria-label', 'Filter projects');
  filter.value = state.query ?? '';
  const tree = document.createElement('div');
  tree.className = 'project-tree';
  tree.setAttribute('role', 'tree');
  tree.setAttribute('aria-label', 'Destination project');
  const status = document.createElement('p');
  status.className = 'project-choice-status';
  status.setAttribute('role', 'status');
  const selection = document.createElement('p');
  selection.className = 'project-choice-status';
  selection.setAttribute('aria-live', 'polite');
  field.append(legend, filter, tree, status, selection);

  let rows = new Map();
  let included;
  function updateSelection() {
    for (const [node, row] of rows) {
      row.classList.toggle('selected', node.id === selected);
      row.setAttribute('aria-selected', String(node.id === selected));
    }
    selection.hidden = !nodes.has(selected);
    selection.textContent = selection.hidden ? '' : 'Selected: ' + projectPath(nodes.get(selected));
  }

  function activate(node) {
    const row = rows.get(node);
    if (!row) return;
    const previous = rows.get(nodes.get(state.active));
    if (previous) previous.tabIndex = -1;
    state.active = node.id;
    row.tabIndex = disabled ? -1 : 0;
  }

  function choose(node) {
    if (disabled || node.unavailable) return;
    selected = node.id;
    rows.get(node)?.focus({preventScroll: true});
    state.scrollTop = tree.scrollTop;
    updateSelection();
    onSelect(node.id);
  }

  function toggle(node) {
    if (disabled) return;
    const list = included ? state.searchCollapsed : state.expanded;
    if (list.has(node.id)) list.delete(node.id);
    else list.add(node.id);
    renderRows();
    rows.get(node)?.focus({preventScroll: true});
  }

  function listedChildren(node) {
    return included ? node.children.filter(child => included.has(child)) : node.children;
  }

  function renderRows(resetScroll = false) {
    const query = filter.value.trim().toLowerCase().replaceAll(/\s*\/\s*/g, '/');
    included = query ? filterProjects(nodes, query) : null;
    const scrollTop = resetScroll ? 0 : tree.scrollTop;
    const fragment = document.createDocumentFragment();
    rows = new Map();
    const pending = [];
    function pushSiblings(siblings, depth) {
      for (let index = siblings.length - 1; index >= 0; index--) {
        pending.push({node: siblings[index], depth, position: index + 1, size: siblings.length});
      }
    }
    pushSiblings(roots.filter(node => !included || included.has(node)), 1);
    while (pending.length) {
      const {node, depth, position, size} = pending.pop();
      const children = listedChildren(node);
      const row = document.createElement('div');
      row.className = 'tree-row project-choice';
      row.style.setProperty('--project-indent', Math.min(depth - 1, 7) * 12 + 'px');
      row.setAttribute('role', 'treeitem');
      row.setAttribute('aria-label', projectPath(node));
      row.setAttribute('aria-level', String(depth));
      row.setAttribute('aria-posinset', String(position));
      row.setAttribute('aria-setsize', String(size));
      if (node.unavailable || disabled) row.setAttribute('aria-disabled', 'true');
      row.tabIndex = -1;
      row.addEventListener('focus', () => activate(node));
      row.addEventListener('click', () => choose(node));
      if (children.length) {
        const expanded = included ? !state.searchCollapsed.has(node.id) : state.expanded.has(node.id);
        row.setAttribute('aria-expanded', String(expanded));
        const control = document.createElement('button');
        control.type = 'button';
        control.className = 'toggle';
        control.tabIndex = -1;
        control.setAttribute('aria-expanded', String(expanded));
        control.setAttribute('aria-label', (expanded ? 'Collapse ' : 'Expand ') + node.name);
        control.append(icon('chevron'));
        control.addEventListener('click', event => {
          event.stopPropagation();
          toggle(node);
        });
        row.append(control);
        if (expanded) pushSiblings(children, depth + 1);
      } else {
        const spacer = document.createElement('span');
        spacer.className = 'indent';
        row.append(spacer);
      }
      const label = document.createElement('span');
      label.className = 'project-choice-label';
      label.textContent = node.name;
      row.append(icon('folder'), label);
      if (node.unavailable) {
        const note = document.createElement('span');
        note.className = 'row-note';
        note.textContent = 'Unavailable';
        row.append(note);
      }
      rows.set(node, row);
      fragment.append(row);
    }
    tree.replaceChildren(fragment);
    tree.hidden = !rows.size;
    status.textContent = rows.size ? '' : 'No projects match your filter.';
    status.hidden = Boolean(rows.size);
    updateSelection();
    const active = [nodes.get(state.active), nodes.get(selected)].find(node => rows.has(node));
    activate(active ?? rows.keys().next().value);
    tree.scrollTop = scrollTop;
  }

  tree.addEventListener('keydown', event => {
    if (disabled || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) return;
    const active = nodes.get(state.active);
    const row = rows.get(active);
    if (!row) return;
    const expanded = row.getAttribute('aria-expanded');
    let destination;
    switch (event.key) {
      case 'ArrowRight':
        if (expanded === 'false') toggle(active);
        else if (expanded === 'true') destination = row.nextElementSibling;
        break;
      case 'ArrowLeft':
        if (expanded === 'true') toggle(active);
        else destination = rows.get(active.parent);
        break;
      case 'ArrowUp': destination = row.previousElementSibling; break;
      case 'ArrowDown': destination = row.nextElementSibling; break;
      case 'Home': destination = tree.firstElementChild; break;
      case 'End': destination = tree.lastElementChild; break;
      case 'Enter':
      case ' ': choose(active); break;
      default: return;
    }
    event.preventDefault();
    destination?.focus();
  });
  filter.addEventListener('input', () => {
    state.query = filter.value;
    state.searchCollapsed.clear();
    renderRows(true);
  });
  tree.addEventListener('scroll', () => { state.scrollTop = tree.scrollTop; });
  const previousScroll = state.scrollTop;
  renderRows();
  queueMicrotask(() => {
    if (tree.isConnected && previousScroll) tree.scrollTop = previousScroll;
  });
  return field;
}
