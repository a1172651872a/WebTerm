import assert from 'node:assert/strict'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { gzipSync } from 'node:zlib'

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const args = process.argv.slice(2)
assert(args.length === 0 || (args.length === 2 && args[0] === '--dist'), 'Usage: check-frontend-size.mjs [--dist directory]')
const dist = args.length ? path.resolve(root, args[1]) : path.join(root, 'web/dist')
const manifest = JSON.parse(fs.readFileSync(path.join(dist, '.vite/manifest.json'), 'utf8'))
const entries = Object.keys(manifest).filter(key => manifest[key].isEntry)
assert(entries.length, 'Build manifest has no entry modules')
const seen = new Set(), files = new Map()
function visit(key) {
  if (seen.has(key)) return
  seen.add(key)
  const chunk = manifest[key]
  assert(chunk, `Missing static import ${key}`)
  if (chunk.file.endsWith('.js')) files.set(chunk.file, gzipSync(fs.readFileSync(path.join(dist, chunk.file))).length)
  for (const dependency of chunk.imports || []) visit(dependency)
}
for (const key of entries) visit(key)
const size = [...files.values()].reduce((total, bytes) => total + bytes, 0), limit = 300 * 1024
console.log(`Initial JavaScript including static imports: ${(size / 1024).toFixed(1)} KiB gzip; limit ${limit / 1024} KiB`)
assert(size <= limit, 'Initial JavaScript exceeds the 300 KiB gzip budget')
