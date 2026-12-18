#!/usr/bin/env node
const fs = require('node:fs')
const path = require('node:path')
const crypto = require('node:crypto')
const { execFileSync } = require('node:child_process')
const sources = require('./icon-gallery/sources')

const root = path.resolve(__dirname, '..')
const output = path.join(root, 'dist/icon-comparison.html')
const cache = path.join(root, '.tools/icon-gallery')
const args = process.argv.slice(2)
const proIndex = args.indexOf('--pro-dir')
const publicBuild = args.includes('--public')
if (args.some((arg) => arg.startsWith('--') && arg !== '--pro-dir' && arg !== '--public') ||
    (proIndex !== -1 && (!args[proIndex + 1] || args[proIndex + 1].startsWith('--'))) ||
    args.filter((arg) => arg === '--public').length > 1 ||
    (publicBuild && proIndex !== -1)) {
  throw new Error('Usage: node scripts/build-icon-gallery.js [--public] [--pro-dir /path/to/svgs/sharp-light]')
}
const proDirectory = proIndex === -1 ? null : path.resolve(args[proIndex + 1])
const normalize = (name) => name.toLowerCase().replace(/_/g, '-').replace(/--+/g, '-')
const hash = (data) => crypto.createHash('sha256').update(data).digest('hex')

function readInventory() {
  const text = fs.readFileSync(path.join(root, 'docs/ui/visual-asset-inventory.md'), 'utf8')
  const catalogue = text.split('## 3. Icon Catalogue\n')[1]?.split('## 4.')[0]
  if (!catalogue) throw new Error('Cannot find icon catalogue in inventory')
  const slots = []
  let category
  for (const line of catalogue.split('\n')) {
    if (line.startsWith('### ')) category = line.slice(4).split(' — ')[0]
    const row = line.match(/^\| `(icon-[a-z0-9-]+)` \| (.*?) \| (.*?) \|$/)
    if (row) slots.push({ id: row[1], meaning: row[2], placement: row[3], category })
  }
  if (!slots.length || new Set(slots.map((slot) => slot.id)).size !== slots.length) {
    throw new Error('Inventory is empty or contains duplicate semantic IDs')
  }
  return slots
}

function readCandidates(slots) {
  const entries = fs.readFileSync(path.join(__dirname, 'icon-gallery/candidates.txt'), 'utf8')
    .split('\n').filter((line) => line.trim() && !line.startsWith('#')).map((line) => {
      const [id, values] = line.split('|').map((part) => part.trim())
      if (!id || !values) throw new Error(`Invalid candidate row: ${line}`)
      return [`icon-${id}`, values.split(',').map((value) => normalize(value.trim()))]
    })
  const candidates = Object.fromEntries(entries)
  if (entries.length !== Object.keys(candidates).length) throw new Error('Duplicate candidate rows')
  const ids = new Set(slots.map((slot) => slot.id))
  for (const id of Object.keys(candidates)) {
    if (!ids.has(id)) throw new Error(`Candidate row has no inventory slot: ${id}`)
  }
  for (const id of ids) {
    if (!candidates[id]) throw new Error(`Missing candidate row: ${id}`)
  }
  return candidates
}

async function prepareSource(source) {
  const archive = path.join(cache, 'downloads', `${source.cache}.tgz`)
  fs.mkdirSync(path.dirname(archive), { recursive: true })
  if (!fs.existsSync(archive)) {
    console.log(`Downloading ${source.title} ${source.version}`)
    const response = await fetch(source.archive, { signal: AbortSignal.timeout(120000) })
    if (!response.ok) throw new Error(`${source.title}: HTTP ${response.status}`)
    const bytes = Buffer.from(await response.arrayBuffer())
    fs.writeFileSync(`${archive}.tmp`, bytes)
    fs.renameSync(`${archive}.tmp`, archive)
  }
  const bytes = fs.readFileSync(archive)
  const checksum = crypto.createHash('sha512').update(bytes)
    .digest(source.integrityHex ? 'hex' : 'base64')
  const expected = source.integrityHex || source.integrity.replace('sha512-', '')
  if (checksum !== expected) throw new Error(`Integrity mismatch: ${archive}; remove this archive and retry`)
  const destination = path.join(cache, 'packages', source.cache)
  fs.mkdirSync(destination, { recursive: true })
  const tarBin = fs.existsSync('/usr/bin/tar') ? '/usr/bin/tar' : '/bin/tar'
  execFileSync(tarBin, ['-xzf', archive, '-C', destination, '--strip-components=1'])
  return destination
}

function svgFiles(directory) {
  return fs.readdirSync(directory, { withFileTypes: true })
    .sort((a, b) => a.name.localeCompare(b.name)).flatMap((entry) => {
      const file = path.join(directory, entry.name)
      if (entry.isDirectory()) return svgFiles(file)
      return entry.isFile() && entry.name.endsWith('.svg') ? [file] : []
    })
}

function catalogue(source, directory) {
  const result = new Map()
  for (const file of svgFiles(path.join(directory, source.directory))) {
    let name = path.basename(file, '.svg')
    let rank = 0
    if (source.id === 'carbon') {
      const size = Number(path.basename(path.dirname(file)))
      if (![16, 20, 24, 32].includes(size)) continue
      rank = size
    } else if (source.id === 'remix') {
      if (name.endsWith('-fill')) continue
      if (name.endsWith('-line')) name = name.slice(0, -5)
    } else if (source.id === 'octicons') {
      const match = name.match(/^(.*)-(16|24)$/)
      if (!match) continue
      name = match[1]
      rank = Number(match[2])
    } else if (source.id === 'material' && name.endsWith('-fill')) {
      continue
    }
    const key = normalize(name)
    if (!result.has(key) || result.get(key).rank > rank) result.set(key, { name, file, rank })
  }
  return result
}

function artwork(file) {
  const raw = fs.readFileSync(file, 'utf8')
  // SVG images are inert in <img>; reject external resources even inside images.
  if (/<(?:script|foreignObject|image|use|style|animate|set)\b|\bon\w+\s*=|\b(?:href|src)\s*=|<!ENTITY|<!DOCTYPE|url\s*\(/i.test(raw)) {
    throw new Error(`Unsupported active/external SVG content: ${file}`)
  }
  const svg = raw.match(/<svg\b[\s\S]*<\/svg>/i)?.[0]
  const box = svg?.match(/\bviewBox=["']([^"']+)["']/i)?.[1]
  if (!box || box.split(/[ ,]+/).length !== 4) throw new Error(`Invalid SVG viewBox: ${file}`)
  return {
    uri: `data:image/svg+xml;base64,${Buffer.from(svg).toString('base64')}`,
    viewBox: box,
    sha256: hash(raw),
  }
}

function findMatch(slot, candidates, icons) {
  return [...candidates[slot.id], slot.id.slice(5)].map((name) => icons?.get(name)).find(Boolean)
}

async function build() {
  const slots = readInventory()
  const candidates = readCandidates(slots)
  const libraries = []
  const glyphs = {}
  const locations = {}
  const directories = await Promise.all(sources.map(prepareSource))
  for (let i = 0; i < sources.length; i++) {
    const source = sources[i]
    const directory = directories[i]
    locations[source.id] = catalogue(source, directory)
    libraries.push({
      id: source.id, title: source.title, version: source.version, license: source.license,
      url: source.url, note: source.note, available: true,
      licenseText: fs.readFileSync(path.join(directory, source.licenseFile), 'utf8'),
    })
  }
  if (!publicBuild) {
    libraries.push({
      id: 'fontawesome', title: 'FA Pro Sharp Light', version: '7.3.1', license: 'Proprietary / local license',
      url: 'https://fontawesome.com/license', available: !!proDirectory,
      note: 'Licensed local SVGs only. Not a Free fallback. Generated output stays in ignored dist/.',
      licenseText: 'Font Awesome Pro artwork is not covered by the open-source licenses above. Use under your Font Awesome license. Do not publish this local comparison with Pro paths unless your license permits it.',
    })
  }
  if (proDirectory) {
    if (!fs.statSync(proDirectory).isDirectory()) throw new Error('--pro-dir must name a Sharp Light SVG directory')
    locations.fontawesome = new Map(svgFiles(proDirectory).map((file) => [
      normalize(path.basename(file, '.svg')), { name: path.basename(file, '.svg'), file },
    ]))
    if (!locations.fontawesome.size) throw new Error('No licensed SVG files found in --pro-dir')
  }
  for (const slot of slots) {
    slot.matches = {}
    for (const library of libraries) {
      const found = findMatch(slot, candidates, locations[library.id])
      if (!found) {
        slot.matches[library.id] = { status: library.available ? 'unmapped' : 'access-needed' }
        continue
      }
      const key = `${library.id}/${found.name}`
      if (!glyphs[key]) glyphs[key] = artwork(found.file)
      slot.matches[library.id] = {
        status: normalize(found.name) === slot.id.slice(5) ? 'name-match' : 'related',
        glyph: key, name: found.name,
        sourcePath: library.id === 'fontawesome' ? path.relative(proDirectory, found.file) : path.relative(directories[sources.findIndex((source) => source.id === library.id)], found.file),
      }
    }
  }
  const data = { slots, libraries, glyphs, proIncluded: !!proDirectory, publicBuild }
  let html = fs.readFileSync(path.join(__dirname, 'icon-gallery/page.html'), 'utf8')
  const payload = JSON.stringify(data).replace(/</g, '\\u003c')
  html = html.replace('/* GALLERY_DATA */', `const gallery = ${payload}`)
  html = html.replace('COMPARISON_LIBRARY_COUNT', String(libraries.length))
  for (const [marker, filename] of [
    ['FONT_SANS', 'IBMPlexSans-Regular.woff2'], ['FONT_MONO', 'IBMPlexMono-Regular.woff2'],
  ]) {
    html = html.replace(marker, fs.readFileSync(path.join(root, 'internal/demo/assets/fonts', filename)).toString('base64'))
  }
  const fontLicense = fs.readFileSync(path.join(root, 'internal/demo/assets/fonts/LICENSE.txt'), 'utf8')
  html = html.replace('<!-- FONT_LICENSE -->', `<pre>${fontLicense.replace(/&/g, '&amp;').replace(/</g, '&lt;')}</pre>`)
  fs.mkdirSync(path.dirname(output), { recursive: true })
  fs.writeFileSync(output, html)
  const provenance = {
    proIncluded: data.proIncluded,
    publicBuild,
    sources: sources.map(({ id, version, url, archive, integrity, integrityHex }) => ({
      id, version, url, archive, integrity: integrity || `sha512hex-${integrityHex}`,
    })),
    slots, glyphs: Object.fromEntries(Object.entries(glyphs).map(([id, { sha256, viewBox }]) => [id, { sha256, viewBox }])),
  }
  fs.writeFileSync(output.replace(/\.html$/i, '.provenance.json'), `${JSON.stringify(provenance, null, 2)}\n`)
  console.log(`Wrote ${output}: ${slots.length} slots, ${Object.keys(glyphs).length} authentic drawings`)
  for (const library of libraries) {
    const mapped = slots.filter((slot) => slot.matches[library.id].glyph).length
    console.log(`  ${library.title}: ${mapped}/${slots.length} candidates${library.available ? '' : ' (licensed SVG directory needed)'}`)
  }
}

if (require.main === module) {
  build().catch((error) => { console.error(error.message); process.exitCode = 1 })
}
module.exports = { readInventory, readCandidates, catalogue, artwork, findMatch, normalize }
