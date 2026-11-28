import { formatBytes, formatRate } from './api'

export { networkRowKey, networkDirectionAvailable } from './networkData.js'

export function networkRate(value, available = true, partial = false) {
  if (available === false) return '不可采集'
  if (value == null || !Number.isFinite(Number(value))) return '--'
  return (partial ? '≥' : '') + (Number(value) > 0 ? formatRate(value) : '0 B/s')
}

export function networkBytes(value, available = true, partial = false) {
  return available === false ? '不可采集' : (partial ? '≥' : '') + formatBytes(value)
}

export function networkFreshness(stream = {}, now = Date.now()) {
  const at = Number(stream.value?.captured_at || 0)
  const seconds = at ? Math.max(0, Math.floor((now - at) / 1000)) : null
  const retrying = !!stream.error || stream.value?.stale || stream.status === 'reconnecting'
  const stale = retrying || (seconds != null && seconds > 3)
  return {
    at,
    seconds,
    stale,
    label: !stream.value
      ? (retrying ? '连接中 · 自动重试' : '采集中')
      : stale
        ? `${seconds == null ? '' : `${seconds} 秒前更新 · `}重连中`
        : '实时 · 每秒更新',
  }
}

export function peerLocation(address) {
  const ip = String(address || '').replace(/^::ffff:/i, '')
  if (!ip) return '未知'
  if (ip === '::1' || ip.startsWith('127.') || ip === '0.0.0.0' || ip === '::') return '本机回环'
  if (/^10\./.test(ip)) return '内网 · 10/8'
  if (/^192\.168\./.test(ip)) return '内网 · 192.168/16'
  if (/^172\.(1[6-9]|2\d|3[01])\./.test(ip)) return '内网 · 172.16/12'
  if (/^169\.254\./.test(ip)) return '链路本地'
  if (/^f[cd]/i.test(ip)) return '内网 · IPv6'
  if (/^fe80/i.test(ip)) return '链路本地 · IPv6'
  return '公网'
}
