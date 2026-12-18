(() => {
  const root = document.querySelector('[data-ai]')
  if (!root) return
  const el = (id) => document.getElementById(`ai-${id}`)
  const presets = {
    security: 'Review the available evidence for security concerns. Prioritize observed risks, distinguish configuration from enforcement, and explain what this limited snapshot cannot establish. Suggest non-invasive manual checks; do not claim the router is secure.',
    optimization: 'Review resource utilization, interface errors and available acceleration evidence. Identify plausible bottlenecks and prioritize optimization checks. Do not assume missing hardware features exist, and explain which additional non-sensitive measurements would validate each suggestion.',
    health: 'Assess router health from available CPU, memory, temperature, fan, power, conntrack and interface readings. Distinguish normal readings from concerns, cite evidence, and suggest safe manual checks. Missing sensors are unknown, not zero.',
  }
  const providerNames = {
    openai: 'OpenAI', anthropic: 'Anthropic', gemini: 'Google Gemini', openrouter: 'OpenRouter', groq: 'Groq',
    deepseek: 'DeepSeek', mistral: 'Mistral', custom: 'Custom endpoint',
  }
  const accountNames = { gemini: 'Google', chatgpt: 'ChatGPT' }
  const signInHints = {
    gemini: 'Google may say the app isn\u2019t verified. The client belongs to this router\u2019s own Cloud project; choose Advanced, then continue.',
    chatgpt: 'Sign in with the ChatGPT account whose plan you want to use.',
  }
  // active is the one connection that model listing and Send review use:
  // { method: 'account', provider, name, label } or { method: 'key', provider, endpoint, keyless }.
  let active = null
  let account = null
  let reconnect = ''
  let attempt = null
  let modelsReady = false
  let snapshot = null
  let controller = null
  let notice = ''
  let timer = 0

  class ReconnectError extends Error {}

  function billing() {
    if (!active) return ''
    if (active.method === 'key') return active.keyless ? 'no API key' : 'billed to the API key\u2019s account'
    if (active.provider === 'chatgpt') return 'uses your ChatGPT plan'
    return `billed to Google Cloud ${active.label}`
  }

  function renderStatus() {
    const state = root.querySelector('.ai-connection-state')
    let kind = 'none'
    let title = 'Not connected'
    let detail = notice || 'Connect an account or check an API key endpoint to load models.'
    if (active) {
      kind = 'connected'
      title = active.method === 'account'
        ? `Connected to ${active.name} via OAuth 2.0`
        : `Connected to ${providerNames[active.provider] || active.provider} ${active.keyless ? '\u00b7 No API key' : 'via API key'}`
      detail = notice || (active.method === 'account' ? (active.label ? `Using ${active.label}.` : 'Signed in for this dashboard session only.') : active.endpoint)
    } else if (reconnect) {
      kind = 'action'
      title = `Reconnect to ${reconnect}`
      detail = 'The sign-in expired or was revoked. Your prompt draft is kept.'
    }
    if (attempt) {
      kind = active ? kind : 'pending'
      detail = `Waiting to finish ${attempt.name} sign-in.${active ? ` ${title.replace('Connected to', 'Still using')} until it succeeds.` : ''}`
      if (!active) title = `Signing in to ${attempt.name}`
    }
    state.dataset.state = kind
    el('state-icon').setAttribute('href', { connected: '#icon-status-ok', action: '#icon-status-warning', pending: '#icon-status-info' }[kind] || '#icon-status-unknown')
    el('state-title').textContent = title
    el('state-detail').textContent = detail
    el('disconnect').hidden = !active
    el('accounts-heading').textContent = active ? 'Change connection' : 'Connect an account'
    el('destination').textContent = active && el('model').value
      ? `Sends your prompt and a minimized router snapshot to ${active.method === 'account' ? active.name : providerNames[active.provider] || active.provider} (${billing()}).`
      : 'No destination selected. Sending shares your prompt and a minimized router snapshot.'
  }

  function updateControls() {
    const busy = controller !== null
    el('connection-fields').disabled = busy
    el('review-fields').disabled = busy
    root.querySelectorAll('[data-ai-oauth]').forEach((button) => { button.disabled = busy || button.dataset.available !== 'true' })
    el('oauth-url').disabled = busy
    el('oauth-finish').disabled = busy || !el('oauth-url').value.trim()
    el('oauth-cancel').disabled = busy
    el('disconnect').disabled = busy
    el('model').disabled = busy || !modelsReady
    el('send').disabled = busy || !active || !modelsReady || !el('model').value || !el('prompt').value.trim() || (el('preview').checked && !snapshot)
    el('retry-models').hidden = busy || !active || modelsReady
    el('cancel').hidden = !busy
    renderStatus()
  }

  function resetModels(placeholder) {
    modelsReady = false
    el('model').replaceChildren(new Option(placeholder, ''))
    el('result').hidden = true
  }

  async function api(path, body, signal) {
    const response = await fetch(`/api/ai/${path}`, {
      method: body ? 'POST' : 'GET',
      headers: body ? { 'Content-Type': 'application/json', 'X-Vyview-AI': '1', 'X-CSRF-Token': root.dataset.csrf } : {},
      body: body ? JSON.stringify(body) : undefined,
      signal, cache: 'no-store', credentials: 'same-origin',
    })
    if (response.status === 401) throw new Error('Your dashboard session has expired. Sign in again before sending a review.')
    if (!response.headers.get('Content-Type')?.includes('application/json')) {
      throw new Error(`The dashboard returned HTTP ${response.status} instead of an AI response. Check your session and connection.`)
    }
    const data = await response.json()
    if (response.status === 409) throw new ReconnectError(data.error)
    if (!response.ok) throw new Error(data.error || `AI request failed (HTTP ${response.status}).`)
    return data
  }

  async function run(message, operation) {
    if (controller) return
    controller = new AbortController()
    const signal = controller.signal
    el('error').hidden = true
    el('progress').textContent = message
    updateControls()
    try {
      await operation(signal)
      el('progress').textContent = ''
    } catch (error) {
      el('progress').textContent = ''
      if (signal.aborted) {
        el('progress').textContent = 'Request cancelled. The provider may still charge for work already started.'
      } else {
        if (error instanceof ReconnectError) {
          await refreshAccounts().catch(() => {})
          resetModels('Reconnect to load models')
        }
        el('error').textContent = error instanceof TypeError ? 'Network request failed. Check the dashboard connection and try again.' : error.message
        el('error').hidden = false
      }
    } finally {
      controller = null
      updateControls()
    }
  }

  function applyAccounts(data) {
    for (const provider of data.providers || []) {
      const note = el(`oauth-${provider.id}-note`)
      if (note) note.textContent = provider.note
      const button = el(`oauth-${provider.id}`)
      if (button) {
        button.dataset.available = String(provider.available)
        button.hidden = !provider.configured
      }
      if (provider.id === 'gemini') el('gemini-setup').hidden = provider.configured
    }
    account = data.connection ? { method: 'account', provider: data.connection.provider, name: data.connection.name, label: data.connection.label || '' } : null
    reconnect = data.reconnect || ''
    if (active?.method === 'account' && (!account || account.provider !== active.provider)) {
      active = null
      resetModels(reconnect ? 'Reconnect to load models' : 'Connect a provider to load models')
    }
  }

  async function refreshAccounts(signal) {
    applyAccounts(await api('connection', null, signal))
  }

  async function loadModels(signal) {
    const current = active
    resetModels('Loading models\u2026')
    updateControls()
    try {
      const body = current.method === 'account'
        ? { account: true }
        : { provider: current.provider, endpoint: current.endpoint, key: el('key').value.trim() }
      const data = await api('models', body, signal)
      if (active !== current) return
      const ids = Array.isArray(data.models) ? data.models : []
      if (ids.length === 0) {
        resetModels('No eligible models returned')
        return
      }
      const names = data.names || {}
      const seen = {}
      ids.forEach((id) => { const name = names[id] || id; seen[name] = (seen[name] || 0) + 1 })
      el('model').replaceChildren(new Option('Select a model', ''), ...ids.map((id) => {
        const name = names[id] || id
        return new Option(seen[name] > 1 && name !== id ? `${name} (${id})` : name, id)
      }))
      modelsReady = true
      return ids.length
    } catch (error) {
      if (active === current) resetModels('Models unavailable')
      throw error
    }
  }

  function invalidateKey() {
    if (active?.method !== 'key') return
    active = account
    resetModels(active ? 'Select Retry model list to load models' : 'Check endpoint first')
    el('connection-status').textContent = 'Connection changed. Check endpoint to load models.'
    updateControls()
  }

  function tick() {
    if (!attempt) return
    const left = Math.max(0, Math.round((attempt.expires - Date.now()) / 1000))
    if (left === 0) {
      closeAttempt()
      notice = 'Sign-in timed out before the address was pasted. Start again.'
      updateControls()
      return
    }
    el('oauth-timer').textContent = `This sign-in closes in ${Math.floor(left / 60)}:${String(left % 60).padStart(2, '0')}.`
    el('oauth-timer').toggleAttribute('data-urgent', left <= 60)
  }

  function closeAttempt() {
    clearInterval(timer)
    el('oauth-timer').textContent = ''
    attempt = null
    el('oauth').hidden = true
    el('oauth-url').value = ''
    root.querySelectorAll('[data-ai-oauth]').forEach((button) => button.removeAttribute('aria-pressed'))
  }

  async function loadContext(signal) {
    snapshot = null
    el('context').textContent = 'Loading current evidence...'
    const data = await api('context', null, signal)
    if (!data.token || !data.context) throw new Error('The dashboard returned an invalid diagnostic snapshot.')
    snapshot = data
    el('context').textContent = JSON.stringify(data.context, null, 2)
  }

  root.querySelectorAll('[data-ai-oauth]').forEach((button) => {
    button.addEventListener('click', () => {
      const name = accountNames[button.dataset.aiOauth]
      notice = ''
      void run(`Preparing ${name} sign-in\u2026`, async (signal) => {
        const data = await api('oauth/start', { provider: button.dataset.aiOauth }, signal)
        let link = null
        try { link = new URL(data.authorize_url) } catch {}
        if (!data.attempt || !['https:', 'http:'].includes(link?.protocol)) throw new Error('The dashboard returned an invalid sign-in link.')
        closeAttempt()
        attempt = { id: data.attempt, provider: data.provider, name, expires: Date.now() + (Number(data.expires_in) || 600) * 1000 }
        button.setAttribute('aria-pressed', 'true')
        el('oauth-title').textContent = `Finish ${name} sign-in`
        el('oauth-link').href = data.authorize_url
        el('oauth-link').textContent = `Open ${name} sign-in`
        el('oauth-callback').textContent = data.callback
        el('oauth-hint').textContent = signInHints[button.dataset.aiOauth] || ''
        el('oauth-hint').hidden = !signInHints[button.dataset.aiOauth]
        el('oauth').hidden = false
        timer = setInterval(tick, 1000)
        tick()
      }).then(() => { if (attempt) el('oauth-link').focus() })
    })
  })
  el('oauth-link').addEventListener('click', () => setTimeout(() => el('oauth-url').focus(), 0))
  el('oauth-url').addEventListener('input', (event) => {
    updateControls()
    if (event.inputType !== 'insertFromPaste' || !attempt) return
    let pasted = null
    try { pasted = new URL(el('oauth-url').value.trim()) } catch {}
    const expected = new URL(el('oauth-callback').textContent)
    if (pasted?.origin === expected.origin && (pasted.searchParams.has('code') || pasted.searchParams.has('error'))) {
      el('oauth').requestSubmit()
    }
  })
  root.querySelectorAll('[data-ai-use-key]').forEach((button) => {
    button.addEventListener('click', () => {
      el('provider').value = button.dataset.aiUseKey
      el('provider').dispatchEvent(new Event('change'))
      el('connection-fields').scrollIntoView({ block: 'start' })
      el('key').focus({ preventScroll: true })
    })
  })
  el('oauth').addEventListener('submit', (event) => {
    event.preventDefault()
    if (!attempt || el('oauth-finish').disabled) return
    const pending = attempt
    void run(`Finishing ${pending.name} sign-in\u2026`, async (signal) => {
      let data
      try {
        data = await api('oauth/finish', { attempt: pending.id, callback: el('oauth-url').value.trim() }, signal)
      } finally {
        // The server consumes an attempt on any finish, successful or not.
        if (attempt === pending) closeAttempt()
      }
      applyAccounts(data)
      if (!account) throw new Error('Sign-in finished without an active connection. Start again.')
      active = account
      notice = ''
      el('progress').textContent = `Connected to ${account.name}. Loading models\u2026`
      await loadModels(signal)
    })
  })
  el('oauth-cancel').addEventListener('click', () => {
    if (!attempt) return
    const id = attempt.id
    closeAttempt()
    updateControls()
    api('oauth/cancel', { attempt: id }).catch(() => {})
  })
  el('disconnect').addEventListener('click', () => {
    if (!active) return
    if (active.method === 'key') {
      el('key').value = ''
      el('connection-status').textContent = 'API key cleared. No endpoint checked.'
      active = account
      notice = ''
      resetModels(active ? 'Select Retry model list to load models' : 'Connect a provider to load models')
      updateControls()
      return
    }
    const name = active.name
    void run(`Disconnecting ${name}\u2026`, async (signal) => {
      const data = await api('disconnect', {}, signal)
      active = null
      applyAccounts(data.status || {})
      resetModels('Connect a provider to load models')
      notice = data.revoked
        ? `Disconnected from ${name}. The provider revoked vyview's access.`
        : `Disconnected locally. To revoke access upstream, remove vyview from your ${name} account's connected apps.`
    })
  })
  el('retry-models').addEventListener('click', () => run('Loading models\u2026', loadModels))
  el('key').addEventListener('input', invalidateKey)
  el('endpoint').addEventListener('input', invalidateKey)
  el('provider').addEventListener('change', () => {
    el('custom').hidden = el('provider').value !== 'custom'
    el('endpoint').required = el('provider').value === 'custom'
    invalidateKey()
  })
  el('model').addEventListener('change', updateControls)
  el('prompt').addEventListener('input', () => {
    root.querySelectorAll('[data-ai-preset]').forEach((button) => button.setAttribute('aria-pressed', 'false'))
    updateControls()
  })
  root.querySelectorAll('[data-ai-preset]').forEach((button) => {
    button.addEventListener('click', () => {
      el('prompt').value = presets[button.dataset.aiPreset]
      root.querySelectorAll('[data-ai-preset]').forEach((item) => item.setAttribute('aria-pressed', String(item === button)))
      updateControls()
      el('prompt').focus()
    })
  })
  el('connection').addEventListener('submit', (event) => {
    event.preventDefault()
    let verified = false
    void run('Checking endpoint and discovering models...', async (signal) => {
      el('connection-status').textContent = 'Checking endpoint\u2026'
      const data = await api('models', {
        provider: el('provider').value, endpoint: el('endpoint').value.trim(), key: el('key').value.trim(),
      }, signal)
      if (!Array.isArray(data.models) || data.models.length === 0 || !data.provider || !data.endpoint) {
        throw new Error('The endpoint returned no selectable models.')
      }
      active = { method: 'key', provider: data.provider, endpoint: data.endpoint, keyless: !el('key').value.trim() }
      notice = ''
      resetModels('Select a model')
      el('model').replaceChildren(new Option('Select a model', ''), ...data.models.map((id) => new Option(id, id)))
      modelsReady = true
      el('connection-status').textContent = `${data.models.length} models found at ${data.endpoint}. No review sent.`
      verified = true
    }).then(() => {
      if (!verified) el('connection-status').textContent = 'Endpoint not verified. No review sent.'
    })
  })
  el('preview').addEventListener('change', () => {
    snapshot = null
    el('context-panel').hidden = !el('preview').checked
    if (el('preview').checked) void run('Preparing context preview...', loadContext)
    else updateControls()
  })
  el('refresh-context').addEventListener('click', () => run('Refreshing context...', loadContext))
  el('review').addEventListener('submit', (event) => {
    event.preventDefault()
    if (el('send').disabled) return
    el('result').hidden = true
    const current = active
    const model = el('model').value
    const label = el('model').selectedOptions[0]?.textContent || model
    void run('Review in progress. This may take up to two minutes...', async (signal) => {
      if (!el('preview').checked) await loadContext(signal)
      const connection = current.method === 'account'
        ? { account: true }
        : { provider: current.provider, endpoint: current.endpoint, key: el('key').value.trim() }
      const data = await api('review', { ...connection, model, prompt: el('prompt').value, context_token: snapshot.token }, signal)
      if (typeof data.text !== 'string' || !data.text.trim()) throw new Error('The model returned no review text.')
      el('answer').textContent = data.text
      el('result-meta').textContent = `${current.method === 'account' ? `${current.name} via OAuth 2.0` : providerNames[current.provider] || current.provider} / ${label}`
      el('truncated').hidden = !data.truncated
      el('result').hidden = false
      el('answer').focus()
    })
  })
  el('cancel').addEventListener('click', () => controller?.abort())
  el('insecure').hidden = location.protocol === 'https:' || ['localhost', '127.0.0.1', '[::1]'].includes(location.hostname)
  // Clear transient state even when the browser keeps this document in its back/forward cache.
  window.addEventListener('pagehide', () => {
    controller?.abort()
    el('key').value = ''
    el('prompt').value = ''
    el('answer').textContent = ''
    el('context').textContent = ''
    snapshot = null
    if (active?.method === 'key') invalidateKey()
    closeAttempt()
  })
  window.addEventListener('pageshow', (event) => {
    if (event.persisted) start()
    else updateControls()
  })

  function start() {
    void run('Checking connection\u2026', async (signal) => {
      await refreshAccounts(signal)
      if (!active && account) {
        active = account
        await loadModels(signal)
      }
    })
  }
  updateControls()
  start()
})()
