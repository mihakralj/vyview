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
        sharp: ['fass', 'fasr', 'fasl', 'fast'],
      }
      const columns = [...document.querySelectorAll('#columns th[data-family]')].map(head => {
        const { family, weight } = head.dataset
        const prefix = families[family]?.[weights.indexOf(weight)]
        if (!prefix) throw new Error(`Unknown Pro style: ${family} ${weight}`)
        const boxes = [...document.querySelectorAll(`#rows td:nth-child(${head.cellIndex + 1}) .pro-glyph`)]
        if (boxes.length !== 260) throw new Error(`Expected 260 previews for ${family} ${weight}`)
        return { boxes, family, weight, prefix }
      })
      const expected = Object.values(families).flat()
      const prefixes = columns.map(column => column.prefix)
      if (prefixes.length !== expected.length || expected.some(prefix => !prefixes.includes(prefix))) {
        throw new Error(`Expected one Pro column per Kit style (${expected.join(', ')}); found ${prefixes.join(', ')}`)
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
            font.includes('duotone') || css.fontWeight !== numeric ||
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
    const expected = styles.length * 260
    const report = [
      `Rendered ${styles.filter(s => s.rendered === 260).length}/${styles.length} complete Kit columns; ${inline}/${expected} inline Pro previews.`,
      '', '| Style | Slots rendered |', '| --- | --- |',
      ...styles.map(s => `| ${s.name} | ${s.rendered}/260 |`), '',
    ].join('\n')
    console.log(report)
    if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, report)
    if (inline !== expected) throw new Error('Some published Pro previews did not render')
  } finally {
    await browser.close()
  }
}

check(process.argv[2]).catch(error => { console.error(error); process.exitCode = 1 })
