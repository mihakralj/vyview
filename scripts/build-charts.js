const esbuild = require('esbuild')
const fs = require('node:fs')
const path = require('node:path')

const root = path.resolve(__dirname, '..')
const outDir = path.join(root, 'internal', 'demo', 'assets')

async function main() {
  await esbuild.build({
    entryPoints: [path.join(root, 'frontend', 'vy-chart.js')],
    bundle: true,
    minify: true,
    format: 'iife',
    target: ['es2022'],
    outfile: path.join(outDir, 'vy-chart.js'),
  })
  fs.copyFileSync(
    path.join(root, 'node_modules', 'uplot', 'dist', 'uPlot.min.css'),
    path.join(outDir, 'uplot.css'),
  )
  const jsStat = fs.statSync(path.join(outDir, 'vy-chart.js'))
  const cssStat = fs.statSync(path.join(outDir, 'uplot.css'))
  console.log(`Built vy-chart.js (${(jsStat.size / 1024).toFixed(1)} KB) + uplot.css (${(cssStat.size / 1024).toFixed(1)} KB)`)
}

main().catch((err) => {
  console.error(err)
  process.exit(1)
})
