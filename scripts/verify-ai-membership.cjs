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
  const data = fs.mkdtempSync(path.join(root, '.local', 'qa-ai-membership-'))
  const password = crypto.randomBytes(24).toString('hex')
  const port = await freePort(), origin = `http://127.0.0.1:${port}`
  const calls = [], errors = [], checks = [], screenshots = []
  let failUpstream = false, failPersonal = false, firstFailureStatus = 0, child, browser
  const upstream = http.createServer(async (request, response) => {
    response.setHeader('Content-Type', 'application/json')
    if (request.url.endsWith('/models')) {
      response.end(JSON.stringify({ data: ['qa-free', 'qa-member', 'qa-admin', 'qa-own'].map(id => ({ id })) }))
      return
    }
    const chunks = []
    for await (const chunk of request) chunks.push(chunk)
    const body = JSON.parse(Buffer.concat(chunks).toString() || '{}')
    calls.push({ model: body.model, key: request.headers.authorization, endpoint: request.url })
    if (failUpstream || (failPersonal && request.url.startsWith('/v1/')) || (firstFailureStatus && request.url.startsWith('/first/'))) {
      response.statusCode = failUpstream || failPersonal ? 502 : firstFailureStatus
      response.end(JSON.stringify({ error: { message: response.statusCode === 429 ? 'QA provider quota exhausted' : 'QA upstream failure' } }))
    } else response.end(JSON.stringify({ choices: [{ message: { role: 'assistant', content: `QA reply: ${body.model}` } }] }))
  })
  await new Promise(resolve => upstream.listen(0, '127.0.0.1', resolve))
  const upstreamURL = `http://127.0.0.1:${upstream.address().port}/v1`
  const binary = process.env.WEBTERM_TEST_BINARY || path.join(root, '.local', process.platform === 'win32' ? 'webterm-ai-membership-qa.exe' : 'webterm-ai-membership-qa')
  const webDirectory = process.env.WEBTERM_TEST_WEB_DIR || path.join(root, 'web', 'dist')
  const log = fs.openSync(path.join(data, 'server.log'), 'w')
  child = spawn(binary, ['-listen', `127.0.0.1:${port}`, '-data', data, '-web', webDirectory], { windowsHide: true, stdio: ['ignore', log, log], env: { ...process.env, WEBTERM_MASTER_KEY: crypto.randomBytes(32).toString('base64'), WEBTERM_ADMIN_PASSWORD: password, WEBTERM_SECURE_COOKIE: '0' } })
  child.on('error', error => errors.push(error.message))
  const report = { createdAt: new Date().toISOString(), fixture: 'isolated SQLite database and local mock AI upstream', checks, screenshots }
  const pass = name => { checks.push(name); console.log(`PASS ${name}`) }
  try {
    await waitFor(async () => { try { return (await fetch(origin + '/healthz')).ok } catch { return false } }, 'QA server start')
    browser = await chromium.launch({ headless: true, executablePath: process.env.WEBTERM_CHROME_PATH || (process.platform === 'win32' ? 'C:/Program Files/Google/Chrome/Application/chrome.exe' : undefined) })
    report.browser = browser.version()
    const admin = await browser.newContext({ viewport: { width: 1440, height: 1050 } })
    const alice = await browser.newContext({ viewport: { width: 1440, height: 1000 } })
    const bob = await browser.newContext(), cara = await browser.newContext()
    async function api(context, method, route, body, expected = 200) {
      const response = await context.request.fetch(origin + '/api/v1' + route, { method, data: body, headers: { 'X-WebTerm-Request': '1' } })
      const text = await response.text()
      assert.equal(response.status(), expected, `${method} ${route}: ${text}`)
      return text ? JSON.parse(text) : null
    }
    await api(admin, 'POST', '/auth/login', { username: 'admin', password })
    for (const [context, username] of [[alice, 'qa-alice'], [bob, 'qa-bob'], [cara, 'qa-cara']]) {
      await api(context, 'POST', '/auth/register', { username, password }, 201)
      await api(context, 'POST', '/auth/login', { username, password })
    }
    const accounts = (await api(admin, 'GET', '/admin/users')).items
    const account = username => accounts.find(item => item.username === username)
    for (const item of accounts.filter(item => item.role !== 'admin')) assert.equal(item.plan_id, 'free')
    const plans = (await api(admin, 'GET', '/admin/ai/plans')).items
    assert.deepEqual(plans.map(item => item.id).sort(), ['free', 'starlight', 'svip', 'vip'])
    await api(admin, 'POST', '/admin/ai/plans', { name: 'Extra', quota: 1 }, 409)
    await api(admin, 'DELETE', '/admin/ai/plans/vip', undefined, 409)
    await api(admin, 'PUT', `/admin/users/${account('admin').id}/plan`, { plan_id: 'vip' }, 409)
    await api(admin, 'PUT', `/admin/users/${account('qa-bob').id}/plan`, { plan_id: 'custom' }, 400)
    await api(alice, 'PUT', `/admin/users/${account('qa-alice').id}/plan`, { plan_id: 'vip' }, 403)
    await api(alice, 'PUT', '/ai/global', { name: 'Forbidden' }, 403)
    await api(alice, 'GET', '/admin/ai/plans', undefined, 403)
    await api(admin, 'PUT', '/admin/ai/policy', { plan_id: 'vip' }, 410)
    await api(admin, 'PUT', `/admin/users/${account('qa-alice').id}/ai-quota`, { quota: -1 }, 410)
    pass('fixed free/VIP/SVIP/starlight types, new-user defaults, administrator separation and protected management APIs')

    const page = await admin.newPage()
    page.on('pageerror', error => errors.push(error.message))
    await page.goto(origin)
    await page.locator('.sidebar').getByRole('button', { name: '设置', exact: true }).click()
    await page.locator('.settings-nav').getByRole('button', { name: 'AI 助手', exact: true }).waitFor()
    assert.equal(await page.locator('.settings-nav').getByRole('button', { name: 'AI 助手', exact: true }).count(), 1)
    assert.equal(await page.getByRole('button', { name: '全局 AI 管理', exact: true }).count(), 0)
    await page.locator('.settings-nav').getByRole('button', { name: 'AI 助手', exact: true }).click()
    await page.getByLabel('管理员账户', { exact: true }).waitFor()
    assert.equal(await page.getByLabel('管理员账户', { exact: true }).locator('select').count(), 0)
    assert.equal(await page.getByRole('heading', { name: '全局模型配置', exact: true }).count(), 0)
    const freeCard = page.getByLabel('免费用户设置', { exact: true })
    const memberCard = page.getByLabel('VIP用户设置', { exact: true })
    await freeCard.waitFor(); await memberCard.waitFor()
    assert(await freeCard.isVisible() && await memberCard.isVisible(), 'both user-type cards must remain visible')
    await page.getByLabel('VIP用户额度方式', { exact: true }).selectOption('limited')
    await page.getByLabel('VIP用户额度次数', { exact: true }).fill('37')
    const service = page.locator('form[aria-label="API 配置"]')
    const apiEditor = page.locator('details').filter({ has: service }).first()
    if (await apiEditor.count() && (await apiEditor.getAttribute('open')) === null) await apiEditor.locator('summary').first().click()
    const profiles = []
    for (const [index, endpoint] of ['first', 'second'].entries()) {
      if (await apiEditor.count() && (await apiEditor.getAttribute('open')) === null) await apiEditor.locator('summary').first().click()
      if (index) await service.getByRole('button', { name: '新建', exact: true }).click()
      await service.getByLabel('配置名称', { exact: true }).fill(`QA API ${endpoint}`)
      await service.getByLabel('请求地址', { exact: true }).fill(upstreamURL.replace('/v1', `/${endpoint}/v1`))
      await service.getByLabel('API 密钥', { exact: true }).fill(`qa-global-secret-${endpoint}`)
      for (const [modelIndex, id] of ['qa-free', 'qa-member', 'qa-admin', ...(index ? ['qa-secondary-only'] : [])].entries()) {
        if (modelIndex) await service.getByRole('button', { name: '添加模型', exact: true }).click()
        await service.getByLabel(`模型 ${modelIndex + 1} ID`, { exact: true }).fill(id)
      }
      const created = page.waitForResponse(response => response.url().endsWith('/api/v1/ai/global') && response.request().method() === 'PUT')
      await service.getByRole('button', { name: '保存配置', exact: true }).click()
      const creationResponse = await created
      assert.equal(creationResponse.status(), 200)
      profiles.push(await creationResponse.json())
      await waitFor(() => service.getByRole('button', { name: '保存配置', exact: true, includeHidden: true }).isEnabled(), 'API configuration save completed')
    }
    assert.equal(await page.getByLabel('VIP用户额度次数', { exact: true }).inputValue(), '37', 'saving API configurations discarded the member quota draft')
    if (await apiEditor.count() && (await apiEditor.getAttribute('open')) === null) await apiEditor.locator('summary').first().click()
    await screenshot(page, 'api-config-desktop')
    if (await apiEditor.count() && (await apiEditor.getAttribute('open')) !== null) await apiEditor.locator('summary').first().click()
    for (const [name, allowed, quota] of [['免费用户', ['qa-free'], 2], ['VIP用户', ['qa-free', 'qa-member', 'qa-secondary-only'], 5]]) {
      await page.getByLabel(`${name}额度方式`, { exact: true }).selectOption('limited')
      const quotaInput = page.getByLabel(`${name}额度次数`, { exact: true })
      await quotaInput.fill('')
      assert(await quotaInput.isVisible(), `${name} quota field disappeared when cleared`)
      assert.equal(await page.getByLabel(`${name}额度方式`, { exact: true }).inputValue(), 'limited')
      await quotaInput.fill(String(quota))
      for (const model of ['qa-free', 'qa-member', 'qa-admin', 'qa-secondary-only']) {
        const checkbox = page.getByLabel(`${name}授权模型${model}`, { exact: true })
        assert.equal(await checkbox.count(), 1, `${name} must aggregate duplicate model IDs`)
        await checkbox.setChecked(allowed.includes(model))
      }
    }
    for (const [type, name, quota] of [['free', '免费用户', 2], ['vip', 'VIP用户', 5]]) {
      const saved = page.waitForResponse(response => response.url().endsWith(`/api/v1/admin/ai/plans/${type}`) && response.request().method() === 'PUT')
      await page.getByRole('button', { name: `保存${name}设置`, exact: true }).click()
      assert.equal((await saved).status(), 200)
      await waitFor(async () => (await api(admin, 'GET', '/admin/ai/plans')).items.find(item => item.id === type)?.quota === quota, `${name} quota saved`)
      if (type === 'free') {
        await waitFor(() => page.getByRole('button', { name: '保存免费用户设置', exact: true }).isEnabled(), 'free save reload completed')
        assert.equal(await page.getByLabel('VIP用户额度次数', { exact: true }).inputValue(), '5', 'saving free settings discarded the member quota draft')
        assert(await page.getByLabel('VIP用户授权模型qa-member', { exact: true }).isChecked(), 'saving free settings discarded the member model draft')
        assert(!(await page.getByLabel('VIP用户授权模型qa-admin', { exact: true }).isChecked()), 'saving free settings changed member model authorizations')
      }
    }
    const assigned = page.waitForResponse(response => response.url().endsWith(`/api/v1/admin/users/${account('qa-bob').id}/plan`) && response.request().method() === 'PUT')
    await page.getByLabel('qa-bob用户类型', { exact: true }).selectOption('vip')
    assert.equal((await assigned).status(), 204)
    await waitFor(async () => (await api(admin, 'GET', '/admin/users')).items.find(item => item.username === 'qa-bob')?.plan_id === 'vip', 'membership assignment')
    pass('one AI entry and named API configurations; free/VIP cards aggregate model IDs and preserve quota inputs and drafts; membership assigned through UI')
    async function screenshot(target, name) {
      const file = path.join(data, name + '.png')
      await target.screenshot({ path: file, fullPage: true, animations: 'disabled' })
      screenshots.push(file)
    }
    await screenshot(page, 'admin-ai-desktop')

    const modelIDs = config => [...new Set(config.global_profiles.flatMap(item => item.models.map(model => model.id)))].sort()
    const freeConfig = await api(alice, 'GET', '/ai/config')
    const memberConfig = await api(bob, 'GET', '/ai/config')
    assert.deepEqual(modelIDs(freeConfig), ['qa-free'])
    assert.deepEqual(modelIDs(memberConfig), ['qa-free', 'qa-member', 'qa-secondary-only'])
    assert.deepEqual(modelIDs(await api(cara, 'GET', '/ai/config')), ['qa-free'])
    assert.deepEqual(modelIDs(await api(admin, 'GET', '/ai/config')), ['qa-admin', 'qa-free', 'qa-member', 'qa-secondary-only'])
    assert(!JSON.stringify(freeConfig).includes('qa-global-secret'))
    assert(!('url' in freeConfig.global_profiles[0]))
    const chat = (context, model, expected = 200, source = 'global', profileID) => api(context, 'POST', '/ai/chat', { prompt: 'QA membership verification', source, ...(profileID ? { profile_id: profileID } : {}), model }, expected)
    const beforeBlocked = calls.length
    await chat(alice, 'qa-member', 400)
    await chat(bob, 'qa-admin', 400)
    assert.equal(calls.length, beforeBlocked, 'unauthorized model reached upstream')
    await api(alice, 'PUT', '/ai/config', { source: 'global', model: 'qa-member' }, 400)
    for (let i = 1; i <= 2; i++) {
      const result = await chat(alice, 'qa-free')
      assert.equal(result.selection_usage.used, i)
      assert.equal(result.selection_usage.quota, 2)
    }
    await chat(alice, 'qa-free', 429)
    const unused = await api(cara, 'GET', '/ai/config')
    assert.equal(unused.active_usage.remaining, 2, 'another free account lost its own allowance')
    assert.equal((await chat(cara, 'qa-free')).selection_usage.used, 1)
    for (const [index, status] of [502, 429].entries()) {
      firstFailureStatus = status
      const beforeFallback = calls.length
      const result = await chat(bob, 'qa-member', 200, 'global', profiles[0].id)
      assert.equal(result.selection_usage.used, index + 1, 'fallback must charge one successful request only')
      assert.equal(result.profile_id, profiles[1].id, 'response must identify the successful API')
      assert.deepEqual(calls.slice(beforeFallback).map(call => call.endpoint), ['/first/v1/chat/completions', '/second/v1/chat/completions'])
    }
    firstFailureStatus = 0
    const beforeAllFailed = calls.length
    failUpstream = true
    await chat(bob, 'qa-member', 502)
    failUpstream = false
    assert.equal(calls.length - beforeAllFailed, 2, 'each same-model API should be attempted once')
    assert.equal((await api(bob, 'GET', '/ai/config')).usage.used, 2, 'all API failures must not consume allowance')
    assert.equal((await chat(bob, 'qa-free')).selection_usage.used, 3)
    pass('per-user quotas and model authorization enforced; upstream failure or 429 switches to the second API and charges once; all failures charge nothing')

    const selectedAPIs = {}
    for (let i = 0; i < 16; i++) {
      const result = await chat(admin, 'qa-free')
      assert(profiles.some(profile => profile.id === result.profile_id))
      selectedAPIs[result.profile_name] = (selectedAPIs[result.profile_name] || 0) + 1
    }
    // Record the live randomized distribution without requiring a particular
    // random outcome. Backend tests verify the selection algorithm directly.
    report.randomSelectionSample = selectedAPIs
    pass('requests without a preferred API succeed across the shared model pool; randomized selection distribution recorded')

    const memberPage = await bob.newPage()
    memberPage.on('pageerror', error => errors.push(error.message))
    await memberPage.goto(origin)
    await memberPage.locator('.topbar').getByRole('button', { name: 'AI 助手', exact: true }).click()
    const memberDrawer = memberPage.getByRole('dialog', { name: 'AI 助手', exact: true })
    await memberDrawer.getByRole('button', { name: '问答', exact: true }).click()
    await memberDrawer.getByLabel('AI 服务来源', { exact: true }).selectOption('global')
    const memberModels = memberDrawer.getByLabel('使用模型', { exact: true })
    assert.equal(await memberModels.locator('option[value="qa-free"]').count(), 1)
    await memberModels.selectOption('qa-secondary-only')
    await memberDrawer.getByPlaceholder('输入问题或描述异常…', { exact: true }).fill('Use the model available only from the second API')
    await memberDrawer.getByRole('button', { name: '发送', exact: true }).click()
    await memberDrawer.locator('.chat-bubble.assistant').getByText('QA reply: qa-secondary-only', { exact: true }).waitFor()
    assert.equal(calls.at(-1).endpoint, '/second/v1/chat/completions')
    await screenshot(memberPage, 'member-model-chat')
    pass('assistant lists each global model once and selects a model available only through another API')

    await api(admin, 'PUT', `/admin/users/${account('qa-alice').id}/plan`, { plan_id: 'vip' }, 204)
    const upgraded = await chat(alice, 'qa-member')
    assert.equal(upgraded.selection_usage.used, 3, 'upgrade reset monthly usage')
    await api(admin, 'PUT', `/admin/users/${account('qa-alice').id}/plan`, { plan_id: 'free' }, 204)
    await chat(alice, 'qa-free', 429)
    for (const id of ['free', 'starlight', 'svip', 'vip']) await api(admin, 'PUT', `/admin/ai/plans/${id}`, { quota: 0, restrict_models: true, models: [] })
    for (const model of ['qa-free', 'qa-member', 'qa-admin']) {
      const result = await chat(admin, model)
      assert.equal(result.selection_usage.source, 'admin')
      assert.equal(result.selection_usage.unlimited, true)
    }
    const adminAccount = (await api(admin, 'GET', '/admin/users')).items.find(item => item.role === 'admin')
    assert.equal(adminAccount.plan_id, '')
    assert.equal(adminAccount.unlimited, true)
    pass('membership switches retain monthly usage; administrators can use every model despite zero user quotas and no user authorizations')

    const own = await alice.newPage()
    own.on('pageerror', error => errors.push(error.message))
    await own.goto(origin)
    await own.locator('.topbar').getByRole('button', { name: 'AI 助手', exact: true }).click()
    const drawer = own.getByRole('dialog', { name: 'AI 助手', exact: true })
    await drawer.waitFor()
    await drawer.getByRole('button', { name: '自定义 API', exact: true }).click()
    const personal = drawer.getByRole('form', { name: '个人 API 配置', exact: true })
    await personal.waitFor()
    await personal.getByLabel('配置名称', { exact: true }).fill('QA own API')
    await personal.getByLabel('请求地址', { exact: true }).fill(upstreamURL)
    await personal.getByLabel('API 密钥', { exact: true }).fill('qa-personal-secret')
    await personal.getByLabel('模型 1 ID', { exact: true }).fill('qa-own')
    await personal.getByRole('button', { name: '添加模型', exact: true }).click()
    await personal.getByLabel('模型 2 ID', { exact: true }).fill('qa-free')
    const personalSaved = own.waitForResponse(response => response.url().endsWith('/api/v1/ai/config') && response.request().method() === 'PUT')
    await personal.getByRole('button', { name: '保存配置', exact: true }).click()
    assert.equal((await personalSaved).status(), 200)
    const personalConfig = await api(alice, 'GET', '/ai/config')
    const personalID = personalConfig.personal_profiles.find(item => item.name === 'QA own API').id
    assert(!JSON.stringify(personalConfig).includes('qa-personal-secret'))
    const ownResult = await chat(alice, 'qa-own', 200, 'personal', personalID)
    assert.equal(ownResult.selection_usage.source, 'personal')
    assert.equal(ownResult.selection_usage.unlimited, true)
    assert.equal(calls.at(-1).key, 'Bearer qa-personal-secret')
    const beforePersonalFailure = calls.length
    failPersonal = true
    await chat(alice, 'qa-free', 502, 'personal', personalID)
    failPersonal = false
    assert.equal(calls.length - beforePersonalFailure, 1, 'personal API failure must not use global or another owner API')
    assert.equal(calls.at(-1).endpoint, '/v1/chat/completions')
    for (const context of [bob, cara, admin]) {
      assert(!(await api(context, 'GET', '/ai/config')).personal_profiles.some(item => item.id === personalID))
      await chat(context, 'qa-own', 400, 'personal', personalID)
    }
    await api(bob, 'PUT', '/ai/config', { id: personalID, source: 'personal', name: 'Stolen', url: upstreamURL, model: 'qa-own' }, 400)
    pass('custom API created inside assistant; personal API remains usable at zero global allowance, uses own key, and is private to its owner')
    await screenshot(own, 'personal-api-desktop')
    await drawer.getByRole('button', { name: '问答', exact: true }).click()
    assert.equal(await drawer.getByLabel('AI 服务来源', { exact: true }).inputValue(), personalID)
    assert.equal(await drawer.getByLabel('使用模型', { exact: true }).inputValue(), 'qa-own')
    await drawer.getByPlaceholder('输入问题或描述异常…', { exact: true }).fill('Verify saved personal configuration')
    await drawer.getByRole('button', { name: '发送', exact: true }).click()
    await drawer.locator('.chat-bubble.assistant').getByText('QA reply: qa-own', { exact: true }).waitFor()
    await screenshot(own, 'personal-api-chat')
    pass('saving custom API immediately selects its model and completes a question in the assistant UI')
    await drawer.getByRole('button', { name: '自定义 API', exact: true }).click()
    await personal.waitFor()
    await own.setViewportSize({ width: 390, height: 844 })
    const drawerBox = await drawer.boundingBox()
    assert(drawerBox && drawerBox.x >= -1 && drawerBox.width <= 391, 'assistant exceeds mobile viewport')
    assert(await drawer.evaluate(element => element.scrollWidth <= element.clientWidth + 1), 'assistant has horizontal overflow')
    await screenshot(own, 'personal-api-mobile')
    await page.setViewportSize({ width: 390, height: 844 })
    const settings = page.locator('.settings-page')
    assert(await settings.evaluate(element => element.scrollWidth <= element.clientWidth + 1), 'AI settings have horizontal overflow')
    await screenshot(page, 'admin-ai-mobile')
    if (await apiEditor.count() && (await apiEditor.getAttribute('open')) === null) await apiEditor.locator('summary').first().click()
    assert(await settings.evaluate(element => element.scrollWidth <= element.clientWidth + 1), 'expanded model editor has horizontal overflow')
    await screenshot(page, 'api-config-mobile')
    assert.deepEqual(errors, [], 'browser errors')
    pass('desktop and 390px mobile AI settings/assistant render without horizontal overflow or JavaScript errors')
    report.upstreamRequests = calls.length
    const reportPath = path.join(root, '.local', 'ai-membership-verification.json')
    fs.writeFileSync(reportPath, JSON.stringify(report, null, 2))
    console.log('AI membership report: ' + reportPath)
  } catch (error) {
    if (browser) for (const [index, context] of browser.contexts().entries()) for (const [pageIndex, page] of context.pages().entries()) {
      await page.screenshot({ path: path.join(data, `failure-${index}-${pageIndex}.png`), fullPage: true, animations: 'disabled' }).catch(() => {})
    }
    fs.writeFileSync(path.join(data, 'failure.json'), JSON.stringify({ error: error.stack, errors, report }, null, 2))
    console.error('QA artifacts: ' + data)
    throw error
  } finally {
    if (browser) await browser.close()
    if (child) child.kill()
    upstream.closeAllConnections()
    await new Promise(resolve => upstream.close(resolve))
    fs.closeSync(log)
  }
})().catch(error => { console.error(error); process.exitCode = 1 })
