// All input stays in this document. Network requests use only links supplied
// by the dashboard; never use the input as a URL, query string or command.
;(() => {
  const searchLink = document.querySelector('[data-search-link]')
  if (!searchLink) return
  const make = (tag, text) => {
    const el = document.createElement(tag)
    el.textContent = text
    return el
  }
  const safePath = href => {
    if (typeof href !== 'string' || !href.startsWith('/') || href.startsWith('//') || href.startsWith('/\\')) return '/'
    const url = new URL(href, location.origin)
    if (url.origin !== location.origin || url.protocol !== location.protocol) return '/'
    return url.pathname + url.search + url.hash
  }
  const makeLink = (text, href) => {
    const el = make('a', text)
    el.setAttribute('href', safePath(href))
    return el
  }
  const words = text => text.trim().split(/\s+/).filter(Boolean)
  const safeArg = /^[a-zA-Z0-9][a-zA-Z0-9._:-]{0,63}$/
  const historyKey = 'vyview-palette-commands'
  const stateLink = (path, node) => {
    const url = new URL(searchLink.href)
    url.pathname = path
    url.searchParams.delete('node')
    if (node) url.searchParams.set('node', node)
    return url.pathname + url.search
  }
  const readOnlyPage = async href => {
    const url = new URL(href, location.origin)
    if (url.origin !== location.origin) throw new Error('View unavailable.')
    const resp = await fetch(url, { credentials: 'same-origin', redirect: 'error' })
    if (!resp.ok) throw new Error('View unavailable.')
    return new DOMParser().parseFromString(await resp.text(), 'text/html')
  }

  function bind(panel) {
    const model = JSON.parse(panel.querySelector('[data-palette-model]').textContent)
    const nodes = model.cli.nodes || {}
    const views = model.views || {}
    const children = new Map()
    // Include implicit parents from valid descendants; only a definition with
    // its own help can supply a copyable command.
    for (const command of Object.keys(nodes)) {
      let parent = ''
      for (const token of words(command)) {
        if (!children.has(parent)) children.set(parent, new Set())
        children.get(parent).add(token)
        parent = (parent + ' ' + token).trim()
      }
    }
    const form = panel.querySelector('form')
    const input = form.querySelector('input')
    const list = panel.querySelector('.results')
    const status = panel.querySelector('[data-palette-status]')
    const pages = Array.from(list.querySelectorAll('a'), a => ({ Title: a.textContent, Href: a.href, Context: '' }))
    let history = []
    try {
      const saved = JSON.parse(sessionStorage.getItem(historyKey) || '[]')
      if (Array.isArray(saved)) history = saved.filter(c => typeof c === 'string' && Object.hasOwn(nodes, c)).slice(0, 12)
    } catch {}
    let cursor = 0
    let revision = 0
    form.hidden = false
    const reset = message => {
      list.replaceChildren()
      panel.querySelector('[data-copy-status]').textContent = ''
      status.textContent = message
    }
    const item = (element, help) => {
      const li = document.createElement('li')
      li.append(element)
      if (help) li.append(make('small', help))
      list.append(li)
    }
    const remember = command => {
      // Only literal installed command names; never store arguments, edit
      // paths, free-text searches, regexes, or arbitrary pasted input.
      if (!Object.hasOwn(nodes, command) || command.includes('node.tag')) return
      history = [command, ...history.filter(c => c !== command)].slice(0, 12)
      cursor = 0
      try { sessionStorage.setItem(historyKey, JSON.stringify(history)) } catch {}
    }
    const resolve = tokens => {
      let key = ''
      const actual = []
      for (const word of tokens) {
        const options = [...(children.get(key) || [])]
        const prefixes = options.filter(t => t !== 'node.tag' && t.startsWith(word))
        let token = options.includes(word) && word !== 'node.tag' ? word : ''
        if (!token && prefixes.length === 1) token = prefixes[0]
        if (!token && !prefixes.length && options.includes('node.tag') && safeArg.test(word) && word !== 'node.tag') token = 'node.tag'
        if (!token) return null
        key = (key + ' ' + token).trim()
        actual.push(token === 'node.tag' ? word : token)
      }
      return { key, text: actual.join(' ') }
    }
    const suggestions = (complete, help) => {
      const text = input.value
      const tokens = words(text)
      const run = tokens[0] === 'run'
      if (run) tokens.shift()
      const tail = (!/\s$/.test(text) && tokens.length) ? tokens.pop() : ''
      let base = resolve(tokens)
      let prefix = tail
      if (help && tail) {
        const full = resolve([...tokens, tail])
        if (full && children.has(full.key)) { base = full; prefix = '' }
      }
      if (!base) return false
      const options = [...(children.get(base.key) || [])].filter(t => t.startsWith(prefix)).sort((a, b) => a.localeCompare(b))
      if (!options.length) return false
      const set = t => {
        input.value = (run ? 'run ' : '') + [base.text, t].filter(Boolean).join(' ') + ' '
        input.focus()
      }
      const unique = options.length === 1 && options[0] !== 'node.tag'
      if (complete && unique) set(options[0])
      reset(`${options.length} supported ${options.length === 1 ? 'token' : 'tokens'}`)
      for (const t of options) {
        const key = [base.key, t].filter(Boolean).join(' ')
        const button = make('button', t === 'node.tag' ? '<value>' : t)
        button.type = 'button'
        button.disabled = t === 'node.tag'
        button.onclick = () => set(t)
        item(button, nodes[key]?.help)
      }
      return !complete || unique
    }
    const records = match => {
      const ts = words(match.toLowerCase())
      const results = [...pages, ...(ts.length ? model.evidence || [] : [])].filter(r =>
        ts.every(t => `${r.Title} ${r.Context} ${r.Href}`.toLowerCase().includes(t)))
      reset(results.length ? `${results.length} ${ts.length ? 'matches' : 'dashboard pages'}` : 'No matching page or indexed record.')
      for (const r of results.slice(0, 80)) item(makeLink(r.Title, r.Href), r.Context)
    }
    const configAction = (verb, tokens) => {
      const selected = new URL(searchLink.href).searchParams.get('node')
      const current = selected && Object.hasOwn(model.branches, selected) ? selected : ''
      let node = current
      if (verb === 'edit') {
        const path = tokens.join(' ')
        if (Object.hasOwn(model.branches, path)) node = path
        else if (current && Object.hasOwn(model.branches, current + ' ' + path)) node = current + ' ' + path
        else { reset('That path is not a configured branch.'); return }
      } else {
        if (tokens.length) { reset('Use the navigation command without arguments.'); return }
        if (verb === 'top') node = ''
        if (verb === 'up') node = Object.hasOwn(model.branches, current) ? model.branches[current] : ''
      }
      location.assign(stateLink(verb === 'exit' ? '/tree' : '/config', node))
    }
    const table = async (href, stages, ticket) => {
      const parsed = stages.map(stage => {
        if (stage.trim() === 'count') return { count: true }
        const m = /^(match|no-match)[ \t]+(\S.*)$/.exec(stage.trim())
        // A bounded regular-expression dialect avoids catastrophic backtracking.
        // Allow anchors, literal text, dot and one .*, but no groups/repetitions.
        if (!m || m[2].length > 96 || /[()[\]{}+?\\]/.test(m[2]) || (m[2].match(/\*/g) || []).length > 1 || /(^|[^.])\*/.test(m[2])) {
          throw new Error('Use | count, | match PATTERN or | no-match PATTERN. Patterns support text, ^, $, . and one .* wildcard.')
        }
        const [before, after] = m[2].split('.*')
        if (m[2].slice(1).includes('^') || m[2].slice(0, -1).includes('$')) throw new Error('Use ^ or $ only at the ends of the pattern.')
        // bounded dialect (<=96 chars, no groups/repetitions)
        // nosemgrep: javascript.lang.security.audit.detect-non-literal-regexp.detect-non-literal-regexp
        const first = new RegExp(before)
        // bounded dialect (<=96 chars, no groups/repetitions)
        // nosemgrep: javascript.lang.security.audit.detect-non-literal-regexp.detect-non-literal-regexp
        const rest = after === undefined ? null : new RegExp(after)
        const matches = text => {
          const hit = first.exec(text)
          return !!hit && (!rest || rest.test(text.slice(hit.index + hit[0].length)))
        }
        return { matches, negate: m[1] === 'no-match' }
      })
      if (parsed.length > 4 || parsed.slice(0, -1).some(p => p.count)) throw new Error('Use up to four filters; count must be last.')
      let doc = document
      if (href && new URL(href, location.origin).href !== location.href) doc = await readOnlyPage(href)
      if (ticket !== revision) return
      const body = doc.querySelector('[aria-label="Record list"] tbody')
      if (!body) throw new Error('No current record table. Open a data view or start with a mapped show command.')
      let rows = [...body.rows].filter(row => !row.classList.contains('iface-group-row')).map(row =>
        Array.from(row.cells, c => c.textContent.trim().replace(/\s+/g, ' ')).join('  ·  ').slice(0, 4096))
      for (const p of parsed) if (p.matches) rows = rows.filter(row => p.matches(row) !== p.negate)
      reset(`${rows.length} matching ${rows.length === 1 ? 'row' : 'rows'} · local table snapshot`)
      if (!parsed.at(-1)?.count) {
        for (const row of rows.slice(0, 80)) item(make('code', row))
        if (rows.length > 80) item(make('small', 'First 80 rows shown. Refine the filter to narrow the results.'))
      }
    }
    const submit = async () => {
      const ticket = ++revision
      const [head, ...pipes] = input.value.split('|')
      const tokens = words(head)
      if (tokens[0] === 'run') {
        tokens.shift()
        if (tokens[0] !== 'show' && tokens[0] !== 'sh') { reset('Only run show is supported.'); return }
      }
      const verb = tokens[0]
      if (!pipes.length && ['configure', 'edit', 'top', 'up', 'exit'].includes(verb)) return configAction(verb, tokens.slice(1))
      if (!verb && pipes.length) return table('', pipes, ticket)
      if (['set', 'delete', 'commit', 'save', 'discard', 'rollback', 'ping', 'traceroute', 'mtr', 'sudo'].includes(verb)) {
        reset('No read-only dashboard action for this command. Nothing was executed.')
        return
      }
      if (verb !== 'show' && verb !== 'sh' && verb !== 'monitor') {
        if (pipes.length) { reset('A table filter must start with | or a mapped show command.'); return }
        records(head)
        return
      }
      const result = resolve(tokens)
      if (!result) { reset('No matching installed command. Use ? to inspect supported tokens.'); return }
      const href = Object.hasOwn(views, result.text) ? views[result.text] : ''
      if (href) {
        remember(result.text)
        if (pipes.length) return table(href, pipes, ticket)
        location.assign(safePath(href))
        return
      }
      if (!nodes[result.key]?.leaf && children.has(result.key)) {
        suggestions(false, true)
        return
      }
      if (!nodes[result.key]) { reset('No installed definition for this command.'); return }
      reset(nodes[result.key].leaf
        ? 'No backed dashboard view for this installed command. Copy it for the router CLI.'
        : 'No backed dashboard view for this installed path. Copy the path for CLI help.')
      const line = make('code', result.text)
      const button = make('button', '')
      button.type = 'button'
      button.className = 'copy-icon-btn'
      button.title = 'Copy command'
      button.setAttribute('aria-label', 'Copy command')
      button.dataset.copy = result.text
      const icon = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
      icon.setAttribute('aria-hidden', 'true')
      icon.setAttribute('focusable', 'false')
      const use = document.createElementNS('http://www.w3.org/2000/svg', 'use')
      use.setAttribute('href', '#icon-copy')
      icon.append(use)
      button.prepend(icon)
      item(line)
      item(button)
      remember(result.text)
    }
    form.addEventListener('submit', event => {
      event.preventDefault()
      submit().catch(error => reset(error.message || 'View unavailable.'))
    })
    input.addEventListener('input', () => {
      revision++
      cursor = 0
      const tokens = words(input.value)
      if (tokens[0] === 'run') tokens.shift()
      if (!input.value.includes('|') && ['show', 'sh', 'monitor'].includes(tokens[0])) {
        const r = resolve(tokens)
        if (r && Object.hasOwn(views, r.text) && !/\s$/.test(input.value)) {
          reset('Read-only view · press Enter to open')
          item(makeLink(r.text, views[r.text]), nodes[r.key]?.help)
        } else if (!suggestions(false, false)) reset('Press Enter to resolve this command or ? for token help.')
      } else records(input.value)
    })
    input.addEventListener('keydown', event => {
      if (event.key === '?' && !input.value.includes('|')) {
        event.preventDefault()
        if (!suggestions(false, true)) reset('No supported child tokens at this position.')
      } else if (event.key === 'Tab' && !event.shiftKey && input.value && !input.value.includes('|')) {
        if (suggestions(true, false)) event.preventDefault()
      } else if (event.key === 'ArrowUp' && history.length) {
        event.preventDefault()
        input.value = history[Math.min(cursor++, history.length - 1)]
      }
    })
    return input
  }

  const standalone = document.querySelector('[data-palette]')
  const standaloneInput = standalone && bind(standalone)
  standaloneInput?.focus()
  let opening = false
  async function open() {
    if (standaloneInput) { standaloneInput.focus(); return }
    if (opening || document.querySelector('.palette-dialog[open]')) return
    opening = true
    const trigger = document.activeElement
    try {
      const doc = await readOnlyPage(searchLink.href)
      const source = doc.querySelector('[data-palette]')
      if (!source) throw new Error('Palette unavailable.')
      const dialog = document.createElement('dialog')
      dialog.className = 'palette-dialog'
      dialog.setAttribute('aria-label', 'Command palette')
      // The fetched document is inert. Copy only the panel, not scripts from
      // its document head or unrelated chrome.
      const panel = document.importNode(source, true)
      dialog.append(panel)
      const input = bind(panel)
      const close = panel.querySelector('[data-palette-close]')
      close.hidden = false
      close.onclick = () => dialog.close()
      dialog.onclose = () => { dialog.remove(); trigger?.focus() }
      document.body.append(dialog)
      dialog.showModal()
      input.focus()
    } catch {
      location.assign(searchLink.href)
    } finally { opening = false }
  }
  searchLink.addEventListener('click', event => {
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button) return
    event.preventDefault()
    void open()
  })
  document.addEventListener('keydown', event => {
    if ((!event.metaKey && !event.ctrlKey) || event.altKey || event.key.toLowerCase() !== 'k') return
    event.preventDefault()
    void open()
  })
})()
