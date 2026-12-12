#!/usr/bin/env node
const fs = require('node:fs')
const path = require('node:path')

const root = path.resolve(__dirname, '..')
const carbon = path.dirname(require.resolve('@carbon/icons/package.json'))
const { version } = require('@carbon/icons/package.json')

const manifest = {
  'icon-router': 'router',
  'icon-overview': 'dashboard',
  'icon-health': 'activity',
  'icon-ethernet': 'network--3',
  'icon-internet': 'earth',
  'icon-clients': 'network--4',
  'icon-routing': 'flow--connection',
  'icon-firewall': 'firewall',
  'icon-connections': 'arrows--horizontal',
  'icon-vpn': 'locked',
  'icon-qos': 'settings--adjust',
  'icon-topology': 'network--enterprise',
  'icon-services': 'bare-metal-server',
  'icon-acceleration': 'chip',
  'icon-configuration': 'compare',
  'icon-logs': 'list',
  'icon-diagnostics': 'network--admin-control',
  'icon-settings': 'settings',
  'icon-logout': 'logout',
  'icon-link': 'link',
  'icon-vlan': 'layers',
  'icon-plug': 'plug',
  'icon-bridge': 'connect',
  'icon-shield': 'security',
  'icon-refresh': 'renew',
  'icon-sidebar-collapse': 'side-panel--close',
  'icon-sidebar-expand': 'side-panel--open',
  'icon-copy': 'copy',
  'icon-status-ok': 'checkmark--outline',
  'icon-status-warning': 'warning--alt',
  'icon-status-critical': 'error--outline',
  'icon-status-unknown': 'help',
  'icon-status-info': 'information',
}

if (process.argv.length > 2) throw new Error('Usage: node scripts/build-icons.js')

const lines = [
  '{{define "icons-sprite"}}',
  `<!-- Generated from @carbon/icons ${version}. Copyright IBM Corp. 2016, 2023. Apache-2.0; see /assets/CARBON-LICENSE.txt. -->`,
  '<svg class="icon-sprite" aria-hidden="true" focusable="false">',
]
for (const [id, name] of Object.entries(manifest)) {
  const raw = fs.readFileSync(path.join(carbon, 'svg/32', `${name}.svg`), 'utf8')
  const svg = raw.match(/<svg\b[^>]*viewBox="([^"]+)"[^>]*>([\s\S]*?)<\/svg>/)
  if (!svg) throw new Error(`Missing SVG viewBox or content: ${name}`)
  lines.push(`  <symbol id="${id}" viewBox="${svg[1]}" fill="currentColor">${svg[2]}</symbol>`)
}
lines.push('</svg>', '{{end}}', '')
fs.writeFileSync(path.join(root, 'internal/demo/templates/icons.html'), lines.join('\n'))
fs.copyFileSync(path.join(carbon, 'LICENSE'), path.join(root, 'internal/demo/assets/CARBON-LICENSE.txt'))
console.log(`Built ${Object.keys(manifest).length} Carbon SVG symbols and license notice.`)
