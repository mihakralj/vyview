const { chromium } = require('@playwright/test')
const { appendFileSync } = require('node:fs')

async function check(url) {
  const browser = await chromium.launch({ channel: 'chrome' })
  try {
    const page = await browser.newPage()
    const target = new URL(url)
    target.searchParams.set('kit-check', Date.now())
    await page.goto(target.href, { waitUntil: 'domcontentloaded' })
    await page.waitForSelector('#rows .pro-glyph i, #rows .pro-glyph svg', { state: 'attached' })
    const styles = await page.evaluate(async () => {
      const weights = ['solid', 'regular', 'light', 'thin']
      const families = {
        classic: ['fas', 'far', 'fal', 'fat'],
        duotone: ['fad', 'fadr', 'fadl', 'fadt'],
        sharp: ['fass', 'fasr', 'fasl', 'fast'],
        'sharp-duotone': ['fasds', 'fasdr', 'fasdl', 'fasdt'],
      }
      const columns = []
      for (const [family, prefixes] of Object.entries(families)) {
        for (const [n, prefix] of prefixes.entries()) {
          const weight = weights[n]
          const head = document.querySelector(`#columns th[data-family="${family}"][data-weight="${weight}"]`)
          if (!head) throw new Error(`Missing column: ${family} ${weight}`)
          const boxes = [...document.querySelectorAll(`#rows td:nth-child(${head.cellIndex + 1}) .pro-glyph`)]
          if (boxes.length !== 260) throw new Error(`Expected 260 previews for ${family} ${weight}`)
          columns.push({ boxes, family, weight, prefix })
        }
      }
      function rendered(box, family, weight, prefix) {
        const svg = box.querySelector(`svg[data-prefix="${prefix}"]`)
        if (svg?.querySelector('path[d]') && svg.getBoundingClientRect().width > 0) return true
        const icon = box.querySelector('i')
        if (!icon) return false
        const css = getComputedStyle(icon, '::before')
        const font = css.fontFamily.split(',')[0].replace(/["']/g, '').toLowerCase()
        const numeric = { solid: '900', regular: '400', light: '300', thin: '100' }[weight]
        if (!font.includes('font awesome') || font.includes('sharp') !== family.includes('sharp') ||
            font.includes('duotone') !== family.includes('duotone') || css.fontWeight !== numeric ||
            !css.content || /^(none|normal|"")$/.test(css.content)) return false
        return [...document.fonts].some(face => face.status === 'loaded' &&
          face.family.replace(/["']/g, '').toLowerCase() === font &&
          (face.weight === numeric || (numeric === '400' && face.weight === 'normal')))
      }
      const deadline = Date.now() + 45000
      let styles
      do {
        styles = columns.map(({ boxes, family, weight, prefix }) => ({
          name: `${family} ${weight}`, rendered: boxes.filter(box => rendered(box, family, weight, prefix)).length,
        }))
        if (styles.every(s => s.rendered === 260)) break
        await new Promise(resolve => setTimeout(resolve, 750))
      } while (Date.now() < deadline)
      return styles
    })
    const inline = styles.reduce((sum, s) => sum + s.rendered, 0)
    const report = [
      `Rendered ${styles.filter(s => s.rendered === 260).length}/16 complete Kit columns; ${inline}/4160 inline Pro previews.`,
      '', '| Style | Slots rendered |', '| --- | --- |',
      ...styles.map(s => `| ${s.name} | ${s.rendered}/260 |`), '',
    ].join('\n')
    console.log(report)
    if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, report)
    if (inline !== 4160) throw new Error('Some published Pro previews did not render')
  } finally {
    await browser.close()
  }
}

check(process.argv[2]).catch(error => { console.error(error); process.exitCode = 1 })
