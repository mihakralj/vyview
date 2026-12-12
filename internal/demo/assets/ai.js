(() => {
  const root = document.querySelector('[data-ai]')
  if (!root) return
  const el = (id) => document.getElementById(`ai-${id}`)
  const presets = {
    security: 'Review the available evidence for security concerns. Prioritize observed risks, distinguish configuration from enforcement, and explain what this limited snapshot cannot establish. Suggest non-invasive manual checks; do not claim the router is secure.',
    optimization: 'Review resource utilization, interface errors and available acceleration evidence. Identify plausible bottlenecks and prioritize optimization checks. Do not assume missing hardware features exist, and explain which additional non-sensitive measurements would validate each suggestion.',
    health: 'Assess router health from available CPU, memory, temperature, fan, power, conntrack and interface readings. Distinguish normal readings from concerns, cite evidence, and suggest safe manual checks. Missing sensors are unknown, not zero.',
  }
  let checked = null
  let snapshot = null
  let controller = null

  function updateControls() {
    const busy = controller !== null
    el('connection-fields').disabled = busy
    el('review-fields').disabled = busy
    el('model').disabled = busy || !checked
    el('send').disabled = busy || !checked || !el('model').value || !el('prompt').value.trim() || (el('preview').checked && !snapshot)
    el('cancel').hidden = !busy
  }

  function invalidateConnection() {
    checked = null
    el('model').replaceChildren(new Option('Check endpoint first', ''))
    el('connection-status').textContent = 'Connection changed. Check endpoint to load models.'
    el('result').hidden = true
    updateControls()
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
        el('error').textContent = error instanceof TypeError ? 'Network request failed. Check the dashboard connection and try again.' : error.message
        el('error').hidden = false
      }
    } finally {
      controller = null
      updateControls()
    }
  }

  async function loadContext(signal) {
    snapshot = null
    el('context').textContent = 'Loading current evidence...'
    const data = await api('context', null, signal)
    if (!data.token || !data.context) throw new Error('The dashboard returned an invalid diagnostic snapshot.')
    snapshot = data
    el('context').textContent = JSON.stringify(data.context, null, 2)
  }

  el('key').addEventListener('input', invalidateConnection)
  el('endpoint').addEventListener('input', invalidateConnection)
  el('provider').addEventListener('change', () => {
    el('custom').hidden = el('provider').value !== 'custom'
    el('endpoint').required = el('provider').value === 'custom'
    invalidateConnection()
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
    invalidateConnection()
    run('Checking endpoint and discovering models...', async (signal) => {
      const data = await api('models', {
        provider: el('provider').value, endpoint: el('endpoint').value.trim(), key: el('key').value.trim(),
      }, signal)
      if (!Array.isArray(data.models) || data.models.length === 0 || !data.provider || !data.endpoint) {
        throw new Error('The endpoint returned no selectable models.')
      }
      checked = { provider: data.provider, endpoint: data.endpoint }
      el('model').replaceChildren(new Option('Select a model', ''), ...data.models.map((id) => new Option(id, id)))
      el('connection-status').textContent = `${data.models.length} models found at ${data.endpoint}. No review sent.`
      el('model').disabled = false
    })
  })
  el('preview').addEventListener('change', () => {
    snapshot = null
    el('context-panel').hidden = !el('preview').checked
    if (el('preview').checked) run('Preparing context preview...', loadContext)
    else updateControls()
  })
  el('refresh-context').addEventListener('click', () => run('Refreshing context...', loadContext))
  el('review').addEventListener('submit', (event) => {
    event.preventDefault()
    if (el('send').disabled) return
    el('result').hidden = true
    run('Review in progress. This may take up to two minutes...', async (signal) => {
      if (!el('preview').checked) await loadContext(signal)
      const data = await api('review', {
        ...checked, key: el('key').value.trim(), model: el('model').value,
        prompt: el('prompt').value, context_token: snapshot.token,
      }, signal)
      if (typeof data.text !== 'string' || !data.text.trim()) throw new Error('The model returned no review text.')
      el('answer').textContent = data.text
      el('result-meta').textContent = `${checked.provider} / ${el('model').value}`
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
    invalidateConnection()
  })
  window.addEventListener('pageshow', updateControls)
  updateControls()
})()
