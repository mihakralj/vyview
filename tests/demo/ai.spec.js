const { test, expect } = require('@playwright/test')
const AxeBuilder = require('@axe-core/playwright').default
const http = require('node:http')

async function mockProvider(review) {
  const requests = []
  const server = http.createServer(async (req, res) => {
    let raw = ''
    for await (const chunk of req) raw += chunk
    requests.push({ path: req.url, authorization: req.headers.authorization, body: raw ? JSON.parse(raw) : null })
    res.setHeader('Content-Type', 'application/json')
    if (req.url === '/v1/models') {
      res.end(JSON.stringify({ data: [{ id: 'synthetic-text-b' }, { id: 'synthetic-text-a' }] }))
    } else if (req.url === '/v1/chat/completions') {
      review(req, res)
    } else {
      res.writeHead(404).end()
    }
  })
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
  return {
    url: `http://127.0.0.1:${server.address().port}/v1`, requests,
    close: () => new Promise((resolve) => { server.close(resolve); server.closeAllConnections() }),
  }
}

async function connect(page, endpoint) {
  await page.getByLabel('Provider', { exact: true }).selectOption('custom')
  await page.getByLabel('OpenAI-compatible API base URL').fill(endpoint)
  await page.getByLabel('API key', { exact: true }).fill('synthetic-browser-key')
  await page.getByRole('button', { name: 'Check endpoint', exact: true }).click()
  await expect(page.getByLabel('Model', { exact: true })).toBeEnabled()
  await page.getByLabel('Model', { exact: true }).selectOption('synthetic-text-a')
}

test('AI diagnostics discovers models, sends the exact preview and never persists the key', async ({ page }) => {
  const provider = await mockProvider((_req, res) => res.end(JSON.stringify({
    id: 'synthetic-review',
    choices: [{ index: 0, message: { role: 'assistant', content: 'Review complete. <img src=x onerror=alert(1)>' }, finish_reason: 'stop' }],
  })))
  try {
    await page.goto('/ai-diagnostics')
    await expect(page.getByLabel('Model', { exact: true })).toBeDisabled()
    await expect(page.getByRole('button', { name: 'Send review' })).toBeDisabled()
    await connect(page, provider.url)
    expect(provider.requests).toHaveLength(1)
    for (const name of ['Security review', 'Optimization review', 'Health review']) {
      await page.getByRole('button', { name, exact: true }).click()
      await expect(page.getByRole('button', { name, exact: true })).toHaveAttribute('aria-pressed', 'true')
      await expect(page.getByLabel('Your prompt')).not.toHaveValue('')
    }
    await page.getByLabel('Your prompt').fill('Review synthetic evidence only.')
    await page.getByLabel('Preview context before sending').check()
    await expect(page.locator('#ai-context')).toContainText('"source": "demo"')
    const preview = JSON.parse(await page.locator('#ai-context').textContent())
    expect(provider.requests).toHaveLength(1)
    await page.getByRole('button', { name: 'Send review' }).click()
    await expect(page.locator('#ai-answer')).toContainText('Review complete.')
    await expect(page.locator('#ai-answer img')).toHaveCount(0)
    expect(provider.requests).toHaveLength(2)
    const sent = provider.requests[1]
    expect(sent.authorization).toBe('Bearer synthetic-browser-key')
    expect(sent.body.messages[2].content).toBe('Review synthetic evidence only.')
    expect(JSON.parse(sent.body.messages[1].content.split('\n').slice(1).join('\n'))).toEqual(preview)
    expect(sent.body.messages[1].content).not.toContain('synthetic-browser-key')
    expect(await page.evaluate(() => JSON.stringify([localStorage, sessionStorage]))).not.toContain('synthetic-browser-key')
    expect(page.url()).not.toContain('synthetic-browser-key')
    await page.getByLabel('API key', { exact: true }).fill('changed-synthetic-key')
    await expect(page.getByLabel('Model', { exact: true })).toBeDisabled()
    await expect(page.getByRole('button', { name: 'Send review' })).toBeDisabled()
    await page.goto('/settings')
    await page.goBack()
    await expect(page.getByLabel('API key', { exact: true })).toHaveValue('')
  } finally {
    await provider.close()
  }
})

test('AI review sends context directly, blocks duplicates and propagates cancellation', async ({ page }) => {
  let upstreamClosed = false
  const provider = await mockProvider((_req, res) => res.on('close', () => { upstreamClosed = true }))
  try {
    await page.goto('/ai-diagnostics')
    await connect(page, provider.url)
    await page.getByRole('button', { name: 'Health review', exact: true }).click()
    await expect(page.getByLabel('Preview context before sending')).not.toBeChecked()
    await page.getByRole('button', { name: 'Send review' }).click()
    await expect.poll(() => provider.requests.length).toBe(2)
    await expect(page.getByRole('button', { name: 'Send review' })).toBeDisabled()
    await page.locator('#ai-review').evaluate((form) => form.requestSubmit())
    expect(provider.requests).toHaveLength(2)
    await page.getByRole('button', { name: 'Cancel request' }).click()
    await expect(page.locator('#ai-progress')).toContainText('Request cancelled.')
    await expect.poll(() => upstreamClosed).toBe(true)
    await expect(page.locator('#ai-result')).toBeHidden()
    await expect(page.getByRole('button', { name: 'Send review' })).toBeEnabled()
  } finally {
    await provider.close()
  }
})

test('AI endpoint errors remain actionable and keep models disabled', async ({ page }) => {
  await page.goto('/ai-diagnostics')
  await page.getByLabel('API key', { exact: true }).fill('sk-ambiguous-synthetic')
  await page.getByRole('button', { name: 'Check endpoint', exact: true }).click()
  await expect(page.getByRole('alert')).toContainText('Select a provider or a custom endpoint.')
  await expect(page.getByLabel('Model', { exact: true })).toBeDisabled()
  await expect(page.getByRole('button', { name: 'Send review' })).toBeDisabled()
})

test('AI diagnostics remains accessible in both themes and on mobile', async ({ page }) => {
  for (const theme of ['dark', 'light']) {
    for (const width of [1440, 390]) {
      await page.setViewportSize({ width, height: 900 })
      await page.goto(`/ai-diagnostics?scoutTheme=${theme}`)
      await page.getByLabel('Provider', { exact: true }).selectOption('custom')
      await page.getByRole('button', { name: 'Security review', exact: true }).click()
      await page.getByLabel('Preview context before sending').check()
      await expect(page.locator('#ai-context')).toContainText('"source": "demo"')
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
      const { violations } = await new AxeBuilder({ page }).analyze()
      expect(violations.filter(({ impact }) => impact === 'serious' || impact === 'critical')).toEqual([])
    }
  }
})
