import { slots } from './catalog.mjs';
import { paths } from './custom.mjs';

const $ = id => document.getElementById(id);
const families = { classic: 'Classic', duotone: 'Duotone', sharp: 'Sharp', 'sharp-duotone': 'Sharp Duotone' };
const styles = [
  { key: 'codicon', title: 'VS Code Codicons' },
  { key: 'free', title: 'Font Awesome Free Classic Solid' },
  { key: 'custom', title: 'Squared vyview SVG' },
];
for (const [family, label] of Object.entries(families)) {
  for (const weight of ['solid', 'regular', 'light', 'thin']) {
    // Keep ballots from the original two-column Pro comparison valid.
    const key = family === 'sharp' && weight === 'light' ? 'sharp' :
      family === 'sharp-duotone' && weight === 'solid' ? 'duotone' : `${family}-${weight}`;
    styles.push({ key, family, weight, title: `Font Awesome Pro ${label} ${weight[0].toUpperCase() + weight.slice(1)}` });
  }
  $('family').add(new Option(label, family));
}
const byKey = new Map(styles.map(style => [style.key, style]));
const kit = document.querySelector('meta[name="fontawesome-kit"]').content;
const storageKey = 'vyview.icon-contact-sheet.v1';
const picks = new Map();
try {
  for (const [id, style] of Object.entries(JSON.parse(localStorage.getItem(storageKey) ?? '{}'))) {
    if (slots.some(slot => slot.id === id) && byKey.has(style)) picks.set(id, style);
  }
} catch (error) {
  $('storage-status').textContent = `Could not restore saved picks (${error.name}). You can still download this ballot.`;
}

function element(tag, text) {
  const el = document.createElement(tag);
  if (text !== undefined) el.textContent = text;
  return el;
}

function publicGlyph(style, name) {
  const ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg');
  svg.setAttribute('aria-hidden', 'true');
  if (style === 'custom') {
    svg.setAttribute('class', 'custom');
    svg.setAttribute('viewBox', '0 0 24 24');
    const path = document.createElementNS(ns, 'path');
    path.setAttribute('d', paths[name]);
    svg.append(path);
  } else {
    const use = document.createElementNS(ns, 'use');
    use.setAttribute('href', `./contact-sheet/public.svg#${style}-${name}`);
    svg.append(use);
  }
  return svg;
}

const entries = [];
for (const { title, family, weight } of styles) {
  const th = element('th', title);
  th.scope = 'col';
  if (family) {
    th.dataset.family = family;
    th.dataset.weight = weight;
  }
  $('columns').append(th);
}
for (const group of new Set(slots.map(s => s.group))) $('group').add(new Option(group, group));
for (const slot of slots) {
  const row = element('tr');
  const heading = element('th', slot.label);
  heading.scope = 'row';
  const clear = element('button', 'Undo pick');
  clear.type = 'button';
  clear.setAttribute('aria-label', `Undo pick for ${slot.label}`);
  clear.hidden = !picks.has(slot.id);
  clear.onclick = () => {
    row.querySelector('input:checked').checked = false;
    clear.hidden = true;
    save(slot.id);
  };
  heading.append(element('code', slot.id), element('small', slot.group), clear);
  row.append(heading);
  for (const { key: style, title, family, weight } of styles) {
    const name = family ? slot.pro : slot[style];
    const cell = row.insertCell();
    const label = element('label');
    label.className = 'pick';
    const radio = element('input');
    radio.type = 'radio';
    radio.name = slot.id;
    radio.value = style;
    radio.checked = picks.get(slot.id) === style;
    radio.setAttribute('aria-label', `${slot.label}: ${title} (${name})`);
    radio.onchange = () => {
      clear.hidden = false;
      save(slot.id, style);
    };
    const box = element('span');
    box.className = 'glyph';
    if (family) {
      cell.dataset.family = family;
      box.classList.add('pro-glyph');
      if (kit) {
        const icon = element('i');
        icon.className = `fa-${family} fa-${weight} fa-${name}`;
        icon.setAttribute('aria-hidden', 'true');
        box.append(icon);
      }
      const link = element('a', 'View on FA ↗');
      link.className = 'preview';
      link.href = `https://fontawesome.com/icons/${name}?f=${family}&s=${weight}`;
      link.target = '_blank';
      link.rel = 'noopener';
      link.setAttribute('aria-label', `Preview ${name} in ${title} (opens a new tab)`);
      cell.append(label, link);
    } else {
      box.append(publicGlyph(style, name));
      cell.append(label);
    }
    label.append(radio, box, element('code', name));
  }
  $('rows').append(row);
  entries.push({ row, slot, search: Object.values(slot).join(' ').toLowerCase() });
}

function filter() {
  let visible = 0;
  const term = $('find').value.trim().toLowerCase();
  for (const { row, slot, search } of entries) {
    row.hidden = !search.includes(term) || ($('group').value !== '' && $('group').value !== slot.group) ||
      ($('picks-only').checked && !picks.has(slot.id));
    if (!row.hidden) visible++;
  }
  $('count').textContent = `${visible} of ${slots.length} slots · ${picks.size} picked`;
  $('empty').hidden = visible !== 0;
  $('download').disabled = picks.size === 0;
}
function save(id, style) {
  if (style) picks.set(id, style);
  else picks.delete(id);
  try {
    localStorage.setItem(storageKey, JSON.stringify(Object.fromEntries(picks)));
    $('storage-status').textContent = '';
  } catch (error) {
    $('storage-status').textContent = `Picks are only saved for this visit (${error.name}). Download them before leaving.`;
  }
  filter();
}
$('find').oninput = filter;
$('group').onchange = filter;
$('family').onchange = () => {
  const family = $('family').value;
  for (const cell of document.querySelectorAll('#columns [data-family], #rows td[data-family]')) {
    cell.hidden = family !== '' && cell.dataset.family !== family;
  }
};
$('picks-only').onchange = filter;
filter();

$('theme').onclick = () => {
  const light = document.documentElement.dataset.theme !== 'light';
  document.documentElement.dataset.theme = light ? 'light' : 'dark';
  $('theme').setAttribute('aria-pressed', String(light));
};
$('size').onchange = () => document.documentElement.style.setProperty('--icon-size', `${$('size').value}px`);
$('download').onclick = () => {
  const lines = ['# vyview icon style feedback', '', '| Semantic slot | Style | Icon |', '| --- | --- | --- |'];
  for (const slot of slots) {
    const style = picks.get(slot.id);
    if (style) lines.push(`| ${slot.id} | ${byKey.get(style).title} | ${slot[style] ?? slot.pro} |`);
  }
  const url = URL.createObjectURL(new Blob([lines.join('\n') + '\n'], { type: 'text/markdown' }));
  const a = element('a');
  a.download = 'vyview-icon-picks.md';
  a.href = url;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
};

if (kit) {
  if (!/^[a-f0-9]{10}$/i.test(kit)) throw new Error('Expected a public 10-character Font Awesome Kit code');
  window.FontAwesomeConfig = { showMissingIcons: false };
  const script = element('script');
  script.src = `https://kit.fontawesome.com/${kit}.js`;
  script.crossOrigin = 'anonymous';
  $('pro-status').textContent = 'Pro previews use the hosted Kit. If a glyph is unavailable, use its Font Awesome link.';
  script.onerror = () => {
    document.documentElement.classList.add('kit-failed');
    $('pro-status').textContent = 'The Pro Kit did not load. Use the Font Awesome links to compare styles.';
  };
  document.head.append(script);
}
