const { test, expect } = require('@playwright/test')
const AxeBuilder = require('@axe-core/playwright').default

test('default dark and selected light themes render the design-system colors', async ({ page }) => {
  await page.emulateMedia({ colorScheme: 'light' })
  await page.goto('/')
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark')
  await expect(page.locator('body')).toHaveCSS('background-color', 'rgb(11, 18, 32)')
  await expect(page.locator('.rail')).toHaveCSS('background-color', 'rgb(13, 21, 38)')
  await expect(page.locator('.chart-card')).toHaveCSS('background-color', 'rgb(17, 26, 46)')
  await expect(page.locator('.chart-rx')).toHaveCSS('stroke', 'rgb(248, 113, 113)')
  await expect(page.locator('.chart-tx')).toHaveCSS('stroke', 'rgb(96, 165, 250)')

  await page.getByRole('link', { name: 'Settings', exact: true }).click()
  await expect(page.getByRole('link', { name: 'Dark theme' })).toHaveAttribute('aria-current', 'true')
  await page.getByRole('link', { name: 'Light theme' }).click()
  await page.getByRole('navigation', { name: 'Main navigation' }).getByRole('link', { name: 'Overview' }).click()
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'light')
  await expect(page.locator('body')).toHaveCSS('background-color', 'rgb(247, 249, 252)')
  await expect(page.locator('.rail')).toHaveCSS('background-color', 'rgb(238, 242, 247)')
  await expect(page.locator('.chart-card')).toHaveCSS('background-color', 'rgb(255, 255, 255)')
  await expect(page.locator('.chart-rx')).toHaveCSS('stroke', 'rgb(185, 28, 28)')
  await expect(page.locator('.chart-tx')).toHaveCSS('stroke', 'rgb(37, 99, 235)')
  const { violations } = await new AxeBuilder({ page }).analyze()
  expect(violations.filter(({ impact }) => impact === 'serious' || impact === 'critical')).toEqual([])
})

test('system theme is selectable and honors the browser preference', async ({ page }) => {
  await page.emulateMedia({ colorScheme: 'light' })
  await page.goto('/settings')
  await page.getByRole('link', { name: 'System theme' }).click()
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'light')
  await page.emulateMedia({ colorScheme: 'dark' })
  await page.reload()
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark')
})

test('navigation, interface and action icons resolve to the shared Carbon SVG sprite', async ({ page }) => {
  for (const route of ['/', '/interfaces']) {
    await page.goto(route)
    const icons = await page.locator('svg use').evaluateAll((uses) => uses.map((use) => {
      const href = use.getAttribute('href')
      const symbol = document.querySelector(href)
      return { href, viewBox: symbol?.getAttribute('viewBox'), paths: symbol?.querySelectorAll('path').length }
    }))
    expect(icons.length).toBeGreaterThan(10)
    for (const icon of icons) {
      expect(icon.href).toMatch(/^#icon-/)
      expect(icon.viewBox).toBe('0 0 32 32')
      expect(icon.paths).toBeGreaterThan(0)
    }
    await expect(page.locator('symbol[id^="fa-"]')).toHaveCount(0)
  }
  await expect(page.locator('.copy-icon-btn use').first()).toHaveAttribute('href', '#icon-copy')
  await expect(page.locator('.port-up use').first()).toHaveAttribute('href', '#icon-status-ok')
  await expect(page.locator('.port-down use').first()).toHaveAttribute('href', '#icon-status-critical')
})

test('semantic text and chart lines retain contrast with protanopia in both themes', async ({ page }) => {
  for (const theme of ['dark', 'light']) {
    await page.goto(`/?scoutTheme=${theme}`)
    const pairs = await page.evaluate(() => {
      const style = getComputedStyle(document.documentElement)
      const rgb = (token) => style.getPropertyValue(token).trim().slice(1).match(/../g).map((value) => {
        const c = parseInt(value, 16) / 255
        return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
      })
      // Machado et al. (2009), full protanopia, applied in linear RGB.
      const protanopia = (rgb) => [
        [0.152286, 1.052583, -0.204868],
        [0.114503, 0.786281, 0.099216],
        [-0.003882, -0.048116, 1.051998],
      ].map((row) => Math.max(0, Math.min(1, row.reduce((sum, value, i) => sum + value * rgb[i], 0))))
      const luminance = ([r, g, b]) => 0.2126 * r + 0.7152 * g + 0.0722 * b
      const results = []
      for (const simulate of [false, true]) {
        for (const surface of ['--bg', '--surface', '--surface-2']) {
          for (const token of ['--text', '--text-muted', '--accent', '--ok', '--warn', '--crit', '--unknown',
            ...Array.from({ length: 16 }, (_, i) => `--chart-${i + 1}`)]) {
            const colors = [rgb(token), rgb(surface)].map((c) => luminance(simulate ? protanopia(c) : c))
            results.push({
              token, surface, simulate,
              contrast: (Math.max(...colors) + 0.05) / (Math.min(...colors) + 0.05),
              minimum: token.startsWith('--chart-') ? 3 : 4.5,
            })
          }
        }
      }
      return results
    })
    for (const pair of pairs) {
      expect(pair.contrast, `${theme}: ${JSON.stringify(pair)}`).toBeGreaterThanOrEqual(pair.minimum)
    }
    await expect(page.locator('.legend-dot.tx')).toHaveCSS('border-top-style', 'dashed')
    await expect(page.locator('.chart-tx')).toHaveCSS('stroke-dasharray', '6px, 4px')
  }
})

test('status colors and TX/RX stay distinguishable under protanopia in both themes', async ({ page }) => {
  for (const theme of ['dark', 'light']) {
    await page.goto(`/?scoutTheme=${theme}`)
    const distances = await page.evaluate(() => {
      const style = getComputedStyle(document.documentElement)
      const linear = (token) => style.getPropertyValue(token).trim().slice(1).match(/../g).map((value) => {
        const c = parseInt(value, 16) / 255
        return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
      })
      // Machado et al. (2009), full protanopia, applied in linear RGB.
      const protanopia = (rgb) => [
        [0.152286, 1.052583, -0.204868],
        [0.114503, 0.786281, 0.099216],
        [-0.003882, -0.048116, 1.051998],
      ].map((row) => Math.max(0, Math.min(1, row.reduce((sum, value, i) => sum + value * rgb[i], 0))))
      const lab = ([r, g, b]) => {
        const xyz = [
          (0.4124564 * r + 0.3575761 * g + 0.1804375 * b) / 0.95047,
          0.2126729 * r + 0.7151522 * g + 0.072175 * b,
          (0.0193339 * r + 0.119192 * g + 0.9503041 * b) / 1.08883,
        ].map((v) => (v > 216 / 24389 ? Math.cbrt(v) : (24389 / 27 * v + 16) / 116))
        return [116 * xyz[1] - 16, 500 * (xyz[0] - xyz[1]), 200 * (xyz[1] - xyz[2])]
      }
      const rad = (deg) => deg * Math.PI / 180
      const hueAngle = (b, a) => {
        const h = Math.atan2(b, a) * 180 / Math.PI
        return h < 0 ? h + 360 : h
      }
      // CIEDE2000 (Sharma, Wu, Dalal 2005).
      const deltaE = (l1, l2) => {
        const [L1, a1, b1] = l1
        const [L2, a2, b2] = l2
        const C1 = Math.hypot(a1, b1)
        const C2 = Math.hypot(a2, b2)
        const G = 0.5 * (1 - Math.sqrt(((C1 + C2) / 2) ** 7 / (((C1 + C2) / 2) ** 7 + 25 ** 7)))
        const a1p = (1 + G) * a1
        const a2p = (1 + G) * a2
        const C1p = Math.hypot(a1p, b1)
        const C2p = Math.hypot(a2p, b2)
        const h1p = C1p === 0 ? 0 : hueAngle(b1, a1p)
        const h2p = C2p === 0 ? 0 : hueAngle(b2, a2p)
        const dL = L2 - L1
        const dC = C2p - C1p
        let dh = h2p - h1p
        if (C1p * C2p === 0) dh = 0
        else if (dh > 180) dh -= 360
        else if (dh < -180) dh += 360
        const dH = 2 * Math.sqrt(C1p * C2p) * Math.sin(rad(dh / 2))
        const Lp = (L1 + L2) / 2
        const Cp = (C1p + C2p) / 2
        let hp = h1p + h2p
        if (C1p * C2p === 0) hp = h1p + h2p
        else if (Math.abs(h1p - h2p) <= 180) hp /= 2
        else hp = (hp + (hp < 360 ? 360 : -360)) / 2
        const T = 1 - 0.17 * Math.cos(rad(hp - 30)) + 0.24 * Math.cos(rad(2 * hp)) +
          0.32 * Math.cos(rad(3 * hp + 6)) - 0.2 * Math.cos(rad(4 * hp - 63))
        const dTheta = 30 * Math.exp(-(((hp - 275) / 25) ** 2))
        const Rc = 2 * Math.sqrt(Cp ** 7 / (Cp ** 7 + 25 ** 7))
        const Sl = 1 + 0.015 * (Lp - 50) ** 2 / Math.sqrt(20 + (Lp - 50) ** 2)
        const Sc = 1 + 0.045 * Cp
        const Sh = 1 + 0.015 * Cp * T
        const Rt = -Math.sin(rad(2 * dTheta)) * Rc
        return Math.sqrt((dL / Sl) ** 2 + (dC / Sc) ** 2 + (dH / Sh) ** 2 + Rt * (dC / Sc) * (dH / Sh))
      }
      const seen = (token) => lab(protanopia(linear(token)))
      const pair = (a, b) => deltaE(seen(a), seen(b))
      return {
        'ok/warn': pair('--ok', '--warn'),
        'ok/crit': pair('--ok', '--crit'),
        'warn/crit': pair('--warn', '--crit'),
        'tx/rx': pair('--chart-6', '--chart-15'),
      }
    })
    for (const [name, value] of Object.entries(distances)) {
      expect(value, `${theme}: ${name}`).toBeGreaterThanOrEqual(name === 'tx/rx' ? 25 : 12)
    }
  }
})

test('live chart legends match non-color line cues', async ({ page }) => {
  await page.route('**/api/series?*', (route) => route.fulfill({
    json: {
      unit: 'bps', mode: 'dual', timestamps: [1700000000, 1700000001],
      values: [[1000, 2000], [2000, 3000]],
      series: [{ label: 'Receive' }, { label: 'Transmit' }],
    },
  }))
  await page.goto('/')
  await page.addScriptTag({ url: '/assets/vy-chart.js' })
  await page.evaluate(() => {
    const chart = document.createElement('vy-chart')
    chart.id = 'test-live-chart'
    chart.dataset.metric = 'iface:all'
    document.querySelector('.chart-card').append(chart)
  })

  const chart = page.locator('#test-live-chart')
  await expect(chart.locator('.vy-ro-item')).toHaveCount(2)
  await expect(chart.locator('.vy-ro-item').nth(0)).toContainText('Receive')
  await expect(chart.locator('.vy-ro-item').nth(1)).toContainText('Transmit')
  await expect(chart.locator('.vy-ro-dot path').nth(0)).toHaveAttribute('stroke-dasharray', 'none')
  await expect(chart.locator('.vy-ro-dot path').nth(1)).toHaveAttribute('stroke-dasharray', '6 4')
  expect(await chart.evaluate((element) => element._uplot.series.slice(1).map((series) => series.dash)))
    .toEqual([[], [6, 4]])
})

test('live patches hide lost readings while preserving input and sidebar state', async ({ page }) => {
  await page.addInitScript(() => {
    window.EventSource = class {
      constructor() {
        this.listeners = {}
        window.testStream = this
      }
      addEventListener(name, callback) { this.listeners[name] = callback }
      close() {}
    }
  })
  await page.route('**/assets/app.js?*', async (route) => {
    const response = await route.fetch()
    await route.fulfill({ response, body: `document.body.dataset.live = 'true';\n${await response.text()}` })
  })
  await page.goto('/dataplane')
  await page.getByRole('button', { name: 'Toggle sidebar' }).click()
  await page.evaluate(() => {
    const main = document.getElementById('main')
    const sensor = document.createElement('section')
    sensor.id = 'test-power-sensor'
    sensor.textContent = 'Input power: 0 W'
    const input = document.createElement('input')
    input.id = 'test-active-filter'
    input.value = 'typing'
    main.append(input, sensor)
    window.testRestore = { html: main.innerHTML, rail: document.querySelector('.rail').outerHTML }
    input.focus()
    const next = main.cloneNode(true)
    next.querySelector('#test-power-sensor').remove()
    const rail = document.querySelector('.rail').cloneNode(true)
    rail.querySelector('a[href^="/dataplane"]').remove()
    window.testStream.listeners.patch({ data: JSON.stringify({ html: next.innerHTML, rail: rail.outerHTML }) })
  })
  await expect(page.locator('#test-power-sensor')).toHaveCount(0)
  await expect(page.locator('.rail a[href^="/dataplane"]')).toHaveCount(0)
  await expect(page.locator('#test-active-filter')).toBeFocused()
  await expect(page.locator('#test-active-filter')).toHaveValue('typing')
  await expect(page.getByRole('button', { name: 'Toggle sidebar' })).toHaveAttribute('aria-expanded', 'false')
  await page.evaluate(() => window.testStream.listeners.patch({ data: JSON.stringify(window.testRestore) }))
  await expect(page.locator('#test-power-sensor')).toHaveText('Input power: 0 W')
  await expect(page.locator('.rail a[href^="/dataplane"]')).toHaveCount(1)
})
