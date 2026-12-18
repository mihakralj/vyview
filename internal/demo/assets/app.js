const themeForm = document.querySelector('[data-theme-form]')
if (themeForm) {
  themeForm.elements.scoutTheme.addEventListener('change', () => themeForm.requestSubmit())
}

const railToggle = document.querySelector('[data-rail-toggle]')
if (railToggle) {
  const railKey = 'vyview-demo-rail'
  const syncRail = () => {
    const collapsed = document.documentElement.getAttribute('data-rail') === 'collapsed'
    railToggle.setAttribute('aria-expanded', collapsed ? 'false' : 'true')
  }
  const toggleRail = () => {
    const next = document.documentElement.getAttribute('data-rail') === 'collapsed' ? 'expanded' : 'collapsed'
    if (next === 'collapsed') {
      document.documentElement.setAttribute('data-rail', 'collapsed')
    } else document.documentElement.removeAttribute('data-rail')
    syncRail()
    try {
      localStorage.setItem(railKey, next)
    } catch {}
  }
  syncRail()
  railToggle.addEventListener('click', toggleRail)
  railToggle.closest('.rail').addEventListener('click', event => {
    const branch = event.target.closest('[data-rail-branch]')
    if (!branch) return
    const expand = branch.getAttribute('aria-expanded') !== 'true'
    branch.closest('nav').querySelectorAll('[data-rail-branch]').forEach(button => {
      const open = button === branch && expand
      button.setAttribute('aria-expanded', String(open))
      document.getElementById(button.getAttribute('aria-controls'))?.classList.toggle('nav-open', open)
    })
  })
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
  const status = button.closest('.inspector, section')?.querySelector('[data-copy-status]')
  try {
    const text = button.dataset.copyTarget
      ? document.getElementById(button.dataset.copyTarget)?.textContent ?? ''
      : button.dataset.copy
    await navigator.clipboard.writeText(text)
    if (status) status.textContent = 'Copied.'
  } catch {
    if (status) status.textContent = 'Clipboard unavailable. Select the value and copy it manually.'
  }
})

// React to live OS color-scheme switches when scoutTheme=system is active.
if (new URLSearchParams(window.location.search).get('scoutTheme') === 'system' && typeof window.matchMedia === 'function') {
  const mq = window.matchMedia('(prefers-color-scheme: dark)')
  mq.addEventListener?.('change', (e) => {
    document.documentElement.setAttribute('data-theme', e.matches ? 'dark' : 'light')
  })
}

// Shrink an overflowing table step by step: first let names wrap, then hide [data-drop-at] columns
// from level 1 up. Download and Upload never drop.
const fitColumnsSteps = ['wrap', '1', '2', '3', '4', '5', '6']
const fitColumnsMemo = new WeakMap()
function fitColumns(wrap, force = false) {
  const width = wrap.clientWidth
  const rows = wrap.querySelectorAll('tr').length
  const memo = fitColumnsMemo.get(wrap)
  if (!force && memo && memo.width === width && memo.rows === rows && wrap.scrollWidth <= width + 1) {
    return
  }
  wrap.removeAttribute('data-drop')
  const overflows = () => wrap.scrollWidth > wrap.clientWidth + 1
  let step = 0
  while (step < fitColumnsSteps.length && overflows()) {
    step++
    wrap.setAttribute('data-drop', fitColumnsSteps.slice(0, step).join(' '))
  }
  // A dropped column can free enough room for names to fit on one line again.
  if (step > 1) {
    const dropped = wrap.getAttribute('data-drop')
    wrap.setAttribute('data-drop', fitColumnsSteps.slice(1, step).join(' '))
    if (overflows()) wrap.setAttribute('data-drop', dropped)
  }
  fitColumnsMemo.set(wrap, { width, rows })
}

const fitColumnsObserved = new WeakMap()
const fitColumnsObserver = typeof ResizeObserver === 'function'
  ? new ResizeObserver((entries) => {
    for (const entry of entries) {
      const width = entry.contentRect.width
      if (fitColumnsObserved.get(entry.target) === width) continue
      fitColumnsObserved.set(entry.target, width)
      fitColumns(entry.target)
    }
  })
  : null

function fitAllColumns() {
  for (const wrap of document.querySelectorAll('[data-fit-columns]')) {
    if (fitColumnsObserver && !fitColumnsObserved.has(wrap)) {
      fitColumnsObserved.set(wrap, -1)
      fitColumnsObserver.observe(wrap)
    }
    fitColumns(wrap)
  }
}
fitAllColumns()
void document.fonts?.ready.then(fitAllColumns)

function setRunLabel(button, icon, label) {
  button.querySelector('use')?.setAttribute('href', icon)
  const text = [...button.childNodes].find((node) => node.nodeType === Node.TEXT_NODE && node.textContent.trim())
  if (text) text.textContent = label
}

document.addEventListener('click', async (event) => {
  const button = event.target.closest('button[data-speedtest-run]')
  if (!button || button.disabled) return
  const status = document.querySelector('[data-speedtest-status]')
  const provider = button.dataset.speedtestRun
  const name = button.querySelector('.sr-only')?.textContent.trim() || provider
  // Show the run as started at once; the next live re-render brings the server's state.
  const others = [...document.querySelectorAll('button[data-speedtest-run]')].filter((other) => other !== button && !other.disabled)
  button.disabled = true
  setRunLabel(button, '#icon-refresh', 'Measuring')
  for (const other of others) {
    other.disabled = true
    setRunLabel(other, '#icon-play', 'Another test is running')
  }
  if (status) status.textContent = `Starting ${name}…`
  try {
    const response = await fetch('/api/speedtest/run', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-Vyview-Action': 'speedtest', 'X-CSRF-Token': status?.dataset.csrf || '' },
      body: JSON.stringify({ provider }),
    })
    const body = await response.json().catch(() => ({}))
    if (!response.ok) throw new Error(body.error || `Request failed (${response.status}).`)
    if (status) status.textContent = `${name} is measuring now. Results appear here when it finishes.`
  } catch (error) {
    for (const other of [button, ...others]) {
      if (!other.isConnected) continue
      other.disabled = false
      setRunLabel(other, '#icon-play', 'Run now')
    }
    if (status) status.textContent = error instanceof Error && error.message ? error.message : 'Unable to start the speed test.'
  }
})

function setSwitch(button, on) {
  button.setAttribute('aria-checked', String(on))
  button.querySelector('use')?.setAttribute('href', on ? '#icon-toggle-on' : '#icon-toggle-off')
  button.closest('tr')?.classList.toggle('bw-row-off', !on)
}

document.addEventListener('click', async (event) => {
  const button = event.target.closest('button[data-speedtest-switch]')
  if (!button || button.disabled) return
  const status = document.querySelector('[data-speedtest-status]')
  const provider = button.dataset.speedtestSwitch
  const name = button.querySelector('.sr-only')?.textContent.replace(/^\s*Scheduled tests\s*/, '').trim() || provider
  const on = button.getAttribute('aria-checked') !== 'true'
  setSwitch(button, on)
  button.disabled = true
  try {
    const response = await fetch('/api/speedtest/providers', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-Vyview-Action': 'speedtest', 'X-CSRF-Token': status?.dataset.csrf || '' },
      body: JSON.stringify({ provider, enabled: on }),
    })
    const body = await response.json().catch(() => ({}))
    if (!response.ok) throw new Error(body.error || `Request failed (${response.status}).`)
    if (status) status.textContent = on ? `${name} is back in the scheduled tests.` : `${name} is switched off and will not run on schedule.`
  } catch (error) {
    if (button.isConnected) setSwitch(button, !on)
    if (status) status.textContent = error instanceof Error && error.message ? error.message : 'Unable to save the provider switch.'
  } finally {
    button.disabled = false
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

let stopReplay = () => {}
function initReplay() {
  stopReplay()
  const replay = document.querySelector('[data-replay]')
  if (!replay) return
  const play = replay.querySelector('[data-replay-play]')
  const reset = replay.querySelector('[data-replay-reset]')
  const status = replay.querySelector('[data-replay-status]')
  const entries = Array.from(replay.querySelectorAll('li')).reverse()
  entries[0].parentElement.append(...entries)
  let index = 0
  let timer = null
  stopReplay = () => window.clearInterval(timer)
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
initReplay()

// Sections rendered as placeholders fetch their data once the page is shown.
// A fragment marked data-async-refresh="<seconds>" is fetched again after that delay.
const asyncHTML = new WeakMap()
// Countdowns to scheduled speed tests tick locally; server renders resync them.
const pad2 = (n) => String(n).padStart(2, '0')
const tickCountdowns = () => {
  if (document.hidden) return
  for (const el of document.querySelectorAll('time[data-countdown]')) {
    const left = Math.floor((Date.parse(el.dateTime) - Date.now()) / 1000)
    if (Number.isNaN(left)) continue
    const h = Math.floor(left / 3600)
    const m = Math.floor(left / 60) % 60
    el.textContent = left <= 0 ? 'due now' : h > 0 ? `in ${h}:${pad2(m)}:${pad2(left % 60)}` : `in ${m}:${pad2(left % 60)}`
  }
}
if (document.querySelector('time[data-countdown]')) {
  tickCountdowns()
  setInterval(tickCountdowns, 1000)
}
const parseInertHTML = (html) => {
  const doc = new DOMParser().parseFromString(`<template>${html}</template>`, 'text/html')
  const tpl = doc.head.firstElementChild || doc.body.firstElementChild
  return tpl ? tpl.content : document.createDocumentFragment()
}
const scheduleAsyncRefresh = (section) => {
  const delay = Number.parseInt(section.querySelector('[data-async-refresh]')?.dataset.asyncRefresh ?? '', 10)
  if (!(delay > 0)) return
  setTimeout(() => {
    if (!section.isConnected) return
    if (document.hidden) {
      document.addEventListener('visibilitychange', () => {
        if (!document.hidden && section.isConnected) {
          delete section.dataset.loaded
          loadAsyncSections()
        }
      }, { once: true })
      return
    }
    delete section.dataset.loaded
    loadAsyncSections()
  }, Math.min(delay, 300) * 1000)
}
const loadAsyncSections = () => {
  const scenario = new URLSearchParams(window.location.search).get('scenario')
  for (const section of document.querySelectorAll('[data-async-src]')) {
    if (section.dataset.loaded || section.dataset.loading) continue
    const url = new URL(section.dataset.asyncSrc, window.location.origin)
    if (url.origin !== window.location.origin) continue
    if (scenario) url.searchParams.set('scenario', scenario)
    section.dataset.loading = 'true'
    fetch(url, { credentials: 'same-origin', headers: { Accept: 'text/html' } })
      .then((resp) => {
        const ct = resp.headers.get('content-type') || ''
        if (!resp.ok || resp.redirected || !ct.toLowerCase().includes('text/html')) {
          throw new Error(`HTTP ${resp.status}`)
        }
        return resp.text()
      })
      .then((html) => {
        // Skip unchanged refreshes so the aria-live region is not re-announced.
        if (asyncHTML.get(section) !== html) {
          section.replaceChildren(parseInertHTML(html))
          asyncHTML.set(section, html)
        }
        delete section.dataset.failed
        section.dataset.loaded = 'true'
        scheduleAsyncRefresh(section)
      })
      .catch(() => {
        // A failed refresh keeps the last good content and tries again later.
        if (asyncHTML.has(section)) {
          section.dataset.loaded = 'true'
          scheduleAsyncRefresh(section)
          return
        }
        section.dataset.failed = 'true'
        section.querySelectorAll('[data-pending]').forEach((el) => { el.textContent = 'Not loaded' })
        const note = section.querySelector('[data-async-status]')
        if (note) note.textContent = 'These checks could not be loaded. Reload the page to try again.'
      })
      .finally(() => {
        delete section.dataset.loading
        section.removeAttribute('aria-busy')
      })
  }
}
loadAsyncSections()

if (document.querySelector('#log-sources')) {
  const main = document.querySelector('#main')
  let pending
  let countPoll
  // A cold count scan renders a placeholder; refetch only the cards until it finishes.
  const allowedLogParams = new Set(['sources', 'priority', 'window', 'newer', 'older', 'tab', 'scenario', 'scoutTheme', 'range'])
  const currentLogPath = () => {
    const url = new URL('/logs', window.location.origin)
    for (const [k, v] of new URLSearchParams(window.location.search)) {
      if (allowedLogParams.has(k)) url.searchParams.set(k, v)
    }
    return url.pathname + url.search
  }
  const pollCounts = (attempt = 0) => {
    clearTimeout(countPoll)
    if (!main.querySelector('[data-log-pending]') || attempt >= 90) return
    const href = currentLogPath()
    countPoll = setTimeout(async () => {
      try {
        const response = await fetch(href, { credentials: 'same-origin', headers: { Accept: 'text/html' } })
        if (!response.ok || response.redirected) throw new Error(`HTTP ${response.status}`)
        const next = new DOMParser().parseFromString(await response.text(), 'text/html').querySelector('#log-sources')
        const current = main.querySelector('#log-sources')
        if (pending || href !== currentLogPath() || !next || !current) return
        if (!next.querySelector('[data-log-pending]')) {
          const focused = document.activeElement?.closest('#log-sources') ? document.activeElement.dataset.logNav : ''
          current.replaceWith(next)
          if (focused) main.querySelector(`[data-log-nav="${CSS.escape(focused)}"]`)?.focus({ preventScroll: true })
        }
      } catch {
        // Keep the placeholder and try again.
      }
      pollCounts(attempt + 1)
    }, attempt < 5 ? 600 : 1500)
  }
  const loadLogs = async (url, focus, push = true) => {
    clearTimeout(countPoll)
    pending?.abort()
    const request = new AbortController()
    pending = request
    main.setAttribute('aria-busy', 'true')
    document.dispatchEvent(new CustomEvent('vyview:log-navigation', { detail: true }))
    try {
      const response = await fetch(url, { signal: request.signal })
      if (response.redirected) {
        window.location.assign(response.url)
        return
      }
      if (!response.ok) throw new Error(`HTTP ${response.status}`)
      const next = new DOMParser().parseFromString(await response.text(), 'text/html').querySelector('#main')
      if (!next?.querySelector('#log-sources')) throw new Error('Missing journal view')
      if (request.signal.aborted) return
      main.replaceChildren(...next.childNodes)
      initReplay()
      if (push && url.href !== window.location.href) history.pushState(null, '', url)
      if (focus) {
        const replacement = main.querySelector(`[data-log-nav="${CSS.escape(focus)}"]`) || main.querySelector('.log-priorities [aria-current]')
        replacement?.focus({ preventScroll: true })
      }
    } catch {
      if (request.signal.aborted) return
      if (!push) {
        window.location.reload()
        return
      }
      const notice = main.querySelector('[data-log-error]')
      notice.hidden = false
      notice.textContent = 'Could not update the journal. Try the filter again.'
    } finally {
      if (pending === request) {
        pending = null
        main.removeAttribute('aria-busy')
        document.dispatchEvent(new CustomEvent('vyview:log-navigation', { detail: false }))
        pollCounts()
      }
    }
  }
  main.addEventListener('click', event => {
    const link = event.target.closest('a[data-log-nav]')
    if (!link || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
    event.preventDefault()
    void loadLogs(new URL(link.href), link.dataset.logNav)
  })
  main.addEventListener('submit', event => {
    if (!event.target.matches('[data-log-form]')) return
    event.preventDefault()
    const url = new URL(event.target.action)
    for (const [key, value] of new FormData(event.target)) {
      if (value) url.searchParams.set(key, value)
    }
    void loadLogs(url, event.submitter?.dataset.logNav)
  })
  window.addEventListener('popstate', () => loadLogs(new URL(window.location.href), '', false))
  pollCounts()
}

// Network map: fit, zoom, pan and node details only change this browser's view.
// State lives on the card, which survives live patches; the SVG itself is replaced.
const netMapState = new WeakMap()

function initNetMaps() {
  for (const card of document.querySelectorAll('[data-netmap]')) {
    const box = card.querySelector('.netmap-box')
    const detail = card.querySelector('[data-netmap-detail]')
    if (!box || !detail || !box.querySelector('svg.netmap')) continue
    let st = netMapState.get(card)
    if (!st) {
      st = { view: null, pinned: null, hint: detail.cloneNode(true).childNodes }
      netMapState.set(card, st)
      bindNetMap(card, box, detail, st)
    }
    card.querySelector('.netmap-tools')?.removeAttribute('hidden')
    applyNetMapView(box, st.view || netMapHome(box))
    if (st.pinned) {
      const node = box.querySelector(`[data-node="${CSS.escape(st.pinned)}"]`)
      if (node) node.classList.add('selected')
      else st.pinned = null
    }
  }
}

function netMapHome(box) {
  const svg = box.querySelector('svg.netmap')
  const [x, y, w, h] = (svg.dataset.home || svg.getAttribute('viewBox')).split(/\s+/).map(Number)
  const W = box.clientWidth || 1
  const H = box.clientHeight || 1
  const s = Math.max(w / W, h / H)
  return { x: x - (W * s - w) / 2, y: y - (H * s - h) / 2, w: W * s, h: H * s }
}

function applyNetMapView(box, v) {
  const svg = box.querySelector('svg.netmap')
  if (svg) svg.setAttribute('viewBox', `${v.x} ${v.y} ${v.w} ${v.h}`)
}

function bindNetMap(card, box, detail, st) {
  const current = () => st.view || netMapHome(box)
  const set = v => { st.view = v; applyNetMapView(box, v) }
  const zoomAt = (f, cx, cy) => {
    const v = current()
    const home = netMapHome(box)
    const r = box.getBoundingClientRect()
    const px = v.x + (cx - r.left) / r.width * v.w
    const py = v.y + (cy - r.top) / r.height * v.h
    const w = Math.min(Math.max(v.w * f, home.w * 0.08), home.w * 3)
    const k = w / v.w
    set({ x: px - (px - v.x) * k, y: py - (py - v.y) * k, w: v.w * k, h: v.h * k })
  }
  const centre = () => { const r = box.getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2] }
  card.addEventListener('click', event => {
    const button = event.target.closest('[data-netmap-zoom]')
    if (!button) return
    const action = button.dataset.netmapZoom
    if (action === 'fit') { st.view = null; applyNetMapView(box, netMapHome(box)) } else zoomAt(action === 'in' ? 0.75 : 1 / 0.75, ...centre())
  })
  box.addEventListener('wheel', event => {
    event.preventDefault()
    zoomAt(event.deltaY < 0 ? 0.88 : 1 / 0.88, event.clientX, event.clientY)
  }, { passive: false })

  const show = node => {
    const lines = (node.dataset.facts || '').split('\n')
    const head = document.createElement('p')
    const name = document.createElement('strong')
    name.textContent = lines.shift() || ''
    head.append(name)
    const dl = document.createElement('dl')
    for (const line of lines) {
      const at = line.indexOf(': ')
      if (at < 0) continue
      const dt = document.createElement('dt')
      const dd = document.createElement('dd')
      dt.textContent = line.slice(0, at)
      dd.textContent = line.slice(at + 2)
      dl.append(dt, dd)
    }
    const parts = [head, dl]
    if (node.dataset.href) {
      const a = document.createElement('a')
      a.href = node.dataset.href
      a.textContent = 'Open record'
      parts.push(a)
    }
    detail.replaceChildren(...parts)
  }
  const pin = node => {
    box.querySelectorAll('.netmap-node.selected').forEach(n => n.classList.remove('selected'))
    if (!node) {
      st.pinned = null
      detail.replaceChildren(...Array.from(st.hint, n => n.cloneNode(true)))
      return
    }
    st.pinned = node.dataset.node
    node.classList.add('selected')
    show(node)
  }
  box.addEventListener('mouseover', event => {
    const node = event.target.closest('.netmap-node')
    if (node && !st.pinned) show(node)
  })
  box.addEventListener('keydown', event => {
    const node = event.target.closest('.netmap-node')
    if (event.key === 'Escape') pin(null)
    else if (node && (event.key === 'Enter' || event.key === ' ')) { event.preventDefault(); pin(node) }
  })

  const pointers = new Map()
  let last = null
  let pinch = 0
  let moved = false
  box.addEventListener('pointerdown', event => {
    pointers.set(event.pointerId, event)
    moved = false
    last = { x: event.clientX, y: event.clientY }
    if (pointers.size === 2) {
      const [a, b] = [...pointers.values()]
      pinch = Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY)
    }
  })
  box.addEventListener('pointermove', event => {
    if (!pointers.has(event.pointerId)) return
    pointers.set(event.pointerId, event)
    if (pointers.size === 2) {
      const [a, b] = [...pointers.values()]
      const d = Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY)
      if (pinch && d) zoomAt(pinch / d, (a.clientX + b.clientX) / 2, (a.clientY + b.clientY) / 2)
      pinch = d
      moved = true
      return
    }
    const dx = event.clientX - last.x
    const dy = event.clientY - last.y
    if (!moved && Math.abs(dx) + Math.abs(dy) > 3) {
      moved = true
      box.classList.add('dragging')
      box.setPointerCapture(event.pointerId)
    }
    if (moved) {
      const v = current()
      const r = box.getBoundingClientRect()
      set({ ...v, x: v.x - dx / r.width * v.w, y: v.y - dy / r.height * v.h })
    }
    last = { x: event.clientX, y: event.clientY }
  })
  const release = event => {
    pointers.delete(event.pointerId)
    if (pointers.size < 2) pinch = 0
    box.classList.remove('dragging')
  }
  box.addEventListener('pointerup', release)
  box.addEventListener('pointercancel', release)
  box.addEventListener('click', event => {
    if (moved) return
    const node = event.target.closest('.netmap-node')
    pin(node && node.dataset.node !== st.pinned ? node : null)
  })
  // Keep an unzoomed map fitted when the box changes size (scrollbar, rail, rotation).
  if (typeof ResizeObserver === 'function') new ResizeObserver(() => { if (!st.view) applyNetMapView(box, netMapHome(box)) }).observe(box)
}

initNetMaps()

// Real-time SSE fragment updates in live router mode (strict CSP, zero eval).
if (document.body.dataset.live === 'true' && typeof EventSource === 'function') {
  const path = window.location.pathname
  if (path !== '/settings' && path !== '/search' && path !== '/ai-diagnostics') {
    const main = document.getElementById('main')
    const badge = document.querySelector('[data-live-badge]')
    let es = null
    let initialConnect = true
    let navigatingLogs = false

    const setBadge = (label, ok) => {
      if (!badge) return
      const svgNS = 'http://www.w3.org/2000/svg'
      const svg = document.createElementNS(svgNS, 'svg')
      svg.setAttribute('class', 'status-icon')
      svg.setAttribute('aria-hidden', 'true')
      svg.setAttribute('focusable', 'false')
      const use = document.createElementNS(svgNS, 'use')
      use.setAttribute('href', `#icon-status-${ok ? 'ok' : 'warning'}`)
      svg.appendChild(use)
      badge.replaceChildren(svg, document.createTextNode(` ${label}`))
      badge.classList.toggle('live-badge', ok)
    }

    const syncAttributes = (cur, next) => {
      for (const attr of Array.from(cur.attributes)) {
        if (attr.name === 'open' && cur.tagName === 'DETAILS') continue
        if (attr.name === 'hidden' && cur.hasAttribute('data-column')) continue
        if (attr.name === 'data-drop' && cur.hasAttribute('data-fit-columns')) continue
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

    const nodeKey = (node) => {
      if (!node || node.nodeType !== Node.ELEMENT_NODE) return ''
      return node.dataset?.key || node.id || (node.tagName === 'VY-CHART' ? `chart:${node.dataset.metric}:${node.dataset.range || 'live'}` : '')
    }

    const morphChildren = (curParent, nextParent) => {
      const keyed = new Map()
      for (const child of Array.from(curParent.childNodes)) {
        const k = nodeKey(child)
        if (k) keyed.set(k, child)
      }
      const nextNodes = Array.from(nextParent.childNodes)
      for (let i = 0; i < nextNodes.length; i++) {
        const next = nextNodes[i]
        let cur = curParent.childNodes[i]
        const k = nodeKey(next)
        if (k && keyed.has(k) && keyed.get(k) !== cur) {
          const match = keyed.get(k)
          curParent.insertBefore(match, cur || null)
          cur = match
        }
        if (!cur) {
          curParent.appendChild(next.cloneNode(true))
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
        // A pinned network-map node keeps its details until the user lets go of it.
        if (cur.hasAttribute('data-netmap-detail')) continue
        // The speed-test status line belongs to the last Run now click, not to the server render.
        if (cur.hasAttribute('data-speedtest-status')) continue
        // Preserve in-flight provider toggle buttons until their POST completes.
        if (cur.hasAttribute('data-speedtest-switch') && cur.disabled) continue
        // Async sections own their content after the first fetch; a re-render only has the placeholder.
        if (cur.dataset.asyncSrc && cur.dataset.asyncSrc === next.dataset.asyncSrc) continue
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
      while (curParent.childNodes.length > nextNodes.length) {
        curParent.removeChild(curParent.lastChild)
      }
    }

    let reconnectTimer = null
    let reconnectAttempt = 0
    const scheduleReconnect = () => {
      if (reconnectTimer || document.hidden || navigatingLogs) return
      const delay = Math.min(30000, 1500 * Math.pow(2, reconnectAttempt++))
      reconnectTimer = setTimeout(async () => {
        reconnectTimer = null
        if (document.hidden || navigatingLogs) return
        try {
          const probe = await fetch(window.location.href, { method: 'HEAD', credentials: 'same-origin' })
          if (probe.status === 401 || (probe.redirected && new URL(probe.url).pathname === '/login')) {
            window.location.assign('/login?next=' + encodeURIComponent(window.location.pathname + window.location.search))
            return
          }
        } catch {}
        connect()
      }, delay)
    }

    const connect = () => {
      if (es || document.hidden || !main || navigatingLogs) return
      clearTimeout(reconnectTimer)
      reconnectTimer = null
      const allowedEventParams = new Set([
        'family', 'format', 'image', 'metric', 'newer', 'node', 'older',
        'pool', 'priority', 'range', 'scenario', 'scoutTheme', 'sort',
        'sources', 'tab', 'window',
      ])
      const params = new URLSearchParams()
      for (const [k, v] of new URLSearchParams(window.location.search)) {
        if (allowedEventParams.has(k)) params.set(k, v)
      }
      params.set('path', path)
      if (initialConnect) params.set('skip_init', '1')
      initialConnect = false
      const streamUrl = new URL('/events', window.location.origin)
      streamUrl.search = params.toString()
      const stream = new EventSource(streamUrl.pathname + streamUrl.search)
      es = stream
      es.addEventListener('open', () => {
        reconnectAttempt = 0
        setBadge('Live', true)
      })
      es.addEventListener('error', () => {
        setBadge('Reconnecting…', false)
        // On 401/503 or hard closure, EventSource enters CLOSED and never auto-retries;
        // also drop any baked-in skip_init=1 so reconnects refresh the full DOM.
        if (stream.readyState === EventSource.CLOSED || params.has('skip_init')) {
          if (es === stream) {
            stream.close()
            es = null
            scheduleReconnect()
          }
        }
      })
      es.addEventListener('tick', (event) => {
        try {
          const detail = JSON.parse(event.data)
          window.dispatchEvent(new CustomEvent('vyview:tick', { detail }))
        } catch {}
      })
      es.addEventListener('patch', (event) => {
        if (es !== stream) return
        let payload
        try {
          payload = JSON.parse(event.data)
        } catch {
          return
        }
        if (!payload || typeof payload.html !== 'string') return
        const tmp = parseInertHTML(payload.html)
        // A saved branch can move to a different DOM position after a refresh.
        const openPaths = path === '/config' ? new Set(Array.from(main.querySelectorAll('[data-config-path][open]'), el => el.dataset.configPath)) : null
        const focusedPath = document.activeElement?.matches('summary') ? document.activeElement.parentElement.dataset.configPath : null
        morphChildren(main, tmp)
        initNetMaps()
        tickCountdowns()
        fitAllColumns()
        loadAsyncSections()
        if (openPaths) {
          for (const branch of main.querySelectorAll('[data-config-path]')) {
            branch.open = openPaths.has(branch.dataset.configPath)
            if (focusedPath === branch.dataset.configPath) branch.querySelector('summary')?.focus({ preventScroll: true })
          }
          refreshConfigFind()
        }
        if (typeof payload.rail === 'string') {
          const currentNav = document.querySelector('.rail nav[aria-label="Main navigation"]')
          const railTemplate = parseInertHTML(payload.rail)
          const nextNav = railTemplate.querySelector('.rail nav[aria-label="Main navigation"]')
          if (currentNav && nextNav) {
            const expanded = new Map(Array.from(currentNav.querySelectorAll('[data-rail-branch]'),
              button => [button.dataset.railBranch, button.getAttribute('aria-expanded')]))
            for (const button of nextNav.querySelectorAll('[data-rail-branch]')) {
              const prior = expanded.get(button.dataset.railBranch)
              if (prior !== undefined) {
                button.setAttribute('aria-expanded', prior)
                nextNav.querySelector(`#${CSS.escape(button.getAttribute('aria-controls'))}`)?.classList.toggle('nav-open', prior === 'true')
              }
            }
            morphChildren(currentNav, nextNav)
          }
        }
        const sheet = document.querySelector('[data-tree-contents]')
        if (sheet && typeof payload.tree === 'string') {
          morphChildren(sheet, parseInertHTML(payload.tree))
        }
        const crumb = document.querySelector('.breadcrumb')
        if (crumb && typeof payload.breadcrumb === 'string') {
          morphChildren(crumb, parseInertHTML(payload.breadcrumb))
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
      clearTimeout(reconnectTimer)
      reconnectTimer = null
      if (!es) return
      es.close()
      es = null
    }

    document.addEventListener('vyview:log-navigation', event => {
      navigatingLogs = event.detail
      if (navigatingLogs) disconnect()
      else {
        initialConnect = true
        connect()
      }
    })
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
      if (!href || href.startsWith('#') || href.startsWith('/api/export')) return
      disconnect()
    })
    window.addEventListener('beforeunload', disconnect)
    window.addEventListener('pagehide', disconnect)
    connect()
  }
}
