// Launch an isolated, headed app with a Telnet echo fixture for actual OS IME
// testing. No shell commands or real credentials are entered in the browser.
const fs = require('node:fs')
const path = require('node:path')
const net = require('node:net')
const crypto = require('node:crypto')
const { spawn } = require('node:child_process')
const { createRequire } = require('node:module')
const root = path.resolve(__dirname, '..')
const { chromium, firefox } = createRequire(path.join(root, 'web/package.json'))('playwright')
const name = process.env.WEBTERM_IME_BROWSER || 'chromium'
const pause = ms => new Promise(resolve => setTimeout(resolve, ms))
;(async () => {
  const listen = net.createServer()
  await new Promise(resolve => listen.listen(0, '127.0.0.1', resolve))
  const port = listen.address().port
  await new Promise(resolve => listen.close(resolve))
  const echo = net.createServer(socket => { socket.on('error', () => {}); socket.write('OS IME verification echo fixture\r\n$ '); socket.on('data', bytes => { if (bytes[0] !== 255) socket.write(bytes) }) })
  await new Promise(resolve => echo.listen(0, '127.0.0.1', resolve))
  const data = fs.mkdtempSync(path.join(root, '.local', 'qa-ime-')), password = crypto.randomBytes(24).toString('hex')
  const child = spawn(path.join(root, '.local/webterm-ops-qa.exe'), ['-listen', `127.0.0.1:${port}`, '-data', data, '-web', path.join(root, 'web/dist')], { windowsHide: true, stdio: 'ignore', env: { ...process.env, WEBTERM_MASTER_KEY: crypto.randomBytes(32).toString('base64'), WEBTERM_ADMIN_PASSWORD: password, WEBTERM_SECURE_COOKIE: '0' } })
  let browser, timer
  const reportPath = path.join(root, '.local', `ime-${name}.json`)
  try {
    const origin = `http://127.0.0.1:${port}`, until = Date.now() + 15000
    while (Date.now() < until) { try { if ((await fetch(origin + '/healthz')).ok) break } catch {}; await pause(150) }
    browser = await (name === 'firefox' ? firefox : chromium).launch({ headless: false, executablePath: name === 'chromium' ? 'C:/Program Files/Google/Chrome/Application/chrome.exe' : undefined })
    const context = await browser.newContext({ viewport: { width: 1600, height: 1000 } })
    await context.request.post(origin + '/api/v1/auth/login', { headers: { 'X-WebTerm-Request': '1' }, data: { username: 'admin', password } })
    await context.request.post(origin + '/api/v1/hosts', { headers: { 'X-WebTerm-Request': '1' }, data: { name: `OS IME ${name}`, address: '127.0.0.1', port: echo.address().port, username: 'qa', protocol: 'telnet', auth_type: 'password' } })
    const page = await context.newPage(), sent = []
    page.on('websocket', socket => { if (socket.url().includes('/ws/terminal/')) socket.on('framesent', frame => { if (Buffer.isBuffer(frame.payload)) sent.push(frame.payload.toString()) }) })
    await page.addInitScript(() => {
      window.imeEvents = []
      for (const type of ['compositionstart', 'compositionupdate', 'compositionend', 'input', 'keydown']) document.addEventListener(type, event => { if (event.target.classList?.contains('xterm-helper-textarea')) imeEvents.push({ type, data: event.data, key: event.key, composing: event.isComposing, at: performance.now() }) }, true)
    })
    await page.goto(origin)
    await page.getByRole('button', { name: '打开终端', exact: true }).click()
    await page.locator('.terminal-tabs.inline .terminal-tab.active .dot.ok').waitFor()
    await page.locator('.terminal-pane.is-active .xterm-helper-textarea').focus()
    await page.evaluate(name => { document.title = `WebTerm 系统输入法验收 ${name}` }, name)
    timer = setInterval(async () => {
      if (page.isClosed()) return
      const observation = await page.evaluate(() => { const textarea = document.querySelector('.terminal-pane.is-active .xterm-helper-textarea'); const rect = textarea?.getBoundingClientRect(); return { events: imeEvents, textarea: rect?.toJSON(), focused: document.activeElement === textarea } }).catch(() => null)
      if (observation) fs.writeFileSync(reportPath, JSON.stringify({ browser: name, version: browser.version(), source: 'actual OS key input must be supplied; launching alone does not pass', observedAt: new Date().toISOString(), sent, ...observation }, null, 2))
    }, 1000)
    console.log(`IME QA ready: ${name}; ${origin}; report ${reportPath}`)
    while (!page.isClosed()) await pause(1000)
  } finally { clearInterval(timer); if (browser) await browser.close(); child.kill(); echo.close() }
})().catch(error => { console.error(error); process.exitCode = 1 })
