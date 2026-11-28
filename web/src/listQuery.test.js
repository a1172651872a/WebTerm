import test from 'node:test'
import assert from 'node:assert/strict'
import { indexedRows, queryList, virtualRange } from './listQuery.js'

test('file query keeps directories first and sorts numeric names without mutating input', () => {
  const items = [{ name: 'file10', directory: false }, { name: '.secret', directory: false }, { name: 'file2', directory: false }, { name: 'dir', directory: true }]
  assert.deepEqual(queryList(items, { kind: 'files', sort: 'name' }).rows, [3, 2, 0])
  assert.deepEqual(queryList(items, { kind: 'files', search: 'secret', showHidden: true }).rows, [1])
  assert.equal(items[0].name, 'file10')
})

test('process tree handles absent parents, collapsed branches, and cycles', () => {
  const items = [
    { pid: 1, ppid: 0, name: 'root', user: 'root', cpu: 1 },
    { pid: 2, ppid: 1, name: 'child', user: 'user', cpu: 2 },
    { pid: 3, ppid: 2, name: 'grandchild', user: 'user', cpu: 3 },
    { pid: 4, ppid: 5, name: 'cycle1', user: 'root', cpu: 4 },
    { pid: 5, ppid: 4, name: 'cycle2', user: 'root', cpu: 5 },
  ]
  const options = { kind: 'processes', sort: 'cpu', tree: true, collapsed: [1] }
  const result = queryList(items, options)
  assert.equal(result.count, 5)
  assert.deepEqual(result.rows.map(row => items[row.index].pid), [1, 5, 4])
  assert.deepEqual(queryList(items, { ...options, collapsed: [], userFilter: 'user' }).rows.map(row => items[row.index].pid), [2, 3])
})

test('large and deeply nested process trees use iterative traversal', () => {
  const items = Array.from({ length: 20000 }, (_, index) => ({ pid: index + 1, ppid: index, name: 'worker', user: 'root', cpu: index }))
  const result = queryList(items, { kind: 'processes', tree: true, sort: 'cpu' })
  assert.equal(result.rows.length, 20000)
  assert.equal(result.rows.at(-1).depth, 12)
})

test('virtual range clamps stale scrolling after shrink and aligns grid rows', () => {
  const options = { rowHeight: 50, columns: 1, overscan: 8, viewportHeight: 500, scrollTop: 90000 }
  const table = virtualRange(120, options)
  assert(table.start < table.end && table.end === 120)
  assert.equal(table.top + (table.end - table.start) * 50 + table.bottom, 6000)
  const grid = virtualRange(2001, { ...options, columns: 4 })
  assert.equal(grid.start % 4, 0)
  assert.equal(grid.top + Math.ceil((grid.end - grid.start) / 4) * 50 + grid.bottom, Math.ceil(2001 / 4) * 50)
})

test('network filtering uses peer IPs and preserves partial totals and independent directions', () => {
  const items = [
    { id: 'tcp|2', name: 'web', port: 443, connections: 2, upload_rate: 0, download_rate: 100, upload_available: false, download_available: true, peers: [{ remote: '203.0.113.42' }] },
    { id: 'tcp|1', name: 'ssh', port: 22, connections: 3, upload_rate: 50, download_rate: 0, upload_available: true, download_available: false },
    { id: 'tcp|3', name: 'idle', port: 80, connections: 0, upload_available: false, download_available: false },
  ]
  const all = queryList(items, { kind: 'network', sort: 'connections' })
  assert.deepEqual(all.rows, [1, 0, 2])
  assert.deepEqual(all.totals, { up: 50, down: 100, conns: 5, upAvailable: true, downAvailable: true, upPartial: true, downPartial: true })
  const filtered = queryList(items, { kind: 'network', search: '  203.0.113.42  ', sort: 'port' })
  assert.deepEqual(filtered.rows, [0])
  assert.equal(filtered.showUpload, false)
  assert.equal(filtered.showDownload, true)
  assert.equal(filtered.totals.conns, 2)
  assert.deepEqual(queryList(items, { kind: 'network', sort: 'port', sortAsc: true, limit: 2 }).rows, [1, 2])
  assert.equal(all.count, 3)
  assert.equal(items[0].name, 'web')
})

test('peer rates sort with stable ties and independent upload/download availability', () => {
  const items = [{ id: 'b', upload_rate: 5, download_rate: 0 }, { id: 'a', upload_rate: 5, download_rate: 0 }]
  const result = queryList(items, { kind: 'peers', sort: 'upload_rate' })
  assert.deepEqual(result.rows, [1, 0])
  assert.equal(result.showUpload, true)
  assert.equal(result.showDownload, false)
})

test('indexed process rows resolve only the viewport instead of copying the whole tree', () => {
  let reads = 0
  const processes = Array.from({ length: 20000 }, (_, index) => ({ pid: index + 1 }))
  const source = new Proxy(processes, { get(target, key) { if (/^\d+$/.test(String(key))) reads++; return target[key] } })
  const view = indexedRows(source, processes.map((_, index) => ({ index, depth: index % 12, hasChildren: true, collapsed: false })))
  assert.equal(view.length, 20000)
  assert.equal(reads, 0)
  const visible = view.slice(12000, 12040)
  assert.equal(reads, 40)
  assert.equal(visible[0].pid, 12001)
  assert.equal(visible[0].hasChildren, true)
  assert.equal(processes[12000].depth, undefined)
})
