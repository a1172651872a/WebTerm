const assert = require('node:assert/strict')
const fs = require('node:fs')
const pause = ms => new Promise(resolve => setTimeout(resolve, ms))

// Opt in with WEBTERM_SOAK_MINUTES=30 when running verify-frontend.cjs.
// Use the production app, real terminal transport and deterministic large
// API fixtures. Histories are bounded so the observer cannot create a leak.
async function runSoak({ page, context, name, minutes, hosts, api, errors, liveWorkers, transport, output, reportPath }) {
  assert(Number.isFinite(minutes) && minutes > 0 && minutes <= 240, 'Invalid soak duration')
  const sessions = (await api('GET', '/terminals')).items.filter(session => session.hostID === hosts.terminal.id)
  assert.equal(sessions.length, 1)
  const originalSession = sessions[0].id, originalTransport = transport()
  const cdp = name === 'chromium' ? await context.newCDPSession(page) : null
  if (cdp) await cdp.send('Performance.enable')
  const report = { startedAt: new Date().toISOString(), requestedMinutes: minutes, fixture: 'production app, local Telnet echo and 5000-file/process/port/peer API fixtures', browser: name, samples: [], cycles: 0, result: 'running', heapSupported: !!cdp, osIME: 'not tested' }
  const save = () => fs.writeFileSync(reportPath, JSON.stringify(report, null, 2))
  const sidebar = label => page.locator('.sidebar').getByRole('button', { name: label, exact: true })
  const host = value => page.locator('.sidebar .sidebar-host').filter({ has: page.getByText(value.name, { exact: true }) }).click()
  const button = async label => { await page.locator('.sidebar-brand').hover(); await page.locator('.panel-tabs').getByRole('button', { name: label === '终端' ? /^终端/ : label, exact: label !== '终端' }).click() }
  await page.evaluate(() => { qaAudit.recordHistory = false; qaReads.length = 0; qaStreams.length = 0; qaLongTasks.length = 0; qaAudit.feedback.length = 0; qaPhases.push({ name: 'soak', at: performance.now() }) })
  const started = Date.now(), deadline = started + minutes * 60000
  let sampledAt = 0
  async function sample() {
    if (cdp) await cdp.send('HeapProfiler.collectGarbage')
    const data = await page.evaluate(() => ({
      pendingReads: qaAudit.pendingReads, reads: qaAudit.reads, streams: qaAudit.streams,
      intervals: qaAudit.intervals.size, timeouts: qaAudit.timeouts.size, frames: qaAudit.frames.size,
      domNodes: document.querySelectorAll('*').length, longTaskCount: qaLongTasks.length,
      longestTask: Math.max(0, ...qaLongTasks.map(task => task.duration)),
    }))
    if (cdp) {
      const { metrics } = await cdp.send('Performance.getMetrics')
      const values = Object.fromEntries(metrics.map(metric => [metric.name, metric.value]))
      Object.assign(data, { heapBytes: values.JSHeapUsedSize, nodes: values.Nodes, documents: values.Documents, listeners: values.JSEventListeners })
    }
    Object.assign(data, { elapsedSeconds: Math.round((Date.now() - started) / 1000), cycles: report.cycles, workers: liveWorkers.size, ...transport() })
    report.samples.push(data)
    sampledAt = Date.now()
    assert.deepEqual(errors, [], 'browser exception during soak')
    assert.deepEqual(transport(), originalTransport, 'navigation replaced or closed the original terminal socket')
    assert.equal(data.pendingReads, 0, 'reads still pending in settled hidden workbench')
    assert(data.workers <= 4, 'list workers accumulated after exit')
    assert(data.frames <= 6, 'animation frames accumulated')
    const baseline = report.samples[0]
    assert(data.streams <= baseline.streams, 'hidden workbench streams accumulated')
    assert(data.intervals <= baseline.intervals + 1, 'intervals accumulated')
    assert(data.timeouts <= baseline.timeouts + 6, 'timeouts accumulated')
    assert(data.domNodes <= baseline.domNodes + 20, 'DOM nodes accumulated in the same settled page')
    if (data.heapBytes && report.samples.length > 5) assert(data.heapBytes <= baseline.heapBytes + Math.max(16 * 1024 * 1024, baseline.heapBytes * .5), 'collected JS heap grew beyond soak budget')
    if (data.listeners) assert(data.listeners <= baseline.listeners + 200, 'event listeners accumulated')
    console.log(`SOAK ${name}: ${data.elapsedSeconds}s, ${report.cycles} cycles, reads=${data.pendingReads}, streams=${data.streams}, workers=${data.workers}, intervals=${data.intervals}, heap=${data.heapBytes ? (data.heapBytes / 1048576).toFixed(1) + ' MiB' : 'unsupported'}`)
    save()
  }
  try {
    await sidebar('设置').click()
    await pause(1100)
    await sample()
    while (Date.now() < deadline) {
      await sidebar('工作台').click()
      await host(hosts.lists)
      await button('文件')
      await page.locator('.file-status').getByText(/5000 项/).waitFor()
      await page.getByLabel('过滤当前目录', { exact: true }).fill('file049')
      await page.locator('.file-status').getByText(/100 项/).waitFor()
      await page.getByLabel('过滤当前目录', { exact: true }).fill('')
      await page.locator('.file-status').getByText(/5000 项/).waitFor()
      await button('进程')
      await page.locator('.toolbar-count').getByText(/5000 个进程/).waitFor()
      await page.getByLabel('进程树', { exact: true }).check()
      await page.getByRole('button', { name: '折叠子进程', exact: true }).first().click()
      await page.getByRole('button', { name: '展开子进程', exact: true }).first().click()
      await button('网络')
      await page.locator('.net-live-state').filter({ hasText: '5000 个端口' }).waitFor()
      await page.locator('.net-main-table tr.proc-row').filter({ hasText: 'socket00000' }).click()
      await page.locator('.net-details .proc-pop-foot').filter({ hasText: '共 5000 条连接' }).waitFor()
      await page.getByLabel('关闭连接明细', { exact: true }).click()
      await host(hosts.alternate)
      await button('进程')
      await page.locator('.toolbar-count').getByText(/5000 个进程/).waitFor()
      await host(hosts.terminal)
      await button('终端')
      await page.locator('.terminal-tabs.inline .terminal-tab.active .dot.ok').waitFor()
      const marker = `qa-soak-${report.cycles}`
      const input = page.locator('.terminal-pane.is-active .xterm-helper-textarea')
      await input.focus()
      await page.keyboard.insertText(marker)
      await input.press('Enter')
      if (output) {
        const until = Date.now() + 5000
        while (!output().includes(marker) && Date.now() < until) await pause(50)
        assert(output().includes(marker), 'original terminal stopped echoing input')
      }
      const listed = await api('GET', '/terminals')
      assert(listed.items.some(session => session.id === originalSession), 'original terminal session disappeared')
      await sidebar('设置').click()
      await pause(1100)
      report.cycles++
      if (Date.now() - sampledAt >= 60000) await sample()
      await pause(Math.min(8000, Math.max(0, deadline - Date.now())))
    }
    await sample()
    report.elapsedSeconds = (Date.now() - started) / 1000
    assert(report.elapsedSeconds >= minutes * 60, 'soak did not run for the requested duration')
    const feedback = await page.evaluate(() => qaAudit.feedback)
    feedback.sort((a, b) => a - b)
    report.clickNextFrameMs = { count: feedback.length, p95: feedback[Math.floor(feedback.length * .95)], max: feedback.at(-1), meaning: 'two animation-frame callbacks after click; does not certify every action has visible feedback' }
    report.result = 'passed'
    console.log(`PASS ${name}: ${report.elapsedSeconds.toFixed(1)}s real-time soak and ${report.cycles} navigation cycles; terminal remained open`)
  } catch (error) {
    report.result = 'failed'; report.error = error.message
    await page.screenshot({ path: reportPath.replace(/\.json$/, '-failure.png'), animations: 'disabled' }).catch(() => {})
    report.failureText = await page.locator('body').innerText().catch(() => '')
    throw error
  }
  finally { report.finishedAt = new Date().toISOString(); save(); if (cdp) await cdp.detach() }
  await sidebar('工作台').click()
  await host(hosts.terminal)
  await button('终端')
  return report
}

module.exports = { runSoak }
