export async function api(path, options = {}) {
  const { body, headers, ...rest } = options
  const response = await fetch('/api/v1' + path, {
    credentials: 'same-origin',
    ...rest,
    headers: {
      'X-WebTerm-Request': '1',
      ...(body && !(body instanceof FormData) ? { 'Content-Type': 'application/json' } : {}),
      ...headers,
    },
    body: body instanceof FormData ? body : body ? JSON.stringify(body) : undefined,
  })
  if (!response.ok) {
    let message = `请求失败 (${response.status})`
    let code = ''
    let challenge
    try {
      const payload = await response.json()
      message = payload.error?.message || message
      code = payload.error?.code || ''
      challenge = payload.challenge
    } catch { /* non-JSON response */ }
    const error = new Error(message)
    error.code = code
    error.status = response.status
    if (challenge) error.challenge = challenge
    throw error
  }
  if (response.status === 204) return null
  return response.json()
}

export function formatBytes(value) {
  if (value == null || !Number.isFinite(Number(value))) return '--'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let number = Number(value)
  let index = 0
  while (number >= 1024 && index < units.length - 1) { number /= 1024; index++ }
  return `${number < 10 && index > 0 ? number.toFixed(1) : Math.round(number)} ${units[index]}`
}

// formatRate 把「字节/秒」格式化为速率文案。零值返回 '-'，避免界面上
// 出现大量无意义的 0 B/s。
export function formatRate(value) {
  const rate = Number(value || 0)
  if (!Number.isFinite(rate) || rate <= 0) return '-'
  if (rate < 1024) return `${Math.round(rate)} B/s`
  return `${formatBytes(rate)}/s`
}

export function formatUptime(value) {  const seconds = Number(value)
  if (!Number.isFinite(seconds) || seconds < 0) return '--'
  const days = Math.floor(seconds / 86400)
  const hours = Math.floor((seconds % 86400) / 3600)
  const minutes = Math.floor((seconds % 3600) / 60)
  if (days) return `${days} 天 ${hours} 小时`
  if (hours) return `${hours} 小时 ${minutes} 分钟`
  return `${minutes} 分钟`
}

export function formatTime(unixSeconds) {
  if (!unixSeconds) return '--'
  return new Date(unixSeconds * 1000).toLocaleString('zh-CN', { hour12: false })
}

export function formatClock(unixSeconds) {
  if (!unixSeconds) return '--'
  return new Date(unixSeconds * 1000).toLocaleTimeString('zh-CN', { hour12: false })
}

export function timeAgo(ts) {
  const diff = Math.floor((Date.now() - ts) / 1000)
  if (diff < 5) return '刚刚'
  if (diff < 60) return `${diff} 秒前`
  if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`
  if (diff < 86400) return `${Math.floor(diff / 3600)} 小时前`
  return new Date(ts).toLocaleString('zh-CN', { hour12: false })
}
