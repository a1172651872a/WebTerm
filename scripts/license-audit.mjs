import fs from 'node:fs'
import path from 'node:path'
import crypto from 'node:crypto'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import { execFileSync } from 'node:child_process'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const args = process.argv.slice(2)
const npmOnly = args.includes('--npm-only'), goOnly = args.includes('--go-only')
const argument = name => args.includes(name) ? args[args.indexOf(name) + 1] : undefined
const outputDir = argument('--output') ? path.resolve(argument('--output')) : null
const goBinary = argument('--go') || process.env.GO_BINARY || 'go'
const allowed = new Set(['MIT', 'BSD-2-Clause', 'BSD-3-Clause', 'Apache-2.0', 'ISC', '0BSD', 'Unicode-DFS-2016', 'Unicode-3.0', 'OFL-1.1', 'CC0-1.0', 'Unlicense'])
const buildAllowed = new Set([...allowed, 'MPL-2.0', 'CC-BY-3.0'])
const violations = [], report = { npm: [], go: [] }
if (outputDir) fs.mkdirSync(outputDir, { recursive: true })

function licenseFiles(dir, recursive = false) {
  const result = []
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    if (entry.isFile() && !/\.(go|js|ts|json)$/i.test(entry.name) && /^(licen[sc]e|copying|notice|thirdpartynotices)([.\-_]|$)/i.test(entry.name)) result.push(path.join(dir, entry.name))
    else if (recursive && entry.isDirectory() && !['.git', 'testdata', 'vendor', 'node_modules'].includes(entry.name)) result.push(...licenseFiles(path.join(dir, entry.name), true))
  }
  return result
}

function copyTexts(files, from, target) {
  for (const file of files) {
    const destination = path.join(target, path.relative(from, file))
    fs.mkdirSync(path.dirname(destination), { recursive: true })
    if (fs.existsSync(destination)) fs.chmodSync(destination, 0o644)
    fs.copyFileSync(file, destination)
    fs.chmodSync(destination, 0o644)
  }
}

if (!goOnly) {
  const require = createRequire(path.join(root, 'web', 'package.json'))
  const parse = require('spdx-expression-parse')
  const lock = JSON.parse(fs.readFileSync(path.join(root, 'web', 'package-lock.json'), 'utf8'))
  function select(node, permits) {
    if (node.license) return !node.plus && !node.exception && permits.has(node.license) ? [node.license] : null
    const left = select(node.left, permits), right = select(node.right, permits)
    return node.conjunction === 'or' ? (left || right) : left && right ? [...left, ...right] : null
  }
  for (const [relative, meta] of Object.entries(lock.packages || {})) {
    if (!relative) continue
    const dir = path.join(root, 'web', relative)
    const installed = fs.existsSync(path.join(dir, 'package.json'))
    const pkg = installed ? JSON.parse(fs.readFileSync(path.join(dir, 'package.json'), 'utf8')) : meta
    const name = pkg.name || relative.replace(/^.*node_modules\//, '')
    const expression = String(pkg.license || meta.license || '').replace(/^Apache 2\.0$/, 'Apache-2.0')
    let selected
    try { selected = select(parse(expression), meta.dev ? buildAllowed : allowed) } catch { /* unknown syntax fails below */ }
    if (!selected) violations.push(`${name}@${meta.version}: unapproved or unknown license ${expression || '(missing)'}`)
    const files = installed ? licenseFiles(dir) : []
    if (installed && !meta.dev && !files.length) violations.push(`${name}: runtime dependency has no license/notice text`)
    report.npm.push({ name, version: meta.version, license: expression, selected, buildOnly: !!meta.dev, installed, files: files.map(file => path.relative(dir, file).replaceAll('\\', '/')) })
    if (outputDir && installed && !meta.dev) copyTexts(files, dir, path.join(outputDir, 'npm', name))
  }
  console.log(`npm: checked ${report.npm.length} direct/transitive lockfile dependencies; ${report.npm.filter(pkg => pkg.installed).length} installed on this platform.`)
}

if (!npmOnly) {
  const policy = JSON.parse(fs.readFileSync(path.join(root, 'scripts', 'go-license-policy.json'), 'utf8'))
  const modules = new Map()
  // Resolve every runtime dependency for both release architectures and the
  // supported Agent platforms. Missing Go or a failed resolution is fatal.
  for (const platform of ['linux', 'windows', 'darwin']) {
    for (const arch of ['amd64', 'arm64']) {
      const output = execFileSync(goBinary, ['list', '-deps', '-f', '{{if .Module}}{{.Module.Path}}|{{.Module.Version}}|{{.Module.Dir}}{{end}}', './cmd/webterm', './cmd/agent'], { cwd: root, env: { ...process.env, CGO_ENABLED: '0', GOOS: platform, GOARCH: arch }, encoding: 'utf8', timeout: 90000 })
      for (const line of output.split(/\r?\n/).filter(Boolean)) {
        const [name, version, dir] = line.split('|')
        if (name !== 'webterm') modules.set(name, { name, version, dir })
      }
    }
  }
  for (const module of modules.values()) {
    const files = licenseFiles(module.dir, true), entries = []
    if (!files.length) violations.push(`${module.name}: no license text found`)
    for (const file of files) {
      const sha256 = crypto.createHash('sha256').update(fs.readFileSync(file)).digest('hex')
      const reviewed = policy.files[sha256]
      if (!reviewed || !reviewed.licenses.every(license => allowed.has(license))) violations.push(`${module.name}: unreviewed license text ${path.relative(module.dir, file)} (${sha256})`)
      entries.push({ file: path.relative(module.dir, file).replaceAll('\\', '/'), sha256, licenses: reviewed?.licenses || [] })
    }
    report.go.push({ name: module.name, version: module.version, files: entries })
    if (outputDir) copyTexts(files, module.dir, path.join(outputDir, 'go', module.name))
  }
  if (outputDir) {
    const goroot = execFileSync(goBinary, ['env', 'GOROOT'], { cwd: root, encoding: 'utf8' }).trim()
    fs.copyFileSync(path.join(goroot, 'LICENSE'), path.join(outputDir, 'Go-LICENSE'))
  }
  console.log(`Go: checked actual license text hashes for ${report.go.length} runtime modules across Linux/Windows/macOS amd64/arm64.`)
}

if (violations.length) {
  console.error('License check failed:\n' + violations.map(value => ` - ${value}`).join('\n'))
  process.exit(1)
}
if (outputDir) fs.writeFileSync(path.join(outputDir, 'inventory.json'), JSON.stringify(report, null, 2) + '\n')
console.log(`License check passed (${npmOnly ? 'npm only; Go not checked' : goOnly ? 'Go only; npm not checked' : 'npm and Go'}).`)
