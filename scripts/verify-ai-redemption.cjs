const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const net = require('node:net')
const http = require('node:http')
const crypto = require('node:crypto')
const { spawn } = require('node:child_process')
const { createRequire } = require('node:module')
const root = path.resolve(__dirname, '..')
const { chromium } = createRequire(path.join(root, 'web', 'package.json'))('playwright')
const pause = ms => new Promise(resolve => setTimeout(resolve, ms))
const types = [['free', '免费用户', 2], ['vip', 'VIP用户', 4], ['svip', 'SVIP用户', 6], ['starlight', '星耀用户', 8]]

async function freePort() {
  const server = net.createServer()
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve))
  const port = server.address().port
  await new Promise(resolve => server.close(resolve))
  return port
}
async function waitFor(check, description, timeout = 20000) {
  const end = Date.now() + timeout
  while (Date.now() < end) { if (await check()) return; await pause(75) }
  throw new Error(`Timed out: ${description}`)
}

;(async () => {
  fs.mkdirSync(path.join(root, '.local'), { recursive: true })
  const data = fs.mkdtempSync(path.join(root, '.local', 'qa-ai-redemption-'))
  const password = crypto.randomBytes(24).toString('hex'), port = await freePort(), origin = `http://127.0.0.1:${port}`
  const checks = [], screenshots = [], errors = [], calls = []
  const report = { createdAt: new Date().toISOString(), fixture: 'isolated SQLite and local mock AI; expiration/migration boundaries are covered by Go tests', checks, screenshots }
  const pass = name => { checks.push(name); console.log('PASS ' + name) }
  const upstream = http.createServer(async (request, response) => {
    response.setHeader('Content-Type', 'application/json')
    if (request.url.endsWith('/models')) { response.end(JSON.stringify({ data: types.map(([id]) => ({ id: `qa-${id}` })) })); return }
    const chunks = []
    for await (const chunk of request) chunks.push(chunk)
    const body = JSON.parse(Buffer.concat(chunks).toString() || '{}')
    calls.push(body.model)
    response.end(JSON.stringify({ choices: [{ message: { role: 'assistant', content: `QA reply: ${body.model}` } }] }))
  })
  await new Promise(resolve => upstream.listen(0, '127.0.0.1', resolve))
  const binary = process.env.WEBTERM_TEST_BINARY || path.join(root, '.local', process.platform === 'win32' ? 'webterm-ai-vip-qa.exe' : 'webterm-ai-vip-qa')
  const webDirectory = process.env.WEBTERM_TEST_WEB_DIR || path.join(root, '.local', 'ai-vip-preview-build')
  const log = fs.openSync(path.join(data, 'server.log'), 'w')
  const child = spawn(binary, ['-listen', `127.0.0.1:${port}`, '-data', data, '-web', webDirectory], { windowsHide: true, stdio: ['ignore', log, log], env: { ...process.env, WEBTERM_MASTER_KEY: crypto.randomBytes(32).toString('base64'), WEBTERM_ADMIN_PASSWORD: password, WEBTERM_SECURE_COOKIE: '0' } })
  child.on('error', error => errors.push(error.message))
  let browser
  try {
    await waitFor(async () => { try { return (await fetch(origin + '/healthz')).ok } catch { return false } }, 'QA server start')
    browser = await chromium.launch({ headless: true, executablePath: process.env.WEBTERM_CHROME_PATH || (process.platform === 'win32' ? 'C:/Program Files/Google/Chrome/Application/chrome.exe' : undefined) })
    report.browser = browser.version()
    const admin = await browser.newContext({ viewport: { width: 1440, height: 1100 } })
    const clients = {}
    async function response(context, method, route, body) {
      const res = await context.request.fetch(origin + '/api/v1' + route, { method, data: body, headers: { 'X-WebTerm-Request': '1' } })
      const text = await res.text()
      return { status: res.status(), body: text ? JSON.parse(text) : null }
    }
    async function api(context, method, route, body, expected = 200) {
      const result = await response(context, method, route, body)
      assert.equal(result.status, expected, `${method} ${route}: ${JSON.stringify(result.body)}`)
      return result.body
    }
    await api(admin, 'POST', '/auth/login', { username: 'admin', password })
    for (const name of ['alice', 'bob', 'cara', 'dave']) {
      clients[name] = await browser.newContext({ viewport: { width: 1440, height: 1000 } })
      await api(clients[name], 'POST', '/auth/register', { username: `qa-${name}`, password }, 201)
      await api(clients[name], 'POST', '/auth/login', { username: `qa-${name}`, password })
    }
    const plans = (await api(admin, 'GET', '/admin/ai/plans')).items
    assert.deepEqual(plans.map(item => item.id).sort(), ['free', 'starlight', 'svip', 'vip'])
    const allUsers = (await api(admin, 'GET', '/admin/users')).items
    const userID = name => allUsers.find(item => item.username === `qa-${name}`).id
    assert(allUsers.filter(item => item.role !== 'admin').every(item => item.plan_id === 'free'))
    const codeRoute = '/admin/ai/redemption-codes'
    await api(clients.alice, 'GET', codeRoute, undefined, 403)
    await api(clients.alice, 'POST', codeRoute, { plan_id: 'vip', duration: 'permanent', count: 1 }, 403)
    await api(admin, 'POST', codeRoute, { plan_id: 'free', duration: 'permanent', count: 1 }, 400)
    await api(admin, 'POST', codeRoute, { plan_id: 'vip', duration: 'month', count: 1 }, 400)
    await api(admin, 'POST', codeRoute, { plan_id: 'vip', duration: 'permanent', count: 101 }, 400)
    const profile = await api(admin, 'PUT', '/ai/global', { name: 'QA tier models', url: `http://127.0.0.1:${upstream.address().port}/v1`, api_key: 'qa-tier-api', models: types.map(([id]) => ({ id: `qa-${id}`, reasoning_effort: 'auto' })) })

    const page = await admin.newPage()
    page.on('pageerror', error => errors.push(error.message))
    await page.goto(origin)
    await page.locator('.sidebar').getByRole('button', { name: '设置', exact: true }).click()
    await page.locator('.settings-nav').getByRole('button', { name: 'AI 助手', exact: true }).click()
    for (const [id, name, quota] of types) {
      const card = page.getByLabel(`${name}设置`, { exact: true })
      await card.waitFor()
      await card.getByLabel(`${name}额度方式`, { exact: true }).selectOption('limited')
      const field = card.getByLabel(`${name}额度次数`, { exact: true })
      await field.fill('')
      assert(await field.isVisible(), 'empty quota input disappeared')
      await field.fill(String(quota))
      for (const [modelID] of types) await card.getByLabel(`${name}授权模型qa-${modelID}`, { exact: true }).setChecked(modelID === id)
    }
    for (const [id, name, quota] of types) {
      const card = page.getByLabel(`${name}设置`, { exact: true })
      const saved = page.waitForResponse(res => res.url().endsWith(`/admin/ai/plans/${id}`) && res.request().method() === 'PUT')
      await card.getByRole('button', { name: `保存${name}设置`, exact: true }).click()
      assert.equal((await saved).status(), 200)
      await waitFor(() => card.getByRole('button', { name: `保存${name}设置`, exact: true }).isEnabled(), `${name} settings saved`)
      if (id === 'free') for (const [otherID, otherName, otherQuota] of types.slice(1)) {
        assert.equal(await page.getByLabel(`${otherName}额度次数`, { exact: true }).inputValue(), String(otherQuota), 'saving free settings discarded another type quota draft')
        assert(await page.getByLabel(`${otherName}授权模型qa-${otherID}`, { exact: true }).isChecked(), 'saving free settings discarded another type model draft')
      }
    }
    for (const [id, , quota] of types) {
      await api(admin, 'PUT', `/admin/users/${userID('dave')}/plan`, { plan_id: id }, 204)
      const config = await api(clients.dave, 'GET', '/ai/config')
      assert.equal(config.usage.quota, quota)
      assert.deepEqual([...new Set(config.global_profiles.flatMap(p => p.models.map(m => m.id)))], [`qa-${id}`])
    }
    await api(admin, 'PUT', `/admin/users/${userID('dave')}/plan`, { plan_id: 'free' }, 204)
    assert.equal(await page.locator('.user-management-row').count(), 0, 'user management must be separate from AI settings')
    pass('four fixed user types independently save and enforce model authorizations and per-user monthly allowances; administrators remain separate')

    async function screenshot(target, name) {
      const file = path.join(data, name + '.png')
      await target.screenshot({ path: file, fullPage: true, animations: 'disabled' })
      screenshots.push(file)
    }
    async function generateUI(planID, duration, count = 1) {
      await page.getByLabel('兑换码升级类型', { exact: true }).selectOption(planID)
      await page.getByLabel('兑换码有效期限', { exact: true }).selectOption(duration)
      await page.getByLabel('生成数量', { exact: true }).fill(String(count))
      const created = page.waitForResponse(res => res.url().endsWith(codeRoute) && res.request().method() === 'POST')
      await page.getByRole('button', { name: '生成兑换码', exact: true }).click()
      const res = await created
      assert.equal(res.status(), 201)
      const result = await res.json()
      const output = page.getByLabel('新生成的兑换码', { exact: true })
      await waitFor(async () => (await output.locator('code').allTextContents()).includes(result.items[0].code), 'generated code displayed')
      const shown = await output.locator('code').allTextContents()
      assert(result.items.every(item => shown.includes(item.code)), 'generated codes were not all displayed')
      return result.items
    }
    const permanent = (await generateUI('vip', 'permanent'))[0]
    const yearCodes = await generateUI('svip', 'year', 2)
    const list = (await api(admin, 'GET', codeRoute)).items
    assert(list.every(item => !('code' in item) && !('code_hash' in item) && !('hash' in item)), 'list returned full codes or hashes')
    assert.equal(list.find(item => item.id === permanent.id).status, 'unused')
    await api(admin, 'POST', '/ai/redeem', { code: permanent.code }, 409)
    await api(clients.bob, 'DELETE', `${codeRoute}/${permanent.id}`, undefined, 403)
    await screenshot(page, 'administrator-four-types-codes')
    pass('administrator generates permanent and one-year codes through UI; full codes appear only at generation; ordinary users cannot manage codes')

    const chat = (context, model, expected = 200) => api(context, 'POST', '/ai/chat', { source: 'global', model, prompt: 'QA redemption allowance' }, expected)
    await chat(clients.alice, 'qa-free')
    await chat(clients.alice, 'qa-free')
    await chat(clients.alice, 'qa-free', 429)
    assert.equal((await api(clients.bob, 'GET', '/ai/config')).usage.used, 0)
    const own = await clients.alice.newPage()
    own.on('pageerror', error => errors.push(error.message))
    await own.goto(origin)
    await own.locator('.topbar').getByRole('button', { name: 'AI 助手', exact: true }).click()
    const drawer = own.getByRole('dialog', { name: 'AI 助手', exact: true })
    await drawer.getByRole('button', { name: '兑换码', exact: true }).click()
    async function redeemUI(code) {
      await drawer.getByLabel('升级兑换码', { exact: true }).fill(code)
      const redeemed = own.waitForResponse(res => res.url().endsWith('/ai/redeem') && res.request().method() === 'POST')
      await drawer.locator('form').getByRole('button', { name: '兑换升级', exact: true }).click()
      const res = await redeemed
      assert.equal(res.status(), 200)
      return res.json()
    }
    const vip = await redeemUI(permanent.code)
    assert.equal(vip.membership.plan_id, 'vip')
    assert.equal(vip.membership.permanent, true)
    assert.equal(vip.membership.plan_expires_at, 0)
    assert.equal((await api(clients.alice, 'GET', '/ai/config')).usage.used, 2, 'upgrade reset monthly consumption')
    await drawer.getByRole('button', { name: '问答', exact: true }).click()
    const models = drawer.getByLabel('使用模型', { exact: true })
    await waitFor(async () => (await models.locator('option').allTextContents()).some(text => text.includes('qa-vip')), 'model permissions refreshed after redemption')
    assert.equal(await models.locator('option[value="qa-free"]').count(), 0)
    await models.selectOption('qa-vip')
    assert((await drawer.getByLabel('当前模型用量', { exact: true }).textContent()).includes('2 / 4'), 'drawer quota did not refresh after redemption')
    await drawer.getByPlaceholder('输入问题或描述异常…', { exact: true }).fill('Verify redeemed VIP model')
    await drawer.getByRole('button', { name: '发送', exact: true }).click()
    await drawer.locator('.chat-bubble.assistant').getByText('QA reply: qa-vip', { exact: true }).waitFor()
    assert.equal((await api(clients.alice, 'GET', '/ai/config')).usage.used, 3)
    await api(clients.bob, 'POST', '/ai/redeem', { code: permanent.code }, 400)
    await api(admin, 'DELETE', `${codeRoute}/${permanent.id}`, undefined, 409)
    const usedCode = (await api(admin, 'GET', codeRoute)).items.find(item => item.id === permanent.id)
    assert.equal(usedCode.status, 'used')
    assert.equal(usedCode.redeemed_by, userID('alice'))
    pass('free user redeems a permanent upgrade once inside the assistant; model UI refreshes immediately and already-consumed monthly allowance is preserved')

    await drawer.getByRole('button', { name: '兑换码', exact: true }).click()
    const upgraded = await redeemUI(yearCodes[0].code)
    assert.equal(upgraded.membership.plan_id, 'svip')
    assert.equal(upgraded.membership.permanent_plan_id, 'vip')
    assert.equal(upgraded.membership.permanent, false)
    const secondsRemaining = upgraded.membership.plan_expires_at - Math.floor(Date.now() / 1000)
    assert(secondsRemaining > 364 * 86400 && secondsRemaining < 367 * 86400)
    const renewed = await redeemUI(yearCodes[1].code)
    const extension = renewed.membership.plan_expires_at - upgraded.membership.plan_expires_at
    assert(extension >= 365 * 86400 && extension <= 366 * 86400, 'same-tier year code did not extend existing expiration by one calendar year')
    const membershipView = drawer.getByLabel('当前用户类型', { exact: true })
    await waitFor(async () => (await membershipView.textContent()).includes('到期'), 'annual expiration displayed')
    await screenshot(own, 'annual-membership-in-assistant')
    await drawer.getByRole('button', { name: '问答', exact: true }).click()
    await waitFor(async () => (await models.locator('option').allTextContents()).some(text => text.includes('qa-svip')), 'second upgrade refreshed model list without login or page reload')
    assert.equal(await models.locator('option[value="qa-vip"]').count(), 0)
    await drawer.getByRole('button', { name: '兑换码', exact: true }).click()
    const lower = (await api(admin, 'POST', codeRoute, { plan_id: 'vip', duration: 'year', count: 1 }, 201)).items[0]
    await api(clients.alice, 'POST', '/ai/redeem', { code: lower.code }, 409)
    assert.equal((await api(admin, 'GET', codeRoute)).items.find(item => item.id === lower.id).status, 'unused')
    await api(clients.bob, 'POST', '/ai/redeem', { code: lower.code })
    pass('year upgrade preserves permanent base and displays expiration; same-tier year code extends expiration; rejected downgrade leaves code unused for another eligible user')

    const starCodes = (await api(admin, 'POST', codeRoute, { plan_id: 'starlight', duration: 'permanent', count: 2 }, 201)).items
    const star = await api(clients.alice, 'POST', '/ai/redeem', { code: starCodes[0].code })
    assert.equal(star.membership.plan_id, 'starlight')
    assert.equal(star.membership.permanent, true)
    const sameYear = (await api(admin, 'POST', codeRoute, { plan_id: 'starlight', duration: 'year', count: 1 }, 201)).items[0]
    await api(clients.alice, 'POST', '/ai/redeem', { code: sameYear.code }, 409)
    assert.equal((await api(admin, 'GET', codeRoute)).items.find(item => item.id === sameYear.id).status, 'unused')
    await api(clients.cara, 'POST', '/ai/redeem', { code: sameYear.code })
    const raceCode = (await api(admin, 'POST', codeRoute, { plan_id: 'svip', duration: 'permanent', count: 1 }, 201)).items[0]
    const race = await Promise.all([clients.bob, clients.dave].map(client => response(client, 'POST', '/ai/redeem', { code: raceCode.code })))
    assert.deepEqual(race.map(item => item.status).sort(), [200, 400], 'concurrent redemption was not single-use')
    const consumed = (await api(admin, 'GET', codeRoute)).items.find(item => item.id === raceCode.id)
    assert.equal(consumed.status, 'used')
    assert([userID('bob'), userID('dave')].includes(consumed.redeemed_by))
    await api(admin, 'DELETE', `${codeRoute}/${starCodes[1].id}`, undefined, 204)
    await api(clients.dave, 'POST', '/ai/redeem', { code: starCodes[1].code }, 400)
    assert.equal((await api(admin, 'GET', codeRoute)).items.find(item => item.id === starCodes[1].id).status, 'revoked')
    assert.equal((await api(clients.alice, 'GET', '/ai/config')).usage.used, 3)
    const adminUsage = (await chat(admin, 'qa-starlight')).selection_usage
    assert.equal(adminUsage.unlimited, true)
    assert.equal(adminUsage.source, 'admin')
    pass('permanent top-tier upgrade, same-tier annual rejection, concurrent single-use redemption and revocation work without resetting user usage or limiting administrators')

    const annualPage = await clients.cara.newPage()
    annualPage.on('pageerror', error => errors.push(error.message))
    await annualPage.goto(origin)
    await annualPage.locator('.topbar').getByRole('button', { name: 'AI 助手', exact: true }).click()
    const annualDrawer = annualPage.getByRole('dialog', { name: 'AI 助手', exact: true })
    await annualDrawer.getByRole('button', { name: '兑换码', exact: true }).click()
    const annualStatus = annualDrawer.getByLabel('当前用户类型', { exact: true })
    await waitFor(async () => (await annualStatus.textContent()).includes('星耀用户') && (await annualStatus.textContent()).includes('到期'), 'current annual membership displayed')
    assert((await annualStatus.textContent()).includes('到期后恢复免费用户'))
    await annualPage.setViewportSize({ width: 390, height: 844 })
    assert(await annualDrawer.evaluate(element => element.scrollWidth <= element.clientWidth + 1), 'redemption drawer horizontal overflow')
    await screenshot(annualPage, 'redemption-mobile')
    await page.setViewportSize({ width: 390, height: 844 })
    await generateUI('vip', 'year')
    assert(await page.locator('.settings-page').evaluate(element => element.scrollWidth <= element.clientWidth + 1), 'administrator settings horizontal overflow')
    const codeAdmin = page.getByLabel('升级兑换码管理', { exact: true })
    const localLayout = await codeAdmin.evaluate(element => {
      const blocks = [element, ...element.querySelectorAll('.ai-code-create-fields, .ai-generated-codes, .ai-generated-code-list, .ai-generated-code, .ai-code-list, .ai-code-row')]
      const overflow = blocks.filter(node => node.clientWidth > 0 && node.scrollWidth > node.clientWidth + 1).map(node => ({ className: node.className, width: node.clientWidth, scrollWidth: node.scrollWidth }))
      const codeLines = [...element.querySelectorAll('.ai-generated-code code')].map(node => {
        const range = document.createRange(); range.selectNodeContents(node)
        const rects = [...range.getClientRects()]
        return { lines: rects.length, fits: rects.every(rect => rect.left >= -1 && rect.right <= innerWidth + 1) }
      })
      return { overflow, codeLines }
    })
    assert.deepEqual(localLayout.overflow, [], 'redemption form, generated codes or history have local horizontal overflow')
    assert(localLayout.codeLines.length > 0 && localLayout.codeLines.every(code => code.lines >= 2 && code.fits), 'full codes must wrap within the mobile viewport')
    report.mobileRedemptionLayout = localLayout
    await waitFor(async () => await page.locator('.toast').count() === 0, 'generation feedback dismissed before screenshot')
    await codeAdmin.evaluate(element => element.scrollIntoView({ block: 'start' }))
    await page.locator('.settings-page').evaluate(element => { element.scrollTop -= (document.querySelector('.settings-nav')?.getBoundingClientRect().height || 0) + 16 })
    await screenshot(page, 'admin-redemption-mobile')
    await codeAdmin.locator('.ai-code-list-head').evaluate(element => element.scrollIntoView({ block: 'start' }))
    await page.locator('.settings-page').evaluate(element => { element.scrollTop -= (document.querySelector('.settings-nav')?.getBoundingClientRect().height || 0) + 16 })
    await screenshot(page, 'admin-redemption-history-mobile')
    assert.deepEqual(errors, [], 'browser errors')
    report.upstreamRequests = calls.length
    report.concurrentStatuses = race.map(item => item.status)
    pass('administrator generation and user redemption render on desktop and 390px mobile without horizontal overflow or JavaScript errors')
    const output = path.join(root, '.local', 'ai-redemption-verification.json')
    fs.writeFileSync(output, JSON.stringify(report, null, 2))
    console.log('Redemption report: ' + output)
  } catch (error) {
    if (browser) for (const [index, context] of browser.contexts().entries()) for (const [pageIndex, page] of context.pages().entries()) await page.screenshot({ path: path.join(data, `failure-${index}-${pageIndex}.png`), fullPage: true, animations: 'disabled' }).catch(() => {})
    fs.writeFileSync(path.join(data, 'failure.json'), JSON.stringify({ error: error.stack, errors, report }, null, 2))
    console.error('QA artifacts: ' + data)
    throw error
  } finally {
    if (browser) await browser.close()
    child.kill()
    upstream.closeAllConnections()
    await new Promise(resolve => upstream.close(resolve))
    fs.closeSync(log)
  }
})().catch(error => { console.error(error); process.exitCode = 1 })
