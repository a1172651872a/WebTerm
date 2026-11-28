import assert from 'node:assert/strict'
import { test } from 'node:test'

let moduleID = 0
const freshModule = () => import(`./peerGeo.js?test=${++moduleID}`)

test('geo uses the local API and shares cached queries', async t => {
  const { lookupPeerGeo } = await freshModule()
  let calls = 0
  t.mock.method(globalThis, 'fetch', async url => {
    calls++
    assert.equal(url, '/api/v1/network/geo?ip=220.200.25.232')
    return { ok: true, json: async () => ({ success: true, country_code: 'CN', region: 'Fujian Sheng', city: 'Fuzhou', connection: { isp: 'China Unicom', asn: 4837 }, source: 'ipwho.is' }) }
  })
  const values = await Promise.all([lookupPeerGeo('220.200.25.232'), lookupPeerGeo('::ffff:220.200.25.232')])
  assert.equal(values[0].display, '中国 福建省福州市 中国联通')
  assert.match(values[0].title, /AS4837/)
  await lookupPeerGeo('220.200.25.232')
  assert.equal(calls, 1)
})

test('backup locations and private IPs are displayed correctly', async t => {
  const { lookupPeerGeo } = await freshModule()
  let calls = 0
  t.mock.method(globalThis, 'fetch', async () => {
    calls++
    return { ok: true, json: async () => ({ success: true, address: '福建省泉州市 联通', source: 'pconline' }) }
  })
  assert.equal((await lookupPeerGeo('220.200.25.232')).display, '中国 福建省泉州市 中国联通')
  assert.equal((await lookupPeerGeo('192.168.1.2')).display, '内网 · 192.168/16')
  assert.equal(calls, 1)
})

test('failed queries retry after cooldown without replacing resolved information', async t => {
  const { lookupPeerGeo } = await freshModule()
  let now = Date.now()
  let calls = 0
  t.mock.method(Date, 'now', () => now)
  t.mock.method(globalThis, 'fetch', async () => {
    calls++
    if (calls === 2) return { ok: true, json: async () => ({ success: true, country_code: 'US', country: 'United States', region: 'California', city: 'Mountain View' }) }
    return { ok: false, status: 502 }
  })
  assert.equal((await lookupPeerGeo('8.8.8.8')).source, 'fallback')
  await lookupPeerGeo('8.8.8.8')
  assert.equal(calls, 1)
  now += 61000
  const resolved = await lookupPeerGeo('8.8.8.8')
  assert.equal(resolved.display, '美国 California Mountain View')
  now += 25 * 3600000
  assert.equal((await lookupPeerGeo('8.8.8.8')).display, resolved.display)
  assert.equal(calls, 3)
})

test('one canceled subscriber keeps a shared geo query alive for other subscribers', async t => {
  const { lookupPeerGeo } = await freshModule()
  let calls = 0, finish, querySignal
  t.mock.method(globalThis, 'fetch', (url, { signal }) => {
    calls++; querySignal = signal
    return new Promise(resolve => { finish = () => resolve({ ok: true, json: async () => ({ success: true, country_code: 'US', city: 'Mountain View' }) }) })
  })
  const first = new AbortController(), second = new AbortController()
  const canceled = lookupPeerGeo('8.8.8.8', { signal: first.signal })
  const retained = lookupPeerGeo('8.8.8.8', { signal: second.signal })
  const rejection = assert.rejects(canceled, { name: 'AbortError' })
  first.abort()
  await rejection
  assert.equal(querySignal.aborted, false)
  finish()
  assert.equal((await retained).source, 'ipwho.is')
  assert.equal(calls, 1)
})

test('leaving the last geo consumer aborts its query and does not cache cancellation', async t => {
  const { lookupPeerGeo } = await freshModule()
  let calls = 0, querySignal
  t.mock.method(globalThis, 'fetch', async (url, { signal }) => {
    calls++; querySignal = signal
    if (calls > 1) return { ok: true, json: async () => ({ success: true, country_code: 'US' }) }
    return new Promise((resolve, reject) => signal.addEventListener('abort', () => reject(new DOMException('canceled', 'AbortError')), { once: true }))
  })
  const controller = new AbortController()
  const request = lookupPeerGeo('1.1.1.1', { signal: controller.signal })
  const rejection = assert.rejects(request, { name: 'AbortError' })
  controller.abort()
  await rejection
  assert.equal(querySignal.aborted, true)
  assert.equal((await lookupPeerGeo('1.1.1.1')).source, 'ipwho.is')
  assert.equal(calls, 2)
})

test('canceled queued geo queries never start and active queries respect the concurrency limit', async t => {
  const { lookupPeerGeo } = await freshModule()
  const started = []
  t.mock.method(globalThis, 'fetch', async (url, { signal }) => {
    started.push(url)
    return new Promise((resolve, reject) => signal.addEventListener('abort', () => reject(new DOMException('canceled', 'AbortError')), { once: true }))
  })
  const controllers = Array.from({ length: 8 }, () => new AbortController())
  const requests = controllers.map((controller, index) => lookupPeerGeo(`8.8.8.${index + 1}`, { signal: controller.signal }))
  const results = Promise.allSettled(requests)
  assert.equal(started.length, 4)
  controllers.slice(4).forEach(controller => controller.abort())
  controllers.slice(0, 4).forEach(controller => controller.abort())
  assert((await results).every(result => result.status === 'rejected' && result.reason.name === 'AbortError'))
  assert.equal(started.length, 4)
})
