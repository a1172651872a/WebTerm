import { memo, useCallback, useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { Settings2 } from 'lucide-react'
import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import { SearchAddon } from '@xterm/addon-search'
import { WebLinksAddon } from '@xterm/addon-web-links'
import { Unicode11Addon } from '@xterm/addon-unicode11'
import { api } from '../api'
import { useApp } from '../store.jsx'
import { readTerminalPreferences, saveTerminalPreferences, terminalThemes } from '../terminalPreferences'
import TerminalExtras from './TerminalExtras'


function TerminalPane({ session, active, onSelection, onStatus }) {
  const { toast } = useApp()
  const container = useRef(null)
  const terminalRef = useRef(null)
  const socketRef = useRef(null)
  const activeRef = useRef(active)
  activeRef.current = active
  const [status, setStatus] = useState('connecting')
  const [searchText, setSearchText] = useState('')
  const [preferences, setPreferences] = useState(readTerminalPreferences)
  const [danger, setDanger] = useState(null)
  const [recording, setRecording] = useState(false)
  const searchRef = useRef(null)
  const sendRef = useRef(null)
  const [history, setHistory] = useState([])
  const [fontsReady, setFontsReady] = useState(() => typeof document === 'undefined' || !document.fonts || document.fonts.status === 'loaded')
  const inputLine = useRef('')
  const transferRef = useRef(null), [transferStatus, setTransferStatus] = useState('')
  // 右键菜单：{ x, y, hasSelection } 或 null
  const [menu, setMenu] = useState(null)
  // 终端工具面板（搜索 / 复制粘贴 / 外观 / Zmodem）默认收起，不占终端高度
  const [toolsOpen, setToolsOpen] = useState(false)
  const [toolsAnchor, setToolsAnchor] = useState(null)
  const toolsRef = useRef(null)

  // 打开时把浮层锚定到终端右上角，避免和右侧栏重叠
  const openTools = useCallback(() => {
    const rect = container.current?.getBoundingClientRect()
    if (rect) {
      const width = 340
      setToolsAnchor({
        top: Math.round(Math.max(8, rect.top + 6)),
        left: Math.round(Math.max(8, Math.min(rect.right - width - 6, window.innerWidth - width - 8))),
      })
    }
    setToolsOpen(true)
  }, [])
  const toggleTools = useCallback(() => (toolsOpen ? setToolsOpen(false) : openTools()), [toolsOpen, openTools])

  // 复制/粘贴走同一套逻辑：工具条按钮、右键菜单、Ctrl+C/V 都调这里
  const clipboardActions = useRef({})
  const menuRef = useRef(null)
  clipboardActions.current.copy = () => {
    const text = terminalRef.current?.terminal.getSelection()
    if (!text) { toast('没有选中的内容', true); return }
    navigator.clipboard.writeText(text).then(() => toast('已复制到剪贴板')).catch(() => toast('浏览器拒绝写入剪贴板，请检查站点权限（需 HTTPS 或 localhost）', true))
  }
  clipboardActions.current.paste = () => {
    navigator.clipboard.readText().then(text => {
      if (!text) return
      // 必须走 term.paste()：它会触发 onData，从而复用那里的「多行命令二次确认」
      // 与 bracketed paste 处理；直接 send 会绕过确认。
      terminalRef.current?.terminal.paste(text)
      terminalRef.current?.terminal.focus()
    }).catch(() => toast('浏览器拒绝读取剪贴板，请检查站点权限（需 HTTPS 或 localhost）', true))
  }

  // 点空白处 / Esc / 滚动 / 改窗口大小 都关掉右键菜单。
  // 用 contains 判断而不是 stopPropagation：原生事件仍会冒泡到 window，
  // 否则点菜单项的 mousedown 会先把菜单卸掉，click 就永远不触发了。
  useEffect(() => {
    if (!menu) return undefined
    const close = () => setMenu(null)
    const onDown = event => { if (!menuRef.current?.contains(event.target)) close() }
    const onKey = event => { if (event.key === 'Escape') close() }
    window.addEventListener('mousedown', onDown)
    window.addEventListener('keydown', onKey)
    window.addEventListener('resize', close)
    window.addEventListener('scroll', close, true)
    return () => {
      window.removeEventListener('mousedown', onDown)
      window.removeEventListener('keydown', onKey)
      window.removeEventListener('resize', close)
      window.removeEventListener('scroll', close, true)
    }
  }, [menu])

  // 工具面板：点外部 / Esc 关闭（同样用 contains，避免误伤面板内点击）
  useEffect(() => {
    if (!toolsOpen) return undefined
    const onDown = event => {
      if (toolsRef.current?.contains(event.target)) return
      if (event.target.closest?.('.terminal-tools-toggle')) return
      setToolsOpen(false)
    }
    const onKey = event => { if (event.key === 'Escape') setToolsOpen(false) }
    window.addEventListener('mousedown', onDown)
    window.addEventListener('keydown', onKey)
    return () => {
      window.removeEventListener('mousedown', onDown)
      window.removeEventListener('keydown', onKey)
    }
  }, [toolsOpen])

  // Ctrl+Space 补全时同时展开面板，否则补全下拉藏在收起的面板里看不见
  useEffect(() => {
    const onComplete = event => {
      if (event.detail?.id !== session.id) return
      openTools()
      setTimeout(() => toolsRef.current?.querySelector('input[aria-label="终端命令补全"]')?.focus(), 60)
    }
    window.addEventListener('webterm-terminal-complete', onComplete)
    return () => window.removeEventListener('webterm-terminal-complete', onComplete)
  }, [session.id, openTools])

  const paletteFor = p => { const theme = { ...(terminalThemes.find(t => t.id === p.theme)?.theme || terminalThemes[0].theme) }; if (/^#[0-9a-f]{6}$/i.test(theme.background)) theme.background += Math.round(Math.max(0.3, Math.min(1, p.opacity ?? 1)) * 255).toString(16).padStart(2, '0'); return theme }

  // Keep xterm's constructor options limited to values it understands. The
  // persisted `theme` field is a palette id, while xterm expects a theme
  // object; applying the whole preferences object here silently replaces the
  // default theme with a string and makes rendering differ between sessions.
  const terminalOptions = () => {
    const saved = readTerminalPreferences()
    const selectedTheme = terminalThemes.find(item => item.id === saved.theme)?.theme || terminalThemes[0].theme
    return {
      fontFamily: saved.fontFamily || 'Cascadia Code, JetBrains Mono, Consolas, monospace',
      fontSize: Number(saved.fontSize) || 13,
      lineHeight: Number(saved.lineHeight) || 1.35,
      cursorStyle: saved.cursorStyle || 'block',
      theme: paletteFor(saved),
    }
  }

  useEffect(() => {
    let disposed = false
    if (typeof document !== 'undefined' && document.fonts?.ready) {
      document.fonts.ready.then(() => { if (!disposed) setFontsReady(true) }).catch(() => { if (!disposed) setFontsReady(true) })
    } else {
      setFontsReady(true)
    }
    return () => { disposed = true }
  }, [])

  useEffect(() => {
    // xterm measures glyph widths during construction. Waiting for the font
    // set avoids a first-frame resize and the visible one-pixel/one-column
    // flicker that otherwise occurs when switching back to a hidden tab.
    if (!fontsReady) return undefined
    const terminal = new Terminal({
	  allowProposedApi: true,
	  allowTransparency: true,
      cursorBlink: true,
      disableStdin: !!session.readonly,
      scrollback: 8000,
      fastScrollModifier: 'alt',
      ...terminalOptions(),
    })
    const fit = new FitAddon()
    terminal.loadAddon(fit)
    const search = new SearchAddon()
    terminal.loadAddon(search); searchRef.current = search
    terminal.loadAddon(new WebLinksAddon((_event, uri) => { if (/^https?:\/\//.test(uri)) window.open(uri, '_blank', 'noopener,noreferrer') }))
    terminal.loadAddon(new Unicode11Addon()); terminal.unicode.activeVersion = '11'
    terminal.parser.registerOscHandler(7, value => { try { const url = new URL(value); if (url.protocol === 'file:') { const path = decodeURIComponent(url.pathname); if (path.startsWith('/')) window.dispatchEvent(new CustomEvent('webterm-terminal-cwd', { detail: { id: session.id, hostID: session.hostID, path } })) } } catch {} return true })
    terminal.open(container.current)
    terminalRef.current = { terminal, fit }
    const encoder = new TextEncoder()
    let modifier = ''
    const modifyInput = e => { if (e.detail.id === session.id) modifier = e.detail.modifier }
    window.addEventListener('webterm-terminal-modifier', modifyInput)
    let disposed = false
    let liveOutput = false
    let retry = 0
    let timer
    let resizeFrame = 0
    let resizeTimer = 0
    let inputTimer = 0
    let outputIdleTimer = 0
    let outputDeadlineTimer = 0
    let outputFrame = 0
    let outputWriting = false
    let outputHead = 0
    let initialTicket = session.ticket
    let connectInFlight = false
    let heartbeatTimer = 0
    let connectTimer = 0
    let ticketAbort
    let lastMessageAt = 0
    let streamID = ''
    let streamOffset = 0
    let pendingInputBytes = 0
    const pendingInput = []
    const pendingOutput = []

    const setBoth = value => { setStatus(value); onStatus?.(value) }

    function cancelOutputFlush() {
      clearTimeout(outputIdleTimer)
      clearTimeout(outputDeadlineTimer)
      cancelAnimationFrame(outputFrame)
      outputIdleTimer = outputDeadlineTimer = outputFrame = 0
    }

    function scheduleOutputFlush() {
      if (disposed || outputWriting) return
      if (!outputDeadlineTimer) outputDeadlineTimer = setTimeout(flushOutput, 16)
      clearTimeout(outputIdleTimer)
      outputIdleTimer = setTimeout(() => {
        outputIdleTimer = 0
        if (document.visibilityState === 'hidden') flushOutput()
        else if (!outputFrame) outputFrame = requestAnimationFrame(flushOutput)
      }, 2)
    }

    function flushOutput() {
      cancelOutputFlush()
      if (disposed || outputWriting || outputHead >= pendingOutput.length) return
      const socket = pendingOutput[outputHead].socket
      const transfer = pendingOutput[outputHead].transfer
      const chunks = []
      let bytes = 0
      while (outputHead < pendingOutput.length && bytes < 64 * 1024 && pendingOutput[outputHead].socket === socket && pendingOutput[outputHead].transfer === transfer) {
        const chunk = pendingOutput[outputHead++].chunk
        chunks.push(chunk)
        bytes += chunk.byteLength
      }
      if (outputHead === pendingOutput.length) { pendingOutput.length = 0; outputHead = 0 }
      const batch = new Uint8Array(bytes)
      let offset = 0
      for (const chunk of chunks) { batch.set(chunk, offset); offset += chunk.byteLength }
      outputWriting = true
      const rendered = transfer && transferRef.current ? transferRef.current.consume(batch) : batch
      const done = () => {
        outputWriting = false
        if (disposed) return
        if (socket === socketRef.current && socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify({ type: 'ack', bytes }))
        if (outputHead < pendingOutput.length) scheduleOutputFlush()
      }
      if (rendered.length) terminal.write(rendered, done); else done()
    }

    function queueOutput(data, socket) {
      pendingOutput.push({ chunk: new Uint8Array(data), socket, transfer: liveOutput && !!transferRef.current })
      // The deadline keeps ACKs moving even when browser frames are suspended.
      scheduleOutputFlush()
    }

    if (window.WebGL2RenderingContext) {
      import('@xterm/addon-webgl').then(({ WebglAddon }) => {
        if (disposed) return
        try {
          const addon = new WebglAddon()
          terminal.loadAddon(addon)
          addon.onContextLoss(() => addon.dispose())
        } catch { /* 保留默认渲染器 */ }
      }).catch(() => {})
    }

    function flushInput() {
      clearTimeout(inputTimer)
      inputTimer = 0
      const socket = socketRef.current
      if (socket?.readyState !== WebSocket.OPEN) return
      try {
        while (pendingInput.length && socket.bufferedAmount < 256 * 1024) {
          const chunks = []
          let size = 0
          while (pendingInput.length && size + pendingInput[0].byteLength <= 16 * 1024) {
            const chunk = pendingInput.shift()
            chunks.push(chunk)
            size += chunk.byteLength
          }
          const batch = new Uint8Array(size)
          let offset = 0
          for (const chunk of chunks) { batch.set(chunk, offset); offset += chunk.byteLength }
          pendingInputBytes -= size
          socket.send(batch)
        }
      } catch { pendingInput.length = 0; pendingInputBytes = 0; return }
      if (pendingInput.length) inputTimer = setTimeout(flushInput, 4)
    }

    function queueInput(data) {
      if (session.readonly) return
      if (socketRef.current?.readyState !== WebSocket.OPEN) return
      const bytes = typeof data === 'string' ? encoder.encode(data) : data
      if (pendingInputBytes + bytes.byteLength > 512 * 1024) {
        setTransferStatus('输入队列已满，本次内容未发送；请分段粘贴或使用文件上传')
        return
      }
      for (let offset = 0; offset < bytes.length; offset += 16 * 1024) {
        const chunk = bytes.subarray(offset, offset + 16 * 1024)
        pendingInput.push(chunk)
        pendingInputBytes += chunk.byteLength
      }
      // A four-millisecond window coalesces keys without delaying a full frame.
      if (!inputTimer) inputTimer = setTimeout(flushInput, 4)
    }
    function sendUserInput(data) {
      if (session.readonly || socketRef.current?.readyState !== WebSocket.OPEN) return
      queueInput(data)
      window.dispatchEvent(new CustomEvent('webterm-terminal-input', { detail: { id: session.id, hostID: session.hostID, data } }))
    }

    if (!session.readonly) import('../zmodemTransfer').then(({ createTransfer }) => {
      if (disposed) return
      transferRef.current = createTransfer({ send: queueInput, ready: async () => { while (!disposed && (pendingInputBytes > 128 * 1024 || socketRef.current?.bufferedAmount > 128 * 1024)) await new Promise(resolve => setTimeout(resolve, 10)); if (disposed || socketRef.current?.readyState !== WebSocket.OPEN) throw new Error('传输连接已关闭') }, control: () => { flushInput(); if (socketRef.current?.readyState === WebSocket.OPEN) socketRef.current.send(JSON.stringify({ type: 'zmodem-end' })) }, status: value => { if (!disposed) setTransferStatus(value) } })
    }).catch(e => { if (!disposed) setTransferStatus(e.message) })
    sendRef.current = sendUserInput
    const sendExternal = event => { if (event.detail?.ids?.includes(session.id)) queueInput(event.detail.data) }
    window.addEventListener('webterm-send-input', sendExternal)

    function scheduleConnect(delay = 0) {
      if (disposed || connectInFlight) return
      clearTimeout(timer)
      timer = setTimeout(() => {
        timer = 0
        connect()
      }, delay)
    }

    async function connect() {
      if (disposed || connectInFlight) return
      connectInFlight = true
      clearTimeout(timer)
      timer = 0
      setBoth(retry ? 'reconnecting' : 'connecting')
      try {
        ticketAbort = new AbortController()
        const ticketTimeout = setTimeout(() => ticketAbort?.abort(), 25000)
        let ticket
        try {
          ticket = initialTicket || (await api(session.shareID ? `/shares/${session.shareID}/join` : '/auth/ws-ticket', { method: 'POST', body: session.shareID ? { token: session.shareToken } : { session_id: session.id }, signal: ticketAbort.signal })).ticket
        } finally { clearTimeout(ticketTimeout); ticketAbort = null }
        initialTicket = null
        if (disposed) return
        const protocol = location.protocol === 'https:' ? 'wss:' : 'ws:'
        const socket = new WebSocket(`${protocol}//${location.host}/ws/terminal/${session.id}?ticket=${encodeURIComponent(ticket)}&flow_control=1&replay_control=1&stream=${encodeURIComponent(streamID)}&offset=${streamOffset}`)
        socket.binaryType = 'arraybuffer'
        socketRef.current = socket
        clearTimeout(connectTimer)
        connectTimer = setTimeout(() => {
          if (socketRef.current === socket && socket.readyState === WebSocket.CONNECTING) socket.close()
        }, 12000)
        socket.onopen = () => {
          if (disposed) { socket.close(); return }
          if (socketRef.current !== socket) { socket.close(); return }
          clearTimeout(connectTimer)
          lastMessageAt = Date.now()
          clearInterval(heartbeatTimer)
          heartbeatTimer = setInterval(() => {
            if (socket.readyState !== WebSocket.OPEN) return
            if (document.visibilityState !== 'visible') return
            if (Date.now() - lastMessageAt > 45000) { socket.close(); return }
            try { socket.send(JSON.stringify({ type: 'keepalive' })) } catch { /* onclose will retry */ }
          }, 10000)
          retry = 0
          setBoth('connected')
          requestAnimationFrame(() => {
            if (disposed || socket.readyState !== WebSocket.OPEN || !container.current?.offsetWidth) return
            fit.fit()
            if (activeRef.current) terminal.focus()
            socket.send(JSON.stringify({ type: 'resize', cols: terminal.cols, rows: terminal.rows }))
          })
          flushInput()
        }
        socket.onmessage = event => {
          if (disposed || socketRef.current !== socket) return
          lastMessageAt = Date.now()
          if (typeof event.data === 'string') {
            try {
              const control = JSON.parse(event.data)
              if (control.type === 'stream') {
                liveOutput = false
                if (control.reset) {
                  let dropped = 0
                  for (let i = outputHead; i < pendingOutput.length; i++) {
                    if (pendingOutput[i].socket === socket) dropped += pendingOutput[i].chunk.byteLength
                  }
                  if (dropped && socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify({ type: 'ack', bytes: dropped }))
                  pendingOutput.length = 0
                  outputHead = 0
                  cancelOutputFlush()
                  terminal.write('\x1bc')
                }
                if (streamID && streamID !== control.stream) { pendingInput.length = 0; pendingInputBytes = 0 }
                streamID = control.stream
                streamOffset = control.offset
              } else if (control.type === 'replay_end') liveOutput = true
              else if (control.type === 'error') setBoth('error')
              else if (control.type === 'danger') setDanger(control)
            } catch { /* ignore invalid controls */ }
          } else { streamOffset += event.data.byteLength; queueOutput(event.data, socket) }
        }
        socket.onerror = () => {
          if (!disposed && socketRef.current === socket) setBoth('reconnecting')
        }
        socket.onclose = () => {
          if (socketRef.current !== socket) return
          clearTimeout(connectTimer)
          clearInterval(heartbeatTimer)
          if (socketRef.current === socket) socketRef.current = null
          if (disposed || socketRef.current !== null) return
          clearTimeout(inputTimer)
          transferRef.current?.abort()
          pendingInput.length = 0
          pendingInputBytes = 0
          setBoth('reconnecting')
          retry = Math.min(retry + 1, 8)
          scheduleConnect(Math.min(500 * 2 ** (retry - 1), 5000))
        }
        connectInFlight = false
      } catch (error) {
        connectInFlight = false
        if (disposed) return
        if (error.code === 'SESSION_CLOSED' || error.code === 'SESSION_NOT_FOUND') {
          setBoth('closed')
          terminal.write(`\r\n\x1b[33m${error.message}\x1b[0m\r\n`)
          return
        }
        setBoth('reconnecting')
        retry = Math.min(retry + 1, 8)
        scheduleConnect(Math.min(500 * 2 ** (retry - 1), 5000))
      }
    }

    const reconnectWhenVisible = () => {
      if (document.visibilityState !== 'visible' || disposed) return
      const socket = socketRef.current
      if (socket?.readyState === WebSocket.OPEN) {
        // Give queued messages time to run after browser suspension.
        lastMessageAt = Date.now()
        try { socket.send(JSON.stringify({ type: 'keepalive' })) } catch { /* onclose will retry */ }
      } else if (!socket || socket.readyState === WebSocket.CLOSED || socket.readyState === WebSocket.CLOSING) {
        retry = 0
        scheduleConnect(0)
      }
    }
    document.addEventListener('visibilitychange', reconnectWhenVisible)
    window.addEventListener('online', reconnectWhenVisible)
    window.addEventListener('pageshow', reconnectWhenVisible)

    const dataDisposable = terminal.onData(data => {
      if (modifier && data.length === 1) { if (modifier === 'ctrl' && /[a-z@\[\]\\^_?]/i.test(data)) data = data === '?' ? '\x7f' : String.fromCharCode(data.toUpperCase().charCodeAt(0) & 31); else if (modifier === 'alt') data = '\x1b' + data; modifier = ''; window.dispatchEvent(new CustomEvent('webterm-terminal-modifier-reset', { detail: { id: session.id } })) }
      for (const char of data) { if (char === '\r' || char === '\n' || char === '\x15') inputLine.current = ''; else if (char === '\x7f' || char === '\b') inputLine.current = inputLine.current.slice(0, -1); else if (char === '\x1b') inputLine.current = ''; else if (char >= ' ') inputLine.current = (inputLine.current + char).slice(-4000) }
      if ((data.match(/\r|\n/g) || []).length > 1 && !window.confirm(`粘贴包含多行命令（${data.split(/\r?\n/).length} 行），确认发送到 ${session.name}？`)) return
      sendUserInput(data)
    })
    const preferenceChange = () => { const p = readTerminalPreferences(); setPreferences(p); Object.assign(terminal.options, { fontSize: p.fontSize, lineHeight: p.lineHeight, cursorStyle: p.cursorStyle, fontFamily: p.fontFamily, theme: paletteFor(p) }); if (container.current?.offsetWidth) fit.fit() }
    window.addEventListener('webterm-terminal-preferences', preferenceChange)
    terminal.attachCustomKeyEventHandler(event => {
      if (event.type !== 'keydown') return true
      const mod = event.ctrlKey || event.metaKey
      if (event.ctrlKey && event.code === 'Space') { event.preventDefault(); window.dispatchEvent(new CustomEvent('webterm-terminal-complete', { detail: { id: session.id, prefix: inputLine.current } })); return false }
      if (mod && event.shiftKey && event.key.toLowerCase() === 'f') {
        event.preventDefault()
        // 搜索框在收起的面板里，先展开等一帧再聚焦
        openTools()
        setTimeout(() => toolsRef.current?.querySelector('input[aria-label="终端搜索"]')?.focus(), 60)
        return false
      }
      // 复制：Ctrl/Cmd+Shift+C 始终复制；Ctrl/Cmd+C 仅在「有选中内容」时复制，
      // 没有选中时放行，仍然是中断（SIGINT）。
      if (mod && !event.altKey && event.key.toLowerCase() === 'c' && (event.shiftKey || terminal.hasSelection())) {
        event.preventDefault(); clipboardActions.current.copy(); return false
      }
      // 粘贴：Ctrl/Cmd+V 与 Ctrl/Cmd+Shift+V 都把剪贴板内容写入终端
      if (mod && !event.altKey && event.key.toLowerCase() === 'v') {
        event.preventDefault(); clipboardActions.current.paste(); return false
      }
      return true
    })
    const resizeDisposable = terminal.onResize(({ cols, rows }) => {
      clearTimeout(resizeTimer)
      resizeTimer = setTimeout(() => {
        if (socketRef.current?.readyState === WebSocket.OPEN) socketRef.current.send(JSON.stringify({ type: 'resize', cols, rows }))
      }, 40)
    })
    const selectionDisposable = terminal.onSelectionChange(() => { if (activeRef.current) onSelection?.(terminal.getSelection()) })
    const observer = new ResizeObserver(() => {
      if (resizeFrame) return
      resizeFrame = requestAnimationFrame(() => {
        resizeFrame = 0
        if (!disposed && container.current?.offsetWidth) fit.fit()
      })
    })
    observer.observe(container.current)
    connect()
    return () => {
      disposed = true
      clearTimeout(timer)
      clearTimeout(resizeTimer)
      clearTimeout(inputTimer)
      cancelAnimationFrame(resizeFrame)
      cancelOutputFlush()
      clearTimeout(connectTimer)
      ticketAbort?.abort()
      pendingOutput.length = 0
      observer.disconnect()
      document.removeEventListener('visibilitychange', reconnectWhenVisible)
      window.removeEventListener('online', reconnectWhenVisible)
      window.removeEventListener('pageshow', reconnectWhenVisible)
      clearInterval(heartbeatTimer)
      dataDisposable.dispose()
      resizeDisposable.dispose()
      selectionDisposable.dispose()
      window.removeEventListener('webterm-send-input', sendExternal)
      window.removeEventListener('webterm-terminal-preferences', preferenceChange)
      window.removeEventListener('webterm-terminal-modifier', modifyInput)
      sendRef.current = null
      transferRef.current?.dispose(); transferRef.current = null
      socketRef.current?.close()
      terminal.dispose()
      terminalRef.current = null
    }
  }, [session.id, fontsReady]) // eslint-disable-line

  useEffect(() => {
    if (!active) return
    const frame = requestAnimationFrame(() => {
      if (container.current?.offsetWidth && terminalRef.current) {
        const { terminal, fit } = terminalRef.current
        fit.fit()
        terminal.focus()
        if (socketRef.current?.readyState === WebSocket.OPEN) {
          socketRef.current.send(JSON.stringify({ type: 'resize', cols: terminal.cols, rows: terminal.rows }))
        }
      }
    })
    return () => cancelAnimationFrame(frame)
  }, [active])

  function confirmDanger(accept) { const socket = socketRef.current; if (socket?.readyState === WebSocket.OPEN && danger) socket.send(JSON.stringify({ type: 'confirm', token: danger.token, accept })); setDanger(null) }
  useEffect(() => {
    if (status !== 'connected' || session.shareID) return
    const request = new AbortController()
    api(`/terminals/${session.id}/recording`, { signal: request.signal }).then(r => { if (!request.signal.aborted) setRecording(r.recording) }).catch(() => {})
    return () => request.abort()
  }, [session.id, status])
  async function toggleRecording() { try { const result = await api(`/terminals/${session.id}/recording`, { method: recording ? 'DELETE' : 'POST' }); setRecording(result.recording); toast(result.recording ? '开始录制终端输入输出' : '录制已停止，可到运维中心回放') } catch (e) { toast(e.message, true) } }
  const applyPreference = patch => saveTerminalPreferences({ ...preferences, ...patch })

  return (
    <div className={`terminal-pane ${active ? 'is-active' : ''}`} aria-hidden={!active}>
      {/* 终端工具收进悬浮按钮，避免常驻工具栏占用终端高度 */}
      <button type="button" className={`terminal-tools-toggle ${toolsOpen ? 'active' : ''}`}
        title="终端工具（搜索 / 复制粘贴 / 外观 / Zmodem）" aria-expanded={toolsOpen}
        onClick={() => toggleTools()}>
        <Settings2 size={14} />
      </button>
      {/* 面板常驻挂载（不条件渲染）：TerminalExtras 的 Ctrl+Space 补全监听必须一直活着 */}
      {createPortal(
        <div className={`terminal-tools-pop ${toolsOpen ? 'open' : ''}`} ref={toolsRef}
          style={toolsAnchor || undefined} aria-hidden={!toolsOpen}>
          <div className="ttp-head">
            <span>终端工具</span>
            <button type="button" className="ttp-close" title="关闭" onClick={() => setToolsOpen(false)}>×</button>
          </div>
      <div className="terminal-tools"><input aria-label="终端搜索" placeholder="查找终端内容" value={searchText} onChange={e => { setSearchText(e.target.value); searchRef.current?.findNext(e.target.value) }} /><button className="btn ghost sm" onClick={() => searchRef.current?.findPrevious(searchText)}>上一处</button><button className="btn ghost sm" onClick={() => searchRef.current?.findNext(searchText)}>下一处</button>{!session.shareID && <button className="btn ghost sm" onClick={toggleRecording}>{recording ? '● 停止录制' : '录制'}</button>}<button className="btn ghost sm" onClick={() => clipboardActions.current.copy()}>复制</button><button className="btn ghost sm" disabled={session.readonly} onClick={() => clipboardActions.current.paste()}>粘贴</button><button className="btn ghost sm" onClick={() => terminalRef.current?.terminal.clear()}>清屏</button><button className="btn ghost sm" onClick={() => terminalRef.current?.terminal.selectAll()}>全选</button><select aria-label="终端主题" value={preferences.theme} onChange={e => applyPreference({ theme: e.target.value })}>{terminalThemes.map(t => <option key={t.id} value={t.id}>{t.name}</option>)}</select><select aria-label="终端字号" value={preferences.fontSize} onChange={e => applyPreference({ fontSize: Number(e.target.value) })}>{[11, 12, 13, 14, 15, 16, 18, 20].map(n => <option key={n} value={n}>{n}px</option>)}</select>{!session.shareID && <button className="btn ghost sm" onClick={() => api('/commands/history').then(r => setHistory(r.items)).catch(e => toast(e.message, true))}>历史</button>}{history.length > 0 && <select aria-label="终端命令历史" defaultValue="" onChange={e => { if (e.target.value) sendRef.current?.(e.target.value); e.target.value = '' }}><option value="">选择历史命令（仅填入）</option>{[...new Set(history.map(h => h.command))].map((text, i) => <option key={i} value={text}>{text.slice(0, 80)}</option>)}</select>}<button className="btn ghost sm" onClick={() => terminalRef.current?.terminal.focus()}>聚焦</button></div>
      <TerminalExtras session={session} send={sendRef} preferences={preferences} applyPreference={applyPreference} focus={() => terminalRef.current?.terminal.focus()} />
      {!session.readonly && <div className="ops-toolbar terminal-transfer"><label className="btn ghost sm">Zmodem 上传<input aria-label="Zmodem 上传文件" type="file" multiple hidden onChange={e => { transferRef.current?.select(e.target.files); e.target.value = '' }} /></label>{transferStatus && <><span className="hint">{transferStatus}</span><button className="btn sm" onClick={() => transferRef.current?.abort()}>取消传输</button></>}<span className="hint">目标机需安装 rz/sz；支持自动接收 sz 文件</span></div>}
          <span className="ttp-hint">Ctrl+Shift+F 可直接打开并定位到搜索框</span>
        </div>, document.body)}
      {danger && <div className="terminal-danger"><strong>危险命令需要确认：{danger.rule?.description}</strong><pre className="ops-output">{danger.command}</pre><div className="ops-toolbar"><button className="btn danger" onClick={() => confirmDanger(true)}>确认执行</button><button className="btn" onClick={() => confirmDanger(false)}>取消并清空输入</button></div></div>}
      <div className="terminal-canvas" ref={container} role="application" aria-label={`SSH 终端：${session.name}`}
        onContextMenu={event => {
          event.preventDefault()
          setMenu({
            x: Math.min(event.clientX, Math.max(8, window.innerWidth - 168)),
            y: Math.min(event.clientY, Math.max(8, window.innerHeight - 168)),
            hasSelection: !!terminalRef.current?.terminal.hasSelection(),
          })
        }} />
      {menu && createPortal(
        <div ref={menuRef} className="term-menu" style={{ left: menu.x, top: menu.y }}
          onContextMenu={event => event.preventDefault()}>
          <button disabled={!menu.hasSelection} onClick={() => { clipboardActions.current.copy(); setMenu(null) }}>复制<span>Ctrl+Shift+C</span></button>
          <button disabled={session.readonly} onClick={() => { clipboardActions.current.paste(); setMenu(null) }}>粘贴<span>Ctrl+V</span></button>
          <span className="term-menu-sep" />
          <button onClick={() => { terminalRef.current?.terminal.selectAll(); setMenu(null) }}>全选</button>
          <button onClick={() => { terminalRef.current?.terminal.clear(); setMenu(null) }}>清屏</button>
        </div>,
        document.body,
      )}
    </div>
  )
}

export default memo(TerminalPane)
