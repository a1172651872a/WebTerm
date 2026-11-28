// 浏览器仅访问本站后端，由后端共享第三方查询缓存与限流处理。

const GEO_TIMEOUT_MS = 14000
const CACHE_TTL_MS = 24 * 60 * 60 * 1000
const RETRY_TTL_MS = 60 * 1000
const CACHE_LIMIT = 2048
const geoCache = new Map()
const pending = new Map()
const queue = []
let requests = 0

const canceled = () => new DOMException('查询已取消', 'AbortError')

function scheduleLookup(task, signal) {
  return new Promise((resolve, reject) => {
    const start = async () => {
      signal.removeEventListener('abort', abortQueued)
      requests++
      try { resolve(await task()) }
      catch (error) { reject(error) }
      finally { requests--; drainQueue() }
    }
    const abortQueued = () => {
      const index = queue.indexOf(start)
      if (index < 0) return
      queue.splice(index, 1)
      signal.removeEventListener('abort', abortQueued)
      reject(canceled())
    }
    queue.push(start)
    signal.addEventListener('abort', abortQueued, { once: true })
    if (signal.aborted) abortQueued()
    else drainQueue()
  })
}

function drainQueue() {
  while (requests < 4 && queue.length) queue.shift()()
}

function cacheInfo(ip, info, ttl) {
  if (geoCache.size >= CACHE_LIMIT && !geoCache.has(ip)) geoCache.delete(geoCache.keys().next().value)
  geoCache.set(ip, { info, expiresAt: Date.now() + ttl })
  return info
}

const COUNTRY_NAMES = {
  CN: '中国', US: '美国', JP: '日本', KR: '韩国', SG: '新加坡', HK: '中国香港',
  TW: '中国台湾', MO: '中国澳门', GB: '英国', DE: '德国', FR: '法国', RU: '俄罗斯',
  CA: '加拿大', AU: '澳大利亚', IN: '印度', NL: '荷兰', IE: '爱尔兰', BR: '巴西',
}

const REGION_NAMES = {
  'anhui sheng': '安徽省', 'beijing shi': '北京市', 'chongqing shi': '重庆市',
  'fujian sheng': '福建省', 'gansu sheng': '甘肃省', 'guangdong sheng': '广东省',
  'guangxi zhuangzu zizhiqu': '广西壮族自治区', 'guizhou sheng': '贵州省',
  'hainan sheng': '海南省', 'hebei sheng': '河北省', 'heilongjiang sheng': '黑龙江省',
  'henan sheng': '河南省', 'hong kong': '中国香港', 'hubei sheng': '湖北省',
  'hunan sheng': '湖南省', 'inner mongolia': '内蒙古自治区', 'jiangsu sheng': '江苏省',
  'jiangxi sheng': '江西省', 'jilin sheng': '吉林省', 'liaoning sheng': '辽宁省',
  'macau': '中国澳门', 'ningxia huizu zizhiqu': '宁夏回族自治区', 'qinghai sheng': '青海省',
  'shaanxi sheng': '陕西省', 'shandong sheng': '山东省', 'shanghai shi': '上海市',
  'shanxi sheng': '山西省', 'sichuan sheng': '四川省', 'taiwan': '中国台湾',
  'tianjin shi': '天津市', 'tibet autonomous region': '西藏自治区',
  'xinjiang uygur autonomous region': '新疆维吾尔自治区', 'yunnan sheng': '云南省',
  'zhejiang sheng': '浙江省',
}

const CITY_NAMES = {
  beijing: '北京市', changchun: '长春市', changsha: '长沙市', chengdu: '成都市',
  chongqing: '重庆市', dalian: '大连市', fuzhou: '福州市', guangzhou: '广州市',
  hangzhou: '杭州市', harbin: '哈尔滨市', hefei: '合肥市', jinan: '济南市',
  kunming: '昆明市', lanzhou: '兰州市', nanchang: '南昌市', nanjing: '南京市',
  nanning: '南宁市', ningbo: '宁波市', qingdao: '青岛市', shanghai: '上海市',
  shenyang: '沈阳市', shenzhen: '深圳市', shijiazhuang: '石家庄市', suzhou: '苏州市',
  taipei: '台北市', taiyuan: '太原市', tianjin: '天津市', urumqi: '乌鲁木齐市',
  wuhan: '武汉市', xiamen: '厦门市', xian: '西安市', xining: '西宁市',
  yinchuan: '银川市', zhengzhou: '郑州市',
}

function cleanIP(address) {
  let ip = String(address || '').trim()
  if (!ip) return ''
  if (ip.startsWith('[') && ip.includes(']')) ip = ip.slice(1, ip.indexOf(']'))
  ip = ip.replace(/^::ffff:/i, '').split('%')[0]
  return ip
}

function isPrivateIP(ip) {
  if (!ip) return true
  if (ip === '::1' || ip === '::' || ip.startsWith('127.') || ip === '0.0.0.0') return true
  if (/^(10\.|192\.168\.|169\.254\.)/.test(ip)) return true
  if (/^172\.(1[6-9]|2\d|3[01])\./.test(ip)) return true
  if (/^(fc|fd|fe8|fe9|fea|feb)/i.test(ip)) return true
  return false
}

function regionName(value) {
  const raw = String(value || '').trim()
  if (!raw) return ''
  const key = raw.toLowerCase()
  if (REGION_NAMES[key]) return REGION_NAMES[key]
  return raw
    .replace(/\s+sheng$/i, '省')
    .replace(/\s+shi$/i, '市')
    .replace(/\s+autonomous region$/i, '自治区')
}

function cityName(value) {
  const raw = String(value || '').trim()
  if (!raw) return ''
  return CITY_NAMES[raw.toLowerCase()] || raw
}

function providerName(connection = {}) {
  const source = [connection.isp, connection.org].filter(Boolean).join(' ')
  if (!source) return ''
  if (/china\s*unicom|unicom|联通/i.test(source)) return '中国联通'
  if (/china\s*telecom|chinanet|中国电信/i.test(source)) return '中国电信'
  if (/china\s*mobile|cmcc|cmnet|中国移动/i.test(source)) return '中国移动'
  if (/china\s*netcom|网通/i.test(source)) return '中国网通'
  if (/教育网|cernet/i.test(source)) return '中国教育网'
  return connection.isp || connection.org || ''
}

function fallbackInfo(ip, reason = '') {
  return {
    ip,
    display: reason ? `${peerLocationFallback(ip)} · 地理信息暂不可用` : peerLocationFallback(ip),
    title: reason ? `${ip} · ${reason}` : `${ip} · ${peerLocationFallback(ip)}`,
    source: 'fallback',
  }
}

function peerLocationFallback(ip) {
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

function makeInfo(ip, payload) {
  if (payload.address) {
    let display = String(payload.address).trim()
      .replace(/(^|\s)(联通|电信|移动)(?=\s|$)/g, '$1中国$2')
    if (/^(北京|天津|上海|重庆|福建|广东|广西|浙江|江苏|山东|山西|陕西|河北|河南|湖北|湖南|江西|安徽|四川|贵州|云南|海南|甘肃|青海|辽宁|吉林|黑龙江|内蒙古|宁夏|新疆|西藏)/.test(display)) display = '中国 ' + display
    return { ip, display, title: `${ip} · ${display} · 数据源：太平洋网络`, source: payload.source }
  }
  const country = COUNTRY_NAMES[String(payload.country_code || '').toUpperCase()] || payload.country || ''
  const region = regionName(payload.region)
  const city = cityName(payload.city)
  const area = region === city ? city : /[\u4e00-\u9fff]/.test(region + city) ? region + city : [region, city].filter(Boolean).join(' ')
  const place = [country, area, providerName(payload.connection)].filter(Boolean)
  const display = place.join(' ') || peerLocationFallback(ip)
  const extra = []
  if (payload.connection?.asn) extra.push(`AS${payload.connection.asn}`)
  if (payload.connection?.org && payload.connection.org !== providerName(payload.connection)) extra.push(payload.connection.org)
  if (payload.connection?.isp && payload.connection.isp !== payload.connection.org) extra.push(payload.connection.isp)
  if (payload.connection?.domain) extra.push(payload.connection.domain)
  if (payload.timezone?.id) extra.push(payload.timezone.id)
  if (payload.latitude != null && payload.longitude != null && Number.isFinite(Number(payload.latitude)) && Number.isFinite(Number(payload.longitude))) {
    extra.push(`${Number(payload.latitude).toFixed(4)}, ${Number(payload.longitude).toFixed(4)}`)
  }
  return { ip, display, title: [display, ...extra, '数据源：ipwho.is'].join(' · '), source: payload.source || 'ipwho.is' }
}

export function peerLocation(address) {
  return peerLocationFallback(cleanIP(address))
}

export function normalizePeerIP(address) {
  return cleanIP(address)
}

function subscribe(ip, request, signal) {
  return new Promise((resolve, reject) => {
    request.consumers++
    let done = false
    const finish = (apply, value) => {
      if (done) return
      done = true
      signal?.removeEventListener('abort', abort)
      request.consumers--
      if (!request.consumers && !request.settled) {
        if (pending.get(ip) === request) pending.delete(ip)
        request.controller.abort()
      }
      apply(value)
    }
    const abort = () => finish(reject, canceled())
    signal?.addEventListener('abort', abort, { once: true })
    request.promise.then(value => finish(resolve, value), error => finish(reject, error))
    if (signal?.aborted) abort()
  })
}

export async function lookupPeerGeo(address, { signal } = {}) {
  if (signal?.aborted) throw canceled()
  const ip = cleanIP(address)
  if (!ip) return fallbackInfo(ip)
  if (isPrivateIP(ip)) return fallbackInfo(ip)
  const cached = geoCache.get(ip)
  if (cached && cached.expiresAt > Date.now()) return cached.info
  if (pending.has(ip)) return subscribe(ip, pending.get(ip), signal)

  const controller = new AbortController()
  const request = { controller, consumers: 0, settled: false, promise: null }
  request.promise = scheduleLookup(async () => {
    let timedOut = false
    const timer = setTimeout(() => { timedOut = true; controller.abort() }, GEO_TIMEOUT_MS)
    try {
      const response = await fetch(`/api/v1/network/geo?ip=${encodeURIComponent(ip)}`, { signal: controller.signal, credentials: 'same-origin' })
      if (!response.ok) throw new Error(response.status === 502 ? '归属服务暂时不可用，自动重试中' : `请求失败 (${response.status})`)
      const payload = await response.json()
      if (controller.signal.aborted && !timedOut) throw canceled()
      if (!payload?.success) throw new Error(payload?.message || '查询失败')
      const info = makeInfo(ip, payload)
      return cacheInfo(ip, info, CACHE_TTL_MS)
    } catch (error) {
      if (controller.signal.aborted && !timedOut) throw canceled()
      return cacheInfo(ip, cached?.info?.source !== 'fallback' && cached?.info ? cached.info : fallbackInfo(ip, error?.name === 'AbortError' ? '查询超时，自动重试中' : error.message || '查询失败'), RETRY_TTL_MS)
    } finally {
      clearTimeout(timer)
    }
  }, controller.signal).finally(() => {
    request.settled = true
    if (pending.get(ip) === request) pending.delete(ip)
  })
  pending.set(ip, request)
  return subscribe(ip, request, signal)
}
