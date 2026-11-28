import { useEffect, useRef, useState } from 'react'
import Guacamole from 'guacamole-common-js'
import { api } from '../api'

export default function DesktopPane({ host, active }) {
  const surface = useRef(null), engine = useRef(null), attempt = useRef(0), ticketRead = useRef(null), [status, setStatus] = useState('未连接'), [error, setError] = useState(''), [options, setOptions] = useState({ domain: '', security: 'any', ignore_certificate: false })
  function disposeEngine() { const e = engine.current; engine.current = null; if (e) { e.keyboard.reset(); e.client.onstatechange = e.client.onerror = e.tunnel.onerror = e.client.getDisplay().onresize = null; e.client.disconnect(); for (const mouse of [e.mouse, e.touch]) mouse.onmousedown = mouse.onmouseup = mouse.onmousemove = null; e.keyboard.onkeydown = e.keyboard.onkeyup = null; e.resize.disconnect(); e.element.remove() } }
  const disconnect = () => { attempt.current++; ticketRead.current?.abort(); ticketRead.current = null; disposeEngine(); setStatus('已断开') }
  useEffect(() => () => { attempt.current++; ticketRead.current?.abort(); ticketRead.current = null; disposeEngine() }, [host.id])
  useEffect(() => { if (!active) engine.current?.keyboard.reset() }, [active])
  async function connect() {
    disconnect(); setError(''); setStatus('连接中')
    const generation = attempt.current
    const request = new AbortController(); ticketRead.current = request
    try {
      const ticket = await api(`/hosts/${host.id}/desktop`, { method: 'POST', signal: request.signal, body: { ...options, width: surface.current.clientWidth || 1280, height: surface.current.clientHeight || 720 } })
      if (generation !== attempt.current || !surface.current) return
      const scheme = location.protocol === 'https:' ? 'wss:' : 'ws:', tunnel = new Guacamole.WebSocketTunnel(`${scheme}//${location.host}/ws/desktop/${host.id}`), client = new Guacamole.Client(tunnel)
      const element = client.getDisplay().getElement(); element.tabIndex = 0; surface.current.replaceChildren(element)
      const keyboard = new Guacamole.Keyboard(element), mouse = new Guacamole.Mouse(element), touch = new Guacamole.Mouse.Touchscreen(element)
      keyboard.onkeydown = keysym => { client.sendKeyEvent(1, keysym); return false }; keyboard.onkeyup = keysym => client.sendKeyEvent(0, keysym)
      const sendMouse = state => { client.sendMouseState(state, true); element.focus() }; mouse.onmousedown = mouse.onmouseup = mouse.onmousemove = touch.onmousedown = touch.onmouseup = touch.onmousemove = sendMouse
      client.onstatechange = state => setStatus(({ 0: '未连接', 1: '连接中', 2: '连接中', 3: '已连接', 4: '断开中', 5: '已断开' })[state] || '连接中')
      client.onerror = error => setError(error.message || '桌面连接失败')
      tunnel.onerror = error => setError(error.message || '桌面通道不可用')
      const fit = () => { const display = client.getDisplay(), width = surface.current?.clientWidth; if (width && display.getWidth()) display.scale(Math.min(1, width / display.getWidth())) }
      client.getDisplay().onresize = fit
      const resize = new ResizeObserver(fit); resize.observe(surface.current)
      engine.current = { client, tunnel, keyboard, mouse, touch, resize, element }; client.connect(`ticket=${encodeURIComponent(ticket.ticket)}`); element.focus()
    } catch (e) { if (generation === attempt.current) { disposeEngine(); setError(e.message); setStatus('连接失败') } }
    finally { if (ticketRead.current === request) ticketRead.current = null }
  }
  return <div className="desktop-pane" style={{ display: active ? 'flex' : 'none' }}><div className="ops-toolbar"><strong>{host.protocol.toUpperCase()} · {host.name} · {status}</strong><button className="btn primary" onClick={connect}>{status === '已连接' ? '重新连接' : '连接桌面'}</button><button className="btn" onClick={disconnect}>断开</button>{host.protocol === 'rdp' && <><input aria-label="RDP 域" placeholder="域（可选）" value={options.domain} onChange={e => setOptions({ ...options, domain: e.target.value })} /><select aria-label="RDP 安全协议" value={options.security} onChange={e => setOptions({ ...options, security: e.target.value })}>{['any', 'nla', 'tls', 'rdp'].map(v => <option key={v}>{v}</option>)}</select><label><input type="checkbox" checked={options.ignore_certificate} onChange={e => setOptions({ ...options, ignore_certificate: e.target.checked })} />接受目标机自签名证书</label></>}</div>{error && <div className="form-error">{error}</div>}<div className="desktop-surface" ref={surface} /><p className="hint">连接依赖部署机的 guacd 服务。点击画面后可输入；切换页面会保留桌面连接。</p></div>
}
