const { test } = require('node:test')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')
const icons = require('./build-icons')

const svg = (body, attrs = 'viewBox="0 0 32 32"') => `<svg xmlns="http://www.w3.org/2000/svg" ${attrs}>${body}</svg>`
const square = '<path d="M4 4h24v24H4z"/>'

function workspace(t) {
  const base = fs.mkdtempSync(path.join(os.tmpdir(), 'vyview-icons-test-'))
  t.after(() => fs.rmSync(base, { recursive: true, force: true }))
  for (const dir of ['icons', 'internal/demo/templates', 'internal/demo/assets', 'carbon/svg/32']) fs.mkdirSync(path.join(base, dir), { recursive: true })
  fs.writeFileSync(path.join(base, 'icons/manifest.json'), '{}\n')
  fs.writeFileSync(path.join(base, 'carbon/LICENSE'), 'Apache License 2.0\n')
  fs.writeFileSync(path.join(base, 'carbon/svg/32/router.svg'), svg('<path d="M21 7 16 2 11 7z"/><circle cx="16" cy="16" r="2"/>'))
  const ui = (text) => fs.writeFileSync(path.join(base, 'internal/demo/templates/page.html'), text)
  return { base, ui, carbon: { dir: path.join(base, 'carbon'), version: '11.93.0' } }
}

test('the shipped icon sources are valid, referenced, and match the generated sprite', () => {
  assert.equal(icons.build({ check: true }).length > 0, true)
})

test('accepts the Carbon drawing subset and plain stroked original art', () => {
  const parsed = icons.parse(svg('<path d="M2 2L30 30" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round"/><g transform="rotate(90 16 16)"><rect x="4" y="4" width="8" height="8" rx="1"/></g>'), 'ok')
  assert.equal(parsed.children.length, 2)
})

test('rejects unsafe or off-contract SVG content', () => {
  const rejects = {
    script: svg(`${square}<script>alert(1)</script>`),
    event: svg('<path d="M4 4h24z" onload="x()"/>'),
    href: svg('<use href="#other"/>'),
    image: svg('<image href="data:image/png;base64,AA"/>'),
    style: svg('<path d="M4 4h24z" style="fill:red"/>'),
    id: svg('<path id="p" d="M4 4h24z"/>'),
    class: svg('<path class="spin" d="M4 4h24z"/>'),
    rootClass: svg(square, 'viewBox="0 0 32 32" class="motion-a"'),
    color: svg('<path d="M4 4h24z" fill="#f00"/>'),
    comment: svg(`<!-- x -->${square}`),
    entity: svg('<path d="M4 4&#x68;24z"/>'),
    grid: svg(square, 'viewBox="0 0 24 24"'),
    size: svg(square, 'viewBox="0 0 32 32" width="32"'),
    nested: svg('<path d="M4 4h24z"><circle r="1"/></path>'),
    empty: svg('<g/>'),
    trailing: `${svg(square)}<path d="M1 1z"/>`,
    namespace: `<svg viewBox="0 0 32 32">${square}</svg>`,
  }
  for (const [name, text] of Object.entries(rejects)) {
    assert.throws(() => icons.parse(text, name), icons.IconError, name)
  }
})

test('Carbon seeding records provenance and edits must be declared as modifications', (t) => {
  const { base, ui, carbon } = workspace(t)
  ui('<use href="#icon-router">')
  icons.importCarbon('icon-router', 'router', { base, carbon })
  const entry = icons.readManifest(path.join(base, 'icons'))['icon-router']
  assert.deepEqual({ ...entry, sha256: undefined }, { origin: 'carbon', source: 'router', version: '11.93.0', sha256: undefined, modified: false })
  icons.build({ base })
  assert.match(fs.readFileSync(path.join(base, 'internal/demo/templates/icons.html'), 'utf8'), /<symbol id="icon-router"[^>]*><path d="M21 7 16 2 11 7z"\/><circle/)
  assert.ok(fs.existsSync(path.join(base, 'internal/demo/assets/CARBON-LICENSE.txt')))

  const file = path.join(base, 'icons/router.svg')
  const unchanged = path.join(base, 'unchanged.svg')
  fs.copyFileSync(file, unchanged)
  assert.equal(icons.importFile('icon-router', unchanged, { base }).modified, false)
  assert.match(fs.readFileSync(file, 'utf8'), /M21 7 16 2 11 7z/)
  fs.writeFileSync(file, fs.readFileSync(file, 'utf8').replace('r="2"', 'r="3"'))
  assert.throws(() => icons.build({ base }), /set "modified": true/)
  const edited = path.join(base, 'edited.svg')
  fs.copyFileSync(file, edited)
  assert.equal(icons.importFile('icon-router', edited, { base }).modified, true)
  icons.build({ base })
  assert.match(fs.readFileSync(path.join(base, 'internal/demo/templates/icons.html'), 'utf8'), /Modified by vyview: icon-router/)
  icons.build({ base, check: true, carbon })

  const manifest = icons.readManifest(path.join(base, 'icons'))
  manifest['icon-router'] = { ...manifest['icon-router'], sha256: icons.sha256(icons.inner(icons.parse(fs.readFileSync(file, 'utf8'), 'router'))), modified: false }
  fs.writeFileSync(path.join(base, 'icons/manifest.json'), JSON.stringify(manifest))
  icons.build({ base })
  assert.throws(() => icons.build({ base, check: true, carbon }), /sha256 is not Carbon router/)
})

test('motion hooks ship in the sprite without counting as a Carbon modification', (t) => {
  const { base, ui, carbon } = workspace(t)
  ui('<use href="#icon-router">')
  icons.importCarbon('icon-router', 'router', { base, carbon })
  const file = path.join(base, 'icons/router.svg')
  fs.writeFileSync(file, fs.readFileSync(file, 'utf8').replace('<path ', '<path class="motion-a" '))
  icons.build({ base, check: false })
  icons.build({ base, check: true, carbon })
  const sprite = fs.readFileSync(path.join(base, 'internal/demo/templates/icons.html'), 'utf8')
  assert.match(sprite, /<symbol id="icon-router"[^>]*><path class="motion-a" d="M21 7 16 2 11 7z"\/>/)
  assert.match(sprite, /Unmodified: icon-router\./)
})

test('Carbon drawings with Illustrator wrappers or two-tone markers still seed', (t) => {
  const { base, carbon } = workspace(t)
  fs.writeFileSync(path.join(carbon.dir, 'svg/32/VPN.svg'), svg('<switch><foreignObject width="1" height="1" requiredExtensions="http://ns.adobe.com/AdobeIllustrator/10.0/"/><g><path d="M4 4h24v24H4z"/></g></switch><path fill="none" d="M8 8h4v4H8z" data-icon-path="inner-path"/>'))
  icons.importCarbon('icon-vpn', 'VPN', { base, carbon })
  const text = fs.readFileSync(path.join(base, 'icons/vpn.svg'), 'utf8')
  assert.doesNotMatch(text, /switch|foreignObject|data-icon-path/)
  assert.equal(icons.readManifest(path.join(base, 'icons'))['icon-vpn'].source, 'VPN')
})

test('editor exports are cleaned into themeable original artwork', (t) => {
  const { base, ui } = workspace(t)
  ui('<use href="#icon-sfp">')
  const exported = path.join(base, 'sfp.svg')
  fs.writeFileSync(exported, `<?xml version="1.0" encoding="UTF-8"?>
<!-- Generator: editor -->
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="32px" height="32px" viewBox="0 0 32 32" version="1.1">
  <title>sfp</title><style>.cls > rect { fill: none; stroke: #161616 }</style>
  <g id="Layer_1" class="cls"><rect x="4" y="8" width="24" height="16"/></g>
</svg>`)
  assert.throws(() => icons.importFile('icon-sfp', exported, { base }), /--author/)
  icons.importFile('icon-sfp', exported, { base, author: 'vyview contributors' })
  const text = fs.readFileSync(path.join(base, 'icons/sfp.svg'), 'utf8')
  assert.equal(icons.parse(text, 'sfp').children.length > 0, true)
  assert.match(text, /fill="none"/)
  assert.match(text, /stroke="currentColor"/)
  assert.doesNotMatch(text, /#161616|id=|class=|width="32px"|<title|<style/)
  assert.deepEqual(icons.readManifest(path.join(base, 'icons'))['icon-sfp'], { origin: 'original', author: 'vyview contributors', license: 'Apache-2.0' })
  icons.build({ base })
  assert.match(fs.readFileSync(path.join(base, 'internal/demo/templates/icons.html'), 'utf8'), /Original vyview artwork, Apache-2.0: icon-sfp/)
  assert.ok(!fs.existsSync(path.join(base, 'internal/demo/assets/CARBON-LICENSE.txt')))
})

test('missing, orphaned, unused and stale icons fail the build', (t) => {
  const { base, ui, carbon } = workspace(t)
  icons.importCarbon('icon-router', 'router', { base, carbon })
  ui('<use href="#icon-router"><use href="#icon-status-{{.}}">')
  assert.throws(() => icons.build({ base }), /missing from icons\/manifest.json: icon-status-\*/)
  ui('')
  assert.throws(() => icons.build({ base }), /unused icons: icon-router/)
  ui('<use href="#icon-router">')
  assert.throws(() => icons.build({ base, check: true, carbon }), /stale/)
  icons.build({ base })
  icons.build({ base, check: true, carbon })
  fs.writeFileSync(path.join(base, 'icons/stray.svg'), svg(square))
  assert.throws(() => icons.build({ base }), /no manifest entry/)
  fs.rmSync(path.join(base, 'icons/stray.svg'))
  fs.rmSync(path.join(base, 'icons/router.svg'))
  assert.throws(() => icons.build({ base }), /missing source/)
})
