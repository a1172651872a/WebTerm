const assert = require('node:assert/strict')
const crypto = require('node:crypto')
const { execFileSync } = require('node:child_process')

const args = ['compose', '-p', 'webterm-ci', '-f', 'deploy/docker-compose.yml', '-f', 'deploy/docker-compose.test.yml']
const origin = process.env.WEBTERM_COMPOSE_ORIGIN || 'http://127.0.0.1:18080'
const pause = ms => new Promise(resolve => setTimeout(resolve, ms))
const compose = (...command) => execFileSync('docker', [...args, ...command], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim()
async function waitFor(check, description) {
  const end = Date.now() + 60000
  while (Date.now() < end) { if (await check()) return; await pause(250) }
  throw new Error('Timed out: ' + description)
}

;(async () => {
  let cookie, socket
  const login = await fetch(origin + '/api/v1/auth/login', { method: 'POST', headers: { 'X-WebTerm-Request': '1', 'Content-Type': 'application/json' }, body: JSON.stringify({ username: 'admin', password: process.env.WEBTERM_ADMIN_PASSWORD }) })
  assert.equal(login.status, 200)
  cookie = login.headers.get('set-cookie').split(';')[0]
  const request = async (method, route, body, status = 200) => {
    const response = await fetch(origin + '/api/v1' + route, { method, headers: { cookie, 'X-WebTerm-Request': '1', 'Content-Type': 'application/json' }, body: body == null ? undefined : JSON.stringify(body) })
    if (response.status !== status) throw new Error(route + ': ' + response.status + ' ' + await response.text())
    return status === 204 ? null : response.json()
  }
  for (const file of ['LICENSE', 'NOTICE']) {
    const response = await fetch(origin + '/' + file)
    assert(response.headers.get('content-type').startsWith('text/plain'))
  }
  const sessionsID = compose('ps', '-q', 'sessions')
  assert(sessionsID, 'Session container unavailable')
  try {
    for (const target of [{ name: 'Ubuntu SSH', address: 'target-ubuntu', port: 2222, os: 'ubuntu' }, { name: 'Alpine SSH', address: 'target-alpine', port: 22, os: 'alpine' }]) {
      const { os, ...hostInput } = target
      const host = await request('POST', '/hosts', { ...hostInput, username: 'tester', password: 'test', auth_type: 'password', protocol: 'ssh' }, 201)
      let probe
      await waitFor(async () => {
        try { probe = await request('POST', `/hosts/${host.id}/probe`, {}); return !!probe.fingerprint } catch { return false }
      }, target.name + ' SSH ready')
      await request('POST', `/hosts/${host.id}/trust`, { fingerprint: probe.fingerprint })
      const distro = await request('POST', `/hosts/${host.id}/commands`, { command: 'cat /etc/os-release' })
      assert.equal(distro.exit_code, 0)
      assert(new RegExp(`^ID="?${target.os}"?$`, 'm').test(distro.stdout), target.name + ' uses another distribution')
      const session = await request('POST', `/hosts/${host.id}/terminal`, {}, 201)
      const url = new URL(`/ws/terminal/${session.id}?ticket=${encodeURIComponent(session.ticket)}`, origin)
      url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
      socket = new WebSocket(url)
      socket.binaryType = 'arraybuffer'
      let output = '', failure = ''
      socket.addEventListener('message', event => { if (event.data instanceof ArrayBuffer) output += Buffer.from(event.data).toString() })
      socket.addEventListener('error', () => { failure = 'WebSocket error' })
      await waitFor(() => socket.readyState === WebSocket.OPEN || !!failure, 'terminal socket')
      assert.equal(failure, '')
      const marker = crypto.randomBytes(12).toString('hex')
      socket.send(new TextEncoder().encode(`WT_CI_ORIGINAL=${marker}; printf '\nREADY:%s\n' "$WT_CI_ORIGINAL"\r`))
      await waitFor(() => output.includes('READY:' + marker), 'original shell')
      compose('stop', 'webterm')
      const listed = await request('GET', '/terminals')
      assert(listed.items.some(item => item.id === session.id))
      output = ''
      socket.send(new TextEncoder().encode(`printf '\nWORKER_DOWN:%s\n' "$WT_CI_ORIGINAL"\r`))
      await waitFor(() => output.includes('WORKER_DOWN:' + marker), 'terminal while worker stopped')
      compose('up', '-d', '--no-deps', '--wait', 'webterm')
      assert.equal(compose('ps', '-q', 'sessions'), sessionsID, 'worker restart replaced session container')
      output = ''
      socket.send(new TextEncoder().encode(`printf '\nWORKER_UP:%s\n' "$WT_CI_ORIGINAL"\r`))
      await waitFor(() => output.includes('WORKER_UP:' + marker), 'same shell after worker restart')
      await request('GET', '/snippets')
      socket.close(); socket = null
      await request('DELETE', `/terminals/${session.id}`, null, 204)
      console.log('PASS Compose: ' + target.name + ', static licenses and same shell across worker restart')
    }
  } finally { socket?.close() }
})().catch(error => { console.error(error); process.exitCode = 1 })
