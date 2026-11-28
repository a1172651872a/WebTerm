const fs = require('node:fs')
const pause = ms => new Promise(resolve => setTimeout(resolve, ms))

// Measure warmed production interactions separately from Playwright's role
// queries, which walk the accessibility tree on the same browser main thread.
async function measureInteractions({ page, context, name, hostName, reportPath }) {
  const cdp = name === 'chromium' ? await context.newCDPSession(page) : null
  const trace = []
  let traceComplete
  if (cdp) {
    cdp.on('Tracing.dataCollected', ({ value }) => trace.push(...value))
    traceComplete = new Promise(resolve => cdp.once('Tracing.tracingComplete', resolve))
    await cdp.send('Profiler.enable')
  }
  const click = (scope, label) => page.evaluate(({ scope, label }) => {
    const button = [...document.querySelectorAll(scope + ' button')].find(element => element.textContent.trim() === label || label === '终端' && element.textContent.trim().startsWith(label))
    if (!button) throw new Error(`Missing ${scope}: ${label}`)
    const start = performance.now()
    button.click()
    return new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve(performance.now() - start))))
  }, { scope, label })
  await click('.sidebar', '工作台')
  await page.evaluate(hostName => [...document.querySelectorAll('.sidebar-host')].find(element => element.querySelector('strong')?.textContent === hostName)?.click(), hostName)
  for (const label of ['文件', '进程', '网络']) { await click('.panel-tabs', label); await pause(1600) }
  await page.evaluate(() => { qaLongTasks.length = 0; qaPhases.push({ name: 'warmed-interactions', at: performance.now() }) })
  const listWorkers = () => page.workers().filter(worker => worker.url().includes('listQuery.worker'))
  const workersBefore = listWorkers()
  let workerCreated = 0, workerClosed = 0
  for (const worker of workersBefore) worker.on('close', () => workerClosed++)
  const onWorker = worker => {
    if (!worker.url().includes('listQuery.worker')) return
    workerCreated++
    worker.on('close', () => workerClosed++)
  }
  page.on('worker', onWorker)
  if (!workersBefore.length) throw new Error('Warmed list panels did not retain their query workers')
  if (cdp) await cdp.send('Tracing.start', { categories: 'devtools.timeline,v8.execute,disabled-by-default-devtools.timeline', transferMode: 'ReportEvents' })
  if (cdp) await cdp.send('Profiler.start')
  const report = { createdAt: new Date().toISOString(), browser: name, fixture: 'warmed production UI and 5000-file/process/port API fixtures; direct DOM click avoids accessibility-query CPU overhead', frameDelays: [], longTasksSupported: await page.evaluate(() => PerformanceObserver.supportedEntryTypes?.includes('longtask')), longTasks: [] }
  try {
    for (let index = 0; index < 30; index++) {
      const label = ['文件', '进程', '网络'][index % 3]
      await page.evaluate(label => qaPhases.push({ name: `switch-${label}`, at: performance.now() }), label)
      report.frameDelays.push({ action: label, ms: await click('.panel-tabs', label) })
      await pause(1200)
    }
    report.longTasks = await page.evaluate(() => qaLongTasks)
    const workersAfter = listWorkers()
    page.off('worker', onWorker)
    if (workerCreated || workerClosed || workersAfter.length !== workersBefore.length) {
      throw new Error(`Panel navigation recreated list workers (${workersBefore.length} before, ${workersAfter.length} after, ${workerCreated} created, ${workerClosed} closed)`)
    }
    const values = report.frameDelays.map(entry => entry.ms).sort((a, b) => a - b)
    report.nextPaintMs = { p95: values[Math.floor(values.length * .95)], max: values.at(-1) }
    report.longestTask = Math.max(0, ...report.longTasks.map(task => task.duration))
    report.result = report.longTasksSupported && report.longestTask >= 50 ? 'performance-budget-exceeded' : report.longTasksSupported ? 'passed-in-this-scenario' : 'long-task-api-unavailable'
  } finally {
    if (cdp) {
      const { profile } = await cdp.send('Profiler.stop')
      fs.writeFileSync(reportPath.replace(/\.json$/, '.cpuprofile'), JSON.stringify(profile))
      await cdp.send('Tracing.end'); await traceComplete; fs.writeFileSync(reportPath.replace(/\.json$/, '.trace.json'), JSON.stringify({ traceEvents: trace })); await cdp.detach()
    }
    fs.writeFileSync(reportPath, JSON.stringify(report, null, 2))
  }
  console.log(`PERF ${name}: warmed tab switches, next paint p95 ${report.nextPaintMs.p95.toFixed(1)}ms, ${report.longTasks.length} observed Long Tasks, longest ${report.longestTask}ms`)
  await click('.sidebar', '设置')
  await click('.sidebar', '工作台')
  return report
}

module.exports = { measureInteractions }
