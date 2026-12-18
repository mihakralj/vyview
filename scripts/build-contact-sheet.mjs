// Regenerate the public sprite from the unpacked releases named below (no Pro packages).
import fs from 'node:fs';
import path from 'node:path';
import { slots } from '../docs/contact-sheet/catalog.mjs';
import { paths } from '../docs/contact-sheet/custom.mjs';

if (slots.length !== 260 || new Set(slots.map(s => s.id)).size !== slots.length ||
    slots.some(s => !s.label || !s.tabler || !s.carbon || !s.pro || !Object.hasOwn(paths, s.custom))) {
  throw new Error('Expected 260 unique, fully mapped semantic slots');
}
function unpacked(root, pkg, version) {
  const manifest = JSON.parse(fs.readFileSync(path.join(root, 'package.json')));
  if (manifest.name !== pkg || manifest.version !== version) throw new Error(`Expected ${pkg}@${version}`);
  return root;
}
const names = field => [...new Set(slots.map(s => s[field]))].sort((a, b) => a.localeCompare(b));
const symbols = [];
for (const [field, pkg, version, dir, root] of [
  ['codicon', '@vscode/codicons', '0.0.36', 'src/icons', process.argv[2]],
  ['free', '@fortawesome/fontawesome-free', '7.3.1', 'svgs/solid', process.argv[3]],
]) {
  unpacked(root, pkg, version);
  for (const name of names(field)) {
    const raw = fs.readFileSync(path.join(root, dir, `${name}.svg`), 'utf8');
    const [, viewBox, body] = raw.match(/<svg\b[^>]*\bviewBox="([^"]+)"[^>]*>([\s\S]+?)<\/svg>/);
    let cleaned = body;
    let prev;
    do {
      prev = cleaned;
      cleaned = cleaned.replace(/<!--[\s\S]*?-->/g, '');
    } while (cleaned !== prev);
    if (cleaned.includes('<!--')) throw new Error(`Unclosed comment in ${field}:${name}`);
    symbols.push(`<symbol id="${field}-${name}" viewBox="${viewBox}">${cleaned.trim()}</symbol>`);
  }
}
for (const [field, pkg, version, root] of [
  ['tabler', '@iconify-json/tabler', '1.2.49', process.argv[4]],
  ['carbon', '@iconify-json/carbon', '1.2.30', process.argv[5]],
]) {
  const set = JSON.parse(fs.readFileSync(path.join(unpacked(root, pkg, version), 'icons.json')));
  for (const name of names(field)) {
    const alias = set.aliases?.[name];
    if (alias && Object.keys(alias).some(key => key !== 'parent')) throw new Error(`Transformed alias ${field}:${name}`);
    const icon = set.icons[alias?.parent ?? name];
    if (!icon) throw new Error(`Missing ${field}:${name}`);
    const { left = set.left ?? 0, top = set.top ?? 0, width = set.width ?? 16, height = set.height ?? 16 } = icon;
    symbols.push(`<symbol id="${field}-${name}" viewBox="${left} ${top} ${width} ${height}">${icon.body}</symbol>`);
  }
}
const notice = `Microsoft Codicons 0.0.36 and Font Awesome Free 7.3.1 by Fonticons, Inc.
Icon artwork licensed CC BY 4.0: https://creativecommons.org/licenses/by/4.0/
Sources: https://github.com/microsoft/vscode-codicons and https://fontawesome.com/license/free
Tabler Icons 3.55.0 (Copyright Paweł Kuna, MIT): contact-sheet/licenses/tabler-icons.txt
Carbon icons 11.92.0 (Copyright IBM Corp., Apache-2.0): contact-sheet/licenses/carbon.txt
Tabler and Carbon paths come from @iconify-json/tabler 1.2.49 and @iconify-json/carbon 1.2.30.
Selected and repackaged as SVG symbols. No Font Awesome Pro artwork.`;
fs.writeFileSync(new URL('../docs/contact-sheet/public.svg', import.meta.url),
  `<svg xmlns="http://www.w3.org/2000/svg"><!-- ${notice} -->\n${symbols.join('\n')}\n</svg>\n`);
