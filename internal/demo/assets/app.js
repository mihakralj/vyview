const railToggle = document.querySelector('[data-rail-toggle]')
if (railToggle) {
  const railKey = 'vyview-demo-rail'
  const syncRail = () => {
    const collapsed = document.documentElement.getAttribute('data-rail') === 'collapsed'
    railToggle.setAttribute('aria-expanded', collapsed ? 'false' : 'true')
  }
  const toggleRail = () => {
    const next = document.documentElement.getAttribute('data-rail') === 'collapsed' ? 'expanded' : 'collapsed'
    if (next === 'collapsed') document.documentElement.setAttribute('data-rail', 'collapsed')
    else document.documentElement.removeAttribute('data-rail')
    syncRail()
    try {
      localStorage.setItem(railKey, next)
    } catch {}
  }
  syncRail()
  railToggle.addEventListener('click', toggleRail)
  document.addEventListener('keydown', (event) => {
    if (event.ctrlKey || event.metaKey || event.altKey || event.key !== '[') return
    if (event.target.closest('input, textarea, select, [contenteditable]')) return
    event.preventDefault()
    toggleRail()
  })

  document.addEventListener('click', (event) => {
    const link = event.target.closest('[data-open-tree]')
    const sheet = document.querySelector('.tree-sheet')
    if (!link || !sheet || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey || typeof sheet.showModal !== 'function') return
    event.preventDefault()
    sheet.showModal()
  })
}

document.addEventListener('click', async (event) => {
  const button = event.target.closest('button[data-copy], button[data-copy-target]')
  if (!button) return
  const status = button.closest('.inspector, section').querySelector('[data-copy-status]')
  try {
    const text = button.dataset.copyTarget
      ? document.getElementById(button.dataset.copyTarget).textContent
      : button.dataset.copy
    await navigator.clipboard.writeText(text)
    status.textContent = 'Copied.'
  } catch {
    status.textContent = 'Clipboard unavailable. Select the value and copy it manually.'
  }
})

let configQuery = ''
let openBeforeFind = null
function refreshConfigFind() {
  const tree = document.getElementById('saved-nodes')
  if (!tree) return
  const input = document.getElementById('config-query')
  const tools = input.closest('.config-find')
  tools.hidden = false
  if (input.value !== configQuery) input.value = configQuery
  const terms = configQuery.toLowerCase().trim().split(/\s+/).filter(Boolean)
  const result = tools.querySelector('[data-config-results]')
  tools.querySelector('[data-clear-config]').hidden = !configQuery
  if (!terms.length) {
    if (openBeforeFind) {
      for (const row of tree.querySelectorAll('.config-branch, .config-leaf')) {
        row.hidden = false
        row.classList.remove('config-match')
        if (row.tagName === 'DETAILS') row.open = openBeforeFind.has(row.dataset.configPath)
      }
      openBeforeFind = null
    }
    tree.hidden = false
    result.textContent = ''
    return
  }
  if (!openBeforeFind) {
    openBeforeFind = new Set(Array.from(tree.querySelectorAll('details[open]'), el => el.dataset.configPath))
  }
  // Match a redacted path or leaf value; keep the path to each hit visible.
  const visit = (group, parent, insideMatch) => {
    let hits = 0
    for (const row of group.children) {
      const branch = row.tagName === 'DETAILS'
      if (!branch && !row.classList.contains('config-leaf')) continue
      const path = branch ? row.dataset.configPath : `${parent} ${row.textContent}`
      const lower = path.toLowerCase()
      const match = !insideMatch && terms.every(term => lower.includes(term))
      const below = branch ? visit(row.querySelector(':scope > .config-children'), path, insideMatch || match) : 0
      row.hidden = !insideMatch && !match && !below
      row.classList.toggle('config-match', match)
      if (branch && !insideMatch) row.open = match || below > 0
      hits += Number(match) + below
    }
    return hits
  }
  const hits = visit(tree, tree.dataset.parentPath, false)
  tree.hidden = hits === 0
  result.textContent = hits ? `${hits} matching ${hits === 1 ? 'node' : 'nodes'}` : 'No matching nodes. Try a shorter path or value.'
}
if (location.pathname === '/config') {
  refreshConfigFind()
  document.addEventListener('input', event => {
    if (event.target.id !== 'config-query') return
    configQuery = event.target.value
    refreshConfigFind()
  })
  document.addEventListener('click', event => {
    if (!event.target.closest('[data-clear-config]')) return
    configQuery = ''
    refreshConfigFind()
    document.getElementById('config-query').focus()
  })
}

const columnStorageKey = 'vyview-demo-interface-columns'
const initColumnChooser = () => {
  const columnChooser = document.querySelector('[data-columns]')
  if (!columnChooser) return
  const controls = Array.from(columnChooser.querySelectorAll('[data-column-choice]'))
  const status = columnChooser.querySelector('[data-columns-status]')
  const apply = () => {
    for (const control of controls) {
      document.querySelectorAll(`[data-column="${control.dataset.columnChoice}"]`).forEach((cell) => {
        cell.hidden = !control.checked
      })
    }
  }
  try {
    const saved = localStorage.getItem(columnStorageKey)
    if (saved !== null) {
      const selected = JSON.parse(saved)
      if (!Array.isArray(selected) || selected.some((item) => typeof item !== 'string')) throw new Error('Invalid column preferences')
      controls.forEach((control) => { control.checked = selected.includes(control.dataset.columnChoice) })
    }
  } catch {
    if (status) status.textContent = 'Could not load saved columns; defaults are shown.'
  }
  apply()
  controls.forEach((control) => control.addEventListener('change', () => {
    apply()
    try {
      localStorage.setItem(columnStorageKey, JSON.stringify(controls.filter((item) => item.checked).map((item) => item.dataset.columnChoice)))
      if (status) status.textContent = 'Column preferences saved in this browser.'
    } catch {
      if (status) status.textContent = 'Could not save column preferences in this browser.'
    }
  }))
}
initColumnChooser()

const replay = document.querySelector('[data-replay]')
if (replay) {
  const play = replay.querySelector('[data-replay-play]')
  const reset = replay.querySelector('[data-replay-reset]')
  const status = replay.querySelector('[data-replay-status]')
  const entries = Array.from(replay.querySelectorAll('li')).reverse()
  entries[0].parentElement.append(...entries)
  let index = 0
  let timer = null
  const stop = (message) => {
    window.clearInterval(timer)
    timer = null
    status.textContent = message
    play.textContent = 'Play fixture'
  }
  const advance = () => {
    entries[index++].hidden = false
    if (index === entries.length) {
      stop(`Replay complete. ${index} entries shown.`)
      play.disabled = true
    } else {
      status.textContent = `${index} of ${entries.length} entries shown.`
    }
  }
  play.addEventListener('click', () => {
    if (timer !== null) {
      stop(`Replay paused. ${index} of ${entries.length} entries shown.`)
      return
    }
    play.textContent = 'Pause replay'
    timer = window.setInterval(advance, 1500)
    advance()
  })
  reset.addEventListener('click', () => {
    stop('Replay is paused.')
    index = 0
    play.disabled = false
    entries.forEach((entry) => { entry.hidden = true })
  })
}

// Real-time SSE fragment updates in live router mode (strict CSP, zero eval).
if (document.body.dataset.live === 'true' && typeof EventSource === 'function') {
  const path = window.location.pathname
  if (path !== '/settings' && path !== '/search' && path !== '/ai-diagnostics') {
    const main = document.getElementById('main')
    const badge = document.querySelector('[data-live-badge]')
    const params = new URLSearchParams(window.location.search)
    params.set('path', path)
    const reconnectURL = '/events?' + params.toString()
    params.set('skip_init', '1')
    const initialURL = '/events?' + params.toString()
    let es = null
    let initialConnect = true

    const setBadge = (label, ok) => {
      if (!badge) return
      badge.innerHTML = `<svg class="status-icon" aria-hidden="true" focusable="false"><use href="#icon-status-${ok ? 'ok' : 'warning'}"></use></svg> ${label}`
      badge.classList.toggle('live-badge', ok)
    }

    const syncAttributes = (cur, next) => {
      for (const attr of Array.from(cur.attributes)) {
        if (attr.name === 'open' && cur.tagName === 'DETAILS') continue
        if (attr.name === 'hidden' && cur.hasAttribute('data-column')) continue
        if (!next.hasAttribute(attr.name)) cur.removeAttribute(attr.name)
      }
      for (const attr of Array.from(next.attributes)) {
        if (attr.name === 'open' && cur.tagName === 'DETAILS') continue
        if (attr.name === 'hidden' && cur.hasAttribute('data-column')) continue
        if (cur.getAttribute(attr.name) !== attr.value) {
          cur.setAttribute(attr.name, attr.value)
        }
      }
    }

    const morphChildren = (curParent, nextParent) => {
      const curNodes = Array.from(curParent.childNodes)
      const nextNodes = Array.from(nextParent.childNodes)
      const maxLen = Math.max(curNodes.length, nextNodes.length)
      for (let i = 0; i < maxLen; i++) {
        const cur = curNodes[i]
        const next = nextNodes[i]
        if (!cur && next) {
          curParent.appendChild(next.cloneNode(true))
          continue
        }
        if (cur && !next) {
          curParent.removeChild(cur)
          continue
        }
        if (cur.nodeType !== next.nodeType || cur.nodeName !== next.nodeName) {
          curParent.replaceChild(next.cloneNode(true), cur)
          continue
        }
        if (cur.nodeType === Node.TEXT_NODE || cur.nodeType === Node.COMMENT_NODE) {
          if (cur.nodeValue !== next.nodeValue) cur.nodeValue = next.nodeValue
          continue
        }
        if (cur.nodeType !== Node.ELEMENT_NODE) continue
        // Never touch live <vy-chart> instances with matching metric/range.
        if (cur.tagName === 'VY-CHART' &&
            cur.id === next.id &&
            cur.dataset.metric === next.dataset.metric &&
            cur.dataset.range === next.dataset.range) {
          continue
        }
        // Preserve active form inputs so typing or column toggles never reset.
        if (cur.matches('input, select, textarea')) {
          if (document.activeElement === cur || cur.hasAttribute('data-column-choice')) continue
        }
        // Update SVG graphics cleanly in place without tearing down parent cells.
        if (cur.namespaceURI === 'http://www.w3.org/2000/svg') {
          if (cur.outerHTML !== next.outerHTML) {
            curParent.replaceChild(next.cloneNode(true), cur)
          }
          continue
        }
        syncAttributes(cur, next)
        morphChildren(cur, next)
      }
    }

    const connect = () => {
      if (es || document.hidden || !main) return
      const url = initialConnect ? initialURL : reconnectURL
      initialConnect = false
      es = new EventSource(url)
      es.addEventListener('open', () => setBadge('Live', true))
      es.addEventListener('error', () => setBadge('Reconnecting…', false))
      es.addEventListener('tick', (event) => {
        try {
          const detail = JSON.parse(event.data)
          window.dispatchEvent(new CustomEvent('vyview:tick', { detail }))
        } catch {}
      })
      es.addEventListener('patch', (event) => {
        let payload
        try {
          payload = JSON.parse(event.data)
        } catch {
          return
        }
        if (!payload || typeof payload.html !== 'string') return
        const tmp = document.createElement('div')
        tmp.innerHTML = payload.html
        // A saved branch can move to a different DOM position after a refresh.
        const openPaths = path === '/config' ? new Set(Array.from(main.querySelectorAll('[data-config-path][open]'), el => el.dataset.configPath)) : null
        const focusedPath = document.activeElement?.matches('summary') ? document.activeElement.parentElement.dataset.configPath : null
        morphChildren(main, tmp)
        if (openPaths) {
          for (const branch of main.querySelectorAll('[data-config-path]')) {
            branch.open = openPaths.has(branch.dataset.configPath)
            if (focusedPath === branch.dataset.configPath) branch.querySelector('summary').focus({ preventScroll: true })
          }
          refreshConfigFind()
        }
        if (typeof payload.rail === 'string') {
          const currentNav = document.querySelector('.rail nav[aria-label="Main navigation"]')
          const railTemplate = document.createElement('div')
          railTemplate.innerHTML = payload.rail
          const nextNav = railTemplate.querySelector('.rail nav[aria-label="Main navigation"]')
          if (currentNav && nextNav) morphChildren(currentNav, nextNav)
        }
        const sheet = document.querySelector('[data-tree-contents]')
        if (sheet && typeof payload.tree === 'string') {
          const next = document.createElement('div')
          next.innerHTML = payload.tree
          morphChildren(sheet, next)
        }
        const crumb = document.querySelector('.breadcrumb')
        if (crumb && typeof payload.breadcrumb === 'string') {
          const next = document.createElement('div')
          next.innerHTML = payload.breadcrumb
          morphChildren(crumb, next)
        }
        // Re-apply saved column visibility without re-binding listeners.
        const chooser = document.querySelector('[data-columns]')
        if (chooser) {
          chooser.querySelectorAll('[data-column-choice]').forEach((control) => {
            document.querySelectorAll(`[data-column="${control.dataset.columnChoice}"]`).forEach((cell) => {
              cell.hidden = !control.checked
            })
          })
        }
      })
    }

    const disconnect = () => {
      if (!es) return
      es.close()
      es = null
    }

    document.addEventListener('visibilitychange', () => {
      if (document.hidden) disconnect()
      else connect()
    })
    // Release SSE stream immediately on navigation so HTTP requests never queue behind it.
    document.addEventListener('click', (event) => {
      if (event.defaultPrevented || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
      const link = event.target.closest('a[href]')
      if (!link || link.target || link.hasAttribute('download')) return
      const href = link.getAttribute('href')
      if (!href || href.startsWith('#')) return
      disconnect()
    })
    window.addEventListener('beforeunload', disconnect)
    window.addEventListener('pagehide', disconnect)
    connect()
  }
}
