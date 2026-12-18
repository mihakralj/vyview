const { test, expect } = require('@playwright/test')
const AxeBuilder = require('@axe-core/playwright').default

test('mobile navigation opens Configuration without switching modes', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/')
  const tree = page.getByRole('navigation', { name: 'Page navigation' }).getByRole('link', { name: 'more' })
  const mobile = page.getByRole('navigation', { name: 'Page navigation' })
  const mobileLabels = await mobile.locator('a').allTextContents()
  expect(mobileLabels.every(label => label === label.toLowerCase())).toBe(true)
  await tree.click()
  await expect(page.getByRole('dialog')).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(tree).toBeFocused()
  await tree.click()
  await page.getByRole('dialog').getByRole('link', { name: 'configuration', exact: true }).click()
  await expect(page.getByRole('main').getByRole('heading', { name: 'Saved configuration tree' })).toBeVisible()
  await tree.click()
  const tools = page.getByRole('dialog').getByRole('list', { name: 'Dashboard tools' })
  expect((await tools.getByRole('link').allTextContents()).slice(0, 2)).toEqual(['configuration', 'ai diagnostics'])
  await tools.getByRole('link', { name: 'ai diagnostics', exact: true }).click()
  await expect(page.getByRole('heading', { level: 1, name: 'AI Diagnostics' })).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
})

test('Configuration branches expand and collapse in place without JavaScript', async ({ browser }) => {
  const context = await browser.newContext({ javaScriptEnabled: false })
  try {
    const page = await context.newPage()
    await page.goto('/?range=1h&scoutTheme=light')
    const rail = page.getByRole('navigation', { name: 'Main navigation' })
    await rail.getByRole('link', { name: 'configuration', exact: true }).click()
    await expect(rail.getByRole('link', { name: 'Tree', exact: true })).toHaveAttribute('aria-current', 'page')
    await expect(rail.getByRole('link', { name: 'overview', exact: true })).toBeVisible()
    await expect(page.getByRole('link', { name: /^(Operate|Configure)$/, includeHidden: true })).toHaveCount(0)
    const tree = page.getByRole('region', { name: 'Saved configuration tree' })
    const root = tree.locator('summary').filter({ hasText: /^interfaces\b/ })
    const child = tree.locator('summary').filter({ hasText: /^ethernet eth0\b/ })
    await expect(child).toBeHidden()
    await root.focus()
    await root.press('Enter')
    await child.click()
    await expect(tree.getByText('203.0.113.42/24', { exact: true })).toBeVisible()
    await root.click()
    await expect(tree.getByText('203.0.113.42/24', { exact: true })).toBeHidden()
    await expect(page).toHaveURL(/\/config\?range=1h&scoutTheme=light$/)
  } finally {
    await context.close()
  }
})

test('live configuration refresh keeps the same branches expanded when roots move', async ({ page }) => {
  let send
  const patch = new Promise(resolve => { send = resolve })
  await page.route('**/config', async route => {
    const response = await route.fetch()
    await route.fulfill({ response, body: (await response.text()).replace('<body>', '<body data-live="true">') })
  })
  await page.route('**/events?**', async route => {
    await route.fulfill({ contentType: 'text/event-stream', body: `event: patch\ndata: ${JSON.stringify({ html: await patch })}\n\n` })
  })
  await page.goto('/config', { waitUntil: 'domcontentloaded' })
  const tree = page.getByRole('region', { name: 'Saved configuration tree' })
  await tree.locator('summary').filter({ hasText: /^interfaces\b/ }).click()
  await tree.locator('summary').filter({ hasText: /^ethernet eth0\b/ }).click()
  send(await page.locator('#main').evaluate(main => {
    const next = main.cloneNode(true)
    next.querySelectorAll('details').forEach(branch => { branch.open = false })
    const root = next.querySelector('.config-tree')
    root.prepend(root.lastElementChild)
    next.querySelector('#config-tree-title').append(' · refreshed')
    return next.innerHTML
  }))
  const updated = page.getByRole('region', { name: 'Saved configuration tree · refreshed' })
  await expect(updated.getByText('203.0.113.42/24', { exact: true })).toBeVisible()
  await expect(updated.getByText('demo-router', { exact: true })).toBeHidden()
  await expect(updated.locator('summary').filter({ hasText: /^ethernet eth0\b/ })).toBeFocused()
})

test('find a configuration node by nested path or value without losing the open tree', async ({ page }) => {
  await page.goto('/config')
  const tree = page.getByRole('region', { name: 'Saved configuration tree' })
  const iface = tree.locator('details[data-config-path="interfaces"]')
  await iface.locator(':scope > summary').click()
  const search = tree.getByRole('searchbox', { name: 'Find a node' })
  await expect(search).toBeVisible()
  await search.fill('ETH0 203.0.113.42')
  await expect(tree.getByText('203.0.113.42/24', { exact: true })).toBeVisible()
  await expect(tree.locator('[data-config-path="interfaces ethernet eth3"]')).toBeHidden()
  await search.fill('no-such-object')
  await expect(tree.getByRole('status')).toContainText('No matching nodes')
  await search.fill('dhcp-server')
  await expect(tree.getByText('shared-network-name LAN', { exact: true })).toBeVisible()
  await tree.getByRole('button', { name: 'Clear search' }).click()
  await expect(iface).toHaveAttribute('open', '')
  await expect(tree.getByText('203.0.113.42/24', { exact: true })).toBeHidden()
  await expect(tree.locator('[data-config-path="service"]')).not.toHaveAttribute('open', '')
  await expect(page).toHaveURL(/\/config$/)
})

test('second configuration tab lists and copies all set commands grouped by root', async ({ page, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/config')
  await page.getByText('View: Tree', { exact: true }).click()
  await page.getByRole('navigation', { name: 'Section views' }).getByRole('link').nth(1).click()
  const block = page.locator('#config-set-commands')
  await expect(block).toBeVisible()
  await expect(block).toHaveCSS('font-family', /IBM Plex Mono/)
  const listing = await block.textContent()
  const groups = listing.trim().split('\n\n').map(section => section.split('\n'))
  expect(groups.map(group => group[0].split(' ')[1])).toEqual(['container', 'interfaces', 'firewall', 'protocols', 'qos', 'service', 'system'])
  for (const group of groups) expect(new Set(group.map(line => line.split(' ')[1])).size).toBe(1)
  expect(listing).toContain("set interfaces ethernet eth3 description 'Lab'")
  expect(listing).toContain('set service dhcp-server shared-network-name LAN')
  await expect(page.getByRole('heading', { name: 'Records' })).toHaveCount(0)
  await page.getByRole('button', { name: 'Copy set commands' }).click()
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(listing)
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
})

test('rail places lenses before operational sections and opens the selected section', async ({ page }) => {
  await page.goto('/')
  const rail = page.getByRole('navigation', { name: 'Main navigation' })
  await expect(rail.locator('> a, > .nav-dock > a').locator('.nav-label')).toHaveText(
    ['overview', 'wan', 'hosts', 'logs', 'container', 'firewall', 'interfaces', 'protocols', 'qos', 'service', 'system', 'configuration', 'ai diagnostics', 'settings'])
  await expect(rail.getByRole('link', { name: 'overview' })).toHaveAttribute('aria-current', 'page')
  await expect(rail.getByRole('link', { name: 'wireguard' })).toHaveCount(0)
  await expect(rail.getByRole('link', { name: 'Links' })).toHaveCount(0)

  await rail.getByRole('link', { name: 'interfaces', exact: true }).click()
  await expect(page).toHaveURL(/\/interfaces$/)
  await expect(page.getByRole('heading', { name: 'Interfaces', exact: true })).toBeVisible()
  const children = rail.locator('#rail-children-interfaces > a')
  await expect(children.locator('.nav-label')).toHaveText(
    ['topology', 'eth0', 'eth1', 'eth2', 'eth3', 'eth3.10', 'eth4', 'eth4.20', 'lo', 'pppoe10', 'wg0', 'xfrm0'])
  for (const child of await children.all()) {
    const name = await child.getAttribute('aria-label')
    await expect(child).toHaveAttribute('href', name === 'topology' ? '/topology' : `/interfaces/${name}`)
  }
  await rail.getByRole('link', { name: 'eth3.10', exact: true }).click()
  await expect(page).toHaveURL(/\/interfaces\/eth3\.10$/)
  await expect(page.getByRole('heading', { name: 'eth3.10', exact: true })).toBeVisible()
  await expect(rail.getByRole('link', { name: 'eth3.10', exact: true })).toHaveAttribute('aria-current', 'page')
  await expect(rail.locator('#rail-children-interfaces .section-views')).toHaveCount(0)
  await rail.getByRole('link', { name: 'topology', exact: true }).click()
  await expect(page).toHaveURL(/\/topology$/)
  await expect(rail.getByRole('link', { name: 'routing' })).toHaveCount(0)
  await expect(rail.getByRole('link', { name: 'Health & Alerts' })).toHaveCount(0)
})

test('expanded rail separates roots and children by size and indentation', async ({ page }) => {
  const rail = page.getByRole('navigation', { name: 'Main navigation' })
  const named = name => rail.getByRole('link', { name, exact: true })
  const metrics = locator => locator.evaluate(link => {
    const label = link.querySelector('.nav-label, .view-label')
    const icon = link.querySelector('svg').getBoundingClientRect()
    const row = link.getBoundingClientRect()
    return { icon: icon.width, iconX: icon.x,
      font: parseFloat(getComputedStyle(label).fontSize), row: row.x, rowHeight: row.height }
  })
  for (const [path, root, child] of [
    ['/internet?tab=bandwidth', 'wan', 'Bandwidth'],
    ['/interfaces/eth0', 'interfaces', 'eth0'],
  ]) {
    await page.goto(path)
    const parent = await metrics(named(root).and(rail.locator('[data-branch-link]')))
    const sub = await metrics(named(child))
    expect(parent.icon).toBe(32)
    expect(sub.rowHeight).toBe(40)
    expect(sub.icon).toBe(20)
    expect(parent.font - sub.font).toBeGreaterThanOrEqual(3)
    expect(sub.iconX - sub.row).toBeLessThanOrEqual(12)
    const selected = rail.locator('.nav-sub [aria-current="page"]')
    const { guide, indicator } = await guideAlignment(selected)
    expect(guide).toBeLessThanOrEqual(9)
    expect(indicator).toBeCloseTo(guide, 0)
  }
  const wan = named('wan').and(rail.locator('[data-branch-link]'))
  await expect(wan).not.toHaveAttribute('aria-current', 'page')
  await wan.click()
  await expect(page).toHaveURL(/\/internet$/)
  await expect(page.locator('#wan-vitals')).toBeVisible()
  await expect(wan).toHaveAttribute('aria-current', 'page')
  await expect(rail.locator('.nav-sub [aria-current="page"]')).toHaveCount(0)
  await expect(rail.getByRole('link', { name: 'Vitals', exact: true })).toHaveCount(0)
})

const guideAlignment = link => link.evaluate(a => {
  const rail = a.closest('.rail').getBoundingClientRect().x
  let group = a.parentElement
  while (getComputedStyle(group, '::before').content === 'none') group = group.parentElement
  const guide = group.getBoundingClientRect().x + parseFloat(getComputedStyle(group, '::before').left) + 0.5
  const box = a.getBoundingClientRect()
  return { guide: guide - rail, indicator: box.x + parseFloat(getComputedStyle(a).borderLeftWidth) / 2 - rail }
})

test('rail width changes preserve open branches and keep the toggle at the bottom', async ({ page }) => {
  await page.goto('/internet?tab=bandwidth')
  const toggle = page.getByRole('button', { name: 'Toggle sidebar' })
  const rail = page.getByRole('navigation', { name: 'Main navigation' })
  const bandwidth = rail.getByRole('link', { name: 'Bandwidth', exact: true })
  await expect(rail.getByRole('link', { name: 'overview', exact: true }).locator('.nav-label')).toHaveCSS('font-size', '16px')
  await expect(rail.getByRole('link', { name: 'overview', exact: true }).locator('.nav-label')).toHaveCSS('font-weight', '400')
  await toggle.click()
  await expect(bandwidth).toBeVisible()
  await expect(rail.getByRole('button', { name: 'wan', exact: true })).toHaveAttribute('aria-expanded', 'true')
  await rail.getByRole('button', { name: 'system', exact: true }).click()
  const nat = rail.getByRole('link', { name: 'nat', exact: true })
  await toggle.click()
  await expect(nat).toBeVisible()
  await expect(bandwidth).toBeHidden()
  await page.keyboard.press('[')
  await expect(nat).toBeVisible()
  await expect(page.locator('.rail-header, .rail .brand')).toHaveCount(0)
  const [control, shell] = await Promise.all([toggle.boundingBox(), page.locator('.rail').boundingBox()])
  expect(control.y + control.height).toBeCloseTo(shell.y + shell.height, 1)
  expect(control.height).toBeGreaterThanOrEqual(44)
})

test('a collapsed root discloses smaller, named child icons in place', async ({ page }) => {
  await page.goto('/')
  await page.getByRole('button', { name: 'Toggle sidebar' }).click()
  const rail = page.getByRole('navigation', { name: 'Main navigation' })
  const system = rail.getByRole('button', { name: 'system', exact: true })
  await expect(system).toHaveAttribute('aria-expanded', 'false')
  await system.focus()
  await page.keyboard.press('Enter')
  const nat = rail.getByRole('link', { name: 'nat', exact: true })
  await expect(system).toHaveAttribute('aria-expanded', 'true')
  await expect(system.locator('svg')).toHaveCSS('width', '32px')
  await expect(nat.locator('svg')).toHaveCSS('width', '20px')
  await expect(nat.locator('svg')).toHaveCSS('height', '20px')
  const rootIcon = await system.locator('svg').boundingBox()
  const childIcon = await nat.locator('svg').boundingBox()
  expect(childIcon.x + childIcon.width / 2).toBeCloseTo(rootIcon.x + rootIcon.width / 2, 1)
  expect(await nat.locator('..').evaluate(group => {
    const guide = getComputedStyle(group, '::before')
    return { width: guide.width, left: guide.left, content: guide.content }
  })).toEqual({ width: '1px', left: '8px', content: '""' })
  await expect(nat).toHaveAttribute('title', 'nat')
  const collapsed = await guideAlignment(nat)
  expect(collapsed.indicator).toBeCloseTo(collapsed.guide, 0)
  const childRow = await nat.boundingBox()
  expect(childRow.height).toBe(40)
  expect(childRow.y).toBeGreaterThan((await system.boundingBox()).y)
  await expect(page.locator('.rail')).toHaveCSS('width', '65px')
  await expect(page).toHaveURL(/\/$/)
  await system.press('Space')
  await expect(nat).toBeHidden()
  await system.click()
  await nat.click()
  await expect(page).toHaveURL(/\/nat$/)
  await expect(rail.getByRole('button', { name: 'system', exact: true })).toHaveAttribute('aria-expanded', 'true')

  await rail.getByRole('button', { name: 'wan', exact: true }).click()
  await expect(system).toHaveAttribute('aria-expanded', 'false')
  await expect(page).toHaveURL(/\/nat$/)
  const bandwidth = rail.getByRole('link', { name: 'Bandwidth', exact: true })
  await expect(bandwidth.locator('use')).toHaveAttribute('href', '#icon-bandwidth')
  await expect(rail.getByRole('link', { name: 'Vitals', exact: true })).toHaveCount(0)
  await bandwidth.click()
  await expect(page).toHaveURL(/\/internet\?tab=bandwidth$/)
  await expect(bandwidth).toHaveAttribute('aria-current', 'page')
  await rail.getByRole('link', { name: 'ai diagnostics', exact: true }).click()
  await expect(page).toHaveURL(/\/ai-diagnostics$/)
  await expect(rail.getByRole('link', { name: 'ai diagnostics', exact: true })).toHaveAttribute('aria-current', 'page')
  await rail.getByRole('link', { name: 'overview', exact: true }).click()
  await expect(page).toHaveURL(/\/$/)
})

test('system navigation separates conntrack and nat and uses lowercase labels', async ({ page }) => {
  await page.goto('/system')
  const rail = page.getByRole('navigation', { name: 'Main navigation' })
  const labels = await rail.locator('.nav-label').allTextContents()
  expect(labels.every(label => label === label.toLowerCase())).toBe(true)
  await expect(rail.getByRole('link', { name: 'conntrack', exact: true })).toHaveAttribute('href', '/conntrack')
  await expect(rail.getByRole('link', { name: 'nat', exact: true })).toHaveAttribute('href', '/nat')
  await rail.getByRole('link', { name: 'conntrack', exact: true }).click()
  await expect(page).toHaveURL(/\/conntrack$/)
  await expect(page.getByRole('heading', { level: 1, name: 'conntrack', exact: true })).toBeVisible()
  await expect(page.getByRole('columnheader', { name: 'NAT', exact: true })).toHaveCount(0)
  await page.goto('/system')
  await rail.getByRole('link', { name: 'nat', exact: true }).click()
  await expect(page).toHaveURL(/\/nat$/)
  await expect(page.getByRole('heading', { level: 1, name: 'nat', exact: true })).toBeVisible()
  await expect(page.getByRole('link', { name: 'Rule 100', exact: true })).toHaveCount(2)
  for (const group of ['Destination NAT44', 'Source NAT44', 'Source NAT64']) await expect(page.getByText(group, { exact: true })).toBeVisible()
  await expect(page.getByRole('row', { name: /Rule 110/ })).toContainText('Disabled')
  await page.goto('/nat?tab=translations')
  await expect(page.getByRole('columnheader', { name: 'Translation', exact: true })).toBeVisible()
  await expect(page.getByText('203.0.113.42:52646')).toBeVisible()
})

const railGeometry = async page => {
  await page.evaluate(() => document.fonts.ready)
  return page.locator('.rail').evaluate(rail => {
    const rect = rail.getBoundingClientRect()
    const inner = rect.right - parseFloat(getComputedStyle(rail).borderRightWidth)
    const textRight = element => {
      const range = document.createRange()
      range.selectNodeContents(element)
      return range.getBoundingClientRect().right
    }
    const links = [...rail.querySelectorAll('a, .rail-branch-toggle')].filter(link =>
      link.closest('nav') && !link.closest('.nav-sub') && link.getBoundingClientRect().width)
    const labelOf = link => link.querySelector('.nav-label') || link
    const icon = links[0].querySelector('.nav-icon').getBoundingClientRect()
    return {
      width: rect.width, bottom: rect.bottom, inner,
      dockBottom: rail.querySelector('.rail-toggle').getBoundingClientRect().top,
      byLabel: Object.fromEntries(links.map(link => [link.title, link.getBoundingClientRect()])),
      icon: { width: icon.width, height: icon.height, center: icon.left + icon.width / 2 - rect.left, rightGap: inner - icon.right },
      labelLeft: labelOf(links[0]).getBoundingClientRect().left - rect.left,
      iconGap: icon.left - rect.left,
      wordGap: inner - Math.max(...links.map(link => textRight(labelOf(link)))),
      iconLefts: links.map(link => link.querySelector('.nav-icon').getBoundingClientRect().left),
      overflowX: rail.scrollWidth - rail.clientWidth,
      subRights: [...rail.querySelectorAll('.nav-sub .nav-label')].map(textRight),
    }
  })
}

test('rail groups Configuration and AI Diagnostics after System and docks Settings alone', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 })
  const rail = page.getByRole('navigation', { name: 'Main navigation' })
  const dock = rail.locator('.nav-dock')
  for (const route of ['/', '/settings', '/ai-diagnostics', '/system', '/config']) {
    await page.goto(route)
    const { byLabel: at, dockBottom: bottom } = await railGeometry(page)
    await expect(dock.getByRole('link')).toHaveText(['settings'])
    await expect(dock).toHaveCSS('border-top-width', '0px')
    await expect(rail.locator('.nav-divider + a[title="configuration"]')).toBeVisible()
    if (route === '/system') {
      await expect(rail.locator('#rail-children-system.nav-open + .nav-divider + a[title="configuration"]')).toBeVisible()
    }
    expect(Math.abs(at.settings.bottom - bottom), route).toBeLessThanOrEqual(1)
    if (route === '/config') {
      const tree = rail.locator('#rail-children-configuration').getByRole('link', { name: 'Tree', exact: true })
      await expect(tree).toBeVisible()
      expect((await tree.boundingBox()).y).toBeGreaterThanOrEqual(at.configuration.bottom)
    } else {
      expect(Math.abs(at.configuration.bottom - at['ai diagnostics'].top), route).toBeLessThanOrEqual(1)
    }
    expect(at.overview.top, route).toBeLessThan(120)
    expect(at.system.bottom, route).toBeLessThan(at.configuration.top)
    await rail.evaluate(nav => { nav.scrollTop = nav.scrollHeight })
    const scrolled = (await railGeometry(page)).byLabel
    expect(scrolled['ai diagnostics'].bottom, route).toBeLessThanOrEqual(scrolled.settings.top)
  }
  await page.getByRole('button', { name: 'Toggle sidebar' }).click()
  const collapsed = await railGeometry(page)
  expect(collapsed.width).toBe(65)
  expect(Math.abs(collapsed.byLabel.settings.bottom - collapsed.dockBottom)).toBeLessThanOrEqual(1)
})

test('rail centres large root icons with 16 px side gaps', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 })
  await page.goto('/')
  const at = await railGeometry(page)
  expect(at.icon).toMatchObject({ width: 32, height: 32 })
  for (const [label, row] of Object.entries(at.byLabel)) expect(row.height, label).toBe(48)
  expect(at.iconGap).toBe(16)
  expect(at.labelLeft).toBe(64)
  await page.getByRole('button', { name: 'Toggle sidebar' }).click()
  const collapsed = await railGeometry(page)
  expect(collapsed.inner).toBe(64)
  expect(collapsed.icon.rightGap).toBe(collapsed.iconGap)
})

test('rail is as narrow as its widest word allows, with equal gaps beside icon and word', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 })
  await page.goto('/')
  const home = await railGeometry(page)
  expect(home.width).toBeLessThan(200)
  expect(new Set(home.iconLefts).size).toBe(1)
  for (const route of ['/', '/tree?node=interfaces', '/tree?node=interfaces%20ethernet%20eth0', '/system', '/settings', '/config']) {
    await page.goto(route)
    const at = await railGeometry(page)
    expect(Math.abs(at.wordGap - at.iconGap), route).toBeLessThanOrEqual(1)
    expect(at.overflowX, route).toBeLessThanOrEqual(0)
    if (route === '/config') {
      expect(at.width - home.width).toBeLessThanOrEqual(3)
    } else {
      expect(at.width, route).toBeCloseTo(home.width, 1)
    }
    for (const right of at.subRights) expect(right, route).toBeLessThanOrEqual(at.inner - at.iconGap + 0.5)
  }
  await page.getByRole('button', { name: 'Toggle sidebar' }).click()
  expect((await railGeometry(page)).iconLefts).toEqual(home.iconLefts)
})

test('rail keeps Settings visible while the rest of the rail scrolls on short windows', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 })
  await page.goto('/tree?node=interfaces')
  await page.setViewportSize({ width: 1280, height: 420 })
  const before = await railGeometry(page)
  await page.getByRole('navigation', { name: 'Main navigation' }).evaluate(nav => { nav.scrollTop = nav.scrollHeight })
  const after = await railGeometry(page)
  expect(before.byLabel.settings.bottom).toBeCloseTo(before.dockBottom, 0)
  expect(after.byLabel.settings.bottom).toBeCloseTo(after.dockBottom, 0)
  expect(after.byLabel.configuration.top).toBeLessThan(before.byLabel.configuration.top)
  expect(after.byLabel['ai diagnostics'].bottom).toBeLessThanOrEqual(after.byLabel.settings.top)
})

test('Settings and AI Diagnostics are separate root destinations', async ({ page }) => {
  await page.goto('/settings')
  const rail = page.getByRole('navigation', { name: 'Main navigation' })
  const settings = rail.getByRole('link', { name: 'settings', exact: true })
  const ai = rail.getByRole('link', { name: 'ai diagnostics', exact: true })
  await expect(settings).toHaveAttribute('aria-current', 'page')
  await expect(page.getByRole('main').getByRole('link', { name: 'ai diagnostics' })).toHaveCount(0)
  await expect(rail.getByRole('link', { name: 'preferences', exact: true })).toHaveCount(0)
  await ai.click()
  await expect(page).toHaveURL(/\/ai-diagnostics$/)
  await expect(ai).toHaveAttribute('aria-current', 'page')
  await expect(settings).not.toHaveAttribute('aria-current', 'page')
})

test('interfaces support filtering, counter shortcuts, data ranges and reading details', async ({ page, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write'])
  await page.goto('/interfaces?scoutTheme=dark')
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark')
  const types = page.getByRole('navigation', { name: 'Interface types' })
  await types.getByRole('link', { name: 'Ethernet' }).click()
  await types.getByRole('link', { name: 'VLAN' }).click()
  await expect(page.locator('tr.iface-row')).toHaveCount(7)
  await page.getByRole('searchbox', { name: 'Filter records' }).fill('ethernet')
  await page.getByRole('button', { name: 'Apply' }).click()
  await expect(page.locator('tr.iface-row')).toHaveCount(5)
  await page.getByRole('region', { name: 'Record list' }).getByRole('link', { name: '2 rx err' }).click()
  await expect(page).toHaveURL(/\/interfaces\/eth3\?scoutTheme=dark#counters$/)
  await expect(page.locator('#counters')).toBeInViewport()
  const path = await page.locator('.detail-chart .chart-rx').getAttribute('d')
  await page.getByRole('link', { name: '7d', exact: true }).click()
  expect(await page.locator('.detail-chart .chart-rx').getAttribute('d')).not.toBe(path)
  await page.getByRole('link', { name: 'Receive power' }).click()
  await expect(page).not.toHaveURL(/tab=/)
  await expect(page.getByRole('heading', { name: 'Receive power · details' })).toBeVisible()
  await page.getByRole('button', { name: 'Copy value' }).first().click()
  await expect(page.getByRole('status')).toHaveText('Copied.')
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe('-5.86 dBm')
  await page.getByRole('link', { name: 'Close details' }).click()
  await expect(page).toHaveURL(/#optics$/)
  await expect(page.locator('#optics')).toBeInViewport()
})

test('palette can jump to a redacted diff record', async ({ page }) => {
  await page.goto('/')
  await page.keyboard.press('Control+k')
  const search = page.getByRole('searchbox', { name: 'Search dashboard' })
  await expect(search).toBeFocused()
  await search.fill('Authentication value')
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  await page.locator('.results').getByRole('link', { name: 'Authentication value' }).click()
  await expect(page).toHaveURL(/tab=diff/)
  await expect(page.getByRole('heading', { name: 'Authentication value · details' })).toBeVisible()
  await expect(page.locator('.inspector code')).toHaveText(['[REDACTED]', '[REDACTED]'])
})

test('longest-prefix lookup selects the most specific fixture route', async ({ page }) => {
  await page.goto('/routing')
  await page.getByRole('link', { name: 'RIB / FIB' }).click()
  await page.getByRole('textbox', { name: 'Destination address' }).fill('192.0.2.20')
  await page.getByRole('button', { name: 'Look up' }).click()
  await page.getByText('Best match:').getByRole('link', { name: '192.0.2.0/24' }).click()
  await expect(page.getByRole('link', { name: 'Open related evidence' })).toHaveAttribute('href', '/interfaces/eth4.20')
  const results = await new AxeBuilder({ page }).analyze()
  expect(results.violations.filter(({ impact }) => impact === 'serious' || impact === 'critical')).toEqual([])
})

test('topology evidence deep links and example journal replay work', async ({ page }) => {
  await page.goto('/topology')
  await page.getByRole('figure').getByRole('link', { name: /Remote peers/ }).click()
  await page.getByRole('link', { name: 'Open related evidence' }).click()
  await expect(page).toHaveURL(/\/vpn\/wireguard$/)
  await page.goto('/logs')
  const replay = page.getByRole('region', { name: 'Journal replay' })
  await replay.getByRole('button', { name: 'Play fixture' }).click()
  await expect(replay.getByRole('status')).toHaveText('1 of 3 entries shown.')
  await replay.getByRole('button', { name: 'Pause replay' }).click()
  await expect(replay.getByRole('status')).toHaveText('Replay paused. 1 of 3 entries shown.')
  await replay.getByRole('button', { name: 'Reset' }).click()
  await expect(replay.getByRole('listitem')).toHaveCount(0)
})

test('zone matrix and offload meters open the corresponding evidence', async ({ page }) => {
  await page.goto('/firewall')
  const matrix = page.getByRole('region', { name: 'Zone matrix' })
  await matrix.getByRole('link', { name: 'WAN → LAN · IPv4 mixed +2' }).click()
  await expect(page.getByText('Showing example rules for')).toContainText('WAN → LAN · IPv4')
  await page.getByRole('region', { name: 'Record list' }).getByRole('link', { name: 'WAN → LAN · IPv4 · default' }).click()
  await expect(page.getByRole('heading', { name: 'WAN → LAN · IPv4 · default · details' })).toBeVisible()
  await page.goto('/dataplane')
  await page.getByRole('link', { name: 'Hardware share' }).click()
  await expect(page.getByRole('heading', { name: 'Hardware path · details' })).toBeVisible()
})

test('services list the local DNS entries and who can resolve them', async ({ page }) => {
  await page.goto('/services?tab=dns')
  await expect(page.getByRole('row', { name: /nas-01/ })).toContainText('192.0.2.20, 2001:db8:4f2a::20')
  await expect(page.getByText('also answers these names for its clients')).toBeVisible()
})
