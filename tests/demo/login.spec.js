const { test, expect, chromium } = require('@playwright/test')
const { spawn } = require('node:child_process')
const { randomUUID } = require('node:crypto')
const { once } = require('node:events')
const { rm } = require('node:fs/promises')
const { createInterface } = require('node:readline')

test('a browser remembers the operator across restarts until banner sign-out', async ({}, testInfo) => {
  const username = 'network-operations-administrator'
  const password = randomUUID()
  const server = spawn('go', ['run', './testdata/authbrowser'], {
    env: { ...process.env, TEST_OPERATOR: username, TEST_PASSWORD: password },
    stdio: ['pipe', 'pipe', 'inherit'],
  })
  const closed = once(server, 'close')
  const profile = testInfo.outputPath('browser-profile')
  let context
  try {
    const lines = createInterface({ input: server.stdout })
    const { value: baseURL } = await lines[Symbol.asyncIterator]().next()
    expect(baseURL).toMatch(/^https:\/\/127\.0\.0\.1:\d+$/)
    const openBrowser = (width) => chromium.launchPersistentContext(profile, {
      baseURL, ignoreHTTPSErrors: true, viewport: { width, height: 800 },
    })
    context = await openBrowser(1280)
    let page = await context.newPage()
    await page.goto('/config?tab=set')
    await expect(page.getByRole('heading', { name: 'Sign in' })).toBeVisible()
    await expect(page.getByLabel('Keep me signed in on this browser')).toBeChecked()
    await page.getByLabel('Username').fill(username)
    await page.getByLabel('Password').fill(password)
    await page.getByRole('button', { name: 'Sign in' }).click()
    await expect(page).toHaveURL(`${baseURL}/config?tab=set`)
    const account = page.getByRole('banner').getByText(username, { exact: true })
    await expect(account).toBeVisible()
    const cookies = await context.cookies()
    expect(cookies).toHaveLength(1)
    const [session] = cookies
    expect(session).toMatchObject({ name: 'vyview_session', httpOnly: true, secure: true, sameSite: 'Strict' })
    expect(session.expires).toBeGreaterThan(Date.now() / 1000)
    const stored = JSON.stringify([cookies, await page.evaluate(() => [localStorage, sessionStorage])])
    expect(stored).not.toContain(password)
    expect(stored).not.toContain(username)
    await context.close()

    context = await openBrowser(320)
    page = await context.newPage()
    await page.goto('/tree')
    const banner = page.getByRole('banner')
    const operator = banner.getByText(username, { exact: true })
    const signOut = banner.getByRole('button', { name: 'Sign out', exact: true })
    await expect(operator).toBeVisible()
    await expect(signOut.locator('svg use')).toHaveAttribute('href', '#icon-logout')
    expect(await signOut.locator('svg').evaluate(svg => svg.getBBox().width)).toBeGreaterThan(0)
    const nameBox = await operator.boundingBox()
    const buttonBox = await signOut.boundingBox()
    expect(buttonBox.x).toBeGreaterThanOrEqual(nameBox.x + nameBox.width - 1)
    expect(buttonBox.x + buttonBox.width).toBeLessThanOrEqual(320)
    expect(Math.abs(nameBox.y + nameBox.height / 2 - buttonBox.y - buttonBox.height / 2)).toBeLessThan(2)
    await signOut.focus()
    await page.keyboard.press('Enter')
    await expect(page).toHaveURL(`${baseURL}/login`)
    expect((await context.cookies()).find(c => c.name === session.name)).toBeUndefined()
    await context.addCookies([session])
    expect((await context.request.get('/api/series')).status()).toBe(401)
  } finally {
    server.stdin.end()
    await context?.close()
    await closed
    await rm(profile, { recursive: true, force: true })
  }
})
