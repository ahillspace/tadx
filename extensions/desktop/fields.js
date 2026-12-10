import {icon} from './artifacts.js';

const collator = new Intl.Collator(undefined, {numeric: true, sensitivity: 'base'});
const subtypes = {
  BinField: ['Bin', 'field-bin'],
  CalculatedField: ['Calculated field', 'field-calculated'],
  CombinedSetField: ['Combined set', 'field-set'],
  GroupField: ['Group', 'field-group'],
  HierarchyField: ['Hierarchy', 'field-hierarchy'],
  Parameter: ['Parameter', 'field-parameter'],
  ParameterField: ['Parameter', 'field-parameter'],
  SetField: ['Set', 'field-set'],
};
const dataTypes = {
  string: ['Text', 'Abc'],
  boolean: ['Boolean', 'T|F'],
  integer: ['Number (whole)', '#'],
  real: ['Number (decimal)', '#'],
  float: ['Number (decimal)', '#'],
  numeric: ['Number', '#'],
  date: ['Date', 'field-date'],
  datetime: ['Date and time', 'field-datetime'],
  spatial: ['Spatial', 'field-geographic'],
  geometry: ['Spatial', 'field-geographic'],
};
const geography = /area.?code|city|country|county|geograph|latitude|longitude|postal|province|^state$|zip/i;
function node(tag, className, text) {
  const element = document.createElement(tag);
  if (className) element.className = className;
  if (text) element.textContent = text;
  return element;
}
function disclosure(name, symbol, className) {
  const details = node('details', className);
  const title = node('summary', 'schema-summary');
  title.append(icon(symbol), node('span', '', name));
  details.append(title);
  return details;
}

function fieldRow(field, props) {
  const item = node('details', 'schema-field');
  const row = node('summary', 'schema-summary');
  const [classification, special] = subtypes[field.type] || (field.formula ? subtypes.CalculatedField : []);
  const [dataType, symbol] = dataTypes[field.dataType?.toLowerCase()] || [field.dataType, 'field'];
  const marker = node('span', 'schema-marker');
  marker.dataset.role = field.role?.toLowerCase() || '';
  const typeIcon = geography.test(field.semanticRole || '') ? 'field-geographic' : symbol;
  marker.append(typeIcon.startsWith('field') ? icon(typeIcon) : node('span', '', typeIcon));
  marker.setAttribute('aria-hidden', 'true');
  row.append(marker, node('span', 'schema-name', field.name));
  if (classification) {
    const indicator = icon(special);
    indicator.setAttribute('role', 'img');
    indicator.removeAttribute('aria-hidden');
    indicator.setAttribute('aria-label', classification);
    row.append(indicator);
  }
  if (field.hidden) row.append(node('span', 'schema-hidden', 'Hidden'));
  item.append(row);
  item.addEventListener('toggle', () => {
    if (!item.open || item.childElementCount > 1) return;
    const body = node('div', 'schema-attributes');
    body.append(props([
      ['Field type', classification || dataType], ['Data type', classification && dataType],
      ['Role', field.role && field.role.toLowerCase().replace(/^./, letter => letter.toUpperCase())],
      ['Semantic role', field.semanticRole], ['Default format', field.defaultFormat], ['Default aggregation', field.aggregation],
      ['Description', field.description], ['References', field.references?.join(', ')],
      ['Upstream table', field.table ? undefined : field.upstreamTable],
      ['Used in sheets', field.sheets?.join(', ')], ['Upstream columns', field.upstream?.join(', ')],
      ['Upstream tags', [...new Set(field.tags || [])].join(', ')],
    ]));
    if (field.formula) {
      body.append(node('div', 'schema-formula-label', 'Formula'),
          node('pre', 'schema-formula', field.formula));
    }
    item.append(body);
  });
  return item;
}

export function fieldBrowser(groups, showSources, props) {
  const content = node('div', 'schema-browser');
  const input = node('input');
  input.type = 'search';
  input.placeholder = 'Filter fields';
  input.setAttribute('aria-label', 'Filter fields');
  const toolbar = node('div', 'schema-toolbar');
  toolbar.append(input);
  content.append(toolbar);
  const fieldGroups = [];
  const sources = [];
  for (const source of groups) {
    if (!source.fields.length) continue;
    const fields = node('div', 'schema-source-fields');
    const sourceNode = showSources ? disclosure(source.name || 'Data source', 'datasource', 'schema-source') : fields;
    if (showSources) {
      sourceNode.open = groups.length === 1;
      sourceNode.append(fields);
    }
    const grouped = new Map();
    for (const field of source.fields) {
      const parameter = ['Parameter', 'ParameterField'].includes(field.type);
      const table = field.table || field.upstreamTable;
      const group = parameter ? 'Parameters' : table || field.folder || 'Other fields';
      const symbol = parameter ? 'field-parameter' : table ? 'table' : field.folder ? 'folder' : 'field';
      const key = JSON.stringify([group, symbol]);
      if (!grouped.has(key)) grouped.set(key, {name: group, symbol, fields: []});
      grouped.get(key).fields.push(field);
    }
    const children = [];
    const order = (left, right) => collator.compare(left.name, right.name);
    for (const group of [...grouped.values()].sort(order)) {
      const strip = disclosure(group.name, group.symbol, 'schema-group');
      strip.open = true;
      const matches = [];
      const body = node('div', 'schema-group-fields');
      const folders = new Map();
      const isMeasure = field => field.role?.toLowerCase() === 'measure';
      for (const field of group.fields.sort((left, right) => Number(isMeasure(left)) - Number(isMeasure(right)) || order(left, right))) {
        const row = fieldRow(field, props);
        let container = body;
        if ((field.table || field.upstreamTable) && field.folder) {
          if (!folders.has(field.folder)) {
            const folder = disclosure(field.folder, 'folder', 'schema-folder');
            folder.open = true;
            folders.set(field.folder, folder);
            body.append(folder);
          }
          container = folders.get(field.folder);
        }
        container.append(row);
        const searchable = [field.name, field.table, field.upstreamTable, field.folder, field.description, field.formula, source.name]
            .filter(Boolean).join('\n').toLowerCase();
        matches.push({row, searchable});
      }
      strip.append(body);
      fields.append(strip);
      children.push(strip);
      fieldGroups.push({strip, matches, folders});
    }
    sources.push({sourceNode, children});
    content.append(sourceNode);
  }
  const empty = node('p', 'message', 'No fields match your search.');
  empty.setAttribute('role', 'status');
  empty.hidden = true;
  content.append(empty);
  let opened;
  input.addEventListener('input', () => {
    const query = input.value.trim().toLowerCase();
    if (query && !opened) opened = new Map([...content.querySelectorAll('.schema-source, .schema-group, .schema-folder')]
        .map(group => [group, group.open]));
    const setVisibility = (group, hidden) => {
      group.hidden = hidden;
      if (opened?.has(group)) group.open = query ? !hidden : opened.get(group);
    };
    for (const {strip, matches, folders} of fieldGroups) {
      for (const {row, searchable} of matches) row.hidden = !searchable.includes(query);
      for (const folder of folders.values()) setVisibility(folder, !folder.querySelector('.schema-field:not([hidden])'));
      setVisibility(strip, matches.every(({row}) => row.hidden));
    }
    for (const {sourceNode, children} of sources) setVisibility(sourceNode, children.every(group => group.hidden));
    empty.hidden = sources.some(({sourceNode}) => !sourceNode.hidden);
    if (!query) opened = undefined;
  });
  return content;
}
