const { test, expect, chromium } = require('@playwright/test')
const AxeBuilder = require('@axe-core/playwright').default
const { spawn } = require('node:child_process')
const crypto = require('node:crypto')
const http = require('node:http')
const { once } = require('node:events')
const { createInterface } = require('node:readline')

const b64 = (value) => Buffer.from(value).toString('base64url')

// fakeOpenAI stands in for auth.openai.com and api.openai.com: dynamic client
// registration, PKCE code exchange, RS256 ID tokens, models and streamed responses.
async function fakeOpenAI() {
  const { publicKey, privateKey } = crypto.generateKeyPairSync('rsa', { modulusLength: 2048 })
  const jwk = { ...publicKey.export({ format: 'jwk' }), kid: 'k1', alg: 'RS256', use: 'sig' }
  const grants = new Map()
  const seen = { authorize: [], responses: [], revoked: [], apiAuth: [] }
  let issuer = ''
  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url, issuer)
    let raw = ''
    for await (const chunk of req) raw += chunk
    const json = (status, body) => res.writeHead(status, { 'Content-Type': 'application/json' }).end(JSON.stringify(body))
    if (url.pathname === '/authorize') {
      seen.authorize.push(Object.fromEntries(url.searchParams))
      const code = crypto.randomUUID()
      grants.set(code, url.searchParams)
      const back = new URL(url.searchParams.get('redirect_uri'))
      back.search = new URLSearchParams({ code, state: url.searchParams.get('state'), client_id: 'oaiapp_browser' })
      res.writeHead(302, { Location: back.toString() }).end()
    } else if (url.pathname === '/jwks') {
      json(200, { keys: [jwk] })
    } else if (url.pathname === '/token') {
      const form = new URLSearchParams(raw)
      const grant = grants.get(form.get('code'))
      grants.delete(form.get('code'))
      const challenge = crypto.createHash('sha256').update(form.get('code_verifier') || '').digest('base64url')
      if (!grant || challenge !== grant.get('code_challenge') || form.get('client_id') !== 'oaiapp_browser' ||
        form.get('redirect_uri') !== grant.get('redirect_uri') || form.get('resource') !== `${issuer}/v1`) {
        return json(400, { error: 'invalid_grant' })
      }
      const header = b64(JSON.stringify({ alg: 'RS256', typ: 'JWT', kid: 'k1' }))
      const now = Math.floor(Date.now() / 1000)
      const claims = b64(JSON.stringify({ iss: issuer, aud: 'oaiapp_browser', sub: 'browser-user', nonce: grant.get('nonce'), iat: now, exp: now + 3600 }))
      const signature = crypto.sign('sha256', Buffer.from(`${header}.${claims}`), privateKey).toString('base64url')
      json(200, {
        access_token: 'synthetic-plan-access', refresh_token: 'synthetic-plan-refresh', token_type: 'Bearer', expires_in: 3600,
        scope: grant.get('scope'), id_token: `${header}.${claims}.${signature}`,
      })
    } else if (url.pathname === '/revoke') {
      seen.revoked.push(new URLSearchParams(raw).get('token'))
      json(200, {})
    } else if (url.pathname === '/v1/models') {
      seen.apiAuth.push(req.headers.authorization)
      json(200, { models: [{ slug: 'gpt-browser', display_name: 'GPT Browser', visibility: 'list' }, { slug: 'internal', visibility: 'hide' }] })
    } else if (url.pathname === '/v1/responses') {
      seen.apiAuth.push(req.headers.authorization)
      seen.responses.push(JSON.parse(raw))
      res.writeHead(200, { 'Content-Type': 'text/event-stream' })
      res.end('data: {"type":"response.output_text.delta","delta":"Plan review complete."}\n\ndata: {"type":"response.completed"}\n\n')
    } else {
      res.writeHead(404).end()
    }
  })
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
  issuer = `http://127.0.0.1:${server.address().port}`
  return { issuer, seen, close: () => new Promise((resolve) => { server.close(resolve); server.closeAllConnections() }) }
}

test('a signed-in operator connects ChatGPT by pasting the loopback address, reviews, and disconnects', async () => {
  const openai = await fakeOpenAI()
  const username = 'oauth-operator'
  const password = crypto.randomUUID()
  const server = spawn('./.tools/vyview-browser.test', ['-test.run=^TestBrowserFixtureServer$'], {
    env: { ...process.env, VYVIEW_BROWSER_FIXTURE: 'oauth', TEST_OPERATOR: username, TEST_PASSWORD: password, FAKE_OPENAI: openai.issuer },
    stdio: ['pipe', 'pipe', 'inherit'],
  })
  const closed = once(server, 'close')
  let browser
  try {
    const { value: baseURL } = await createInterface({ input: server.stdout })[Symbol.asyncIterator]().next()
    browser = await chromium.launch()
    const context = await browser.newContext({ baseURL, ignoreHTTPSErrors: true })
    // The provider redirects to a loopback port on the operator's computer,
    // which nothing answers; record the address the browser would show.
    let callback = ''
    context.on('request', (request) => {
      if (/^http:\/\/127\.0\.0\.1:\d+\/auth\/callback\?/.test(request.url())) callback = request.url()
    })
    const page = await context.newPage()
    await page.goto('/ai-diagnostics')
    await page.getByLabel('Username').fill(username)
    await page.getByLabel('Password').fill(password)
    await page.getByRole('button', { name: 'Sign in' }).click()
    await expect(page).toHaveURL(`${baseURL}/ai-diagnostics`)

    const status = page.locator('.ai-connection-strip [role="status"]')
    await expect(status).toContainText('Not connected')
    await expect(page.locator('.ai-provider h3')).toHaveText(['Gemini', 'Claude', 'ChatGPT'])
    await expect(page.getByRole('button', { name: 'Sign in with Google' })).toBeHidden()
    await expect(page.locator('#ai-gemini-setup')).toBeVisible()
    await page.getByRole('button', { name: 'Continue with ChatGPT' }).click()
    await expect(page.getByRole('heading', { name: 'Finish ChatGPT sign-in' })).toBeVisible()
    await expect(status).toContainText('Signing in to ChatGPT')
    await expect(page.getByRole('link', { name: 'Open ChatGPT sign-in' })).toBeFocused()
    await expect(page.locator('#ai-oauth-timer')).toHaveText(/^This sign-in closes in (10:00|9:5\d)\.$/)

    const [popup] = await Promise.all([page.waitForEvent('popup'), page.getByRole('link', { name: 'Open ChatGPT sign-in' }).click()])
    await expect.poll(() => callback).toMatch(/\/auth\/callback\?code=/)
    await popup.close()
    const authorize = openai.seen.authorize[0]
    expect(authorize).toMatchObject({ client_id: 'dynamic_agent_client', code_challenge_method: 'S256', agent_name_hint: 'vyview', resource: `${openai.issuer}/v1` })
    expect(callback.startsWith(await page.locator('#ai-oauth-callback').textContent())).toBe(true)

    // A paste of the callback address finishes sign-in without a further click.
    const field = page.getByLabel('Address from the failed tab')
    await expect(field).toBeFocused()
    await field.evaluate((input, value) => {
      input.value = value
      input.dispatchEvent(new InputEvent('input', { bubbles: true, inputType: 'insertFromPaste' }))
    }, callback)
    await expect(status).toContainText('Connected to ChatGPT via OAuth 2.0')
    await expect(page.getByRole('heading', { name: 'Change connection' })).toBeVisible()
    await expect(page.locator('#ai-oauth')).toBeHidden()
    const model = page.getByLabel('Model', { exact: true })
    await expect(model).toBeEnabled()
    await expect(model.locator('option')).toHaveText(['Select a model', 'GPT Browser'])
    await model.selectOption('gpt-browser')
    await expect(page.locator('#ai-destination')).toContainText('ChatGPT (uses your ChatGPT plan)')

    await page.getByRole('button', { name: 'Health review', exact: true }).click()
    await page.getByRole('button', { name: 'Send review' }).click()
    await expect(page.locator('#ai-answer')).toHaveText('Plan review complete.')
    await expect(page.locator('#ai-result-meta')).toHaveText('ChatGPT via OAuth 2.0 / GPT Browser')
    const sent = openai.seen.responses[0]
    expect(sent).toMatchObject({ model: 'gpt-browser', stream: true, store: false })
    expect(sent.max_output_tokens).toBeUndefined()
    expect(openai.seen.apiAuth).toEqual(['Bearer synthetic-plan-access', 'Bearer synthetic-plan-access'])
    const exposed = JSON.stringify([await page.content(), await page.evaluate(() => [localStorage, sessionStorage]), await context.cookies()])
    for (const secret of ['synthetic-plan-access', 'synthetic-plan-refresh', new URL(callback).searchParams.get('code')]) {
      expect(exposed).not.toContain(secret)
    }
    const { violations } = await new AxeBuilder({ page }).analyze()
    expect(violations.filter(({ impact }) => impact === 'serious' || impact === 'critical')).toEqual([])

    await page.reload()
    await expect(status).toContainText('Connected to ChatGPT via OAuth 2.0')
    await expect(model).toBeEnabled()
    await page.getByRole('button', { name: 'Disconnect' }).click()
    await expect(status).toContainText('Not connected')
    await expect(status).toContainText("The provider revoked vyview's access.")
    await expect(model).toBeDisabled()
    expect(openai.seen.revoked).toEqual(['synthetic-plan-refresh'])
  } finally {
    server.stdin.end()
    await browser?.close()
    await closed
    await openai.close()
  }
})
