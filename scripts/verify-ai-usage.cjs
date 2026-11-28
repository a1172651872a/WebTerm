const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const net = require('node:net')
const http = require('node:http')
const crypto = require('node:crypto')
const { spawn } = require('node:child_process')
const { DatabaseSync } = require('node:sqlite')
const { createRequire } = require('node:module')
const root = path.resolve(__dirname, '..')
const { chromium } = createRequire(path.join(root, 'web/package.json'))('playwright')
const pause = ms => new Promise(resolve => setTimeout(resolve, ms))
async function until(check, message) {
  const end = Date.now() + 20000
  while (Date.now() < end) { if (await check()) return; await pause(80) }
  throw new Error(message)
}
async function freePort() {
  const listener = net.createServer()
  await new Promise(resolve => listener.listen(0, '127.0.0.1', resolve))
  const port = listener.address().port
  await new Promise(resolve => listener.close(resolve))
  return port
}

;(async () => {
  const data = fs.mkdtempSync(path.join(root, '.local/qa-ai-usage-'))
  const password = crypto.randomBytes(20).toString('hex')
  const port = await freePort(), origin = `http://127.0.0.1:${port}`
  const checks = [], errors = [], screenshots = []
  const report = { fixture: 'isolated SQLite with 2000 seeded users and local AI service', checks, errors, screenshots }
  const pass = text => { checks.push(text); console.log('PASS ' + text) }
  let rejectUpstream = false
  const upstream = http.createServer(async (request, response) => {
    for await (const chunk of request) { /* drain the request */ }
    response.setHeader('Content-Type', 'application/json')
    if (rejectUpstream) { response.statusCode = 503; response.end('{"error":{"message":"QA unavailable"}}'); return }
    response.end(JSON.stringify({ choices: [{ message: { role: 'assistant', content: 'QA usage reply' } }] }))
  })
  await new Promise(resolve => upstream.listen(0, '127.0.0.1', resolve))
  const log = fs.openSync(path.join(data, 'server.log'), 'w')
  const child = spawn(process.env.WEBTERM_TEST_BINARY || path.join(root, '.local/webterm-user-usage-qa.exe'), ['-listen', `127.0.0.1:${port}`, '-data', data, '-web', process.env.WEBTERM_TEST_WEB_DIR || path.join(root, 'web/dist')], {
    windowsHide: true, stdio: ['ignore', log, log], env: { ...process.env, WEBTERM_MASTER_KEY: crypto.randomBytes(32).toString('base64'), WEBTERM_ADMIN_PASSWORD: password, WEBTERM_SECURE_COOKIE: '0' },
  })
  let browser, fixtureDB
  try {
    await until(async () => { try { return (await fetch(origin + '/healthz')).ok } catch { return false } }, 'fixture did not start')
    browser = await chromium.launch({ headless: true, executablePath: process.env.WEBTERM_CHROME_PATH || 'C:/Program Files/Google/Chrome/Application/chrome.exe' })
    const admin = await browser.newContext({ viewport: { width: 1440, height: 1000 } })
    const alice = await browser.newContext({ viewport: { width: 1440, height: 1000 } })
    async function api(context, method, route, body, expected = 200) {
      const response = await context.request.fetch(origin + '/api/v1' + route, { method, data: body, headers: { 'X-WebTerm-Request': '1' } })
      const text = await response.text(), result = text ? JSON.parse(text) : null
      assert.equal(response.status(), expected, `${method} ${route}: ${JSON.stringify(result)}`)
      return result
    }
    await api(admin, 'POST', '/auth/login', { username: 'admin', password })
    await api(alice, 'POST', '/auth/register', { username: 'usage-alice', password }, 201)
    await api(alice, 'POST', '/auth/login', { username: 'usage-alice', password })
    const aliceID = (await api(alice, 'GET', '/auth/me')).user.id
    fixtureDB = new DatabaseSync(path.join(data, 'webterm.db'))
    fixtureDB.exec('PRAGMA busy_timeout=5000; BEGIN')
    const insert = fixtureDB.prepare("INSERT INTO users(id,username,password_hash,role,plan_id,permanent_plan_id) VALUES(?,?,'unused','user',?,?)")
    const plans = ['free', 'vip', 'svip', 'starlight']
    for (let i = 0; i < 2000; i++) {
      const name = `directory-${String(i).padStart(4, '0')}`, plan = plans[i % 4]
      insert.run(name, name, plan, plan)
    }
    fixtureDB.exec('COMMIT')
    const paged = await api(admin, 'GET', '/admin/users?page=20&page_size=100&search=directory-')
    assert.equal(paged.total, 2000); assert.equal(paged.items.length, 100); assert.equal(paged.has_next, false)
    const profile = await api(admin, 'PUT', '/ai/global', { name: 'Usage QA API', url: `http://127.0.0.1:${upstream.address().port}/v1`, api_key: 'usage-qa-key', models: [{ id: 'usage-qa-model', reasoning_effort: 'auto' }] })
    for (const id of plans) await api(admin, 'PUT', `/admin/ai/plans/${id}`, { quota: 2, restrict_models: true, models: [{ profile_id: profile.id, model_id: 'usage-qa-model' }] })

    const page = await admin.newPage()
    page.on('pageerror', error => errors.push(error.message))
    const userRequests = []
    page.on('request', request => { if (request.url().includes('/admin/users')) userRequests.push(request.url()) })
    await page.goto(origin)
    await page.locator('.sidebar').getByRole('button', { name: '设置', exact: true }).click()
    await page.locator('.settings-nav').getByRole('button', { name: 'AI 助手', exact: true }).click()
    await page.getByLabel('AI 次数兑换码管理', { exact: true }).waitFor()
    assert.equal(userRequests.length, 0, 'AI settings still loaded the entire user directory')
    await page.locator('.settings-nav').getByRole('button', { name: '用户管理', exact: true }).click()
    const management = page.getByLabel('用户管理', { exact: true })
    await until(async () => await management.locator('.user-management-row').count() === 25, 'first user page failed')
    assert((await management.textContent()).includes('2002 个账户'))
    await management.getByRole('button', { name: '下一页', exact: true }).click()
    await until(async () => (await management.textContent()).includes('第 2 / 81 页'), 'next page failed')
    await management.getByLabel('搜索用户名', { exact: true }).fill('directory-1999')
    await until(async () => await management.locator('.user-management-row').count() === 1 && (await management.textContent()).includes('共 1 个账户'), 'username search failed')
    await management.getByLabel('directory-1999用户类型', { exact: true }).selectOption('vip')
    await until(async () => (await api(admin, 'GET', '/admin/users?search=directory-1999')).items[0].plan_id === 'vip', 'user type update failed')
    await management.getByRole('button', { name: '清空筛选', exact: true }).click()
    await management.getByLabel('筛选账户角色', { exact: true }).selectOption('admin')
    await until(async () => await management.locator('.user-management-row').count() === 1 && (await management.textContent()).includes('不限额度'), 'administrator role filter failed')
    assert.equal(await management.locator('article select').count(), 0)
    await management.getByRole('button', { name: '清空筛选', exact: true }).click()
    await management.getByLabel('筛选用户等级', { exact: true }).selectOption('svip')
    await until(async () => (await management.textContent()).includes('共 500 个账户'), 'membership filter failed')
    async function screenshot(target, name) {
      const filename = path.join(data, name + '.png')
      await target.screenshot({ path: filename, fullPage: true, animations: 'disabled' }); screenshots.push(filename)
    }
    await screenshot(page, 'user-management-desktop')
    pass('2000-user directory uses bounded pages, username search and role/type filters; manual type changes persist; AI settings do not request users')

    await management.getByRole('button', { name: '清空筛选', exact: true }).click()
    await management.getByLabel('搜索用户名', { exact: true }).fill('usage-alice')
    await until(async () => await management.locator('.user-management-row').count() === 1 && (await management.textContent()).includes('usage-alice'), 'ban target search failed')
    await management.getByRole('button', { name: '封禁usage-alice', exact: true }).click()
    await page.getByRole('dialog', { name: '封禁用户', exact: true }).getByRole('button', { name: '确认封禁', exact: true }).click()
    await until(async () => (await management.textContent()).includes('已封禁'), 'ban badge not displayed')
    await api(alice, 'GET', '/auth/me', undefined, 401)
    const deniedLogin = await api(alice, 'POST', '/auth/login', { username: 'usage-alice', password }, 403)
    assert.equal(deniedLogin.error.code, 'ACCOUNT_BANNED')
    await management.getByLabel('筛选账户状态', { exact: true }).selectOption('banned')
    await until(async () => await management.locator('.user-management-row').count() === 1, 'banned filter failed')
    await management.getByRole('button', { name: '解封usage-alice', exact: true }).click()
    await page.getByRole('dialog', { name: '解封用户', exact: true }).getByRole('button', { name: '确认解封', exact: true }).click()
    await until(async () => await management.locator('.user-management-row').count() === 0, 'unban did not remove banned filter result')
    await api(alice, 'GET', '/auth/me', undefined, 401)
    await api(alice, 'POST', '/auth/login', { username: 'usage-alice', password })
    pass('user management bans and unbans accounts through confirmation dialogs; banned logins fail and old sessions stay invalid after unban')

    await page.locator('.settings-nav').getByRole('button', { name: 'AI 助手', exact: true }).click()
    const codeAdmin = page.getByLabel('AI 次数兑换码管理', { exact: true })
    async function generateUI(uses, days) {
      await codeAdmin.getByLabel('每码兑换次数', { exact: true }).fill(String(uses))
      await codeAdmin.getByLabel('次数兑换有效期方式', { exact: true }).selectOption(days ? 'days' : 'permanent')
      if (days) await codeAdmin.getByLabel('次数兑换有效天数', { exact: true }).fill(String(days))
      const created = page.waitForResponse(response => response.url().endsWith('/admin/ai/usage-codes') && response.request().method() === 'POST')
      await codeAdmin.getByRole('button', { name: '生成次数兑换码', exact: true }).click()
      const response = await created; assert.equal(response.status(), 201)
      const result = await response.json()
      await until(async () => (await codeAdmin.getByLabel('新生成的次数兑换码', { exact: true }).textContent()).includes(result.items[0].code), 'generated code not displayed')
      return result.items[0]
    }
    const short = await generateUI(2, 7), permanent = await generateUI(1, 0)
    const revoke = await generateUI(3, 1)
    page.once('dialog', dialog => dialog.accept())
    await codeAdmin.getByRole('button', { name: `撤销次数兑换码${revoke.code_hint}`, exact: true }).click()
    await until(async () => (await api(admin, 'GET', '/admin/ai/usage-codes')).items.find(item => item.id === revoke.id).status === 'revoked', 'revoke did not persist')
    pass('administrator generates custom request counts and custom/permanent validity through the UI, and revokes unused codes')

    const chat = () => api(alice, 'POST', '/ai/chat', { source: 'global', model: 'usage-qa-model', prompt: 'quota test' })
    await chat()
    const own = await alice.newPage()
    own.on('pageerror', error => errors.push(error.message))
    await own.goto(origin)
    await own.locator('.topbar').getByRole('button', { name: 'AI 助手', exact: true }).click()
    const drawer = own.getByRole('dialog', { name: 'AI 助手', exact: true })
    await drawer.getByRole('button', { name: '兑换码', exact: true }).click()
    const redeem = drawer.getByLabel('兑换 AI 使用次数', { exact: true })
    async function redeemUI(code) {
      await redeem.getByLabel('次数兑换码', { exact: true }).fill(code)
      const response = own.waitForResponse(response => response.url().endsWith('/ai/redeem-usage') && response.request().method() === 'POST')
      await redeem.getByRole('button', { name: '兑换使用次数', exact: true }).click()
      assert.equal((await response).status(), 200)
    }
    await redeemUI(short.code); await redeemUI(permanent.code)
    await until(async () => (await redeem.locator('.ai-member-status').textContent()).includes('3 次'), 'stacked balance not displayed')
    await redeem.getByText('查看各笔次数与有效期', { exact: true }).click()
    assert.equal(await redeem.locator('.ai-usage-grants > div').count(), 2)
    let usage = (await api(alice, 'GET', '/ai/config')).usage
    assert.equal(usage.monthly_used, 1); assert.equal(usage.bonus_remaining, 3); assert.equal(usage.remaining, 4)
    await chat(); usage = (await api(alice, 'GET', '/ai/config')).usage
    assert.equal(usage.monthly_used, 1); assert.equal(usage.bonus_remaining, 2)
    const grants = (await api(alice, 'GET', '/ai/usage-grants')).items
    assert.equal(grants[0].remaining, 1); assert.equal(grants[0].permanent, false)
    rejectUpstream = true
    await api(alice, 'POST', '/ai/chat', { source: 'global', model: 'usage-qa-model', prompt: 'failure refund' }, 502)
    rejectUpstream = false
    usage = (await api(alice, 'GET', '/ai/config')).usage
    assert.equal(usage.bonus_remaining, 2); assert.equal(usage.monthly_used, 1)
    await chat(); await chat()
    usage = (await api(alice, 'GET', '/ai/config')).usage
    assert.equal(usage.bonus_remaining, 1); assert.equal(usage.monthly_used, 2)
    assert.equal(usage.bonus_expiring_remaining, 0); assert.equal(usage.bonus_permanent_remaining, 1)
    await chat(); usage = (await api(alice, 'GET', '/ai/config')).usage
    assert.equal(usage.monthly_used, 2); assert.equal(usage.remaining, 0)
    await api(alice, 'POST', '/ai/chat', { source: 'global', model: 'usage-qa-model', prompt: 'exhaustion' }, 429)
    const expired = await api(admin, 'POST', '/admin/ai/usage-codes', { uses: 9, validity_days: 1, count: 1 }, 201)
    const grant = (await api(alice, 'POST', '/ai/redeem-usage', { code: expired.items[0].code })).grant
    fixtureDB.prepare('UPDATE ai_usage_grants SET expires_at=? WHERE id=? AND user_id=?').run(Math.floor(Date.now() / 1000) - 1, grant.id, aliceID)
    assert.equal((await api(alice, 'GET', '/ai/config')).usage.bonus_remaining, 0)
    assert.equal((await api(alice, 'GET', '/ai/usage-grants')).items.length, 0)
    await api(admin, 'POST', '/ai/redeem-usage', { code: revoke.code }, 409)
    assert.equal((await api(admin, 'GET', '/ai/config')).usage.unlimited, true)
    pass('user redeems expiring and permanent packages; expiring requests precede monthly allowance, permanent requests follow it; failures refund correctly, expired packages stop working and admins stay unlimited')

    const mobile = await browser.newContext({ viewport: { width: 390, height: 844 } })
    await api(mobile, 'POST', '/auth/login', { username: 'admin', password })
    const mp = await mobile.newPage(); mp.on('pageerror', error => errors.push(error.message))
    await mp.goto(origin)
    await mp.locator('.topbar .mobile-menu').click()
    await mp.locator('.sidebar').getByRole('button', { name: '设置', exact: true }).click()
    await mp.locator('.settings-nav').getByRole('button', { name: '用户管理', exact: true }).click()
    await until(async () => await mp.locator('.user-management-row').count() === 25, 'mobile users not loaded')
    assert(await mp.locator('.settings-page').evaluate(element => element.scrollWidth <= element.clientWidth + 1))
    await screenshot(mp, 'user-management-mobile')
    await mp.locator('.settings-nav').getByRole('button', { name: 'AI 助手', exact: true }).click()
    const mobileCodes = mp.getByLabel('AI 次数兑换码管理', { exact: true })
    await mobileCodes.scrollIntoViewIfNeeded()
    assert(await mobileCodes.evaluate(element => element.scrollWidth <= element.clientWidth + 1))
    await screenshot(mp, 'usage-codes-mobile')
    await own.setViewportSize({ width: 390, height: 844 })
    assert(await drawer.evaluate(element => element.scrollWidth <= element.clientWidth + 1))
    await screenshot(own, 'usage-redeem-mobile')
    assert.deepEqual(errors, [])
    pass('desktop and 390px mobile layouts render without horizontal overflow or JavaScript errors')

    await page.locator('.settings-nav').getByRole('button', { name: '公告管理', exact: true }).click()
    const announcementSettings = page.getByLabel('公告管理', { exact: true })
    await until(async () => !(await announcementSettings.getByLabel('启用登录公告', { exact: true }).isDisabled()), 'announcement settings not loaded')
    const noticeTitle = '系统维护公告'
    const noticeBody = '测试公告内容，登录和刷新均应显示。\n<script>window.__noticeXss = true</script>\n次日自动恢复提醒。'
    await announcementSettings.getByLabel('启用登录公告', { exact: true }).check()
    await announcementSettings.getByLabel('公告标题', { exact: true }).fill(noticeTitle)
    await announcementSettings.getByLabel('公告内容', { exact: true }).fill(noticeBody)
    await announcementSettings.getByRole('button', { name: '预览公告', exact: true }).click()
    const preview = page.getByRole('dialog', { name: noticeTitle, exact: true })
    assert.equal(await preview.locator('.announcement-copy').textContent(), noticeBody)
    await preview.getByRole('button', { name: '关闭预览', exact: true }).click()
    const noticeSave = page.waitForResponse(response => response.url().endsWith('/admin/announcement') && response.request().method() === 'PUT')
    await announcementSettings.getByRole('button', { name: '保存公告', exact: true }).click()
    assert.equal((await noticeSave).status(), 200)
    await screenshot(page, 'announcement-settings-desktop')
    await api(alice, 'PUT', '/admin/announcement', { enabled: false }, 403)
    await own.setViewportSize({ width: 1440, height: 1000 })
    await own.goto(origin)
    let notice = own.getByRole('dialog', { name: noticeTitle, exact: true })
    await notice.waitFor()
    assert.equal(await notice.locator('.announcement-copy').textContent(), noticeBody)
    assert.equal(await own.evaluate(() => window.__noticeXss), undefined)
    await screenshot(own, 'announcement-desktop')
    await notice.getByRole('button', { name: '我知道了', exact: true }).click()
    await own.reload(); await notice.waitFor()
    await notice.getByRole('button', { name: '我知道了', exact: true }).click()
    await api(alice, 'POST', '/auth/logout', undefined, 204)
    await own.reload()
    await own.getByLabel('用户名', { exact: true }).fill('usage-alice')
    await own.getByLabel('密码', { exact: true }).fill(password)
    await own.getByRole('button', { name: '登录工作台', exact: true }).click()
    await notice.waitFor()
    await notice.getByRole('button', { name: '今日不再显示', exact: true }).click()
    await notice.waitFor({ state: 'hidden' })
    assert.equal((await api(alice, 'GET', '/announcement')).announcement, null)
    await own.reload()
    await own.locator('.topbar').waitFor()
    assert.equal(await own.getByRole('dialog', { name: noticeTitle, exact: true }).count(), 0)
    await api(alice, 'POST', '/auth/login', { username: 'usage-alice', password })
    assert.equal((await api(alice, 'GET', '/announcement')).announcement, null)
    assert((await api(admin, 'GET', '/announcement')).announcement)
    fixtureDB.prepare('UPDATE announcement_dismissals SET dismissed_on=? WHERE user_id=?').run('2000-01-01', aliceID)
    await own.reload(); await notice.waitFor()
    await own.setViewportSize({ width: 390, height: 844 })
    assert(await notice.evaluate(element => element.scrollWidth <= element.clientWidth + 1))
    await screenshot(own, 'announcement-mobile')
    await notice.getByRole('button', { name: '今日不再显示', exact: true }).click()
    pass('announcement administrator editor and preview work; login and reload show plain text safely, daily dismissal survives login and refresh per user, and a new day restores the dialog')

    await api(mobile, 'POST', '/announcement/dismiss-today')
    await mp.locator('.settings-nav').getByRole('button', { name: '公告管理', exact: true }).click()
    const mobileNotices = mp.getByLabel('公告管理', { exact: true })
    await mobileNotices.getByLabel('公告内容', { exact: true }).waitFor()
    assert(await mobileNotices.evaluate(element => element.scrollWidth <= element.clientWidth + 1))
    await screenshot(mp, 'announcement-settings-mobile')
    await announcementSettings.getByLabel('启用登录公告', { exact: true }).uncheck()
    const disableNotice = page.waitForResponse(response => response.url().endsWith('/admin/announcement') && response.request().method() === 'PUT')
    await announcementSettings.getByRole('button', { name: '保存公告', exact: true }).click()
    assert.equal((await disableNotice).status(), 200)
    assert.equal((await api(admin, 'GET', '/announcement')).announcement, null)
    assert.deepEqual(errors, [])
    pass('announcement settings and dialog fit 390px mobile screens; disabling an announcement hides it')
    fs.writeFileSync(path.join(root, '.local/ai-usage-verification.json'), JSON.stringify(report, null, 2))
    console.log('Report: ' + path.join(root, '.local/ai-usage-verification.json'))
  } catch (error) {
    if (browser) for (const [index, context] of browser.contexts().entries()) for (const [pageIndex, page] of context.pages().entries()) await page.screenshot({ path: path.join(data, `failure-${index}-${pageIndex}.png`), fullPage: true, animations: 'disabled' }).catch(() => {})
    fs.writeFileSync(path.join(data, 'failure.json'), JSON.stringify({ error: error.stack, ...report }, null, 2))
    console.error('Artifacts: ' + data)
    throw error
  } finally {
    if (browser) await browser.close()
    fixtureDB?.close(); child.kill()
    upstream.closeAllConnections(); await new Promise(resolve => upstream.close(resolve))
    fs.closeSync(log)
  }
})().catch(error => { console.error(error); process.exitCode = 1 })
