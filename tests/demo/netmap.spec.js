const { test, expect } = require('@playwright/test')
const AxeBuilder = require('@axe-core/playwright').default

const viewBox = map => map.evaluate(svg => svg.getAttribute('viewBox'))

test('top talkers shows the network map between the summary cards and the records', async ({ page }) => {
  await page.goto('/clients')
  const map = page.getByRole('group', { name: 'Network map' })
  await expect(map).toBeVisible()

  // Placement: after the KPI grid, before the record list.
  const order = await page.evaluate(() => {
    const at = el => el ? el.getBoundingClientRect().top : NaN
    return [at(document.querySelector('.kpi-grid')), at(document.querySelector('[data-netmap]')), at(document.querySelector('[aria-label="Record list"]'))]
  })
  expect(order[0]).toBeLessThan(order[1])
  expect(order[1]).toBeLessThan(order[2])

  // Rings, shapes and edge kinds from the example network.
  await expect(map.locator('.netmap-ring')).toHaveCount(4)
  await expect(map.locator('.netmap-ring-beyond')).toHaveCount(1)
  await expect(map.locator('.netmap-self')).toHaveCount(1)
  await expect(map.locator('.netmap-edge-tunnel')).not.toHaveCount(0)
  await expect(map.locator('.netmap-edge-unknown')).not.toHaveCount(0)
  await expect(map.getByRole('button', { name: 'laptop-01 10.10.0.21' })).toBeVisible()
  await expect(map.getByRole('button', { name: /^vyos-self/ })).toHaveCount(0)

  // The map is not on the other tab.
  await page.goto('/clients?tab=paths')
  await expect(page.locator('[data-netmap]')).toHaveCount(0)
})

test('network map zooms, pans, fits and pins node details', async ({ page }) => {
  await page.goto('/clients')
  const card = page.locator('[data-netmap]')
  const map = card.locator('svg.netmap')
  await expect(card.getByRole('button', { name: 'Zoom in' })).toBeVisible()
  const fitted = await viewBox(map)

  await card.getByRole('button', { name: 'Zoom in' }).click()
  const zoomed = await viewBox(map)
  expect(zoomed).not.toBe(fitted)
  expect(Number(zoomed.split(' ')[2])).toBeLessThan(Number(fitted.split(' ')[2]))

  const box = await card.locator('.netmap-box').boundingBox()
  await page.mouse.move(box.x + 40, box.y + 40)
  await page.mouse.down()
  await page.mouse.move(box.x + 140, box.y + 90, { steps: 6 })
  await page.mouse.up()
  expect(await viewBox(map)).not.toBe(zoomed)

  await card.getByRole('button', { name: 'Fit' }).click()
  expect(await viewBox(map)).toBe(fitted)

  const node = map.getByRole('button', { name: /^10\.255\.0\.4 / })
  await node.focus()
  await page.keyboard.press('Enter')
  const detail = card.locator('[data-netmap-detail]')
  await expect(detail).toContainText('10.255.0.4')
  await expect(detail).toContainText('OSPF hops')
  await expect(detail).toContainText('AS64500')
  await expect(node).toHaveClass(/selected/)
  await page.keyboard.press('Escape')
  await expect(node).not.toHaveClass(/selected/)

  const { violations } = await new AxeBuilder({ page }).include('[data-netmap]').analyze()
  expect(violations.filter(({ impact }) => impact === 'serious' || impact === 'critical')).toEqual([])
})

test('network map stays inside the phone viewport', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await page.goto('/clients?scoutTheme=light')
  await expect(page.getByRole('group', { name: 'Network map' })).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)

  await page.goto('/clients?scenario=unavailable')
  await expect(page.locator('[data-netmap]')).toHaveCount(0)
})
