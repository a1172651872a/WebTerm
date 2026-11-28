import { networkDirectionAvailable, networkRowKey } from './networkData.js'

// Virtual tables resolve only the visible indices. In particular, process
// trees must not copy thousands of process objects on the main thread.
export function indexedRows(source, rows = []) {
  const get = entry => typeof entry === 'number' ? source[entry] : { ...source[entry.index], depth: entry.depth, hasChildren: entry.hasChildren, collapsed: entry.collapsed }
  return {
    length: rows.length,
    slice(start = 0, end = rows.length) { return rows.slice(start, end).map(get) },
    map(callback) { return rows.map((entry, index) => callback(get(entry), index)) },
    every(callback) { return rows.every((entry, index) => callback(get(entry), index)) },
  }
}

export const emptyNetworkTotals = { up: 0, down: 0, conns: 0, upAvailable: false, downAvailable: false, upPartial: false, downPartial: false }

export function queryList(items, options) {
  const network = options.kind === 'network', peers = options.kind === 'peers'
  const search = String(options.search || '').toLowerCase().trim()
  const rows = []
  const users = new Set()
  const collator = options.kind === 'files' ? new Intl.Collator('zh-CN', { numeric: true }) : null
  const totals = { ...emptyNetworkTotals }
  let showUpload = false, showDownload = false
  for (let index = 0; index < items.length; index++) {
    const item = items[index]
    if (network || peers) {
      if (search && ![item.pid, item.name, item.port, item.proto, item.local_ip, item.state, ...(item.peers || []).map(peer => peer.remote)].join(' ').toLowerCase().includes(search)) continue
      showUpload ||= networkDirectionAvailable(item, 'upload')
      showDownload ||= networkDirectionAvailable(item, 'download')
      if (network) {
        totals.up += Number(item.upload_rate || 0)
        totals.down += Number(item.download_rate || 0)
        totals.conns += Number(item.connections || 0)
        totals.upAvailable ||= item.connections > 0 && item.upload_available !== false
        totals.downAvailable ||= item.connections > 0 && item.download_available !== false
        totals.upPartial ||= item.connections > 0 && (item.upload_partial || item.upload_available === false)
        totals.downPartial ||= item.connections > 0 && (item.download_partial || item.download_available === false)
      }
    } else if (options.kind === 'processes') {
      users.add(item.user)
      if (options.userFilter && item.user !== options.userFilter) continue
      if (!`${item.pid} ${item.user} ${item.name} ${item.command}`.toLowerCase().includes(search)) continue
    } else {
      if (!options.showHidden && item.name.startsWith('.')) continue
      if (!item.name.toLowerCase().includes(search)) continue
    }
    rows.push(index)
  }
  rows.sort((left, right) => {
    const a = items[left], b = items[right]
    if (network || peers) {
      const field = options.sort === 'upload' ? 'upload_rate' : options.sort === 'download' ? 'download_rate' : options.sort
      const delta = Number(a[field] || 0) - Number(b[field] || 0)
      const tie = peers ? String(a.id).localeCompare(String(b.id)) : options.portTie ? Number(a.port || 0) - Number(b.port || 0) : networkRowKey(a).localeCompare(networkRowKey(b))
      return delta * (options.sortAsc ? 1 : -1) || tie
    }
    if (options.kind === 'processes') return Number(b[options.sort] || 0) - Number(a[options.sort] || 0) || Number(a.pid) - Number(b.pid)
    if (a.directory !== b.directory) return Number(b.directory) - Number(a.directory)
    if (options.sort === 'size' || options.sort === 'modified') return Number(b[options.sort] || 0) - Number(a[options.sort] || 0) || collator.compare(a.name, b.name)
    return collator.compare(a.name, b.name)
  })
  const count = rows.length
  if (network || peers) return { rows: options.limit ? rows.slice(0, options.limit) : rows, count, totals, showUpload, showDownload }
  if (options.kind !== 'processes' || !options.tree) return { rows: options.limit ? rows.slice(0, options.limit) : rows, count, users: [...users] }

  const children = new Map(), byPID = new Map(), seen = new Set(), collapsed = new Set(options.collapsed || [])
  for (const index of rows) {
    const process = items[index], parent = Number(process.ppid)
    byPID.set(Number(process.pid), index)
    if (!children.has(parent)) children.set(parent, [])
    children.get(parent).push(index)
  }
  const ordered = []
  const visit = root => {
    const stack = [{ index: root, depth: 0 }]
    while (stack.length) {
      const entry = stack.pop(), process = items[entry.index], pid = Number(process.pid)
      if (seen.has(pid)) continue
      seen.add(pid)
      const kids = children.get(pid) || [], isCollapsed = collapsed.has(process.pid)
      ordered.push({ ...entry, hasChildren: !!kids.length, collapsed: isCollapsed })
      if (isCollapsed) {
        // Mark descendants too, so the cycle fallback cannot show hidden rows.
        const hidden = [...kids]
        while (hidden.length) {
          const childPID = Number(items[hidden.pop()].pid)
          if (seen.has(childPID)) continue
          seen.add(childPID)
          hidden.push(...(children.get(childPID) || []))
        }
      } else {
        for (let i = kids.length - 1; i >= 0; i--) stack.push({ index: kids[i], depth: Math.min(12, entry.depth + 1) })
      }
    }
  }
  for (const index of rows) if (!byPID.has(Number(items[index].ppid))) visit(index)
  for (const index of rows) visit(index)
  return { rows: ordered, count, users: [...users] }
}

export function virtualRange(count, { rowHeight, columns = 1, overscan, scrollTop, viewportHeight, offset = 0 }) {
  const rowCount = Math.ceil(count / columns)
  const visibleCount = Math.max(1, Math.ceil(viewportHeight / rowHeight))
  const first = Math.min(Math.max(0, rowCount - visibleCount), Math.max(0, Math.floor((scrollTop - offset) / rowHeight)))
  const startRow = Math.max(0, first - overscan)
  const endRow = Math.min(rowCount, first + visibleCount + overscan)
  return { start: startRow * columns, end: Math.min(count, endRow * columns), top: startRow * rowHeight, bottom: (rowCount - endRow) * rowHeight }
}
