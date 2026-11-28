// Shared by the UI and list worker; keep this module free of browser APIs.
export function networkRowKey(row) {
  return row.id || `${row.proto}|${row.pid}|${row.name}|${row.local_ip || row.ips?.[0] || ''}|${row.port}`
}

export function networkDirectionAvailable(row = {}, direction) {
  if (row[`${direction}_available`] === true) return true
  const total = row[`total_${direction}`] ?? row[direction]
  return Number(row[`${direction}_rate`] || 0) > 0 || Number(total || 0) > 0
}
