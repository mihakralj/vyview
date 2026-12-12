import uPlot from 'uplot'

const cssVar = (name, fallback) => {
  const val = getComputedStyle(document.documentElement).getPropertyValue(name).trim()
  return val || fallback
}

const seriesDash = (label, index) => {
  if (/^(tx|transmit|upload)$/i.test(label)) return [6, 4]
  if (/^(rx|receive|download)$/i.test(label)) return []
  return [[], [6, 4], [2, 3], [8, 3, 2, 3], [10, 4]][index % 5]
}

const hexToRgba = (color, alpha) => {
  if (color.startsWith('#') && color.length === 7) {
    const r = parseInt(color.slice(1, 3), 16)
    const g = parseInt(color.slice(3, 5), 16)
    const b = parseInt(color.slice(5, 7), 16)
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

const formatUnit = (v, unit) => {
  if (v == null || Number.isNaN(v)) return '—'
  if (unit === 'bps') return formatBps(v)
  if (unit === '%') return `${v.toFixed(1)}%`
  if (unit === 'W') return `${v.toFixed(2)} W`
  if (unit === '°C') return `${v.toFixed(1)} °C`
  return `${v.toFixed(1)} ${unit || ''}`.trim()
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
    this._onTick = (ev) => this._handleTick(ev.detail)
    window.addEventListener('vyview:tick', this._onTick)
    this._load()
  }

  disconnectedCallback() {
    // Defer teardown to a microtask so DOM moves never destroy an active uPlot canvas.
    queueMicrotask(() => {
      if (this.isConnected) return
      window.removeEventListener('vyview:tick', this._onTick)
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
    try {
      const resp = await fetch(`/api/series?metric=${encodeURIComponent(metric)}&range=${encodeURIComponent(range)}`, {
        headers: { Accept: 'application/json' },
      })
      if (!resp.ok) return
      const payload = await resp.json()
      if (!this.isConnected) return
      this._initChart(payload)
    } catch {
      // Keep server-rendered SVG fallback visible if fetch fails.
    }
  }

  _initChart(payload) {
    this._meta = payload
    const unit = payload.unit || this.dataset.unit || ''
    const mode = payload.mode || this.dataset.mode || 'line'
    const ts = Array.isArray(payload.timestamps) ? payload.timestamps.slice() : []
    const vals = Array.isArray(payload.values) ? payload.values.map((arr) => arr.slice()) : []
    if (vals.length === 0) return

    const isBtop = mode === 'btop' || mode === 'mirrored'
    if (isBtop && vals.length >= 2) {
      vals[1] = vals[1].map((v) => (v == null ? null : -Math.abs(v)))
    }
    this._data = [ts, ...vals]

    this.innerHTML = ''
    const header = document.createElement('div')
    header.className = 'vy-chart-bar'
    const readout = document.createElement('div')
    readout.className = 'vy-chart-readout mono'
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
        a.textContent = fmt.toUpperCase()
        a.title = `Export ${expMetric} (${expRange}) as ${fmt.toUpperCase()}`
        actions.append(a)
      }
    }
    header.append(readout, actions)

    const host = document.createElement('div')
    host.className = 'vy-chart-canvas'
    this.append(header, host)
    this._readout = readout
    this._resetBtn = resetBtn

    const gridColor = cssVar('--chart-grid', '#22304d')
    const axisColor = cssVar('--chart-axis', '#93a1b8')
    const seriesMeta = payload.series || []
    const defaultTokens = ['--chart-1', '--chart-2', '--chart-3', '--chart-4', '--chart-5']

    const seriesOpts = [
      {
        label: 'Time',
        value: (_u, raw) => {
          if (raw == null) return '—'
          return new Date(raw * 1000).toLocaleTimeString([], { hour12: false })
        },
      },
    ]

    for (let i = 0; i < vals.length; i++) {
      const sm = seriesMeta[i] || {}
      const stroke = cssVar(sm.color || defaultTokens[i % defaultTokens.length], '#22d3ee')
      const showFill = i < 2 && (mode === 'dual' || isBtop || vals.length === 1)
      const sOpt = {
        label: sm.label || `Series ${i + 1}`,
        stroke,
        dash: seriesDash(sm.label || '', i),
        width: isBtop ? 1.75 : (i === 0 || vals.length <= 2 ? 2 : 1.25),
        fill: showFill ? hexToRgba(stroke, isBtop ? 0.22 : 0.16) : undefined,
        points: { show: false },
        value: (_u, raw) => formatUnit(raw, unit),
      }
      seriesOpts.push(sOpt)
    }

    const height = Number(this.dataset.height) || 220
    const width = Math.max(260, Math.floor(host.clientWidth || this.clientWidth || 640))

    const yScale = { auto: true }
    if (unit === '%') {
      yScale.auto = false
      yScale.range = [0, 100]
    } else if (isBtop) {
      yScale.range = (_u, dataMin, dataMax) => {
        const peak = Math.max(Math.abs(dataMin || 0), Math.abs(dataMax || 0), 1000)
        return [-peak * 1.15, peak * 1.15]
      }
    } else {
      yScale.range = (_u, _dataMin, dataMax) => {
        const hi = Math.max(dataMax || 0, unit === 'bps' ? 1000 : 1)
        return [0, hi * 1.15]
      }
    }

    const drawHooks = []
    if (isBtop) {
      drawHooks.push((u) => {
        const y0 = Math.round(u.valToPos(0, 'y', true)) + 0.5
        const ctx = u.ctx
        ctx.save()
        ctx.strokeStyle = cssVar('--border-strong', '#475569')
        ctx.lineWidth = 1
        ctx.beginPath()
        ctx.moveTo(u.bbox.left, y0)
        ctx.lineTo(u.bbox.left + u.bbox.width, y0)
        ctx.stroke()
        ctx.restore()
      })
    }

    const opts = {
      width,
      height,
      legend: { show: false },
      cursor: {
        drag: { x: true, y: false },
        sync: { key: 'vyview-charts' },
      },
      scales: {
        x: { time: true },
        y: yScale,
      },
      axes: [
        {
          stroke: axisColor,
          grid: { stroke: gridColor, width: 1 },
          ticks: { stroke: gridColor, width: 1 },
          font: '12px "IBM Plex Sans", sans-serif',
        },
        {
          stroke: axisColor,
          size: 56,
          grid: { stroke: gridColor, width: 1 },
          ticks: { stroke: gridColor, width: 1 },
          font: '12px "IBM Plex Sans", sans-serif',
          values: (_u, splits) => splits.map((v) => formatAxisTick(v, unit)),
        },
      ],
      series: seriesOpts,
      hooks: {
        draw: drawHooks,
        setSelect: [
          (u) => {
            if (u.select.width > 2) {
              this._zoomed = true
              this._resetBtn.hidden = false
            }
          },
        ],
        setCursor: [
          (u) => {
            this._updateReadout(u.cursor.idx)
          },
        ],
      },
    }

    this._uplot = new uPlot(opts, this._data, host)
    this._updateReadout(null)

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

  _updateReadout(idx) {
    if (!this._readout || !this._data || !this._meta) return
    const tsArr = this._data[0]
    if (!tsArr || tsArr.length === 0) {
      this._readout.textContent = 'Waiting for live samples…'
      return
    }
    const i = idx != null && idx >= 0 && idx < tsArr.length ? idx : tsArr.length - 1
    const unit = this._meta.unit || ''
    const seriesMeta = this._meta.series || []
    const defaultTokens = ['--chart-1', '--chart-2', '--chart-3', '--chart-4', '--chart-5']
    const timeStr = new Date(tsArr[i] * 1000).toLocaleTimeString([], { hour12: false })
    const time = document.createElement('span')
    time.className = 'vy-ro-time'
    time.textContent = timeStr
    const parts = [time]
    for (let s = 1; s < this._data.length; s++) {
      const sm = seriesMeta[s - 1] || {}
      const color = cssVar(sm.color || defaultTokens[(s - 1) % defaultTokens.length], '#22d3ee')
      const item = document.createElement('span')
      item.className = 'vy-ro-item'
      const swatch = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
      swatch.setAttribute('class', 'vy-ro-dot')
      swatch.setAttribute('viewBox', '0 0 24 12')
      swatch.setAttribute('aria-hidden', 'true')
      const line = document.createElementNS('http://www.w3.org/2000/svg', 'path')
      line.setAttribute('d', 'M0 6H24')
      line.setAttribute('stroke', color)
      line.setAttribute('stroke-width', '3')
      line.setAttribute('stroke-dasharray', seriesDash(sm.label || '', s - 1).join(' ') || 'none')
      swatch.append(line)
      const value = document.createElement('strong')
      value.textContent = formatUnit(this._data[s][i], unit)
      item.append(swatch, `${sm.label || `Series ${s}`}: `, value)
      parts.push(item)
    }
    this._readout.replaceChildren(...parts)
  }

  _handleTick(tick) {
    if (!tick || !tick.metrics || !this._uplot || !this._data || !this._meta) return
    const metric = this.dataset.metric
    const vals = tick.metrics[metric]
    if (!Array.isArray(vals) || vals.length === 0) return

    const ts = Number(tick.ts)
    if (!Number.isFinite(ts)) return

    const tsArr = this._data[0]
    if (tsArr.length > 0 && ts <= tsArr[tsArr.length - 1]) return

    const mode = this._meta.mode || this.dataset.mode || 'line'
    const isBtop = mode === 'btop' || mode === 'mirrored'
    tsArr.push(ts)
    for (let s = 1; s < this._data.length; s++) {
      let v = s - 1 < vals.length ? vals[s - 1] : null
      if (v != null && isBtop && s === 2) {
        v = -Math.abs(v)
      }
      this._data[s].push(v)
    }

    // Keep sliding window bounded in live mode (and cap historical arrays).
    const range = this.dataset.range || 'live'
    const windowSec = this._meta.windowSec || 300
    if (range === 'live') {
      const cutoff = ts - windowSec
      while (tsArr.length > 2 && tsArr[0] < cutoff) {
        tsArr.shift()
        for (let s = 1; s < this._data.length; s++) this._data[s].shift()
      }
    } else if (tsArr.length > 1200) {
      tsArr.shift()
      for (let s = 1; s < this._data.length; s++) this._data[s].shift()
    }

    if (!this._zoomed) {
      this._uplot.setData(this._data, true)
    }
    if (this._uplot.cursor.idx == null) {
      this._updateReadout(null)
    }
  }
}

if (!customElements.get('vy-chart')) {
  customElements.define('vy-chart', VyChart)
}
