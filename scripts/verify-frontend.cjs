const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const net = require('node:net')
const http = require('node:http')
const crypto = require('node:crypto')
const { spawn } = require('node:child_process')
const { createRequire } = require('node:module')
const root = path.resolve(__dirname, '..')
const { chromium, firefox } = createRequire(path.join(root, 'web', 'package.json'))('playwright')
const pause = ms => new Promise(resolve => setTimeout(resolve, ms))
const browsers = (process.env.WEBTERM_TEST_BROWSERS || 'chromium,firefox').split(',')
const soakMinutes = Number(process.env.WEBTERM_SOAK_MINUTES || 0)
const reportSuffix = process.env.WEBTERM_REPORT_SUFFIX || ''

async function freePort() {
  const server = net.createServer()
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const port = server.address().port
  await new Promise(resolve => server.close(resolve))
  return port
}

async function waitFor(check, description, timeout = 15000) {
  const end = Date.now() + timeout
  while (Date.now() < end) { if (await check()) return; await pause(50) }
  throw new Error(`Timed out: ${description}`)
}

;(async () => {
  fs.mkdirSync(path.join(root, '.local'), { recursive: true })
  const data = fs.mkdtempSync(path.join(root, '.local', 'qa-frontend-'))
  const password = crypto.randomBytes(24).toString('hex'), port = await freePort(), origin = `http://127.0.0.1:${port}`
  const echo = net.createServer(socket => { socket.on('error', () => {}); socket.write('WebTerm test terminal\r\n$ '); socket.on('data', bytes => { if (bytes[0] !== 255) socket.write(bytes) }) })
  await new Promise(resolve => echo.listen(0, '127.0.0.1', resolve))
  const binary = process.env.WEBTERM_TEST_BINARY || path.join(root, '.local', process.platform === 'win32' ? 'webterm-ops-qa.exe' : 'webterm-ui-qa')
  const child = spawn(binary, ['-listen', `127.0.0.1:${port}`, '-data', data, '-web', path.join(root, 'web', 'dist')], { windowsHide: true, stdio: 'ignore', env: { ...process.env, WEBTERM_MASTER_KEY: crypto.randomBytes(32).toString('base64'), WEBTERM_ADMIN_PASSWORD: password, WEBTERM_SECURE_COOKIE: '0' } })
  const report = { createdAt: new Date().toISOString(), fixture: 'local Telnet and mocked 5000-item API responses', browsers: [] }
  let browser, streamServer
  try {
    await waitFor(async () => { try { return (await fetch(origin + '/healthz')).ok } catch { return false } }, 'QA server start')
    for (const name of browsers) {
      const executablePath = name === 'chromium' ? process.env.WEBTERM_CHROME_PATH || (process.platform === 'win32' ? 'C:/Program Files/Google/Chrome/Application/chrome.exe' : undefined) : undefined
      browser = await (name === 'firefox' ? firefox : chromium).launch({ headless: true, executablePath })
      const context = await browser.newContext({ viewport: { width: 1600, height: 1000 } })
      async function api(method, route, body, expected = 200) {
        const response = await context.request.fetch(origin + '/api/v1' + route, { method, data: body, headers: { 'X-WebTerm-Request': '1' } })
        assert.equal(response.status(), expected, `${route}: ${await response.text()}`)
        return expected === 204 ? null : response.json()
      }
      await api('POST', '/auth/login', { username: 'admin', password })
      const lists = await api('POST', '/hosts', { name: `QA Lists ${name}`, address: '127.0.0.1', port: 22, username: 'tester', password: 'qa-only', auth_type: 'password', collect_mode: 'agent' }, 201)
      const alternate = await api('POST', '/hosts', { name: `QA Alternate ${name}`, address: '127.0.0.1', port: 22, username: 'tester', password: 'qa-only', auth_type: 'password', collect_mode: 'agent' }, 201)
      const terminal = await api('POST', '/hosts', { name: `QA Terminal ${name}`, address: '127.0.0.1', port: echo.address().port, username: 'tester', auth_type: 'password', protocol: 'telnet' }, 201)
      const files = Array.from({ length: 5000 }, (_, index) => ({ name: `file${String(index).padStart(5, '0')}.txt`, path: `/file${String(index).padStart(5, '0')}.txt`, directory: false, size: index, mode_octal: '0644', uid: 0, gid: 0, modified: 1760000000 }))
      const processes = Array.from({ length: 5000 }, (_, index) => ({ pid: index + 2, ppid: index ? index + 1 : 1, name: `process${index}`, command: `/usr/bin/process${index} --test`, exe: `/usr/bin/process${index}`, user: 'tester', state: 'S', cpu: index % 100, memory: index % 50, rss: index * 1024 }))
      const page = await context.newPage(), errors = [], workers = [], terminalOutput = []
      const peerRows = Array.from({ length: 5000 }, (_, index) => ({ id: `peer-${index}`, remote: `10.20.${Math.floor(index / 256)}.${index % 256}`, peer_port: index + 1000, upload_rate: index + 1, download_rate: (index + 1) * 2, upload_available: true, download_available: true }))
      const sockets = Array.from({ length: 5000 }, (_, index) => ({ id: `socket-${index}`, pid: index + 2, name: `socket${String(index).padStart(5, '0')}`, port: index + 20, local_ip: '0.0.0.0', connections: index === 0 ? 5000 : 1, upload_rate: index + 1, download_rate: (index + 1) * 2, upload_available: true, download_available: true, peers: index === 0 ? peerRows : [peerRows[index]] }))
      const liveWorkers = new Set()
      let terminalConnections = 0, terminalCloses = 0
      const profile = name === 'chromium' && process.env.WEBTERM_PROFILE === '1' ? await context.newCDPSession(page) : null
      if (profile) { await profile.send('Profiler.enable'); await profile.send('Profiler.start') }
      page.on('pageerror', error => errors.push(error.message))
      page.on('worker', worker => { workers.push(worker.url()); liveWorkers.add(worker); worker.on('close', () => liveWorkers.delete(worker)) })
      page.on('websocket', socket => { if (socket.url().includes('/ws/terminal/')) { terminalConnections++; socket.on('close', () => terminalCloses++); socket.on('framereceived', frame => { if (Buffer.isBuffer(frame.payload)) { terminalOutput.push(frame.payload); if (terminalOutput.length > 1000) terminalOutput.shift() } }) } })
      await page.addInitScript(() => {
        window.qaLongTasks = []
        window.qaPhases = [{ at: 0, name: 'initialization' }]
        if (PerformanceObserver.supportedEntryTypes?.includes('longtask')) new PerformanceObserver(list => window.qaLongTasks.push(...list.getEntries().map(entry => ({ start: entry.startTime, duration: entry.duration, phase: window.qaPhases.findLast(phase => phase.at <= entry.startTime)?.name })))).observe({ type: 'longtask' })
        window.qaReads = []
        window.qaAudit = { pendingReads: 0, reads: 0, streams: 0, intervals: new Set(), timeouts: new Set(), frames: new Set(), feedback: [], recordHistory: true }
        const audit = window.qaAudit
        for (const [schedule, cancel, bucket, repeated] of [['setTimeout', 'clearTimeout', 'timeouts', false], ['setInterval', 'clearInterval', 'intervals', true], ['requestAnimationFrame', 'cancelAnimationFrame', 'frames', false]]) {
          const original = window[schedule].bind(window), clear = window[cancel].bind(window)
          window[schedule] = (callback, ...args) => {
            let id
            id = original(typeof callback === 'function' ? (...values) => { if (!repeated) audit[bucket].delete(id); callback(...values) } : callback, ...args)
            audit[bucket].add(id)
            return id
          }
          window[cancel] = id => { audit[bucket].delete(id); clear(id) }
        }
        document.addEventListener('click', event => {
          const start = performance.now()
          const target = event.target instanceof Element ? event.target.closest('button,a,[role="button"],[role="tab"],input,select,tr') || event.target : event.target
          const action = (target.getAttribute?.('aria-label') || target.getAttribute?.('title') || target.textContent || target.tagName || 'unknown').replace(/\s+/g, ' ').trim().slice(0, 80)
          requestAnimationFrame(() => requestAnimationFrame(() => { audit.feedback.push({ action, ms: performance.now() - start }); if (audit.feedback.length > 1000) audit.feedback.shift() }))
        }, true)
        const read = window.fetch.bind(window)
        window.fetch = (url, options = {}) => {
          const item = { url: String(url), method: options.method || 'GET', ended: false, canceled: false }
          audit.pendingReads++; audit.reads++
          if (audit.recordHistory) window.qaReads.push(item)
          return read(url, options).then(response => { item.ended = true; audit.pendingReads--; return response }, error => { item.ended = true; audit.pendingReads--; item.canceled = error.name === 'AbortError'; throw error })
        }
        window.qaStreams = []
        const Stream = window.EventSource
        window.EventSource = class extends Stream {
          constructor(url, options) { super(url, options); this.qa = { url: String(url), closed: false }; audit.streams++; if (audit.recordHistory) window.qaStreams.push(this.qa) }
          close() { if (!this.qa.closed) audit.streams--; this.qa.closed = true; super.close() }
        }
      })
      await page.route(`**/api/v1/hosts/${lists.id}/files?*`, route => route.fulfill({ json: { path: '/', items: files } }))
      let metricSequence = 0, metricStale = false
      const metrics = () => ({ cpu: 10 + (++metricSequence % 60), memory_percent: 31, disk_percent: 18, memory_total: 8e9, memory_used: 2.5e9, disk_total: 1e11, disk_used: 1.8e10, network_rx: 1024, network_tx: 512, uptime_seconds: 1234, hostname: 'test-host', os: 'QA Linux', kernel: 'QA', at: Date.now() / 1000, stale: metricStale, collection_error: metricStale ? 'QA collection unavailable' : '' })
      const streamValues = { metrics, processes: () => ({ items: processes }), network: () => ({ items: sockets, processes: sockets, captured_at: Date.now() }) }
      // Keep SSE open as production does. A fulfilled finite body reconnects
      // forever and starts fallback polling, creating an artificial burst.
      streamServer = http.createServer((request, response) => {
        const kind = new URL(request.url, 'http://127.0.0.1').searchParams.get('kind')
        if (!streamValues[kind]) { response.writeHead(404); response.end(); return }
        response.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache', 'Access-Control-Allow-Origin': origin, 'Access-Control-Allow-Credentials': 'true' })
        const send = () => { if (!response.destroyed && !response.writableNeedDrain) response.write(`event: ${kind}\ndata: ${JSON.stringify(streamValues[kind]())}\n\n`) }
        send()
        const timer = setInterval(send, kind === 'network' ? 1000 : 1500)
        response.on('close', () => clearInterval(timer))
      })
      await new Promise(resolve => streamServer.listen(0, '127.0.0.1', resolve))
      const streamOrigin = `http://127.0.0.1:${streamServer.address().port}`
      for (const kind of ['metrics', 'processes', 'network']) {
        const value = streamValues[kind]
        for (const host of [lists, alternate]) {
          await page.route(`**/api/v1/hosts/${host.id}/${kind}`, route => route.fulfill({ json: value() }))
          await page.route(`**/api/v1/hosts/${host.id}/${kind}/stream?*`, route => route.continue({ url: `${streamOrigin}/?kind=${kind}` }))
        }
      }
      await page.route(`**/api/v1/hosts/${lists.id}/services`, route => route.fulfill({ json: { items: [] } }))
      let dockerReads = 0
      await page.route(`**/api/v1/hosts/${lists.id}/docker`, async route => {
        dockerReads++
        await pause(350)
        await route.fulfill({ json: { engine: 'QA Docker', containers: [{ ID: 'qa-id', Names: 'qa-no-stats', Status: 'running', Image: 'alpine' }] } }).catch(() => {})
      })
      await page.route(`**/api/v1/hosts/${lists.id}/agent-status`, async route => { await pause(650); await route.fulfill({ json: { online: true, metrics: { hostname: 'obsolete-agent' } } }).catch(() => {}) })
      await page.route(`**/api/v1/hosts/${alternate.id}/agent-status`, route => route.fulfill({ json: { online: true, metrics: { hostname: 'current-agent' } } }))
      await page.route(`**/api/v1/hosts/${lists.id}/commands/check`, route => route.fulfill({ json: { danger: false } }))
      await page.route(`**/api/v1/hosts/${lists.id}/commands`, async route => {
        await pause(700)
        await route.fulfill({ json: { stdout: 'QA original host command completed', stderr: '', exit_code: 0 } }).catch(() => {})
      })
      await page.route(`**/api/v1/hosts/${lists.id}/processes/*`, async route => {
        const pid = Number(new URL(route.request().url()).pathname.split('/').at(-1))
        if (pid === 2) await pause(400)
        await route.fulfill({ json: { pid, exe: `/usr/bin/process${pid - 2}`, status: { Name: `process${pid - 2}` }, threads: ['TID 2 Name: test State: S'], files: ['0 -> pipe:[12]'], connections: [] } }).catch(() => {})
      })
      await page.goto(origin)
      const phase = name => page.evaluate(name => { window.qaPhases.push({ name, at: performance.now() }); performance.mark(name) }, name)
      await page.getByText(`QA Lists ${name}`, { exact: true }).first().click()
      await page.locator('.metric-spark canvas').first().waitFor()
      const initialCurve = await page.locator('.metric-spark canvas').first().evaluate(canvas => canvas.toDataURL())
      assert(await page.locator('.metric-spark canvas').first().evaluate(canvas => {
        const pixels = canvas.getContext('2d').getImageData(0, 0, canvas.width, canvas.height).data
        let painted = 0
        for (let index = 3; index < pixels.length; index += 4) if (pixels[index]) painted++
        return painted > 10
      }), 'chart canvas is blank')
      await waitFor(async () => (await page.locator('.metric-spark canvas').first().evaluate(canvas => canvas.toDataURL())) !== initialCurve, 'uPlot live updates')
      metricStale = true
      await page.locator('.sysinfo-card').getByText('最近有效采样', { exact: true }).waitFor()
      assert(!(await page.locator('.sysinfo-card .live-pill').textContent()).includes('实时'), 'stale metrics reported as live')
      await page.locator('.inline-warning').filter({ hasText: 'QA collection unavailable' }).waitFor()
      metricStale = false
      await page.locator('.sysinfo-card').getByText('SSE 实时', { exact: true }).waitFor()
      await phase('file-table')
      await page.getByRole('button', { name: '文件', exact: true }).click()
      await page.locator('.file-status').getByText(/5000 项/).waitFor()
      const scroll = page.locator('.file-manager .file-table:visible')
      assert(await page.locator('.file-table tbody tr:not(.virtual-spacer)').count() < 80)
      await scroll.evaluate(element => { element.scrollTop = element.scrollHeight })
      await page.getByRole('button', { name: 'file04999.txt', exact: true }).waitFor()
      const fileRowHeight = await page.locator('.file-table tbody tr:not(.virtual-spacer)').nth(1).evaluate(row => row.getBoundingClientRect().height)
      const fileScrollHeight = await scroll.evaluate(element => element.scrollHeight)
      assert(Math.abs(fileScrollHeight - 5000 * fileRowHeight) < 150, `file virtual height ${fileScrollHeight} does not match ${fileRowHeight} px rows`)
      await scroll.evaluate((element, height) => { element.scrollTop = 2500 * height }, fileRowHeight)
      await page.getByRole('button', { name: 'file02500.txt', exact: true }).waitFor()
      await page.getByLabel('选择 file02500.txt', { exact: true }).check()
      await page.getByRole('button', { name: '清除选择', exact: true }).click()
      const filterStart = performance.now()
      await phase('file-filter')
      await page.getByLabel('过滤当前目录', { exact: true }).fill('file04')
      await page.locator('.file-status').getByText(/1000 项/).waitFor()
      const filterMs = performance.now() - filterStart
      assert(await page.locator('.file-table tbody tr:not(.virtual-spacer)').count() > 0, 'list blank after shrink')
      await page.getByLabel('过滤当前目录', { exact: true }).fill('file04999')
      await page.locator('.file-status').getByText(/1 项/).waitFor()
      await page.getByLabel('过滤当前目录', { exact: true }).fill('')
      await page.locator('.file-status').getByText(/5000 项/).waitFor()
      await phase('file-grid')
      await page.getByLabel('图标视图', { exact: true }).check()
      await page.locator('.file-icon-item').first().waitFor()
      assert.equal(await page.locator('.file-table table').count(), 0, 'hidden table rendered all 5000 rows')
      await scroll.evaluate(element => { element.scrollTop = element.scrollHeight })
      await page.getByRole('button', { name: 'file04999.txt', exact: true }).waitFor()
      assert(await page.locator('.file-icon-item').count() < 250)
      await page.setViewportSize({ width: 820, height: 900 })
      await scroll.evaluate(element => { element.scrollTop = element.scrollHeight })
      await page.getByRole('button', { name: 'file04999.txt', exact: true }).waitFor()
      await page.screenshot({ path: path.join(data, `${name}-grid.png`), animations: 'disabled' })
      await page.setViewportSize({ width: 1600, height: 1000 })
      await phase('process-table')
      await page.getByRole('button', { name: '进程', exact: true }).click()
      const processPanel = page.locator('.process-panel:visible')
      await processPanel.locator('.toolbar-count').getByText(/5000 个进程/).waitFor()
      const visibleProcessPanels = await page.locator('.process-panel:visible').count()
      assert.equal(visibleProcessPanels, 1, 'expected exactly one visible process panel')
      assert(await processPanel.locator('tr.proc-row').count() < 90)
      const processRowHeight = await processPanel.locator('tr.proc-row').nth(1).evaluate(row => row.getBoundingClientRect().height)
      const processScroll = processPanel.locator('.table-scroll')
      const processScrollHeight = await processScroll.evaluate(element => element.scrollHeight)
      assert(Math.abs(processScrollHeight - 5000 * processRowHeight) < 150, `process virtual height ${processScrollHeight} does not match ${processRowHeight} px rows`)
      await page.getByLabel('排序方式', { exact: true }).filter({ visible: true }).selectOption('pid')
      await processScroll.evaluate(element => { element.scrollTop = element.scrollHeight })
      await page.getByLabel('选择进程 2', { exact: true }).waitFor()
      await processScroll.evaluate(element => { element.scrollTop = 0 })
      await page.getByLabel('进程树', { exact: true }).check()
      await phase('process-tree')
      await page.getByRole('button', { name: '折叠子进程', exact: true }).first().click()
      await waitFor(async () => (await processPanel.locator('tr.proc-row').count()) === 1, 'collapsed tree hides descendants')
      await page.getByRole('button', { name: '展开子进程', exact: true }).click()
      await processPanel.locator('tr.proc-row').first().click()
      await page.getByRole('dialog').waitFor()
      await page.getByRole('button', { name: '关闭', exact: true }).click()
      await pause(500)
      assert.equal(await page.locator('.proc-modal').count(), 0, 'canceled detail reopened')
      await phase('network-table')
      await page.locator('.sidebar-brand').hover()
      await page.getByRole('button', { name: '网络', exact: true }).click()
      await page.locator('.net-live-state').filter({ hasText: '5000 个端口' }).waitFor()
      const networkScroll = page.locator('.net-main-table')
      assert(await page.locator('.net-main-table tr.proc-row').count() < 90, 'network table rendered hundreds of rows')
      await networkScroll.evaluate(element => { element.scrollTop = element.scrollHeight })
      await page.getByRole('button', { name: /显示更多/ }).click()
      await page.getByRole('button', { name: /已显示 400 \/ 5000/ }).waitFor()
      assert(await page.locator('.net-main-table tr.proc-row').count() < 90, 'load more defeated network virtualization')
      await networkScroll.evaluate(element => { element.scrollTop = 0 })
      await page.locator('.net-main-table tr.proc-row').filter({ hasText: 'socket00000' }).click()
      await page.locator('.net-details .proc-pop-foot').filter({ hasText: '共 5000 条连接' }).waitFor()
      assert(await page.locator('.net-peer-table tbody tr:not(.virtual-spacer)').count() < 90, 'network details rendered all peers')
      await page.locator('.net-peer-table').evaluate(element => { element.scrollTop = element.scrollHeight })
      await page.locator('.net-peer-table').getByText('10.20.0.0', { exact: true }).waitFor()
      await page.getByLabel('关闭连接明细', { exact: true }).click()
      await page.getByPlaceholder('搜索 PID、进程、端口或 IP').fill('socket04999')
      await page.locator('.net-live-state').filter({ hasText: '1 个端口' }).waitFor()
      await page.locator('.net-main-table tr.proc-row').filter({ hasText: 'socket04999' }).waitFor()
      assert.equal(await page.locator('.net-main-table tr.proc-row').count(), 1)
      await page.getByPlaceholder('搜索 PID、进程、端口或 IP').fill('')
      await page.locator('.net-live-state').filter({ hasText: '5000 个端口' }).waitFor()
      console.log(`PASS ${name}: 5000-port/peer network filtering, summaries, paging and virtualization`)
      await phase('operations-settings')
      await page.locator('.sidebar-brand').hover()
      await page.getByRole('button', { name: '运维工具', exact: true }).click()
      await page.getByRole('button', { name: '容器', exact: true }).click()
      try { await page.locator('.ops-panel tbody tr').filter({ hasText: 'qa-no-stats' }).waitFor({ timeout: 10000 }) }
      catch (error) {
        console.error({ dockerReads, errors, panel: await page.locator('.ops-panel').allTextContents() })
        await page.screenshot({ path: path.join(data, `${name}-resource-failure.png`), animations: 'disabled' })
        throw error
      }
      assert.equal(dockerReads, 1)
      assert((await page.locator('.ops-panel').textContent()).includes('--'), 'missing Docker stats must display unavailable')
      console.log(`PASS ${name}: Docker without stats`)
      await page.locator('.sidebar').getByRole('button', { name: '设置', exact: true }).click()
      const hiddenReads = await page.evaluate(id => window.qaReads.filter(item => item.url.startsWith(`/api/v1/hosts/${id}/`)).length, lists.id)
      await pause(800)
      assert.equal(await page.evaluate(id => window.qaReads.filter(item => item.url.startsWith(`/api/v1/hosts/${id}/`)).length, lists.id), hiddenReads, 'hidden workbench kept requesting host data')
      assert(await page.evaluate(id => window.qaStreams.filter(item => item.url.startsWith(`/api/v1/hosts/${id}/`)).every(item => item.closed), lists.id), 'hidden workbench left a stream open')
      console.log(`PASS ${name}: hidden workbench stops reads and streams`)
      await page.getByRole('button', { name: '关于与许可', exact: true }).click()
      await page.getByRole('button', { name: '加载许可全文', exact: true }).click()
      await page.locator('pre').filter({ hasText: 'Apache License' }).waitFor()
      for (const file of ['LICENSE', 'NOTICE']) {
        const response = await context.request.get(`${origin}/${file}`)
        assert(response.headers()['content-type'].startsWith('text/plain'))
        assert(!(await response.text()).includes('<!doctype'))
      }
      await page.locator('.sidebar').getByRole('button', { name: '运维中心', exact: true }).click()
      await page.getByRole('button', { name: 'Agent 采集', exact: true }).click()
      await page.locator('.ops-page .ops-form select').first().selectOption(lists.id)
      await page.waitForFunction(id => window.qaReads.some(item => item.url === `/api/v1/hosts/${id}/agent-status` && !item.ended), lists.id)
      await page.locator('.ops-page .ops-form select').first().selectOption(alternate.id)
      await page.locator('.ops-details pre').filter({ hasText: 'current-agent' }).waitFor({ state: 'attached' })
      await pause(750)
      assert.equal(await page.getByText('obsolete-agent', { exact: false }).count(), 0, 'old host status overwrote current host')
      assert(await page.evaluate(id => window.qaReads.some(item => item.url === `/api/v1/hosts/${id}/agent-status` && item.canceled), lists.id), 'old host status was not aborted')
      console.log(`PASS ${name}: host change cancels stale Agent status`)
      await page.locator('.sidebar').getByRole('button', { name: '设置', exact: true }).click()
      assert(await page.evaluate(id => window.qaReads.filter(item => item.url === `/api/v1/hosts/${id}/agent-status`).every(item => item.ended), alternate.id))
      await page.locator('.topbar').getByRole('button', { name: 'AI 助手', exact: true }).click()
      await phase('ai-config')
      await page.getByRole('dialog', { name: 'AI 助手', exact: true }).waitFor()
      await page.getByRole('button', { name: '刷新配置、模型与用量', exact: true }).waitFor({ state: 'visible' })
      await waitFor(() => page.getByRole('button', { name: '刷新配置、模型与用量', exact: true }).isEnabled(), 'AI config initial read')
      let releaseAIRead
      const heldAIRead = new Promise(resolve => { releaseAIRead = resolve })
      await page.route('**/api/v1/ai/config', async route => {
        await heldAIRead
        await route.fulfill({ status: 500, json: { error: { message: 'obsolete AI config failure' } } }).catch(() => {})
      })
      await page.getByRole('button', { name: '刷新配置、模型与用量', exact: true }).click()
      await page.waitForFunction(() => window.qaReads.some(item => item.url === '/api/v1/ai/config' && !item.ended))
      await page.getByRole('button', { name: '关闭面板', exact: true }).click()
      await page.waitForFunction(() => window.qaReads.filter(item => item.url === '/api/v1/ai/config').at(-1)?.canceled)
      releaseAIRead()
      await pause(700)
      assert(!(await page.locator('.ai-model-error').allTextContents()).includes('obsolete AI config failure'))
      console.log(`PASS ${name}: AI close cancels configuration read`)
      await page.locator('.sidebar').getByRole('button', { name: '工作台', exact: true }).click()
      await phase('commands')
      await page.getByRole('button', { name: '快捷命令', exact: true }).click()
      await page.locator('.qc-runbar input').fill('echo qa-change-host')
      await page.locator('.qc-runbar').getByRole('button', { name: '执行', exact: true }).click()
      await page.waitForFunction(id => window.qaReads.some(item => item.url === `/api/v1/hosts/${id}/commands` && !item.ended), lists.id)
      await page.getByText(`QA Alternate ${name}`, { exact: true }).first().click()
      await pause(800)
      assert(!(await page.locator('.qc-output').textContent()).includes('QA original host command completed'), 'old command result appeared under another host')
      await page.getByText(`QA Lists ${name}`, { exact: true }).first().click()
      await page.locator('.qc-runbar input').fill('echo qa-keep-running')
      await page.locator('.qc-runbar').getByRole('button', { name: '执行', exact: true }).click()
      await page.waitForFunction(id => window.qaReads.filter(item => item.url === `/api/v1/hosts/${id}/commands`).at(-1)?.ended === false, lists.id)
      await page.locator('.sidebar').getByRole('button', { name: '设置', exact: true }).click()
      await page.waitForFunction(id => window.qaReads.filter(item => item.url === `/api/v1/hosts/${id}/commands`).at(-1)?.ended, lists.id)
      assert(!(await page.evaluate(id => window.qaReads.filter(item => item.url === `/api/v1/hosts/${id}/commands`).at(-1).canceled, lists.id)), 'page switch canceled running command')
      await page.locator('.sidebar').getByRole('button', { name: '工作台', exact: true }).click()
      await page.locator('.qc-output').filter({ hasText: 'QA original host command completed' }).waitFor()
      console.log(`PASS ${name}: running commands survive navigation and results stay with their host`)
      await page.getByText(`QA Terminal ${name}`, { exact: true }).first().click()
      await phase('terminal')
      await page.getByRole('button', { name: '终端', exact: true }).click()
      await page.getByRole('button', { name: '打开终端', exact: true }).click()
      await page.locator('.terminal-tabs.inline .terminal-tab.active .dot.ok').waitFor()
      const input = page.locator('.terminal-pane.is-active .xterm-helper-textarea')
      await input.focus()
      const text = '中文输入测试🚀'
      if (name === 'chromium') {
        const cdp = await context.newCDPSession(page)
        await cdp.send('Input.imeSetComposition', { text, selectionStart: text.length, selectionEnd: text.length })
        await cdp.send('Input.insertText', { text })
      } else {
        // Browser composition handlers, not a physical OS input-method test.
        await input.evaluate((element, text) => {
          element.dispatchEvent(new CompositionEvent('compositionstart', { bubbles: true }))
          element.value = text
          element.dispatchEvent(new CompositionEvent('compositionupdate', { data: text, bubbles: true }))
          element.dispatchEvent(new CompositionEvent('compositionend', { data: text, bubbles: true }))
        }, text)
      }
      await waitFor(() => Buffer.concat(terminalOutput).includes(Buffer.from('中文输入测试')), 'Chinese composition output')
      await input.press('Enter')
      await page.locator('.sidebar').getByRole('button', { name: '设置', exact: true }).click()
      await page.locator('.sidebar').getByRole('button', { name: '工作台', exact: true }).click()
      await page.locator('.terminal-tabs.inline .terminal-tab.active .dot.ok').waitFor()
      assert(workers.some(url => url.includes('listQuery.worker')), 'list worker did not start')
      assert.deepEqual(errors, [])
      if (process.env.WEBTERM_PERF_QUIET === '1') {
        const { measureInteractions } = require('./browser-performance.cjs')
        await measureInteractions({ page, context, name, hostName: lists.name, reportPath: path.join(root, '.local', `performance-${name}.json`) })
        await page.locator('.sidebar .sidebar-host').filter({ has: page.getByText(terminal.name, { exact: true }) }).click()
        await page.locator('.panel-tabs').getByRole('button', { name: /^终端/ }).click()
      }
      let soak
      if (soakMinutes > 0) {
        const { runSoak } = require('./browser-soak.cjs')
        soak = await runSoak({ page, context, name, minutes: soakMinutes, hosts: { lists, alternate, terminal }, api, errors, liveWorkers, transport: () => ({ connections: terminalConnections, closes: terminalCloses }), output: () => Buffer.concat(terminalOutput).toString(), reportPath: path.join(root, '.local', `soak-${name}.json`) })
      }
      const longTasks = await page.evaluate(() => window.qaLongTasks)
      await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))))
      const clickFeedback = await page.evaluate(() => window.qaAudit.feedback)
      const clickDelays = clickFeedback.map(entry => entry.ms).sort((a, b) => a - b)
      const clickFeedbackSummary = {
        count: clickDelays.length,
        p95Ms: clickDelays.length ? clickDelays[Math.floor(clickDelays.length * .95)] : null,
        maxMs: clickDelays.at(-1) ?? null,
        slowest: [...clickFeedback].sort((a, b) => b.ms - a.ms).slice(0, 10),
        under100ms: clickDelays.length > 0 && clickDelays.at(-1) < 100,
      }
      if (profile) {
        const { profile: cpuProfile } = await profile.send('Profiler.stop')
        fs.writeFileSync(path.join(root, '.local', 'frontend-chromium.cpuprofile'), JSON.stringify(cpuProfile))
        await profile.detach()
      }
      report.browsers.push({ name, version: browser.version(), filterMs, fileRowHeight, processRowHeight, workers: workers.length, composition: name === 'chromium' ? 'CDP browser IME composition' : 'DOM composition events', clickFeedback: clickFeedbackSummary, longTasks, soak, tests: 'license routes, uPlot updates, 5000-item filtering, table/grid virtualization and resize, process collapse, 5000-port/peer network virtualization and paging, canceled details, Docker without stats, hidden workbench reads/streams, host change and AI close cancellation, running commands and host result isolation, terminal composition/navigation' })
      await page.screenshot({ path: path.join(data, `${name}-terminal.png`) })
      await page.setViewportSize({ width: 430, height: 932 })
      await page.locator('.terminal-pane.is-active .terminal-canvas').scrollIntoViewIfNeeded()
      await page.screenshot({ path: path.join(data, `${name}-terminal-mobile.png`), animations: 'disabled' })
      for (const session of (await api('GET', '/terminals')).items.filter(session => session.hostID === terminal.id)) await api('DELETE', `/terminals/${session.id}`, null, 204)
      console.log(`PASS ${name}: lists, charts, license, composition and terminal navigation; filter ${filterMs.toFixed(1)} ms; row heights ${fileRowHeight}/${processRowHeight}`)
      await browser.close(); browser = null
      await new Promise(resolve => streamServer.close(resolve)); streamServer = null
    }
    const reportPath = path.join(root, '.local', `frontend-verification${reportSuffix ? '-' + reportSuffix : ''}.json`)
    fs.writeFileSync(reportPath, JSON.stringify(report, null, 2))
    console.log('Browser report: ' + reportPath)
  } finally { if (browser) await browser.close(); if(streamServer) { streamServer.closeAllConnections(); await new Promise(resolve=>streamServer.close(resolve)) }; child.kill(); echo.close() }
})().catch(error => { console.error(error); process.exitCode = 1 })
