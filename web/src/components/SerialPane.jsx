import { useEffect, useRef, useState } from 'react'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'

export default function SerialPane({ host, active }) {
  const element = useRef(null), engine = useRef(null), portRef = useRef(null), generation = useRef(0), closing = useRef(Promise.resolve()), connectingRef = useRef(false)
  const [connecting, setConnecting] = useState(false)
  const [status, setStatus] = useState('未连接'), [error, setError] = useState(''), [settings, setSettings] = useState(() => {
    const defaults = { baudRate: host.serial_config?.baud_rate || 115200, dataBits: host.serial_config?.data_bits || 8, stopBits: host.serial_config?.stop_bits || 1, parity: host.serial_config?.parity || 'none' }
    try { return { ...defaults, ...JSON.parse(localStorage.getItem(`webterm.serial.${host.id}`) || '{}') } } catch { return defaults }
  })
  async function close(update = true) {
    const epoch = ++generation.current, state = portRef.current; portRef.current = null
    if (state) { state.closed = true; state.releaseOutput?.() }
    closing.current = closing.current.catch(() => {}).then(async () => {
      if (!state) return
      await Promise.allSettled([state.reader.cancel(), state.writer.abort()])
      await Promise.allSettled([state.finished, state.pending])
      try { state.writer.releaseLock() } catch {}
      await state.port.close().catch(() => {})
    })
    await closing.current
    if (update && epoch === generation.current && engine.current) setStatus('已断开')
  }
  useEffect(() => {
    const terminal = new Terminal({ cursorBlink: true, fontSize: 13, scrollback: 8000, theme: { background: '#0b111d', foreground: '#d6e4f0' } }), fit = new FitAddon(); terminal.loadAddon(fit); terminal.open(element.current)
    const input = terminal.onData(data => {
      const state = portRef.current; if (!state) return
      const bytes = new TextEncoder().encode(data)
      if (state.queued + bytes.length > 128 * 1024) { setError('串口写入队列已满，请等待发送完成'); return }
      state.queued += bytes.length
      state.pending = state.pending.then(() => { if (!state.closed) return state.writer.write(bytes) }).catch(e => { if (!state.closed && engine.current) setError(e.message) }).finally(() => { state.queued -= bytes.length })
    })
    const observer = new ResizeObserver(() => { if (element.current?.offsetWidth) fit.fit() }); observer.observe(element.current); engine.current = { terminal, fit }
    const disconnected = e => { if (e.target === portRef.current?.port) close() }; navigator.serial?.addEventListener('disconnect', disconnected)
    return () => { generation.current++; close(false); observer.disconnect(); input.dispose(); terminal.dispose(); engine.current = null; navigator.serial?.removeEventListener('disconnect', disconnected) }
  }, [host.id])
  useEffect(() => { if (!active) return; const frame = requestAnimationFrame(() => { if (engine.current && element.current?.offsetWidth) { engine.current.fit.fit(); engine.current.terminal.focus() } }); return () => cancelAnimationFrame(frame) }, [active])
  async function connect() {
    if (!navigator.serial) { setError('当前浏览器不支持 Web Serial。请使用 Chrome / Edge，并通过 HTTPS 或 localhost 访问。'); return }
    if (connectingRef.current) return
    connectingRef.current = true; setConnecting(true)
    await close(false); const attempt = generation.current; setError(''); setStatus('等待选择串口')
    let port, reader, writer, opened = false
    try {
      port = await navigator.serial.requestPort()
      if (generation.current !== attempt || !engine.current) return
      await port.open(settings)
      opened = true
      if (generation.current !== attempt || !engine.current) { await port.close(); return }
      try { localStorage.setItem(`webterm.serial.${host.id}`, JSON.stringify(settings)) } catch {}
      reader = port.readable.getReader(); writer = port.writable.getWriter()
      const state = { port, reader, writer, pending: Promise.resolve(), queued: 0, closed: false }
      portRef.current = state; setStatus('已连接'); engine.current.terminal.focus()
      state.finished = (async () => { try { while (portRef.current === state) { const { value, done } = await reader.read(); if (done) break; if (value && engine.current) await new Promise(resolve => { state.releaseOutput = resolve; engine.current.terminal.write(value, () => { state.releaseOutput = null; resolve() }) }) } } catch (e) { if (portRef.current === state && engine.current) setError(e.message) } finally { try { reader.releaseLock() } catch {} } })()
      state.finished.then(() => { if (portRef.current === state) close() })
    } catch (e) {
      if (portRef.current?.port === port) await close(false)
      else if (opened) { try { reader?.releaseLock(); writer?.releaseLock() } catch {}; await port.close().catch(() => {}) }
      if (attempt === generation.current && engine.current) { setStatus('连接失败'); setError(e.name === 'NotFoundError' ? '未选择串口设备' : e.message) }
    } finally { connectingRef.current = false; if (engine.current) setConnecting(false) }
  }
  return <div className="serial-pane" style={{ display: active ? 'flex' : 'none' }}><div className="ops-toolbar"><strong>串口 · {host.name} · {status}</strong><select aria-label="串口波特率" value={settings.baudRate} onChange={e => setSettings({ ...settings, baudRate: Number(e.target.value) })}>{[1200, 2400, 4800, 9600, 19200, 38400, 57600, 115200, 230400, 460800, 921600].map(n => <option key={n} value={n}>{n} baud</option>)}</select><select aria-label="串口数据位" value={settings.dataBits} onChange={e => setSettings({ ...settings, dataBits: Number(e.target.value) })}>{[7, 8].map(n => <option key={n} value={n}>{n} 数据位</option>)}</select><select aria-label="串口停止位" value={settings.stopBits} onChange={e => setSettings({ ...settings, stopBits: Number(e.target.value) })}>{[1, 2].map(n => <option key={n} value={n}>{n} 停止位</option>)}</select><select aria-label="串口校验" value={settings.parity} onChange={e => setSettings({ ...settings, parity: e.target.value })}>{[['none', '无校验'], ['even', '偶校验'], ['odd', '奇校验']].map(([id, label]) => <option key={id} value={id}>{label}</option>)}</select><button className="btn primary" disabled={connecting} onClick={connect}>连接串口</button><button className="btn" onClick={() => close()}>断开串口</button></div>{error && <div className="form-error">{error}</div>}<div className="serial-surface" ref={element} /><p className="hint">连接的是当前电脑的串口设备；切换页面保留连接，关闭浏览器会释放设备。</p></div>
}
