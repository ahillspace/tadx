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
  field: 'M4 3h10v12H4z M7 7h4 M7 10h4',
  'field-calculated': 'M5 7h8 M5 11h8',
  'field-geographic': 'M16 9a7 7 0 1 1-14 0a7 7 0 1 1 14 0 M2 9h14 M9 2c-4 3-4 11 0 14c4-3 4-11 0-14',
  'field-date': 'M2.5 4.5h13v11h-13z M5.5 2.5v4 M12.5 2.5v4 M3 8h12',
  'field-datetime': 'M10 15H2.5V4.5h13v3 M5.5 2.5v4 M12.5 2.5v4 M3 8h6 M16 12a3.5 3.5 0 1 1-7 0a3.5 3.5 0 1 1 7 0 M12.5 10v2.5h1.5',
  'field-bin': 'M2.5 8h4v7h-4z M7 4h4v11H7z M11.5 6h4v9h-4z',
  'field-group': 'M8 13l5-5a2 2 0 0 0-3-3L4 11a3 3 0 1 0 4 4l6-6',
  'field-set': 'M11 9a4 4 0 1 1-8 0a4 4 0 1 1 8 0 M15 9a4 4 0 1 1-8 0a4 4 0 1 1 8 0',
  'field-hierarchy': 'M3 3h4v4H3z M12 3h3v4h-3z M12 11h3v4h-3z M7 5h5 M9 5v8h3',
  'field-parameter': 'M2 6h6 M11 6h5 M2 12h2 M7 12h9 M8 4h3v4H8z M4 10h3v4H4z',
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

export function lineageDiagram(graph) {
  const nodes = new Map(graph.nodes.map(node => [node.id, node]));
  const root = nodes.get(graph.root);
  if (!root) return null;
  const links = new Map();
  for (const edge of graph.edges) {
    for (const id of [edge.from, edge.to]) {
      if (!links.has(id)) links.set(id, []);
      links.get(id).push(edge);
    }
  }
  const titles = ['Data sources in this workbook', 'Inputs', 'Contains', 'Used by', 'Part of'];
  function neighbors(node, path, direction) {
    const groups = new Map();
    for (const edge of links.get(node.id) || []) {
      const outgoing = edge.from === node.id;
      const contains = edge.relationship === 'contains';
      const side = outgoing && !contains ? 'downstream' : 'upstream';
      if (direction && side !== direction && !(contains && outgoing)) continue;
      const other = nodes.get(outgoing ? edge.to : edge.from);
      if (!other || path.has(other.id)) continue;
      const workbookSource = node.kind === 'workbook' &&
          (contains && outgoing && ['embedded_datasource', 'datasource'].includes(other.kind) ||
           !contains && !outgoing && other.kind === 'datasource');
      const title = workbookSource ? titles[0] : contains ? (outgoing ? 'Contains' : 'Part of') : (outgoing ? 'Used by' : 'Inputs');
      if (!groups.has(title)) groups.set(title, new Map());
      groups.get(title).set(other.id, {node: other, direction: side});
    }
    return groups;
  }
  const figure = document.createElement('figure');
  figure.className = 'lineage-map';
  figure.setAttribute('aria-label', 'Lineage diagram');
  const path = new Set([root.id]);
  const groups = neighbors(root, path);
  if (!groups.size) return null;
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
  function renderBranches(parent, related, ancestry, depth) {
    for (const title of titles) {
      if (!related.has(title)) continue;
      const branch = document.createElement('section');
      branch.className = 'map-branch';
      const head = document.createElement(depth ? 'h4' : 'h3');
      head.textContent = title;
      const list = document.createElement('ul');
      const rows = [...related.get(title).values()].sort((a, b) => a.node.name.localeCompare(b.node.name));
      const appendNodes = batch => {
        for (const {node, direction} of batch) {
          const li = document.createElement('li');
          li.append(nodeLabel(node));
          const nextPath = new Set([...ancestry, node.id]);
          const next = neighbors(node, nextPath, direction);
          if (next.size && !depth) {
            const nested = document.createElement('div');
            nested.className = 'map-nested';
            renderBranches(nested, next, nextPath, depth + 1);
            li.append(nested);
          } else if (next.size) {
            const nested = document.createElement('details');
            nested.className = 'map-nested';
            const summary = document.createElement('summary');
            summary.textContent = 'More relationships';
            nested.append(summary);
            nested.addEventListener('toggle', () => {
              if (nested.open && nested.childElementCount === 1) renderBranches(nested, next, nextPath, depth + 1);
            });
            li.append(nested);
          }
          list.append(li);
        }
      };
      const limit = depth ? 3 : 5;
      appendNodes(rows.slice(0, limit));
      branch.append(head, list);
      if (rows.length > limit) {
        const more = document.createElement('button');
        more.type = 'button';
        more.className = 'more-related';
        more.textContent = 'Show ' + (rows.length - limit) + ' more';
        more.addEventListener('click', () => {
          appendNodes(rows.slice(limit));
          head.tabIndex = -1;
          head.focus({preventScroll: true});
          more.remove();
        });
        branch.append(more);
      }
      parent.append(branch);
    }
  }
  figure.append(nodeLabel(root, true));
  const branches = document.createElement('div');
  branches.className = 'map-branches';
  renderBranches(branches, groups, path, 0);
  figure.append(branches);
  return figure;
}
