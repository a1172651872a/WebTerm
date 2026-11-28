// Maintainer utility. Run after building the frontend and a local WebTerm binary.
// All hosts, telemetry and directory entries are fixtures. The terminal is a
// loopback socket which prints a fixed transcript and never executes input.
const fs = require('node:fs')
const path = require('node:path')
const http = require('node:http')
const net = require('node:net')
const crypto = require('node:crypto')
const { spawn } = require('node:child_process')
const { createRequire } = require('node:module')
const root = path.resolve(__dirname, '..')
const { chromium } = createRequire(path.join(root, 'web/package.json'))('playwright')
const sleep = ms => new Promise(resolve => setTimeout(resolve, ms))
const listen = server => new Promise(resolve => server.listen(0, '127.0.0.1', () => resolve(server.address().port)))

async function main() {
  const binary = process.env.WEBTERM_TEST_BINARY
  if (!binary) throw Error('Set WEBTERM_TEST_BINARY to a locally built WebTerm executable.')
  const workspace = path.join(root, '.local')
  fs.mkdirSync(workspace, { recursive: true })
  const data = fs.mkdtempSync(path.join(workspace, 'docs-demo-'))
  const images = path.join(root, 'docs', 'images')
  fs.mkdirSync(images, { recursive: true })
  const transcript = ['\x1b[1;36mWebTerm / documentation lab\x1b[0m', '', 'demo@console:~$ ls /srv/atlas', 'assets/  config/  releases/  README.md', '', 'demo@console:~$ cat /srv/atlas/VERSION', 'atlas-documentation 1.4.2', '', 'demo@console:~$ '].join('\r\n')
  const terminal = net.createServer(socket => { socket.on('error', () => {}); socket.on('data', () => {}); socket.write(transcript) })
  const terminalPort = await listen(terminal)
  const probe = net.createServer()
  const port = await listen(probe)
  await new Promise(resolve => probe.close(resolve))
  const origin = `http://127.0.0.1:${port}`
  const password = crypto.randomBytes(24).toString('hex')
  const app = spawn(binary, ['-listen', `127.0.0.1:${port}`, '-data', data, '-web', path.join(root, 'web', 'dist')], { windowsHide: true, stdio: 'ignore', env: { ...process.env, WEBTERM_MASTER_KEY: crypto.randomBytes(32).toString('base64'), WEBTERM_ADMIN_PASSWORD: password, WEBTERM_SECURE_COOKIE: '0' } })
  let browser, sampler
  try {
    for (let i = 0; i < 150; i++) { if (await fetch(origin + '/healthz').then(r => r.ok).catch(() => false)) break; await sleep(100) }
    browser = await chromium.launch({ headless: true, executablePath: process.env.WEBTERM_CHROME_PATH || undefined })
    const context = await browser.newContext({ viewport: { width: 1536, height: 960 }, deviceScaleFactor: 1, locale: 'zh-CN', timezoneId: 'UTC' })
    const page = await context.newPage()
    page.setDefaultTimeout(12000)
    const shot = async name => { await page.mouse.move(1,1); await page.evaluate(() => document.fonts.ready); await sleep(350); await page.screenshot({ path: path.join(images, name + '.png'), animations: 'disabled' }) }
    await page.goto(origin)
    await page.locator('.login-card').waitFor()
    await shot('login')
    async function post(route, body) { const res = await context.request.post(origin + '/api/v1' + route, { data: body, headers: { 'X-WebTerm-Request':'1' } }); if (!res.ok()) throw Error(route + ': ' + res.status()); return res.json() }
    await post('/auth/login', { username: 'admin', password })
    const edge = 'Atlas · edge-01'
    for (const [name,address,group] of [[edge,'192.0.2.10','Atlas'],['Atlas · worker-02','192.0.2.11','Atlas'],['Lumen · storage','198.51.100.12','Lumen']]) {
      await post('/hosts',{ name,address,group,port:22,protocol:'ssh',username:'demo',password:crypto.randomBytes(16).toString('hex'),auth_type:'password',collect_mode:'agent' })
    }
    const consoleName = 'Lab · console'
    await post('/hosts',{ name:consoleName,address:'127.0.0.1',group:'Lab',port:terminalPort,protocol:'telnet',username:'demo',auth_type:'password' })
    let seq=0
    const metric = () => ({ hostname:'edge-01', os:'Debian GNU/Linux', kernel:'6.12.0', uptime_seconds:1123920, cpu:34+Math.round(9*Math.sin(++seq/2)), cpu_count:4, cpu_cores:[0,1,2,3].map(i=>({name:'cpu'+i,percent:[21,47,31,38][i]})), load1:0.64,load5:0.58,load15:0.42,memory_percent:38,memory_used:3264175144,memory_total:8589934592,swap_total:1073741824,swap_used:0,disk_percent:24,disk_used:30923764531,disk_total:128849018880,network_rx:567890,network_tx:234560,at:Date.now()/1000 })
    const files = ['assets/','config/','releases/','shared/','CHANGELOG.md','README.md','atlas.service','deploy.yaml','version.json'].map((entry,i) => { const name=entry.replace(/\/$/,''); const dir=entry.endsWith('/'); return { name,path:'/'+name,directory:dir,size:dir?0:(i+1)*742,mode_octal:dir?'0755':'0644',uid:1000,gid:1000,modified:1760616000+i*300 } })
    await page.route('**/hosts/*/files?*', r=>r.fulfill({json:{path:'/',items:files}}))
    await page.route('**/hosts/*/metrics',r=>r.fulfill({json:metric()}))
    sampler = http.createServer((req,res)=>{ res.writeHead(200,{'Content-Type':'text/event-stream','Access-Control-Allow-Origin':origin,'Access-Control-Allow-Credentials':'true','Cache-Control':'no-store'}); const tick=()=>res.write(`event: metrics\ndata: ${JSON.stringify(metric())}\n\n`); tick(); const timer=setInterval(tick,420); res.on('close',()=>clearInterval(timer)) })
    const samplePort = await listen(sampler)
    await page.route('**/hosts/*/metrics/stream?*',r=>r.continue({url:`http://127.0.0.1:${samplePort}/metrics`}))
    await page.reload()
    const sidebar=page.locator('.sidebar')
    await sidebar.getByRole('button',{name:/主机管理/}).click()
    await page.getByRole('heading',{name:'主机管理'}).waitFor()
    await shot('hosts')
    await sidebar.getByText(edge,{exact:true}).click()
    await page.getByRole('button',{name:'文件',exact:true}).click()
    await page.getByRole('button',{name:'README.md',exact:true}).waitFor()
    await sleep(1600)
    await shot('files')
    await sidebar.getByText(consoleName,{exact:true}).click()
    await page.getByRole('button',{name:'终端',exact:true}).click()
    await page.getByRole('button',{name:'打开终端',exact:true}).click()
    await page.locator('.terminal-tabs.inline .terminal-tab.active .dot.ok').waitFor()
    await sleep(800)
    await shot('terminal')
    console.log('Captured login, hosts, files and terminal from isolated documentation fixtures.')
  } finally { if(browser) await browser.close(); sampler?.close(); terminal.close(); app.kill() }
}
main().catch(err=>{console.error(err);process.exitCode=1})
