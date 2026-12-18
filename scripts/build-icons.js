#!/usr/bin/env node
// Builds the embedded icon sprite from the tracked sources in icons/.
// Each semantic icon-* ID has one editable SVG and one provenance entry in
// icons/manifest.json. See icons/README.md for the authoring workflow.
const crypto = require('node:crypto')
const fs = require('node:fs')
const path = require('node:path')

const root = path.resolve(__dirname, '..')
const VIEWBOX = '0 0 32 32'
const SVG_NS = 'http://www.w3.org/2000/svg'
const ID = /^icon-[a-z0-9]+(?:-[a-z0-9]+)*$/
const SHA256 = /^[0-9a-f]{64}$/
const ORIGINAL_LICENSE = 'Apache-2.0'

const number = /^[-+]?(?:\d+(?:\.\d*)?|\.\d+)(?:e[-+]?\d+)?$/i
const paint = /^(?:currentColor|none)$/
const presentation = {
  fill: paint,
  stroke: paint,
  'fill-rule': /^(?:nonzero|evenodd)$/,
  'clip-rule': /^(?:nonzero|evenodd)$/,
  'stroke-width': number,
  'stroke-linecap': /^(?:butt|round|square)$/,
  'stroke-linejoin': /^(?:miter|round|bevel)$/,
  'stroke-miterlimit': number,
  transform: /^\s*(?:matrix|translate|scale|rotate|skewX|skewY)\s*\([-+0-9eE.,\s]*\)(?:[\s,]*(?:matrix|translate|scale|rotate|skewX|skewY)\s*\([-+0-9eE.,\s]*\))*\s*$/,
  // Motion hooks: app.css animates these parts only through --icon-motion-*
  // custom properties, which are the only styles that reach <use> clones.
  class: /^motion-[ab]$/,
}
const shapes = {
  path: { d: /^\s*[Mm][-+0-9eE.,\sMmZzLlHhVvCcSsQqTtAa]*$/ },
  circle: { cx: number, cy: number, r: number },
  ellipse: { cx: number, cy: number, rx: number, ry: number },
  rect: { x: number, y: number, width: number, height: number, rx: number, ry: number },
  line: { x1: number, y1: number, x2: number, y2: number },
  polygon: { points: /^[-+0-9eE.,\s]+$/ },
  polyline: { points: /^[-+0-9eE.,\s]+$/ },
}
const required = { path: ['d'], circle: ['r'], ellipse: ['rx', 'ry'], rect: ['width', 'height'], polygon: ['points'], polyline: ['points'] }

class IconError extends Error {}
const fail = (where, message) => { throw new IconError(`${where}: ${message}`) }
const sha256 = (text) => crypto.createHash('sha256').update(text).digest('hex')
const fileName = (id) => `${id.slice('icon-'.length)}.svg`

// A deliberately strict tokenizer: only elements with double-quoted
// attributes and whitespace between them. Comments, text, entities, CDATA,
// processing instructions and doctype are rejected rather than skipped.
function tokenize(text, where) {
  const tag = /<(\/?)([A-Za-z][\w:-]*)((?:\s+[^\s=/>"]+\s*=\s*"[^"<&]*")*)\s*(\/?)>/y
  const attribute = /\s+([^\s=/>"]+)[ \t]*=[ \t]*"([^"]*)"/y
  const tokens = []
  let at = 0
  while (true) {
    while (at < text.length && /\s/.test(text[at])) at++
    if (at >= text.length) return tokens
    tag.lastIndex = at
    const match = tag.exec(text)
    if (!match) fail(where, `unsupported content at offset ${at}: ${JSON.stringify(text.slice(at, at + 40))}`)
    const attrs = {}
    attribute.lastIndex = 0
    for (let attr; (attr = attribute.exec(match[3])) !== null;) {
      const [, key, value] = attr
      if (Object.hasOwn(attrs, key)) fail(where, `duplicate attribute ${key} on <${match[2]}>`)
      attrs[key] = value
    }
    if (match[1] && (match[4] || match[3])) fail(where, `malformed closing tag </${match[2]}>`)
    tokens.push({ close: !!match[1], name: match[2], attrs, empty: !!match[4] })
    at = tag.lastIndex
  }
}

// Parses and validates one icon source and returns its element tree.
function parse(text, where) {
  const tokens = tokenize(text, where)
  const stack = []
  let svg
  for (const token of tokens) {
    if (token.close) {
      const open = stack.pop()
      if (!open || open.name !== token.name) fail(where, `unexpected </${token.name}>`)
      continue
    }
    if (!svg) {
      if (token.name !== 'svg' || token.empty) fail(where, 'the file must start with <svg>')
      const { xmlns, viewBox, fill, ...rest } = token.attrs
      if (xmlns !== SVG_NS) fail(where, `<svg> needs xmlns="${SVG_NS}"`)
      if (viewBox !== VIEWBOX) fail(where, `<svg> needs viewBox="${VIEWBOX}" (draw on the 32-unit grid), found ${JSON.stringify(viewBox)}`)
      if (fill !== undefined && fill !== 'currentColor') fail(where, '<svg fill> may only be currentColor')
      const extra = Object.keys(rest)
      if (extra.length) fail(where, `<svg> has unsupported attribute(s): ${extra.join(', ')}`)
      svg = { name: 'svg', children: [] }
      stack.push(svg)
      continue
    }
    const parent = stack.at(-1)
    if (!parent) fail(where, `content after </svg>: <${token.name}>`)
    if (parent.name !== 'svg' && parent.name !== 'g') fail(where, `<${parent.name}> cannot contain <${token.name}>`)
    if (token.name !== 'g' && !shapes[token.name]) fail(where, `<${token.name}> is not allowed; use path, circle, ellipse, rect, line, polygon, polyline or g`)
    const allowed = { ...presentation, ...(shapes[token.name] || {}) }
    for (const [key, value] of Object.entries(token.attrs)) {
      if (!allowed[key]) fail(where, `<${token.name} ${key}> is not allowed`)
      if (!allowed[key].test(value)) fail(where, `<${token.name} ${key}="${value}"> has an invalid value`)
    }
    for (const key of required[token.name] || []) {
      if (token.attrs[key] === undefined) fail(where, `<${token.name}> is missing ${key}`)
    }
    const node = { name: token.name, attrs: token.attrs, children: [] }
    parent.children.push(node)
    if (!token.empty) stack.push(node)
  }
  if (!svg) fail(where, 'empty file')
  if (stack.length) fail(where, `unclosed <${stack.at(-1).name}>`)
  const count = (node) => node.children.reduce((sum, child) => sum + (shapes[child.name] ? 1 : 0) + count(child), 0)
  if (!count(svg)) fail(where, 'no drawable shape')
  return svg
}

function element(node, hooks = true) {
  const attrs = Object.entries(node.attrs).filter(([key]) => hooks || key !== 'class').map(([key, value]) => ` ${key}="${value.trim().replace(/\s+/g, ' ')}"`).join('')
  if (!node.children.length) return `<${node.name}${attrs}/>`
  return `<${node.name}${attrs}>${node.children.map((child) => element(child, hooks)).join('')}</${node.name}>`
}

// Canonical forms: `inner` is the sprite body; `geometry` is the provenance
// hash input, which ignores motion hooks so tagging parts is not a redraw;
// `source` is the reviewable file written to icons/.
const inner = (svg, hooks = true) => svg.children.map((child) => element(child, hooks)).join('')
const geometry = (svg) => inner(svg, false)
function source(svg) {
  const lines = svg.children.map((child) => `  ${element(child)}`)
  return [`<svg xmlns="${SVG_NS}" viewBox="${VIEWBOX}" fill="currentColor">`, ...lines, '</svg>', ''].join('\n')
}

function readManifest(dir) {
  const file = path.join(dir, 'manifest.json')
  let manifest
  try {
    manifest = JSON.parse(fs.readFileSync(file, 'utf8'))
  } catch (error) {
    throw new IconError(`icons/manifest.json: ${error.message}`)
  }
  if (!manifest || typeof manifest !== 'object' || Array.isArray(manifest)) fail('icons/manifest.json', 'must be an object keyed by icon ID')
  for (const [id, entry] of Object.entries(manifest)) {
    const where = `icons/manifest.json ${id}`
    if (!ID.test(id)) fail(where, 'IDs must look like icon-name (lowercase, hyphenated)')
    if (!entry || typeof entry !== 'object') fail(where, 'entry must be an object')
    const keys = Object.keys(entry).sort((a, b) => a.localeCompare(b)).join(',')
    if (entry.origin === 'carbon') {
      if (!['modified,origin,sha256,source,version', 'modified,note,origin,sha256,source,version'].includes(keys)) fail(where, 'carbon entries need exactly origin, source, version, sha256, modified and optional note')
      if (!/^[A-Za-z0-9-]+$/.test(entry.source)) fail(where, 'invalid Carbon source name')
      if (!/^\d+\.\d+\.\d+$/.test(entry.version)) fail(where, 'invalid Carbon version')
      if (!SHA256.test(entry.sha256)) fail(where, 'invalid sha256')
      if (typeof entry.modified !== 'boolean') fail(where, 'modified must be true or false')
    } else if (entry.origin === 'original') {
      if (!['author,license,origin', 'author,license,note,origin'].includes(keys)) fail(where, 'original entries need exactly origin, author, license and optional note')
      if (typeof entry.author !== 'string' || !entry.author.trim()) fail(where, 'author is required')
      if (entry.license !== ORIGINAL_LICENSE) fail(where, `original artwork must be licensed ${ORIGINAL_LICENSE}`)
    } else {
      fail(where, 'origin must be "carbon" or "original"')
    }
    if (entry.note !== undefined && typeof entry.note !== 'string') fail(where, 'note must be a string')
  }
  return manifest
}

function writeManifest(dir, manifest) {
  const sorted = Object.fromEntries(Object.keys(manifest).sort((a, b) => a.localeCompare(b)).map((id) => [id, manifest[id]]))
  fs.writeFileSync(path.join(dir, 'manifest.json'), `${JSON.stringify(sorted, null, 2)}\n`)
}

// Loads every icon, checking files, manifest and Carbon modification flags.
function load(dir) {
  const manifest = readManifest(dir)
  const expected = new Set(Object.keys(manifest).map(fileName))
  for (const file of fs.readdirSync(dir)) {
    if (file.endsWith('.svg') && !expected.has(file)) fail(`icons/${file}`, `no manifest entry; add icon-${file.slice(0, -4)} or delete the file`)
  }
  const icons = []
  for (const [id, entry] of Object.entries(manifest)) {
    const where = `icons/${fileName(id)}`
    const file = path.join(dir, fileName(id))
    if (!fs.existsSync(file)) fail(where, `missing source for ${id}`)
    const svg = parse(fs.readFileSync(file, 'utf8'), where)
    const body = inner(svg)
    if (entry.origin === 'carbon') {
      const changed = sha256(geometry(svg)) !== entry.sha256
      if (changed && !entry.modified) fail(where, `differs from Carbon ${entry.source}; set "modified": true for ${id} in icons/manifest.json`)
      if (!changed && entry.modified) fail(where, `is identical to Carbon ${entry.source}; set "modified": false for ${id}`)
    }
    icons.push({ id, entry, body })
  }
  if (icons.some(({ entry }) => entry.origin === 'carbon') && !fs.existsSync(path.join(dir, 'CARBON-LICENSE.txt'))) {
    fail('icons/CARBON-LICENSE.txt', 'required while any icon derives from Carbon')
  }
  return icons
}

// Every icon the UI references must exist, and every shipped icon must be used.
// A reference ending in "-" (e.g. #icon-status-{{...}}) is a template prefix.
function references(base = root) {
  const found = new Set()
  const walk = (dir) => {
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
      const file = path.join(dir, entry.name)
      if (entry.isDirectory()) walk(file)
      else if (/\.(go|html|js)$/.test(entry.name) && !entry.name.endsWith('_test.go') && entry.name !== 'icons.html') {
        const text = fs.readFileSync(file, 'utf8')
        const pattern = entry.name.endsWith('.go') ? /"(icon-[a-z0-9-]+)"|#(icon-[a-z0-9-]+)/g : /#(icon-[a-z0-9-]+)/g
        for (const match of text.matchAll(pattern)) found.add(match[1] || match[2])
      }
    }
  }
  for (const dir of ['internal', 'cmd']) if (fs.existsSync(path.join(base, dir))) walk(path.join(base, dir))
  return found
}

function checkReferences(ids, refs) {
  const known = new Set(ids)
  const prefixes = [...refs].filter((ref) => ref.endsWith('-'))
  const missing = [...refs].filter((ref) => !ref.endsWith('-') && !known.has(ref))
  for (const prefix of prefixes) if (!ids.some((id) => id.startsWith(prefix))) missing.push(`${prefix}*`)
  if (missing.length) throw new IconError(`UI references icons missing from icons/manifest.json: ${missing.sort((a, b) => a.localeCompare(b)).join(', ')}`)
  const unused = ids.filter((id) => !refs.has(id) && !prefixes.some((prefix) => id.startsWith(prefix)))
  if (unused.length) throw new IconError(`icons/manifest.json ships unused icons: ${unused.join(', ')}`)
}

function sprite(icons) {
  const group = (test) => icons.filter(test).map(({ id }) => id).join(', ') || 'none'
  const lines = [
    '{{define "icons-sprite"}}',
    '<!-- Generated by scripts/build-icons.js from icons/; do not edit. -->',
  ]
  if (icons.some(({ entry }) => entry.origin === 'carbon')) {
    const versions = [...new Set(icons.filter(({ entry }) => entry.origin === 'carbon').map(({ entry }) => entry.version))].sort((a, b) => a.localeCompare(b)).join(', ')
    lines.push(`<!-- Derived from IBM Carbon icons (@carbon/icons ${versions}), Copyright IBM Corp., Apache-2.0; see /assets/CARBON-LICENSE.txt. Unmodified: ${group(({ entry }) => entry.origin === 'carbon' && !entry.modified)}. Modified by vyview: ${group(({ entry }) => entry.origin === 'carbon' && entry.modified)}. -->`)
  }
  if (icons.some(({ entry }) => entry.origin === 'original')) {
    lines.push(`<!-- Original vyview artwork, Apache-2.0: ${group(({ entry }) => entry.origin === 'original')}. -->`)
  }
  lines.push('<svg class="icon-sprite" aria-hidden="true" focusable="false">')
  for (const { id, body } of icons) lines.push(`  <symbol id="${id}" viewBox="${VIEWBOX}" fill="currentColor">${body}</symbol>`)
  lines.push('</svg>', '{{end}}', '')
  return lines.join('\n')
}

const outputs = (base) => ({
  sprite: path.join(base, 'internal/demo/templates/icons.html'),
  license: path.join(base, 'internal/demo/assets/CARBON-LICENSE.txt'),
})

function build({ base = root, check = false, carbon } = {}) {
  const dir = path.join(base, 'icons')
  const icons = load(dir)
  if (check) verifyCarbon(icons, carbon || carbonPackage())
  checkReferences(icons.map(({ id }) => id), references(base))
  const out = outputs(base)
  const text = sprite(icons)
  const license = path.join(dir, 'CARBON-LICENSE.txt')
  const wantLicense = icons.some(({ entry }) => entry.origin === 'carbon')
  if (check) {
    const stale = []
    if (!fs.existsSync(out.sprite) || fs.readFileSync(out.sprite, 'utf8') !== text) stale.push('internal/demo/templates/icons.html')
    if (wantLicense && (!fs.existsSync(out.license) || !fs.readFileSync(out.license).equals(fs.readFileSync(license)))) stale.push('internal/demo/assets/CARBON-LICENSE.txt')
    if (stale.length) throw new IconError(`generated icon output is stale: ${stale.join(', ')}; run make icons`)
  } else {
    fs.writeFileSync(out.sprite, text)
    if (wantLicense) fs.copyFileSync(license, out.license)
    else fs.rmSync(out.license, { force: true })
  }
  return icons
}

function carbonPackage() {
  const dir = path.dirname(require.resolve('@carbon/icons/package.json'))
  return { dir, version: require('@carbon/icons/package.json').version }
}

// Parses as-is when the drawing already fits the contract, so geometry and
// hashes stay byte-stable; otherwise cleans it first.
function accept(raw, where) {
  try {
    return parse(raw, where)
  } catch (error) {
    if (!(error instanceof IconError)) throw error
    // Some Carbon drawings carry an Illustrator <switch> wrapper.
    const unwrapped = raw.replace(/<foreignObject\b[^>]*\/>/g, '').replace(/<\/?switch>/g, '')
    return parse(clean(unwrapped), where)
  }
}

function readCarbon(name, carbon) {
  if (!/^[A-Za-z0-9-]+$/.test(name)) fail(name, 'invalid Carbon icon name')
  const upstream = path.join(carbon.dir, 'svg/32', `${name}.svg`)
  if (!fs.existsSync(upstream)) fail(name, `not found in @carbon/icons ${carbon.version} svg/32`)
  return accept(fs.readFileSync(upstream, 'utf8'), `@carbon/icons/svg/32/${name}.svg`)
}

// Confirms each Carbon entry's recorded hash is the real upstream drawing,
// so a hand-edited hash cannot pass a modified file off as unmodified.
function verifyCarbon(icons, carbon) {
  for (const { id, entry } of icons) {
    if (entry.origin !== 'carbon') continue
    if (entry.version !== carbon.version) fail(`icons/manifest.json ${id}`, `records Carbon ${entry.version} but ${carbon.version} is installed; reseed or update the pin`)
    if (sha256(geometry(readCarbon(entry.source, carbon))) !== entry.sha256) fail(`icons/manifest.json ${id}`, `sha256 is not Carbon ${entry.source} ${carbon.version}; reseed with node scripts/build-icons.js carbon ${id} ${entry.source}`)
  }
}

// Seeds or resets an icon from the pinned Carbon package.
function importCarbon(id, name, { base = root, carbon = carbonPackage() } = {}) {
  if (!ID.test(id)) fail(id, 'IDs must look like icon-name')
  const svg = readCarbon(name, carbon)
  const dir = path.join(base, 'icons')
  const manifest = readManifest(dir)
  fs.writeFileSync(path.join(dir, fileName(id)), source(svg))
  manifest[id] = { origin: 'carbon', source: name, version: carbon.version, sha256: sha256(geometry(svg)), modified: false }
  writeManifest(dir, manifest)
  fs.copyFileSync(path.join(carbon.dir, 'LICENSE'), path.join(dir, 'CARBON-LICENSE.txt'))
}

// Cleans an editor export (Figma, Illustrator, Inkscape) into the strict form.
function clean(text) {
  const { optimize } = require('svgo')
  const result = optimize(text, {
    multipass: true,
    floatPrecision: 3,
    plugins: [
      'preset-default',
      'removeTitle',
      'removeDimensions',
      'convertStyleToAttrs',
      { name: 'removeAttrs', params: { attrs: ['id', 'class', 'data-.*', 'xml:space', 'xmlns:.*', 'version', 'style'] } },
    ],
  })
  // Any authored paint becomes currentColor so the icon follows the theme.
  return result.data.replace(/\b(fill|stroke)="(?!none")[^"]*"/g, '$1="currentColor"')
}

// Accepts new or edited artwork. Existing Carbon-derived icons keep their
// provenance and are marked modified; anything else is original artwork.
function importFile(id, file, { base = root, author } = {}) {
  if (!ID.test(id)) fail(id, 'IDs must look like icon-name')
  const svg = accept(fs.readFileSync(file, 'utf8'), path.relative(base, path.resolve(file)) || file)
  const dir = path.join(base, 'icons')
  const manifest = readManifest(dir)
  const previous = manifest[id]
  if (previous?.origin === 'carbon') {
    manifest[id] = { ...previous, modified: sha256(geometry(svg)) !== previous.sha256 }
  } else {
    const who = author || previous?.author
    if (!who) fail(id, 'new original artwork needs --author "Name"')
    manifest[id] = { origin: 'original', author: who, license: ORIGINAL_LICENSE, ...(previous?.note ? { note: previous.note } : {}) }
  }
  fs.writeFileSync(path.join(dir, fileName(id)), source(svg))
  writeManifest(dir, manifest)
  return manifest[id]
}

// Review page: every icon at its shipped sizes, both themes, plus a 32-unit grid.
function sheet({ base = root } = {}) {
  const icons = load(path.join(base, 'icons'))
  const label = ({ entry }) => entry.origin === 'original' ? 'original' : entry.modified ? `carbon ${entry.source} (modified)` : `carbon ${entry.source}`
  const use = (id, size) => `<svg width="${size}" height="${size}" aria-hidden="true"><use href="#${id}"/></svg>`
  const grid = Array.from({ length: 33 }, (_, i) => `<path d="M${i} 0V32M0 ${i}H32"/>`).join('')
  const rows = icons.map((icon) => `<tr class="${icon.entry.origin === 'original' || icon.entry.modified ? 'changed' : ''}"><th><code>${icon.id}</code><small>${label(icon)}</small></th>${['dark', 'light'].map((theme) => `<td class="${theme}">${[16, 20, 32].map((size) => use(icon.id, size)).join('')}</td>`).join('')}<td class="zoom"><svg viewBox="0 0 32 32" width="128" height="128" aria-hidden="true"><g class="grid">${grid}</g><use href="#${icon.id}"/></svg></td></tr>`).join('\n')
  const html = `<!doctype html><meta charset="utf-8"><title>vyview icon sheet</title>
<style>body{font:13px "IBM Plex Sans",system-ui,sans-serif;margin:24px;background:#fff;color:#161616}table{border-collapse:collapse}th,td{padding:8px 12px;border-bottom:1px solid #ddd;text-align:left;vertical-align:middle}th small{display:block;color:#666;font-weight:400}td svg{margin-right:12px;vertical-align:middle}.dark{background:#0b1526;color:#e6edf7}.light{background:#f4f6f9;color:#161616}.zoom svg{background:#fff;color:#161616;border:1px solid #ccc}.grid{fill:none;stroke:#0f62fe;stroke-opacity:.3;stroke-width:.06}.icon-sprite{position:absolute;width:0;height:0;overflow:hidden}.changed th code{color:#8a3ffc}</style>
<h1>vyview icons (${icons.length})</h1><p>Shipped sizes 16/20/32 px on dark and light surfaces; the zoom shows the 32-unit grid. Purple IDs are original or modified artwork.</p>
${sprite(icons).split('\n').filter((line) => !line.startsWith('{{')).join('\n')}
<table><thead><tr><th>Icon</th><th>Dark</th><th>Light</th><th>32-unit grid</th></tr></thead><tbody>
${rows}
</tbody></table>
`
  const out = path.join(base, 'dist/icon-sheet.html')
  fs.mkdirSync(path.dirname(out), { recursive: true })
  fs.writeFileSync(out, html)
  return out
}

const usage = `Usage: node scripts/build-icons.js [command]
  build                       validate icons/ and regenerate the sprite (default)
  check                       validate and fail if the generated sprite is stale
  import <icon-id> <file.svg> [--author "Name"]
                              accept new or edited artwork from an SVG editor
  carbon <icon-id> <carbon-name>
                              seed or reset an icon from the pinned @carbon/icons
  sheet                       write dist/icon-sheet.html for visual review`

function main(argv) {
  const [command = 'build', ...args] = argv
  if (command === 'build' && !args.length) {
    console.log(`Built ${build().length} SVG symbols from icons/.`)
  } else if (command === 'check' && !args.length) {
    console.log(`Checked ${build({ check: true }).length} icons; sprite is current.`)
  } else if (command === 'carbon' && args.length === 2) {
    importCarbon(args[0], args[1])
    console.log(`Seeded ${args[0]} from Carbon ${args[1]}. Run make icons after wiring it into the UI.`)
  } else if (command === 'import' && (args.length === 2 || (args.length === 4 && args[2] === '--author'))) {
    const entry = importFile(args[0], args[1], { author: args[3] })
    console.log(`Accepted ${args[0]} as ${entry.origin === 'carbon' ? `Carbon ${entry.source}${entry.modified ? ' (modified)' : ''}` : 'original artwork'}. Run make icons.`)
  } else if (command === 'sheet' && !args.length) {
    console.log(`Wrote ${path.relative(root, sheet())}.`)
  } else {
    console.error(usage)
    process.exitCode = 2
  }
}

if (require.main === module) {
  try {
    main(process.argv.slice(2))
  } catch (error) {
    if (!(error instanceof IconError)) throw error
    console.error(`icons: ${error.message}`)
    process.exitCode = 1
  }
}

module.exports = { parse, inner, geometry, source, clean, sha256, readManifest, load, references, checkReferences, sprite, build, importCarbon, importFile, sheet, IconError }
