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
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
})

test('Configuration branches expand and collapse in place without JavaScript', async ({ browser }) => {
  const context = await browser.newContext({ javaScriptEnabled: false })
  try {
    const page = await context.newPage()
    await page.goto('/?range=1h&scoutTheme=light')
    const rail = page.getByRole('navigation', { name: 'Main navigation' })
    await rail.getByRole('link', { name: 'configuration', exact: true }).click()
    await expect(rail.getByRole('link', { name: 'configuration', exact: true })).toHaveAttribute('aria-current', 'page')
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
  await page.getByRole('navigation', { name: 'Section views' }).getByRole('link').nth(1).click()
  const block = page.locator('#config-set-commands')
  await expect(block).toBeVisible()
  await expect(block).toHaveCSS('font-family', /IBM Plex Mono/)
  const listing = await block.textContent()
  const groups = listing.trim().split('\n\n').map(section => section.split('\n'))
  expect(groups.map(group => group[0].split(' ')[1])).toEqual(['interfaces', 'firewall', 'protocols', 'qos', 'service', 'system'])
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
    ['overview', 'wan', 'hosts', 'log', 'firewall', 'interfaces', 'protocols', 'qos', 'service', 'system', 'configuration', 'settings'])
  await expect(rail.getByRole('link', { name: 'overview' })).toHaveAttribute('aria-current', 'page')
  await expect(rail.getByRole('link', { name: 'wireguard' })).toHaveCount(0)
  await expect(rail.getByRole('link', { name: 'Links' })).toHaveCount(0)

  await page.goto('/vpn/wireguard')
  await expect(rail.getByRole('link', { name: 'wireguard', exact: true })).toHaveAttribute('aria-current', 'page')
  await expect(rail.getByRole('link', { name: 'routing' })).toHaveCount(0)
  await expect(rail.getByRole('link', { name: 'Health & Alerts' })).toHaveCount(0)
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
    const links = [...rail.querySelectorAll('nav a')].filter(link => !link.closest('.nav-sub'))
    const labelOf = link => link.querySelector('.nav-label')
    return {
      width: rect.width, bottom: rect.bottom, inner,
      header: rail.querySelector('.rail-header').getBoundingClientRect().height,
      byLabel: Object.fromEntries(links.map(link => [labelOf(link).textContent, link.getBoundingClientRect()])),
      iconGap: links[0].querySelector('.nav-icon').getBoundingClientRect().left - rect.left,
      wordGap: inner - Math.max(...links.map(link => textRight(labelOf(link)))),
      iconLefts: links.map(link => link.querySelector('.nav-icon').getBoundingClientRect().left),
      overflowX: rail.scrollWidth - rail.clientWidth,
      subRights: [...rail.querySelectorAll('.nav-sub .nav-label')].map(textRight),
    }
  })
}

test('rail docks Configuration above Settings in the bottom corner like an activity bar', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 })
  for (const route of ['/', '/settings', '/ai-diagnostics', '/tree?node=interfaces', '/config']) {
    await page.goto(route)
    const { byLabel: at, bottom } = await railGeometry(page)
    expect(Math.abs(at.settings.bottom - bottom), route).toBeLessThanOrEqual(1)
    expect(Math.abs(at.configuration.bottom - at.settings.top), route).toBeLessThanOrEqual(1)
    expect(at.overview.top, route).toBeLessThan(120)
    expect(at.system.bottom + 40, route).toBeLessThan(at.configuration.top)
  }
  await page.getByRole('button', { name: 'Toggle sidebar' }).click()
  const collapsed = await railGeometry(page)
  expect(collapsed.width).toBe(64)
  expect(Math.abs(collapsed.byLabel.settings.bottom - collapsed.bottom)).toBeLessThanOrEqual(1)
})

test('rail is as narrow as its widest word allows, with equal gaps beside icon and word', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 })
  await page.goto('/')
  const home = await railGeometry(page)
  expect(home.width).toBeLessThan(200)
  expect(new Set(home.iconLefts).size).toBe(1)
  // The bold current Configuration label is the only state that is allowed to widen the rail.
  for (const route of ['/', '/tree?node=interfaces', '/tree?node=interfaces%20ethernet%20eth0', '/system', '/settings', '/config']) {
    await page.goto(route)
    const at = await railGeometry(page)
    expect(Math.abs(at.wordGap - at.iconGap), route).toBeLessThanOrEqual(1)
    expect(at.overflowX, route).toBeLessThanOrEqual(0)
    if (route !== '/config') expect(at.width, route).toBeCloseTo(home.width, 1)
    for (const right of at.subRights) expect(right, route).toBeLessThanOrEqual(at.inner - at.iconGap + 0.5)
  }
  await page.getByRole('button', { name: 'Toggle sidebar' }).click()
  expect((await railGeometry(page)).iconLefts).toEqual(home.iconLefts)
})

test('rail keeps the docked pair visible while the top cluster scrolls on short windows', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 900 })
  await page.goto('/tree?node=interfaces')
  const tall = await railGeometry(page)
  await page.setViewportSize({ width: 1280, height: 420 })
  const before = await railGeometry(page)
  expect(before.header).toBe(tall.header)
  expect(before.byLabel.settings.bottom).toBeLessThanOrEqual(420)
  expect(Math.abs(before.byLabel.configuration.bottom - before.byLabel.settings.top)).toBeLessThanOrEqual(1)
  await page.locator('.rail nav').evaluate(nav => { nav.scrollTop = nav.scrollHeight })
  const after = await railGeometry(page)
  expect(after.byLabel.settings.bottom).toBeLessThanOrEqual(420)
  expect(after.byLabel.system.bottom).toBeLessThanOrEqual(after.byLabel.configuration.top + 1)
})

test('Settings links to AI Diagnostics and stays highlighted there', async ({ page }) => {
  await page.goto('/settings')
  const cards = page.getByRole('main').locator('section.card')
  const [prefs, tools] = await Promise.all([cards.nth(0).boundingBox(), cards.nth(1).boundingBox()])
  expect(tools.y - (prefs.y + prefs.height)).toBeGreaterThanOrEqual(12)
  await page.getByRole('main').getByRole('link', { name: 'ai diagnostics' }).click()
  await expect(page).toHaveURL(/\/ai-diagnostics/)
  const rail = page.getByRole('navigation', { name: 'Main navigation' })
  await expect(rail.getByRole('link', { name: 'settings', exact: true })).toHaveClass(/nav-section-active/)
})

test('interfaces support filter, detail tabs, data ranges, and copy', async ({ page, context }) => {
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
  await page.getByRole('link', { name: 'eth3', exact: true }).click()
  const path = await page.locator('.detail-chart .chart-rx').getAttribute('d')
  await page.getByRole('link', { name: '7d', exact: true }).click()
  expect(await page.locator('.detail-chart .chart-rx').getAttribute('d')).not.toBe(path)
  await page.getByRole('navigation', { name: 'Section views' }).getByRole('link', { name: 'Optics' }).click()
  await page.getByRole('link', { name: 'Receive power' }).click()
  await expect(page.getByRole('heading', { name: 'Receive power · details' })).toBeVisible()
  await page.getByRole('button', { name: 'Copy value' }).first().click()
  await expect(page.getByRole('status')).toHaveText('Copied.')
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe('-5.86 dBm')
  await page.getByRole('link', { name: 'Close details' }).click()
  await expect(page).not.toHaveURL(/sel=/)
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
  await page.getByRole('link', { name: 'Zone matrix' }).click()
  const matrix = page.getByRole('region', { name: 'Zone matrix' })
  await matrix.getByRole('link', { name: 'WAN → LAN · mixed +2' }).click()
  await expect(page.getByText('Showing example rules for')).toContainText('WAN → LAN')
  await page.getByRole('region', { name: 'Record list' }).getByRole('link', { name: 'WAN → LAN · default' }).click()
  await expect(page.getByRole('heading', { name: 'WAN → LAN · default · details' })).toBeVisible()
  await page.goto('/dataplane')
  await page.getByRole('link', { name: 'Hardware share' }).click()
  await expect(page.getByRole('heading', { name: 'Hardware path · details' })).toBeVisible()
})
