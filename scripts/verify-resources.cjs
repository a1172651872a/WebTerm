const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const { pathToFileURL } = require('node:url')
const { createRequire } = require('node:module')
const root = path.resolve(__dirname, '..')
const webRequire = createRequire(path.join(root, 'web', 'package.json'))
const { chromium, firefox } = webRequire('playwright')

// Exercise the production hooks in real React StrictMode, including readers
// that finish after cancellation. The temporary entry never enters dist.
const harness = String.raw`
import React, { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import useResource from './src/useResource.js'
import useReadTask from './src/useReadTask.js'
const qa = window.qa = { calls: [], applied: [], failed: [], selected: [], refreshed: [], snapshot: {} }
let next = 0, props = { resourceKey: 'initial', enabled: false, immediate: false }
function load(signal, key, kind, respectAbort = true) {
  if (signal.aborted) return Promise.reject(new DOMException('canceled', 'AbortError'))
  return new Promise((resolve, reject) => {
    const call = { id: ++next, key, kind, aborted: false, finished: false }
    const settle = (apply, value) => { if (call.finished) return; call.finished = true; signal.removeEventListener('abort', abort); apply(value) }
    const abort = () => { call.aborted = true; if (respectAbort) settle(reject, new DOMException('canceled', 'AbortError')) }
    call.finish = value => settle(resolve, { value })
    call.fail = () => settle(reject, new Error('QA read failed'))
    signal.addEventListener('abort', abort, { once: true })
    qa.calls.push(call)
  })
}
function Probe({ resourceKey, enabled = true, interval = 0, immediate = true, timeout = 30000, respectAbort = true, grouped = false }) {
  const resource = useResource(resourceKey, signal => grouped ? Promise.all(['left', 'right'].map(side => load(signal, resourceKey + ':' + side, 'resource', respectAbort))) : load(signal, resourceKey, 'resource', respectAbort), {
    enabled, interval, immediate, timeout, onData: data => qa.applied.push(data.value), onError: error => qa.failed.push(error.message),
  })
  const task = useReadTask(resourceKey)
  qa.snapshot = { data: resource.data, error: resource.error, loading: resource.loading }
  qa.refresh = () => { const index = qa.refreshed.push('waiting') - 1; resource.reload().then(data => { qa.refreshed[index] = data?.value ?? 'empty' }) }
  qa.select = value => task.run(signal => load(signal, value, 'detail', false), data => qa.selected.push(data.value), error => qa.failed.push(error.message))
  qa.cancel = task.cancel
  return <pre>{JSON.stringify(qa.snapshot)}</pre>
}
const container = document.getElementById('root'), app = createRoot(container)
qa.mount = patch => { props = { ...props, ...patch }; app.render(<StrictMode><Probe {...props} /></StrictMode>) }
qa.leave = () => app.render(null)
qa.finish = (id, value) => qa.calls.find(call => call.id === id).finish(value)
qa.mount({})
`

;(async () => {
  const { createServer } = await import(pathToFileURL(webRequire.resolve('vite')).href)
  const entryName = `.qa-resources-${process.pid}.jsx`, entry = path.join(root, 'web', entryName)
  fs.writeFileSync(entry, harness)
  let server, browser
  const report = { createdAt: new Date().toISOString(), browsers: [] }
  try {
    server = await createServer({
      root: path.join(root, 'web'), configFile: false, logLevel: 'error',
      plugins: [{ name: 'resource-qa', configureServer(server) {
        server.middlewares.use('/__qa/resources', (request, response) => {
          response.setHeader('Content-Type', 'text/html')
          response.end(`<div id="root"></div><script type="module" src="/${entryName}"></script>`)
        })
      } }],
      server: { host: '127.0.0.1', port: 0 },
    })
    await server.listen()
    const origin = `http://127.0.0.1:${server.httpServer.address().port}`
    for (const name of (process.env.WEBTERM_TEST_BROWSERS || 'chromium,firefox').split(',')) {
      const executablePath = name === 'chromium' ? process.env.WEBTERM_CHROME_PATH || (process.platform === 'win32' ? 'C:/Program Files/Google/Chrome/Application/chrome.exe' : undefined) : undefined
      browser = await (name === 'firefox' ? firefox : chromium).launch({ headless: true, executablePath })
      const page = await browser.newPage(), errors = []
      page.setDefaultTimeout(12000)
      page.on('pageerror', error => errors.push(error.message))
      await page.goto(origin + '/__qa/resources')
      await page.waitForFunction(() => window.qa?.snapshot.loading === false)
      const mount = patch => page.evaluate(patch => qa.mount(patch), patch)
      const pending = (key, kind = 'resource') => page.evaluate(({ key, kind }) => qa.calls.filter(call => call.key === key && call.kind === kind && !call.finished && !call.aborted).map(call => call.id), { key, kind })
      const waitRead = (key, kind = 'resource', count = 1) => page.waitForFunction(({ key, kind, count }) => qa.calls.filter(call => call.key === key && call.kind === kind && !call.finished && !call.aborted).length === count, { key, kind, count })
      const finish = (id, value) => page.evaluate(({ id, value }) => qa.finish(id, value), { id, value })

      await mount({ resourceKey: 'slow-A', enabled: true, immediate: true, respectAbort: false })
      await waitRead('slow-A')
      const old = (await pending('slow-A'))[0]
      await mount({ resourceKey: 'current-B' })
      await waitRead('current-B')
      assert(await page.evaluate(id => qa.calls.find(call => call.id === id).aborted, old), 'old key was not canceled')
      await finish((await pending('current-B'))[0], 'new-data')
      await page.waitForFunction(() => qa.snapshot.data?.value === 'new-data')
      await finish(old, 'obsolete-data')
      assert.equal(await page.evaluate(() => qa.snapshot.data.value), 'new-data')
      assert(!(await page.evaluate(() => qa.applied)).includes('obsolete-data'), 'stale onData ran')
      console.log(`PASS ${name}: key change cancels stale reads`)

      await mount({ resourceKey: 'poll', interval: 40, respectAbort: true })
      await waitRead('poll')
      const held = (await pending('poll'))[0]
      await page.waitForTimeout(180)
      assert.deepEqual(await pending('poll'), [held], 'slow polling overlapped')
      await page.evaluate(() => { qa.refresh(); qa.refresh() })
      await finish(held, 'before-write')
      await page.waitForFunction(id => qa.calls.some(call => call.key === 'poll' && call.id !== id && !call.finished), held)
      const fresh = (await pending('poll'))[0]
      assert.equal((await pending('poll')).length, 1, 'queued invalidation started duplicate reads')
      await finish(fresh, 'after-write')
      await page.waitForFunction(() => qa.refreshed.length === 2 && qa.refreshed.every(value => value === 'after-write'))
      await mount({ enabled: false })
      const beforeExit = await page.evaluate(() => qa.calls.length)
      await page.waitForTimeout(140)
      assert.equal(await page.evaluate(() => qa.calls.length), beforeExit, 'polling continued while disabled')
      console.log(`PASS ${name}: slow polling and queued invalidation`)

      await mount({ resourceKey: 'timeout', enabled: true, interval: 0, timeout: 60 })
      await page.waitForFunction(() => qa.snapshot.error.includes('读取超时'))
      assert.equal(await page.evaluate(() => qa.snapshot.loading), false)
      assert.equal(await page.evaluate(() => qa.calls.filter(call => call.key === 'timeout').at(-1).aborted), true)
      console.log(`PASS ${name}: timeout cancellation`)

      await mount({ resourceKey: 'details', enabled: false, timeout: 30000 })
      await page.evaluate(() => { qa.select('first') })
      await waitRead('first', 'detail')
      const first = (await pending('first', 'detail'))[0]
      await page.evaluate(() => { qa.select('second') })
      await waitRead('second', 'detail')
      const second = (await pending('second', 'detail'))[0]
      await finish(first, 'stale-detail')
      await finish(second, 'selected-detail')
      await page.waitForFunction(() => qa.selected.includes('selected-detail'))
      assert(!(await page.evaluate(() => qa.selected)).includes('stale-detail'))
      await page.evaluate(() => { qa.select('closing') })
      await waitRead('closing', 'detail')
      const closing = (await pending('closing', 'detail'))[0]
      await page.evaluate(() => qa.cancel())
      await finish(closing, 'closed-detail')
      assert(!(await page.evaluate(() => qa.selected)).includes('closed-detail'))
      console.log(`PASS ${name}: detail selection and close cancellation`)

      await mount({ resourceKey: 'group', enabled: true, grouped: true, respectAbort: true })
      await waitRead('group:left')
      await waitRead('group:right')
      await page.evaluate(() => qa.calls.find(call => call.key === 'group:left' && !call.finished).fail())
      await page.waitForFunction(() => qa.snapshot.error === 'QA read failed')
      assert(await page.evaluate(() => qa.calls.find(call => call.key === 'group:right').aborted), 'failed group left sibling read running')
      console.log(`PASS ${name}: grouped failure cancels sibling reads`)

      // Repeated StrictMode teardown catches accumulated timers, requests,
      // and callbacks without depending on garbage-collector timing.
      for (let index = 0; index < 60; index++) {
        const key = `cycle-${index}`
        await mount({ resourceKey: key, enabled: true, interval: 25, respectAbort: true, grouped: false })
        await waitRead(key)
        await page.evaluate(() => qa.leave())
        await page.waitForFunction(() => qa.calls.every(call => call.finished || call.aborted))
      }
      const count = await page.evaluate(() => qa.calls.length)
      await page.waitForTimeout(150)
      assert.equal(await page.evaluate(() => qa.calls.length), count, 'unmounted timer survived')
      assert.deepEqual(errors, [])
      report.browsers.push({ name, version: browser.version(), mountCycles: 60, tests: 'StrictMode cleanup, key changes, stale results, serialized slow polling, coalesced write invalidation, timeouts, grouped failure cancellation, selection/close cancellation', requests: count })
      console.log(`PASS ${name}: resource lifecycle, slow polling, stale results and 60 mount cycles`)
      await browser.close(); browser = null
    }
    fs.mkdirSync(path.join(root, '.local'), { recursive: true })
    fs.writeFileSync(path.join(root, '.local', 'resources-verification.json'), JSON.stringify(report, null, 2))
  } finally {
    if (browser) await browser.close()
    if (server) await server.close()
    fs.rmSync(entry, { force: true })
  }
})().catch(error => { console.error(error); process.exitCode = 1 })
