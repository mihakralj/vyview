// Regenerate the public sprite from the unpacked releases named below (no Pro packages).
import fs from 'node:fs';
import path from 'node:path';
import { slots } from '../docs/contact-sheet/catalog.mjs';
import { paths } from '../docs/contact-sheet/custom.mjs';

if (slots.length !== 260 || new Set(slots.map(s => s.id)).size !== slots.length ||
    slots.some(s => !s.label || !s.pro || !Object.hasOwn(paths, s.custom))) {
  throw new Error('Expected 260 unique, fully mapped semantic slots');
}
const symbols = [];
for (const [field, pkg, version, dir, root] of [
  ['codicon', '@vscode/codicons', '0.0.36', 'src/icons', process.argv[2]],
  ['free', '@fortawesome/fontawesome-free', '7.3.1', 'svgs/solid', process.argv[3]],
]) {
  const manifest = JSON.parse(fs.readFileSync(path.join(root, 'package.json')));
  if (manifest.name !== pkg || manifest.version !== version) throw new Error(`Expected ${pkg}@${version}`);
  for (const name of [...new Set(slots.map(s => s[field]))].sort()) {
    const raw = fs.readFileSync(path.join(root, dir, `${name}.svg`), 'utf8');
    const [, viewBox, body] = raw.match(/<svg\b[^>]*\bviewBox="([^"]+)"[^>]*>([\s\S]+?)<\/svg>/);
    symbols.push(`<symbol id="${field}-${name}" viewBox="${viewBox}">${body.replace(/<!--[\s\S]*?-->/g, '').trim()}</symbol>`);
  }
}
const notice = `Microsoft Codicons 0.0.36 and Font Awesome Free 7.3.1 by Fonticons, Inc.
Icon artwork licensed CC BY 4.0: https://creativecommons.org/licenses/by/4.0/
Sources: https://github.com/microsoft/vscode-codicons and https://fontawesome.com/license/free
Selected and repackaged as SVG symbols. No Font Awesome Pro artwork.`;
fs.writeFileSync(new URL('../docs/contact-sheet/public.svg', import.meta.url),
  `<svg xmlns="http://www.w3.org/2000/svg"><!-- ${notice} -->\n${symbols.join('\n')}\n</svg>\n`);
