export const kind = {
  workbook: ['Workbook', 'Workbooks'],
  datasource: ['Data source', 'Data sources'],
  flow: ['Flow', 'Flows'],
  'pulse-definition': ['Pulse definition', 'Pulse definitions'],
  lineage: ['Lineage', 'Lineage'],
  metadata: ['Metadata', 'Metadata'],
  'pulse-metric': ['Pulse metric', 'Pulse metrics'],
  embedded_datasource: ['Embedded data source', 'Embedded data sources'],
  table: ['Table', 'Tables'],
  database: ['Database', 'Databases'],
};
const shapes = {
  site: 'M2 2.5h13v12H2z M2 7h13 M5 5h.1 M8 5h.1 M5 10h7',
  workspace: 'M1.5 5V3h5l2 2h7v9h-14z M2 7h13',
  folder: 'M1.5 4h5l2 2h7v8h-14z',
  workbook: 'M2 2.5h11v12H2z M5 2.5v12 M14 5h2v10 M7.5 7H11 M7.5 10H11',
  datasource: 'M3 4.5c0-3 12-3 12 0s-12 3-12 0z M3 4.5v8c0 3 12 3 12 0v-8 M3 8.5c0 3 12 3 12 0',
  flow: 'M1 7h4v4H1z M12 2h4v4h-4z M12 12h4v4h-4z M5 9h3V4h4 M8 9v5h4',
  'pulse-definition': 'M1 9h4l2-6 3 12 2-6h5',
  'pulse-metric': 'M1 9h4l2-6 3 12 2-6h5',
  lineage: 'M2 2h4v4H2z M12 7h4v4h-4z M2 12h4v4H2z M6 4h2v10H6 M8 9h4',
  metadata: 'M3 2h8l3 3v11H3z M6 7h5 M6 10h5 M6 13h3',
  database: 'M3 4c0-3 12-3 12 0s-12 3-12 0z M3 4v9c0 3 12 3 12 0V4',
  table: 'M2 3h14v12H2z M2 7h14 M7 7v8',
  file: 'M4 2h7l3 3v11H4z M10 2v4h4 M6 10h6',
  reload: 'M14.5 6a6 6 0 1 0 .2 5 M14.5 2.5v4h-4',
  choose: 'M1 4h5l2 2h7v3 M1 4v10h7 M10 12h6 M13 9l3 3-3 3',
  activity: 'M9 2a7 7 0 1 0 0 14 7 7 0 1 0 0-14z M9 4v5l4 2',
  chevron: 'm6 3 6 6-6 6',
};
export function icon(name) {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('viewBox', '0 0 18 18');
  svg.setAttribute('class', 'icon');
  svg.setAttribute('aria-hidden', 'true');
  const path = document.createElementNS(ns, 'path');
  svg.dataset.kind = name;
  path.setAttribute('d', name === 'embedded_datasource' ? shapes.datasource : shapes[name] ?? shapes.file);
  svg.append(path);
  return svg;
}

// The preview requests one hop. Each branch connects a reported neighbor to the
// selected item. The branch label preserves whether it contains, uses or feeds it.
export function lineageDiagram(graph) {
  const nodes = new Map(graph.nodes.map(node => [node.id, node]));
  const root = nodes.get(graph.root);
  const category = (edge, other) => {
    if (root.kind === 'workbook' &&
        (edge.relationship === 'contains' && other.kind === 'embedded_datasource' ||
         edge.relationship === 'upstream' && other.kind === 'datasource')) return 'Data sources in this workbook';
    if (edge.relationship === 'contains') return 'Contains';
    return edge.to === root.id ? 'Inputs' : 'Used by';
  };
  const groups = new Map();
  for (const edge of graph.edges) {
    if (edge.from !== root?.id && edge.to !== root?.id) continue;
    const other = nodes.get(edge.from === root.id ? edge.to : edge.from);
    if (!other || other === root) continue;
    const title = category(edge, other);
    if (!groups.has(title)) groups.set(title, new Map());
    groups.get(title).set(other.id, other);
  }
  const figure = document.createElement('figure');
  figure.className = 'lineage-map';
  figure.setAttribute('aria-label', 'Lineage diagram');
  if (!root || !groups.size) return null;
  function nodeLabel(node, selected = false) {
    const label = document.createElement('div');
    label.className = selected ? 'map-node selected-node' : 'map-node';
    const text = document.createElement('span');
    text.textContent = node.name;
    const type = document.createElement('small');
    type.textContent = node.kind === 'datasource' ? 'Published data source' : kind[node.kind]?.[0] || node.kind;
    text.append(type);
    label.append(icon(node.kind), text);
    return label;
  }
  figure.append(nodeLabel(root, true));
  const branches = document.createElement('div');
  branches.className = 'map-branches';
  for (const title of ['Data sources in this workbook', 'Inputs', 'Contains', 'Used by']) {
    if (!groups.has(title)) continue;
    const branch = document.createElement('section');
    branch.className = 'map-branch';
    const head = document.createElement('h3');
    head.textContent = title;
    const rows = [...groups.get(title).values()].sort((a, b) => a.name.localeCompare(b.name));
    const list = document.createElement('ul');
    const appendNodes = batch => {
      for (const node of batch) {
        const li = document.createElement('li');
        li.append(nodeLabel(node));
        list.append(li);
      }
    };
    appendNodes(rows.slice(0, 5));
    branch.append(head, list);
    if (rows.length > 5) {
      const more = document.createElement('button');
      more.type = 'button';
      more.className = 'more-related';
      more.textContent = 'Show ' + (rows.length - 5) + ' more';
      more.addEventListener('click', () => {
        appendNodes(rows.slice(5));
        head.tabIndex = -1;
        head.focus({preventScroll: true});
        more.remove();
      });
      branch.append(more);
    }
    branches.append(branch);
  }
  figure.append(branches);
  return figure;
}
