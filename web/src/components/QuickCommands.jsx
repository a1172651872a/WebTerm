import { useCallback, useEffect, useRef, useState } from 'react'
import { Globe, History, LoaderCircle, Play, RefreshCw, SquareTerminal, Star, Trash2, User } from 'lucide-react'
import { useApp } from '../store.jsx'
import { api } from '../api'
import useResource from '../useResource'

const BUILTIN_SNIPPETS = [
  { name: '系统信息', command: 'uname -a && cat /etc/os-release 2>/dev/null | head -5' },
  { name: '运行时间与负载', command: 'uptime' },
  { name: '磁盘占用', command: 'df -hT -x tmpfs -x devtmpfs' },
  { name: '磁盘 inode', command: 'df -ih | head -20' },
  { name: '大目录 Top10', command: 'du -xh --max-depth=1 / 2>/dev/null | sort -rh | head -11' },
  { name: '内存详情', command: 'free -h' },
  { name: 'CPU Top15', command: 'ps aux --sort=-%cpu | head -16' },
  { name: '内存 Top15', command: 'ps aux --sort=-%mem | head -16' },
  { name: '监听端口', command: 'ss -tlnp 2>/dev/null || netstat -tlnp' },
  { name: '连接数统计', command: 'ss -s' },
  { name: 'Docker 容器', command: 'docker ps 2>/dev/null || echo "docker 未安装"' },
  { name: 'Docker 资源占用', command: 'docker stats --no-stream 2>/dev/null || echo "docker 未安装"' },
  { name: '失败的服务', command: 'systemctl --failed --no-pager 2>/dev/null || echo "非 systemd 系统"' },
  { name: '系统日志', command: 'journalctl -p err -n 30 --no-pager 2>/dev/null || tail -30 /var/log/messages' },
  { name: '内核日志', command: 'dmesg -T 2>/dev/null | tail -30 || dmesg | tail -30' },
  { name: '计划任务', command: 'crontab -l 2>/dev/null; ls /etc/cron.d 2>/dev/null' },
  { name: '最近登录', command: 'last -n 10' },
  { name: '当前在线用户', command: 'who -a' },
  { name: 'Nginx 配置检查', command: 'nginx -t 2>&1 || echo "nginx 未安装"' },
  { name: 'CPU 信息', command: 'lscpu | head -20' },
]

const readLocal = (key, fallback) => {
  try { return JSON.parse(localStorage.getItem(key)) || fallback } catch { return fallback }
}

const FILTERS = [
  ['all', '全部'],
  ['builtin', '内置'],
  ['global', '全局'],
  ['personal', '个人'],
]

export default function QuickCommands({ hostID, hostName, active = true }) {
  const { toast, user } = useApp()
  const [command, setCommand] = useState('')
  const [running, setRunning] = useState(false)
  const [result, setResult] = useState(null)
  const [history, setHistory] = useState(() => readLocal(`webterm.cmdhist.${hostID}`, []))
  const [snippets, setSnippets] = useState([])
  const [filter, setFilter] = useState(() => localStorage.getItem('webterm.snippetFilter') || 'all')
  const abortRef = useRef(null)
  const currentHost = useRef(hostID), mounted = useRef(false)
  currentHost.current = hostID

  const { reload: loadSnippets, loading: loadingSnippets } = useResource('/snippets', null, { enabled: active, onData: r => setSnippets(r.items || []), onError: err => toast(err.message, true) })
  useEffect(() => { setHistory(readLocal(`webterm.cmdhist.${hostID}`, [])); setResult(null) }, [hostID])
  useEffect(() => {
    mounted.current = true
    return () => { mounted.current = false; abortRef.current?.abort() }
  }, [])

  function persistHistory(list, targetID = hostID) {
    if (mounted.current && currentHost.current === targetID) setHistory(list)
    try { localStorage.setItem(`webterm.cmdhist.${targetID}`, JSON.stringify(list.slice(0, 30))) } catch { /* 存储满时忽略 */ }
  }

  async function run(cmd = command) {
    const text = cmd.trim()
    if (!text || running || !hostID) return
    const controller = new AbortController()
    abortRef.current = controller
    setRunning(true)
    setResult(null)
    try {
      const check = await api(`/hosts/${hostID}/commands/check`, { method: 'POST', signal: controller.signal, body: { command: text } })
      if (controller.signal.aborted) return
      if (check.danger && !window.confirm(`${check.rule.description}\n\n${text}\n\n确认执行？`)) return
      const output = await api(`/hosts/${hostID}/commands`, { method: 'POST', signal: controller.signal, body: { command: text, confirmation: check.token || '' } })
      if (mounted.current && currentHost.current === hostID) setResult({ command: text, ...output })
      persistHistory([{ command: text, at: Date.now(), exit: output.exit_code }, ...history.filter(h => h.command !== text)], hostID)
    } catch (err) {
      if (!mounted.current || currentHost.current !== hostID) return
      if (err.name === 'AbortError') setResult({ command: text, error: '命令已取消' })
      else { setResult({ command: text, error: err.message }); toast(err.message, true) }
    } finally { if (mounted.current) setRunning(false); if (abortRef.current === controller) abortRef.current = null }
  }

  async function saveSnippet(scope) {
    const text = command.trim()
    if (!text) return
    const name = window.prompt(scope === 'global' ? '全局命令名称（所有用户可用）：' : '个人命令名称：', text.slice(0, 30))
    if (!name) return
    try {
      await api('/snippets', { method: 'POST', body: { name, command: text, scope } })
      await loadSnippets()
      toast(scope === 'global' ? '全局快捷命令已创建' : '个人快捷命令已收藏')
    } catch (err) { toast(err.message, true) }
  }

  async function removeSnippet(item, event) {
    event.stopPropagation()
    if (!window.confirm(`删除快捷命令“${item.name}”？`)) return
    try {
      await api(`/snippets/${item.id}`, { method: 'DELETE' })
      setSnippets(list => list.filter(s => s.id !== item.id))
      toast('快捷命令已删除')
    } catch (err) { toast(err.message, true) }
  }

  function chooseFilter(value) {
    setFilter(value)
    localStorage.setItem('webterm.snippetFilter', value)
  }

  const globalSnippets = snippets.filter(s => s.scope === 'global')
  const personalSnippets = snippets.filter(s => s.scope === 'personal')
  const showBuiltin = filter === 'all' || filter === 'builtin'
  const showGlobal = filter === 'all' || filter === 'global'
  const showPersonal = filter === 'all' || filter === 'personal'

  const renderItem = (item, scope) => (
    <button key={`${scope}-${item.id || item.name}`} className="qc-item" onClick={() => { setCommand(item.command); run(item.command) }} disabled={running}>
      <strong>
        {scope === 'global' && <Globe size={11} style={{ verticalAlign: -1, marginRight: 4, color: 'var(--accent-2)' }} />}
        {scope === 'personal' && <User size={11} style={{ verticalAlign: -1, marginRight: 4, color: 'var(--accent)' }} />}
        {item.name}
      </strong>
      <code>{item.command}</code>
      {scope !== 'builtin' && <span className="icon-btn danger qc-del" title="删除" onClick={e => removeSnippet(item, e)}><Trash2 size={12} /></span>}
    </button>
  )

  return (
    <div className="data-panel" style={{ minHeight: 480 }}>
      <div className="qc-layout">
        <div className="qc-side">
          <div className="qc-side-head">
            <span>快捷命令库</span>
            <button className="icon-btn" style={{ width: 20, height: 20 }} title="刷新命令库" onClick={loadSnippets}>
              <RefreshCw size={12} className={loadingSnippets ? 'spin' : ''} />
            </button>
          </div>
          <div className="qc-filters">
            {FILTERS.map(([value, label]) => (
              <button key={value} className={filter === value ? 'active' : ''} onClick={() => chooseFilter(value)}>{label}</button>
            ))}
          </div>
          {showBuiltin && BUILTIN_SNIPPETS.map(item => renderItem(item, 'builtin'))}
          {showGlobal && globalSnippets.length > 0 && <>
            <div className="qc-side-head" style={{ paddingTop: 8 }}><span><Globe size={10} style={{ verticalAlign: -1 }} /> 全局命令（管理员）</span></div>
            {globalSnippets.map(item => renderItem(item, 'global'))}
          </>}
          {showPersonal && personalSnippets.length > 0 && <>
            <div className="qc-side-head" style={{ paddingTop: 8 }}><span><User size={10} style={{ verticalAlign: -1 }} /> 我的命令</span></div>
            {personalSnippets.map(item => renderItem(item, 'personal'))}
          </>}
          {globalSnippets.length === 0 && personalSnippets.length === 0 && (filter === 'global' || filter === 'personal') && (
            <div style={{ padding: '8px 6px', color: 'var(--text-3)', fontSize: 11 }}>该分类下暂无命令。执行一条命令后可收藏；管理员可在设置中发布全局命令。</div>
          )}
        </div>
        <div className="qc-main">
          <form className="qc-runbar" onSubmit={e => { e.preventDefault(); run() }}>
            <input value={command} onChange={e => setCommand(e.target.value)} placeholder={`在 ${hostName || '主机'} 上执行命令（60 秒超时）…`} spellCheck={false} />
            <button type="button" className="btn" title="收藏为个人命令" onClick={() => saveSnippet('personal')} disabled={!command.trim()}><Star size={15} /></button>
            {user.role === 'admin' && <button type="button" className="btn" title="发布为全局命令" onClick={() => saveSnippet('global')} disabled={!command.trim()}><Globe size={15} /></button>}
            <button className="btn primary" disabled={running || !command.trim()}>
              {running ? <LoaderCircle className="spin" size={15} /> : <Play size={15} />} 执行
            </button>
          </form>
          {result && (
            <div className="qc-meta">
              <span className="badge dim mono" style={{ maxWidth: '50%', overflow: 'hidden', textOverflow: 'ellipsis' }}><SquareTerminal size={11} /> {result.command}</span>
              {result.error ? <span className="badge danger">执行失败</span> : <>
                <span className={`badge ${result.exit_code === 0 ? 'ok' : 'danger'}`}>退出码 {result.exit_code}</span>
                <span className="badge info">{result.duration_ms} ms</span>
                {result.truncated && <span className="badge warn">输出已截断</span>}
              </>}
            </div>
          )}
          <div className="qc-output">
            {running && <span><LoaderCircle className="spin" size={14} style={{ verticalAlign: -2 }} /> 正在执行…</span>}
            {!running && !result && <span style={{ color: 'var(--text-3)' }}>选择左侧命令或输入自定义命令执行。全局命令由管理员维护，个人命令仅自己可见。</span>}
            {result?.error && <span className="qc-stderr">{result.error}</span>}
            {result && !result.error && <>
              {result.stdout}
              {result.stderr && <span className="qc-stderr">{result.stderr}</span>}
              {!result.stdout && !result.stderr && <span style={{ color: 'var(--text-3)' }}>（命令没有输出）</span>}
            </>}
          </div>
          {history.length > 0 && (
            <div className="qc-history">
              <div className="qc-side-head" style={{ padding: '8px 14px 2px' }}><span><History size={11} style={{ verticalAlign: -1 }} /> 执行历史</span>
                <button className="btn ghost sm" onClick={() => persistHistory([])}>清空</button>
              </div>
              {history.slice(0, 15).map((item, index) => (
                <button key={index} className="qc-history-item" onClick={() => { setCommand(item.command); run(item.command) }} disabled={running}>
                  <span className={`dot ${item.exit === 0 ? 'ok' : 'danger'}`} />
                  <code>{item.command}</code>
                  <small>{new Date(item.at).toLocaleTimeString('zh-CN', { hour12: false })}</small>
                </button>
              ))}
            </div>
          )}
        </div>
      </div>
    </div>
  )
}
