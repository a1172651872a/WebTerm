const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const { pathToFileURL } = require('node:url')
const { createRequire } = require('node:module')
const root = path.resolve(__dirname, '..'), webRequire = createRequire(path.join(root, 'web/package.json'))
const { chromium, firefox } = webRequire('playwright')
const harness = String.raw`
import React, { StrictMode, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { useListQuery } from './src/useListQuery.js'
const qa = window.qa = { posts: [], snapshots: [], live: 0, inFlight: 0, maximumInFlight: 0, sample: 0, count: 0, pending: true }
const NativeWorker = window.Worker
window.Worker = class extends NativeWorker {
  constructor(...args) { super(...args); this.timers = new Set(); this.active = true; qa.live++ }
  set onmessage(callback) {
    super.onmessage = event => {
      const timer = setTimeout(() => { this.timers.delete(timer); qa.inFlight--; if (this.active) callback(event) }, 200)
      this.timers.add(timer)
    }
  }
  postMessage(message) { qa.posts.push({ id: message.id, sample: message.items?.[0]?.sample }); qa.inFlight++; qa.maximumInFlight = Math.max(qa.maximumInFlight, qa.inFlight); super.postMessage(message) }
  terminate() { if (!this.active) return; this.active = false; qa.live--; for (const timer of this.timers) clearTimeout(timer); this.timers.clear(); super.terminate() }
}
const items = sample => Array.from({length:5000},(_,index)=>({pid:index+1,ppid:0,name:'process'+index,user:'qa',cpu:index,sample}))
function Probe() {
  const [rows,setRows] = useState(()=>items(0)), [options,setOptions] = useState({kind:'processes',sort:'cpu',resourceKey:'A'})
  const result = useListQuery(rows,options)
  qa.update = sample => setRows(items(sample))
  qa.options = patch => setOptions(value=>({...value,...patch}))
  qa.sample = result.items.slice(0,1)[0]?.sample ?? null
  qa.count = result.count; qa.pending = result.pending
  qa.rows = result.items
  qa.snapshots.push({resourceKey:options.resourceKey,sample:qa.sample})
  return <pre>{JSON.stringify({sample:qa.sample,count:qa.count,pending:qa.pending})}</pre>
}
const root = createRoot(document.getElementById('root'))
qa.leave = () => root.render(null)
root.render(<StrictMode><Probe /></StrictMode>)
`
;(async () => {
  const { createServer } = await import(pathToFileURL(webRequire.resolve('vite')).href)
  const entryName = `.qa-list-${process.pid}.jsx`, entry = path.join(root, 'web', entryName)
  fs.writeFileSync(entry, harness)
  let server, browser
  const report = { createdAt: new Date().toISOString(), browsers: [] }
  try {
    server = await createServer({ root: path.join(root, 'web'), configFile: false, logLevel: 'error', plugins: [{ name: 'query-qa', configureServer(server) { server.middlewares.use('/__qa/list', (_, res) => { res.setHeader('Content-Type','text/html'); res.end(`<div id="root"></div><script type="module" src="/${entryName}"></script>`) }) } }], server: { host: '127.0.0.1', port: 0 } })
    await server.listen()
    for (const name of (process.env.WEBTERM_TEST_BROWSERS || 'chromium,firefox').split(',')) {
      browser = await (name === 'firefox' ? firefox : chromium).launch({ headless: true, executablePath: name === 'chromium' && process.platform === 'win32' ? 'C:/Program Files/Google/Chrome/Application/chrome.exe' : undefined })
      const page = await browser.newPage(), errors = []
      page.on('pageerror', error => errors.push(error.message))
      await page.goto(`http://127.0.0.1:${server.httpServer.address().port}/__qa/list`)
      await page.waitForFunction(() => qa.count === 5000 && !qa.pending)
      await page.evaluate(() => { qa.inFlight = 0; qa.maximumInFlight = 0; qa.posts.length = 0; let sample = 0; qa.timer = setInterval(() => qa.update(++sample),40) })
      await page.waitForFunction(() => qa.sample >= 2)
      assert(await page.evaluate(() => qa.maximumInFlight === 1), 'list queries overlapped')
      assert(await page.evaluate(() => qa.posts.length <= Math.ceil((qa.posts.at(-1)?.sample || 0)/3) + 3), 'intermediate samples were queued without a bound')
      await page.evaluate(() => { clearInterval(qa.timer); qa.update(99) })
      await page.waitForFunction(() => qa.sample === 99)
      await page.evaluate(() => { qa.update(100); qa.options({search:'missing'}) })
      await page.waitForFunction(() => qa.count === 0 && !qa.pending)
      await page.evaluate(() => qa.options({search:''}))
      await page.waitForFunction(() => qa.sample === 100)
      await page.evaluate(() => { qa.options({search:'',resourceKey:'B'}); qa.update(101) })
      await page.waitForFunction(() => qa.sample === 101)
      assert(!(await page.evaluate(() => qa.snapshots.some(value=>value.resourceKey==='B' && value.sample===100))), 'old resource rows displayed under a new key')
      const completedPosts = await page.evaluate(() => qa.posts.length)
      await page.evaluate(() => qa.options({keepWorker:true}))
      await page.waitForTimeout(250)
      assert.equal(await page.evaluate(() => qa.posts.length), completedPosts, 'keepWorker change repeated an already completed query')
      await page.evaluate(() => qa.options({enabled:false}))
      await page.waitForTimeout(50)
      await page.evaluate(() => qa.options({enabled:true}))
      await page.waitForTimeout(250)
      assert.equal(await page.evaluate(() => qa.posts.length), completedPosts, 'enable/disable repeated an unchanged query')
      await page.evaluate(() => { qa.options({enabled:false}); qa.rowsBeforePause=qa.rows; qa.update(102); qa.postsBeforePause=qa.posts.length })
      await page.waitForTimeout(350)
      assert.equal(await page.evaluate(() => qa.live),1,'kept worker was terminated while hidden')
      assert.equal(await page.evaluate(() => qa.posts.length),await page.evaluate(() => qa.postsBeforePause),'hidden list kept submitting new samples')
      assert.equal(await page.evaluate(() => qa.sample),101,'hidden list replaced its last completed result')
      assert(await page.evaluate(() => qa.rows === qa.rowsBeforePause),'hidden list rebuilt its indexed rows for an unpublished sample')
      await page.evaluate(() => qa.options({enabled:true}))
      await page.waitForFunction(() => qa.sample === 102 && qa.live === 1)
      await page.evaluate(() => qa.leave())
      await page.waitForFunction(() => qa.live === 0)
      assert.deepEqual(errors,[])
      report.browsers.push({name,version:browser.version(),tests:'sampling faster than delayed Worker delivery, bounded latest-sample queue, intermediate results, lifecycle-only toggle deduplication, latest filtering and resource isolation, hidden pause with retained Worker/result, latest-sample resume and StrictMode cleanup'})
      console.log(`PASS ${name}: bounded worker queue, query/resource isolation, lifecycle deduplication, pause/resume and cleanup`)
      await browser.close(); browser=null
    }
    fs.writeFileSync(path.join(root,'.local/list-query-verification.json'),JSON.stringify(report,null,2))
  } finally { if(browser)await browser.close();if(server)await server.close();fs.rmSync(entry,{force:true}) }
})().catch(error=>{console.error(error);process.exitCode=1})
