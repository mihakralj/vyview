import uPlot from 'uplot'

const cssVar = (name, fallback) => {
  const val = getComputedStyle(document.documentElement).getPropertyValue(name).trim()
  return val || fallback
}

const direction = (label) => /\b(tx|transmit|upload|ul)\b/i.test(label) ? 'tx'
  : /\b(rx|receive|download|dl)\b/i.test(label) ? 'rx' : null

const hexToRgba = (color, alpha) => {
  if (color.startsWith('#') && color.length === 7) {
    const r = Number.parseInt(color.slice(1, 3), 16)
    const g = Number.parseInt(color.slice(3, 5), 16)
    const b = Number.parseInt(color.slice(5, 7), 16)
    return `rgba(${r}, ${g}, ${b}, ${alpha})`
  }
  return color
}

const formatBps = (v) => {
  if (v == null || Number.isNaN(v)) return '—'
  const a = Math.abs(v)
  if (a >= 1e9) return `${(a / 1e9).toFixed(2)} Gb/s`
  if (a >= 1e8) return `${(a / 1e6).toFixed(0)} Mb/s`
  if (a >= 1e6) return `${(a / 1e6).toFixed(1)} Mb/s`
  if (a >= 1e3) return `${(a / 1e3).toFixed(1)} kb/s`
  return `${Math.round(a)} b/s`
}

// unitParts splits a reading into number and unit so the stat panel can set
// the unit smaller than the figure.
const unitParts = (v, unit) => {
  if (v == null || Number.isNaN(v)) return ['—', '']
  if (unit === 'bps') {
    const [num, u] = formatBps(v).split(' ')
    return [num, u]
  }
  if (unit === '%') return [v.toFixed(1), '%']
  if (unit === 'W') return [v.toFixed(2), 'W']
  if (unit === '°C') return [v.toFixed(1), '°C']
  if (unit === 'ms') return [v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1) : v.toFixed(2), 'ms']
  return [v.toFixed(1), unit || '']
}

const formatUnit = (v, unit) => {
  const [num, u] = unitParts(v, unit)
  if (num === '—') return num
  return u === '%' ? `${num}%` : `${num} ${u}`.trim()
}

// rangeSec parses a range token ("24h", "7d", ...) into seconds.
const rangeSec = (range) => {
  const m = /^(\d+)([mhd])$/.exec(String(range || '').trim())
  if (!m) return 0
  const n = Number(m[1])
  return m[2] === 'm' ? n * 60 : m[2] === 'h' ? n * 3600 : n * 86400
}

// formatTime names a timestamp precisely enough for the visible span.
const formatTime = (sec, spanSec) => {
  const d = new Date(sec * 1000)
  if (spanSec > 86400) {
    return d.toLocaleString([], { weekday: 'short', hour: '2-digit', minute: '2-digit', hour12: false })
  }
  if (spanSec > 3600) return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hour12: false })
  return d.toLocaleTimeString([], { hour12: false })
}

const formatAxisTick = (v, unit) => {
  if (v == null || Number.isNaN(v)) return ''
  if (unit === 'bps') {
    const a = Math.abs(v)
    if (a === 0) return '0'
    if (a >= 1e9) return `${(a / 1e9).toFixed(1)}G`
    if (a >= 1e6) return `${a >= 1e7 ? Math.round(a / 1e6) : (a / 1e6).toFixed(1)}M`
    if (a >= 1e3) return `${a >= 1e4 ? Math.round(a / 1e3) : (a / 1e3).toFixed(1)}k`
    return `${Math.round(a)}`
  }
  if (unit === '%') return `${Math.round(v)}%`
  if (unit === 'W') return `${v.toFixed(1)}W`
  if (unit === '°C') return `${Math.round(v)}°C`
  if (unit === 'ms') return `${v >= 10 ? Math.round(v) : v.toFixed(1)}ms`
  return String(v)
}

// drawMarker paints one provider dot: a filled circle.
const drawMarker = (ctx, x, y, r, fill, stroke, dpr) => {
  ctx.beginPath()
  ctx.arc(x, y, r, 0, Math.PI * 2)
  ctx.fillStyle = fill
  ctx.fill()
  ctx.strokeStyle = stroke
  ctx.lineWidth = 1.5 * dpr
  ctx.stroke()
}

class VyChart extends HTMLElement {
  connectedCallback() {
    if (this._mounted) return
    this._mounted = true
    const h = Number(this.dataset.height) || 220
    this.style.minHeight = `${h + 28}px`
    this._uplot = null
    this._data = null
    this._meta = null
    this._zoomed = false
    this._resizeObs = null
    this._abort = null
    this._onTick = (ev) => this._handleTick(ev.detail)
    window.addEventListener('vyview:tick', this._onTick)
    void this._load()
  }

  disconnectedCallback() {
    // Defer teardown to a microtask so DOM moves never destroy an active uPlot canvas.
    queueMicrotask(() => {
      if (this.isConnected) return
      window.removeEventListener('vyview:tick', this._onTick)
      if (this._abort) {
        this._abort.abort()
        this._abort = null
      }
      if (this._resizeObs) {
        this._resizeObs.disconnect()
        this._resizeObs = null
      }
      if (this._uplot) {
        this._uplot.destroy()
        this._uplot = null
      }
      this._mounted = false
    })
  }

  async _load() {
    const metric = this.dataset.metric
    const range = this.dataset.range || 'live'
    if (!metric) return
    if (this._abort) this._abort.abort()
    const controller = new AbortController()
    this._abort = controller
    try {
      const resp = await fetch(`/api/series?metric=${encodeURIComponent(metric)}&range=${encodeURIComponent(range)}`, {
        headers: { Accept: 'application/json' },
        signal: controller.signal,
      })
      if (!resp.ok) return
      const payload = await resp.json()
      if (!this.isConnected || this._abort !== controller) return
      this._initChart(payload)
    } catch {
      // Keep server-rendered SVG fallback visible if fetch fails or aborts.
    }
  }

  _initChart(payload) {
    this._meta = payload
    const mode = payload.mode || this.dataset.mode || 'line'
    const isSpeed = mode === 'speed'
    this.classList.toggle('vy-chart-speed', isSpeed)
    const unit = (isSpeed && this.dataset.unit) || payload.unit || this.dataset.unit || ''
    const ts = Array.isArray(payload.timestamps) ? payload.timestamps.slice() : []
    const columns = Array.isArray(payload.values) ? payload.values : []
    const metadata = payload.series || []
    // Both speed charts share the full export, but plot only their own unit.
    this._seriesIndices = columns.map((_, i) => i)
      .filter((i) => !isSpeed || metadata[i]?.unit === unit)
    const vals = this._seriesIndices.map((i) => columns[i].slice())
    const seriesMeta = this._seriesIndices.map((i) => isSpeed ? { ...metadata[i], scale: 'y' } : metadata[i] || {})
    if (vals.length === 0) return

    const isBtop = mode === 'btop' || mode === 'mirrored'
    const isDirectional = unit === 'bps' && seriesMeta.some((m) => direction(m.label))
    const isMirrored = isBtop || (!isSpeed && isDirectional)
    this._isSpeed = isSpeed
    this._negative = seriesMeta.map((m, i) => isMirrored &&
      (direction(m.label) === 'tx' || (!direction(m.label) && isBtop && i === 1)))
    vals.forEach((col, i) => {
      if (this._negative[i]) vals[i] = col.map((v) => v == null ? null : -Math.abs(v))
    })
    this._data = [ts, ...vals]
    this._padded = { head: false, tail: false }
    this._frame(Date.now() / 1000)
    this._unit = unit
    // RX/TX pairs keep their fixed order; other series sort by value.
    this._fixedOrder = isMirrored || mode === 'dual' || isSpeed
    this._thresholds = (Array.isArray(payload.thresholds) ? payload.thresholds : [])
      .filter((t) => t && Number.isFinite(t.value))

    const defaultTokens = ['--chart-1', '--chart-2', '--chart-3', '--chart-4', '--chart-5']
    this._labels = vals.map((_, i) => (seriesMeta[i] || {}).label || `Series ${i + 1}`)
    this._colors = vals.map((_, i) => {
      const dir = direction(this._labels[i])
      return cssVar(dir === 'rx' ? '--chart-rx' : dir === 'tx' ? '--chart-tx'
        : (seriesMeta[i] || {}).color || defaultTokens[i % defaultTokens.length], '#22d3ee')
    })
    this._smeta = vals.map((_, i) => seriesMeta[i] || {})
    this._units = this._smeta.map((m) => m.unit || unit)
    this._markers = this._smeta.map((m) => m.style === 'markers')
    const isSpeedLatency = isSpeed && unit === 'ms'
    const windowSec = Number(payload.windowSec) || rangeSec(payload.range || this.dataset.range)
    const showSpeedMarkers = isSpeed && unit === 'bps' && windowSec <= 86400
    const pingIndex = isSpeedLatency ? this._labels.indexOf('Ping average') : -1
    const jitterIndex = isSpeedLatency ? this._labels.indexOf('Jitter average') : -1
    this._jitterIndex = jitterIndex

    this.replaceChildren()
    const header = document.createElement('div')
    header.className = 'vy-chart-bar'
    const legend = document.createElement('div')
    legend.className = 'vy-chart-readout'
    const legendSeen = new Set()
    for (let i = 0; i < vals.length; i++) {
      if (isSpeed && this._smeta[i].legend) continue
      // Series sharing a legend key get one entry per provider.
      const key = this._smeta[i].legend
      if (key && legendSeen.has(key)) continue
      if (key) legendSeen.add(key)
      const item = document.createElement('span')
      item.className = 'vy-ro-item'
      item.append(this._swatch(i), i === jitterIndex ? 'Jitter band' : key || this._labels[i])
      legend.append(item)
    }
    const actions = document.createElement('span')
    actions.className = 'vy-chart-actions'
    const resetBtn = document.createElement('button')
    resetBtn.type = 'button'
    resetBtn.className = 'vy-chart-reset'
    resetBtn.textContent = 'Reset zoom'
    resetBtn.hidden = true
    resetBtn.addEventListener('click', () => {
      this._zoomed = false
      resetBtn.hidden = true
      if (this._uplot && this._data) this._uplot.setData(this._data, true)
    })
    actions.append(resetBtn)
    const expMetric = this.dataset.metric || ''
    const expRange = this.dataset.range || 'live'
    if (expMetric) {
      for (const fmt of ['csv', 'json']) {
        const a = document.createElement('a')
        a.className = 'vy-chart-export'
        a.href = `/api/export?metric=${encodeURIComponent(expMetric)}&range=${encodeURIComponent(expRange)}&format=${fmt}`
        a.download = ''
        a.textContent = fmt.toUpperCase()
        a.title = `Export ${expMetric} (${expRange}) as ${fmt.toUpperCase()}`
        actions.append(a)
      }
    }
    header.append(legend, actions)

    const body = document.createElement('div')
    body.className = 'vy-chart-body'
    if (isSpeed) body.classList.add('vy-chart-body-speed')
    const host = document.createElement('div')
    host.className = 'vy-chart-canvas'
    const stats = document.createElement('dl')
    stats.className = 'vy-chart-stats'
    // The panel carries the headline series: those flagged as such, the RX/TX
    // pair, otherwise the first.
    const headline = [...vals.keys()].filter((i) => this._smeta[i].headline)
    this._statSeries = headline.length ? headline : this._fixedOrder ? [...vals.keys()].slice(0, 2) : [0]
    this._statEls = this._statSeries.map((i) => {
      const group = document.createElement('div')
      group.className = 'vy-stat'
      const dt = document.createElement('dt')
      dt.append(this._swatch(i), this._labels[i])
      const value = document.createElement('dd')
      value.className = 'vy-stat-value'
      const num = document.createElement('span')
      const u = document.createElement('small')
      value.append(num, u)
      const note = document.createElement('dd')
      note.className = 'vy-stat-note'
      group.append(dt, value, note)
      stats.append(group)
      return { num, u, note }
    })
    body.append(host, stats)
    this.append(header, body)
    this._resetBtn = resetBtn

    const gridColor = cssVar('--chart-grid', '#22304d')
    const axisColor = cssVar('--chart-axis', '#93a1b8')
    const surface = cssVar('--surface', '#111a2e')
    const linear = uPlot.paths.linear()

    const seriesOpts = [{ label: 'Time' }]
    for (let i = 0; i < vals.length; i++) {
      const stroke = this._colors[i]
      const scale = this._smeta[i].scale || 'y'
      if (this._markers[i]) {
        // Provider readings on latency and >24h throughput views are for the tooltip and stats only.
        seriesOpts.push({ label: this._labels[i], stroke, scale, show: !isSpeed || showSpeedMarkers, width: 0, paths: () => null, points: { show: false } })
        continue
      }
      const negative = this._negative[i]
      seriesOpts.push({
        label: this._labels[i],
        stroke,
        scale,
        dash: [],
        show: i !== jitterIndex,
        width: isBtop ? 1.75 : isSpeed ? 2.25 : (i === 0 || vals.length <= 2 ? 2 : 1.25),
        paths: linear,
        fill: (u) => this._gradient(u, stroke, negative),
        fillTo: () => 0,
        points: payload.points === true ? { show: true, size: 6, width: 1.5 } : { show: false },
        spanGaps: false,
      })
    }

    const height = Number(this.dataset.height) || 220
    const width = Math.max(260, Math.floor(host.clientWidth || this.clientWidth || 640))
    const thresholdMax = Math.max(0, ...this._thresholds.map((t) => t.value))

    const yScale = { auto: true }
    if (unit === '%') {
      yScale.auto = false
      yScale.range = [0, 100]
    } else if (isMirrored) {
      yScale.range = (_u, dataMin, dataMax) => {
        const peak = Math.max(Math.abs(dataMin || 0), Math.abs(dataMax || 0), 1000)
        return [-peak * 1.15, peak * 1.15]
      }
    } else if (isSpeed && unit === 'bps') {
      yScale.range = (_u, _dataMin, dataMax) => [0, Math.max(1e9, Math.ceil((dataMax || 0) / 1e9) * 1e9)]
    } else if (isSpeedLatency) {
      yScale.range = (u, _dataMin, dataMax) => {
        let peak = Math.max(60, dataMax ?? 0)
        const [first, last] = u.series[0].idxs
        if (pingIndex >= 0 && jitterIndex >= 0 && first != null && last != null) {
          const ping = u.data[pingIndex + 1]
          const jitter = u.data[jitterIndex + 1]
          for (let i = first; i <= last; i++) {
            if (ping[i] != null && jitter[i] != null) peak = Math.max(peak, ping[i] + Math.max(0, jitter[i]))
          }
        }
        return [0, Math.ceil(peak / 10) * 10]
      }
    } else {
      // A threshold stays in view so the headroom to it is visible.
      yScale.range = (_u, _dataMin, dataMax) => {
        const hi = Math.max(dataMax || 0, thresholdMax * 1.05, unit === 'bps' ? 1000 : 1)
        return [0, hi * 1.15]
      }
    }

    const drawHooks = []
    const drawClearHooks = []
    if (isSpeed) {
      if (showSpeedMarkers) drawHooks.push((u) => this._drawMarkers(u, surface))
      if (pingIndex >= 0 && jitterIndex >= 0) drawClearHooks.push((u) => this._drawJitterBand(u, pingIndex, jitterIndex))
      drawHooks.push((u) => this._drawHoverMarkers(u, surface))
    }
    if (isMirrored) {
      drawHooks.push((u) => {
        const dpr = window.devicePixelRatio || 1
        const y0 = Math.round(u.valToPos(0, 'y', true)) + 0.5
        const ctx = u.ctx
        ctx.save()
        ctx.strokeStyle = cssVar('--border-strong', '#475569')
        ctx.lineWidth = dpr
        ctx.beginPath()
        ctx.moveTo(u.bbox.left, y0)
        ctx.lineTo(u.bbox.left + u.bbox.width, y0)
        ctx.stroke()
        ctx.restore()
      })
    }
    if (this._thresholds.length > 0) {
      const warn = cssVar('--warn', '#f5a524')
      drawHooks.push((u) => this._drawThresholds(u, warn))
    }

    const axis = {
      stroke: axisColor,
      grid: { stroke: gridColor, width: 1, dash: [3, 4] },
      ticks: { show: false },
      font: '12px "IBM Plex Sans", sans-serif',
    }
    const opts = {
      width,
      height,
      legend: { show: false },
      cursor: {
        y: false,
        drag: { x: true, y: false },
        sync: { key: 'vyview-charts' },
        points: {
          // Provider dots are already markers; only the curves get a cursor dot.
          size: (_u, si) => (this._markers[si - 1] ? 0 : 9),
          width: 2,
          stroke: () => surface,
          fill: (_u, si) => this._colors[si - 1],
        },
      },
      scales: { x: { time: true }, y: yScale },
      axes: [
        { ...axis },
        {
          ...axis,
          size: 52,
          ...(isSpeed && unit === 'bps' ? {
            label: 'Throughput',
            labelSize: 38,
            labelGap: 6,
          } : {}),
          ...(isSpeed ? {
            splits: (_u, _axisIdx, _min, max) => {
              let step = unit === 'bps' ? 1e9 : 10
              const ceiling = Math.max(unit === 'bps' ? 1e9 : 60, Number.isFinite(max) ? max : 0)
              // Cap tick count to avoid unbounded allocations on extreme spikes.
              while (ceiling / step > 20) step *= 2
              const end = Math.ceil(ceiling / step) * step
              return Array.from({ length: Math.min(25, Math.floor(end / step) + 1) }, (_, i) => i * step)
            },
          } : {}),
          values: (_u, splits) => splits.map((v) => formatAxisTick(v, unit)),
        },
      ],
      series: seriesOpts,
      hooks: {
        drawClear: drawClearHooks,
        draw: drawHooks,
        setSelect: [
          (u) => {
            if (u.select.width > 2) {
              this._zoomed = true
              this._resetBtn.hidden = false
            }
          },
        ],
        setCursor: [(u) => this._updateTip(u)],
      },
    }

    this._uplot = new uPlot(opts, this._data, host)
    void document.fonts?.ready.then(() => {
      if (this.isConnected && this._uplot) this._uplot.redraw(false)
    })
    this._tip = document.createElement('div')
    this._tip.className = 'vy-chart-tip mono'
    this._tip.hidden = true
    this._uplot.over.append(this._tip)
    this._updateStats()

    this._resizeObs = new ResizeObserver((entries) => {
      for (const entry of entries) {
        const w = Math.floor(entry.contentRect.width)
        if (w > 100 && this._uplot) {
          this._uplot.setSize({ width: w, height })
        }
      }
    })
    this._resizeObs.observe(host)
  }

  _swatch(i) {
    const m = this._smeta[i]
    if (m.style === 'markers') return this._markerSwatch(i)
    if (i === this._jitterIndex) {
      const band = document.createElement('span')
      band.className = 'vy-ro-dot vy-band-swatch'
      band.setAttribute('aria-hidden', 'true')
      return band
    }
    const swatch = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
    swatch.setAttribute('class', 'vy-ro-dot')
    swatch.setAttribute('viewBox', '0 0 24 12')
    swatch.setAttribute('aria-hidden', 'true')
    const line = document.createElementNS('http://www.w3.org/2000/svg', 'path')
    line.setAttribute('d', 'M0 6H24')
    line.setAttribute('stroke', this._colors[i])
    line.setAttribute('stroke-width', '3')
    line.setAttribute('stroke-dasharray', 'none')
    swatch.append(line)
    return swatch
  }

  // _markerSwatch draws the provider's dot on a tiny canvas.
  _markerSwatch(i) {
    const c = document.createElement('canvas')
    const dpr = window.devicePixelRatio || 1
    c.className = 'vy-ro-dot vy-ro-mark'
    c.width = 14 * dpr
    c.height = 14 * dpr
    c.setAttribute('aria-hidden', 'true')
    const ctx = c.getContext('2d')
    if (ctx) {
      drawMarker(ctx, 7 * dpr, 7 * dpr, 4.5 * dpr, this._colors[i], cssVar('--surface', '#111a2e'), dpr)
    }
    return c
  }

  // _drawMarkers paints every provider reading at its test time.
  _drawMarkers(u, surface) {
    const ctx = u.ctx
    const dpr = window.devicePixelRatio || 1
    const ts = this._data[0]
    const { left, top, width, height } = u.bbox
    ctx.save()
    ctx.setLineDash([])
    ctx.beginPath()
    ctx.rect(left - 6 * dpr, top - 6 * dpr, width + 12 * dpr, height + 12 * dpr)
    ctx.clip()
    const active = u.cursor.idx
    for (let i = 0; i < this._markers.length; i++) {
      if (!this._markers[i] || u.series[i + 1].show === false) continue
      const m = this._smeta[i]
      const col = this._data[i + 1]
      for (let k = 0; k < col.length; k++) {
        if (col[k] == null) continue
        const x = u.valToPos(ts[k], 'x', true)
        if (x < left || x > left + width) continue
        const hovered = k === active
        drawMarker(ctx, x, u.valToPos(col[k], m.scale || 'y', true), (hovered ? 5 : 4) * dpr,
          hovered ? this._colors[i] : hexToRgba(this._colors[i], 0.3), surface, dpr)
      }
    }
    ctx.restore()
  }

  _drawJitterBand(u, pingIndex, jitterIndex) {
    const ping = u.data[pingIndex + 1]
    const jitter = u.data[jitterIndex + 1]
    const ts = u.data[0]
    const ctx = u.ctx
    const color = this._colors[jitterIndex]
    const { left, top, width, height } = u.bbox
    const upper = []
    const lower = []
    const flush = () => {
      if (upper.length > 1) {
        ctx.beginPath()
        ctx.moveTo(upper[0][0], upper[0][1])
        for (let i = 1; i < upper.length; i++) ctx.lineTo(upper[i][0], upper[i][1])
        for (let i = lower.length - 1; i >= 0; i--) ctx.lineTo(lower[i][0], lower[i][1])
        ctx.closePath()
        ctx.fill()
      }
      upper.length = 0
      lower.length = 0
    }
    ctx.save()
    ctx.beginPath()
    ctx.rect(left, top, width, height)
    ctx.clip()
    ctx.fillStyle = hexToRgba(color, 0.18)
    for (let i = 0; i < ts.length; i++) {
      if (ping[i] == null || jitter[i] == null) {
        flush()
        continue
      }
      const x = u.valToPos(ts[i], 'x', true)
      upper.push([x, u.valToPos(ping[i] + Math.max(0, jitter[i]), 'y', true)])
      lower.push([x, u.valToPos(Math.max(0, ping[i] - Math.max(0, jitter[i])), 'y', true)])
    }
    flush()
    ctx.restore()
  }

  _drawHoverMarkers(u, surface) {
    const idx = u.cursor.idx
    if (!this._isSpeed || idx == null) return
    const ctx = u.ctx
    const dpr = window.devicePixelRatio || 1
    const ts = this._data[0][idx]
    if (ts == null) return
    ctx.save()
    for (const i of this._statSeries) {
      if (i === this._jitterIndex) continue
      const value = this._data[i + 1][idx]
      if (value == null) continue
      const x = u.valToPos(ts, 'x', true)
      const y = u.valToPos(value, 'y', true)
      ctx.beginPath()
      ctx.arc(x, y, 4.5 * dpr, 0, Math.PI * 2)
      ctx.fillStyle = surface
      ctx.fill()
      ctx.strokeStyle = this._colors[i]
      ctx.lineWidth = 2 * dpr
      ctx.stroke()
    }
    ctx.restore()
  }

  // _gradient fades an area from the line toward the zero baseline.
  _gradient(u, color, negative) {
    const { top, height } = u.bbox
    const rawY0 = u.valToPos(0, 'y', true)
    if (!Number.isFinite(top) || !Number.isFinite(height) || height <= 0 || !Number.isFinite(rawY0)) {
      return hexToRgba(color, this._isSpeed ? 0.12 : 0.08)
    }
    const y0 = Math.min(Math.max(rawY0, top), top + height)
    const g = negative ? u.ctx.createLinearGradient(0, top + height, 0, y0) : u.ctx.createLinearGradient(0, top, 0, y0)
    g.addColorStop(0, hexToRgba(color, this._isSpeed ? 0.16 : 0.12))
    g.addColorStop(1, hexToRgba(color, 0))
    return g
  }

  _drawThresholds(u, color) {
    const ctx = u.ctx
    const { left, top, width } = u.bbox
    const dpr = window.devicePixelRatio || 1
    ctx.save()
    for (const t of this._thresholds) {
      const y = Math.round(u.valToPos(t.value, 'y', true)) + 0.5
      if (y < top || y > top + u.bbox.height) continue
      ctx.fillStyle = hexToRgba(color, 0.07)
      ctx.fillRect(left, top, width, y - top)
      ctx.strokeStyle = color
      ctx.lineWidth = dpr
      ctx.setLineDash([5 * dpr, 4 * dpr])
      ctx.beginPath()
      ctx.moveTo(left, y)
      ctx.lineTo(left + width, y)
      ctx.stroke()
      ctx.setLineDash([])
      ctx.fillStyle = color
      ctx.font = `${11 * dpr}px "IBM Plex Mono", monospace`
      ctx.textAlign = 'right'
      ctx.textBaseline = 'top'
      ctx.fillText(`${t.label ? `${t.label} ` : ''}${formatUnit(t.value, this._unit)}`, left + width - 4 * dpr, y + 3 * dpr)
    }
    ctx.restore()
  }

  // _frame pads the data with empty points at the start and end of the selected
  // range, so the time axis always spans the whole range and nothing (not even
  // zero) is drawn before the first sample or after the last.
  _frame(now) {
    this._unframe()
    const windowSec = Number(this._meta.windowSec)
    if (!(windowSec > 0)) return
    const ts = this._data[0]
    const end = Math.max(now, ts.length ? ts[ts.length - 1] : now)
    const start = end - windowSec
    this._end = end
    this._padded = { head: !(ts.length && ts[0] <= start), tail: !(ts.length && ts[ts.length - 1] >= end) }
    if (this._padded.head) this._data.forEach((col, s) => col.unshift(s === 0 ? start : null))
    if (this._padded.tail) this._data.forEach((col, s) => col.push(s === 0 ? end : null))
  }

  _unframe() {
    if (this._padded.tail) this._data.forEach((col) => col.pop())
    if (this._padded.head) this._data.forEach((col) => col.shift())
    this._padded = { head: false, tail: false }
  }

  _span() {
    const ts = this._data[0]
    return ts.length > 1 ? ts[ts.length - 1] - ts[0] : 0
  }

  // _updateStats shows each headline series' latest reading and its peak in view.
  _updateStats() {
    if (!this._statEls || !this._data) return
    const ts = this._data[0]
    const span = this._span()
    this._statSeries.forEach((si, k) => {
      const el = this._statEls[k]
      const col = this._data[si + 1]
      let last = null
      let peak = null
      let peakAt = 0
      for (let i = 0; i < col.length; i++) {
        const v = col[i]
        if (v == null) continue
        last = Math.abs(v)
        if (peak == null || Math.abs(v) > peak) {
          peak = Math.abs(v)
          peakAt = ts[i]
        }
      }
      const unit = this._units[si]
      const [num, u] = unitParts(last, unit)
      el.num.textContent = num
      el.u.textContent = u
      if (this._isSpeed) {
        el.note.textContent = last == null ? (this._meta.emptyText || 'No tests yet') : this._bestNote(si)
        return
      }
      let note = last == null ? (this._meta.emptyText || 'Waiting for samples') : `peak ${formatUnit(peak, unit)} at ${formatTime(peakAt, span)}`
      if (k === 0 && this._thresholds.length > 0) {
        note += ` · ${this._thresholds[0].label || 'threshold'} ${formatUnit(this._thresholds[0].value, this._unit)}`
      }
      el.note.textContent = note
    })
  }

  // _bestNote names the best single provider reading in view for a headline
  // series: the fastest rate, or the lowest latency.
  _bestNote(si) {
    const field = this._labels[si].split(' ')[0].toLowerCase()
    const unit = this._units[si]
    const lower = unit === 'ms'
    let best = null
    for (let i = 0; i < this._labels.length; i++) {
      if (!this._markers[i] || !this._labels[i].endsWith(` ${field}`)) continue
      const col = this._data[i + 1]
      for (let k = 0; k < col.length; k++) {
        const v = col[k] == null ? null : Math.abs(col[k])
        if (v != null && (best == null || (lower ? v < best.v : v > best.v))) best = { v, i, k }
      }
    }
    if (!best) return 'JMA(10) average of provider readings'
    return `best ${formatUnit(best.v, unit)} · ${this._smeta[best.i].legend}`
  }

  // _updateTip follows the crosshair with the time and every series' value.
  _updateTip(u) {
    const tip = this._tip
    if (!tip) return
    const idx = u.cursor.idx
    if (idx == null || u.cursor.left == null || u.cursor.left < 0 || !this._data[0].length) {
      tip.hidden = true
      return
    }
    const entries = []
    if (this._isSpeed) {
      const providers = new Map()
      for (let s = 1; s < this._data.length; s++) {
        const i = s - 1
        const v = this._data[s][idx]
        if (v == null) continue
        const meta = this._smeta[i]
        const label = this._labels[i]
        if (meta.legend) {
          if (!providers.has(meta.legend)) providers.set(meta.legend, { name: meta.legend, swatch: i, measurements: [] })
          const provider = providers.get(meta.legend)
          const lower = label.toLowerCase()
          if (this._unit === 'bps') {
            if (lower.endsWith(' download')) provider.measurements.push({ value: formatUnit(v, this._units[i]), suffix: 'down' })
            if (lower.endsWith(' upload')) provider.measurements.push({ value: formatUnit(v, this._units[i]), suffix: 'up' })
          } else {
            if (lower.endsWith(' ping')) provider.measurements.push({ value: formatUnit(v, this._units[i]), suffix: 'ping' })
            if (lower.endsWith(' jitter')) provider.measurements.push({ value: formatUnit(v, this._units[i]), suffix: 'jitter' })
          }
          continue
        }
        if (i === this._jitterIndex) {
          entries.push({ label: 'Jitter band', swatch: i, measurements: [{ value: `±${formatUnit(v, this._units[i])}` }] })
        } else {
          entries.push({ label, swatch: i, measurements: [{ value: formatUnit(v, this._units[i]) }] })
        }
      }
      for (const provider of providers.values()) {
        if (provider.measurements.length) {
          entries.push({
            label: this._unit === 'bps' ? `${provider.name} test` : provider.name,
            swatch: provider.swatch,
            measurements: provider.measurements,
          })
        }
      }
    } else {
      const rows = []
      for (let s = 1; s < this._data.length; s++) {
        const v = this._data[s][idx]
        if (v != null) rows.push({ s: s - 1, v: Math.abs(v) })
      }
      if (!this._fixedOrder) rows.sort((a, b) => b.v - a.v)
      for (const row of rows) {
        entries.push({
          label: this._labels[row.s],
          swatch: row.s,
          measurements: [{ value: formatUnit(row.v, this._units[row.s]) }],
        })
      }
    }
    if (entries.length === 0) {
      tip.hidden = true
      return
    }
    const time = document.createElement('div')
    time.className = 'vy-tip-time'
    time.textContent = formatTime(this._data[0][idx], this._span())
    const lines = entries.slice(0, 8).map((entry) => {
      const line = document.createElement('div')
      line.className = 'vy-tip-row'
      line.append(this._swatch(entry.swatch), `${entry.label}: `)
      entry.measurements.forEach((measurement, i) => {
        if (i > 0) line.append(' · ')
        const value = document.createElement('strong')
        value.textContent = measurement.value
        line.append(value, measurement.suffix ? ` ${measurement.suffix}` : '')
      })
      return line
    })
    if (entries.length > 8) {
      const more = document.createElement('div')
      more.className = 'vy-tip-time'
      more.textContent = `+${entries.length - 8} more`
      lines.push(more)
    }
    tip.replaceChildren(time, ...lines)
    tip.hidden = false
    const w = u.over.clientWidth
    const h = u.over.clientHeight
    const gap = 14
    const x = u.cursor.left + gap + tip.offsetWidth > w ? u.cursor.left - gap - tip.offsetWidth : u.cursor.left + gap
    const y = Math.min(Math.max((u.cursor.top ?? h / 2) - tip.offsetHeight / 2, 0), Math.max(h - tip.offsetHeight, 0))
    tip.style.transform = `translate(${Math.round(Math.max(x, 0))}px, ${Math.round(y)}px)`
  }

  _handleTick(tick) {
    if (!tick || !tick.metrics || !this._uplot || !this._data || !this._meta) return
    // Pause in-place data mutation while zoomed so uPlot's active viewport and
    // hover indices stay aligned until the user resets zoom.
    if (this._zoomed) return
    const metric = this.dataset.metric
    const vals = tick.metrics[metric]
    if (!Array.isArray(vals) || vals.length === 0) return

    const ts = Number(tick.ts)
    if (!Number.isFinite(ts)) return

    this._unframe()
    const tsArr = this._data[0]
    if (tsArr.length > 0 && ts <= tsArr[tsArr.length - 1]) {
      this._frame(this._end)
      return
    }

    tsArr.push(ts)
    for (let s = 1; s < this._data.length; s++) {
      const source = this._seriesIndices[s - 1]
      let v = source < vals.length ? vals[source] : null
      if (v != null && this._negative[s - 1]) {
        v = -Math.abs(v)
      }
      this._data[s].push(v)
    }

    // The window slides with the newest sample; older samples leave the chart.
    const cutoff = ts - (Number(this._meta.windowSec) || 300)
    while (tsArr.length > 1 && (tsArr[0] < cutoff || tsArr.length > 1200)) {
      for (let s = 0; s < this._data.length; s++) this._data[s].shift()
    }
    this._frame(ts)
    this._uplot.setData(this._data, true)
    this._updateStats()
  }
}

if (!customElements.get('vy-chart')) {
  customElements.define('vy-chart', VyChart)
}
