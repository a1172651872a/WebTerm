import React, { lazy, Suspense, useEffect, useRef, useState } from 'react'
import { Play, Pause, Download, Trash2, RefreshCw, TerminalSquare, Server, KeyRound, Radio, Video, Layers } from 'lucide-react'
import { Terminal } from '@xterm/xterm'
import { api, formatBytes, formatTime } from '../api'
import { useApp } from '../store.jsx'
import MiniChart from './MiniChart.jsx'
import useResource from '../useResource'

const BulkTools = lazy(() => import('./BulkTools'))
const AgentSettings = lazy(() => import('./AgentSettings'))
const AlertSettings = lazy(() => import('./AlertSettings'))
const ShareSettings = lazy(() => import('./ShareSettings'))

export function RecordingPlayer({ id }) {
  const el = useRef(null), engine = useRef(null)
  const [playing, setPlaying] = useState(false), [speed, setSpeed] = useState(1), [time, setTime] = useState(0), [duration, setDuration] = useState(0), [error, setError] = useState(''), [seeking, setSeeking] = useState(false)
  async function readPage(e) {
    if (e.load) return e.load
    if (e.buffer.length || e.eof || performance.now() < (e.nextRead || 0)) return
    e.load = (async () => {
      const page = await api(`/recordings/${id}/events?cursor=${e.cursor}`, { signal: e.abort.signal })
      if (engine.current !== e) return
      e.buffer = page.items; e.cursor = page.cursor; e.atEnd = page.eof; e.eof = page.eof && page.status !== 'recording'
      e.nextRead = page.eof && !e.eof ? performance.now() + 1000 : 0
      setDuration(old => Math.max(old, page.duration, page.items.at(-1)?.time || 0))
    })()
    try { await e.load } finally { e.load = null }
  }
  async function advance(e, target) {
    for (let count = 0; count < 80 && engine.current === e; count++) {
      await readPage(e)
      if (engine.current !== e) return
      const event = e.buffer[0]
      if (!event || event.time > target) return
      e.buffer.shift()
      if (event.type === 'o' || event.type === 'gap') await new Promise(resolve => {
        const complete = () => { if (e.releaseOutput === complete) e.releaseOutput = null; resolve() }
        e.releaseOutput = complete
        e.terminal.write(Uint8Array.from(atob(event.data), c => c.charCodeAt(0)), complete)
      })
      else if (event.type === 'r' && event.rows > 0 && event.cols > 0) e.terminal.resize(event.cols, event.rows)
      e.lastEvent = event.time
    }
  }
  useEffect(() => {
    const terminal = new Terminal({ cols: 100, rows: 30, disableStdin: true, convertEol: false, scrollback: 8000, fontSize: 12, theme: { background: '#0b111d', foreground: '#d6e4f0' } })
    terminal.open(el.current)
    const e = { terminal, abort: new AbortController(), buffer: [], cursor: 0, eof: false, clock: 0, busy: false, lastEvent: 0 }
    engine.current = e; setError(''); setTime(0); setDuration(0); setPlaying(false); setSeeking(false)
    readPage(e).catch(err => { if (engine.current === e && err.name !== 'AbortError') setError(err.message) })
    return () => { e.abort.abort(); e.releaseOutput?.(); if (engine.current === e) engine.current = null; terminal.dispose() }
  }, [id])
  useEffect(() => {
    if (!playing || seeking) return
    let last = performance.now(), disposed = false
    const timer = setInterval(async () => {
      const e = engine.current, now = performance.now(), delta = (now - last) / 1000; last = now
      if (!e || e.busy) return
      e.busy = true
      try {
        e.clock += Math.min(delta, 0.2) * speed
        await advance(e, e.clock)
        if (!disposed && engine.current === e) {
          setTime(Math.min(duration || e.clock, e.clock))
          if (e.eof && !e.buffer.length) { setTime(e.lastEvent); setPlaying(false) }
        }
      } catch (err) { if (err.name !== 'AbortError' && !disposed) { setError(err.message); setPlaying(false) } }
      finally { e.busy = false }
    }, 40)
    return () => { disposed = true; clearInterval(timer) }
  }, [playing, speed, seeking, duration])
  async function seek(value) {
    const e = engine.current
    if (!e || e.busy || seeking || e.load) return
    setPlaying(false); setSeeking(true); e.busy = true; e.buffer = []; e.cursor = 0; e.eof = false; e.atEnd = false; e.nextRead = 0; e.clock = value; e.lastEvent = 0; e.terminal.reset()
    try {
      do { await advance(e, value); await new Promise(resolve => setTimeout(resolve, 0)) } while (engine.current === e && (!e.eof || e.buffer.length) && !(e.atEnd && !e.buffer.length) && (!e.buffer.length || e.buffer[0].time <= value))
      if (engine.current === e) setTime(value)
    } catch (err) { if (engine.current === e && err.name !== 'AbortError') setError(err.message) }
    finally { e.busy = false; if (engine.current === e) setSeeking(false) }
  }
  return <div className="ops-details"><div className="ops-toolbar"><button className="btn" disabled={seeking || !!error} onClick={async () => { if (time >= duration && !playing) await seek(0); setPlaying(p => !p) }}>{playing ? <Pause size={14} /> : <Play size={14} />}{playing ? '暂停' : seeking ? '定位中' : '回放'}</button><select aria-label="回放速度" value={speed} onChange={e => setSpeed(Number(e.target.value))}>{[0.5, 1, 2, 4, 8].map(n => <option key={n} value={n}>{n} 倍速</option>)}</select><input aria-label="回放进度" type="range" disabled={seeking} min="0" max={duration || 1} step="0.1" value={time} onChange={e => seek(Number(e.target.value))} /><span>{time.toFixed(1)} / {duration.toFixed(1)} 秒</span><a className="btn" href={`/api/v1/recordings/${id}?download=1`}><Download size={14} />下载原始录制</a></div>{error && <div className="form-error">{error}</div>}<div className="recording-screen" ref={el} /></div>
}

function Recordings() {
  const [selected, setSelected] = useState(''), { toast, askConfirm } = useApp()
  const { data, reload } = useResource('/recordings', null, { onError: e => toast(e.message, true) })
  const items = data?.items || []
  return <><div className="ops-toolbar"><button className="btn" onClick={reload}><RefreshCw size={14} />刷新</button></div><div className="ops-table"><table><thead><tr><th>主机 / 会话</th><th>开始时间</th><th>状态</th><th>大小</th><th>操作</th></tr></thead><tbody>{items.map(r => <tr key={r.id}><td>{r.host_name || r.host_id}<small>{r.session_id}</small></td><td>{formatTime(r.started_at)}</td><td>{r.status}<small className="ops-error">{r.error}</small></td><td>{formatBytes(r.bytes)}</td><td><button className="btn ghost sm" onClick={() => setSelected(r.id)}><Play size={13} />回放</button><button className="icon-btn" title="删除录制" disabled={r.status === 'recording'} onClick={() => askConfirm({ title: '删除录制', detail: r.id, danger: true, action: async () => { await api(`/recordings/${r.id}`, { method: 'DELETE' }); if (selected === r.id) setSelected(''); await reload() } })}><Trash2 size={14} /></button></td></tr>)}</tbody></table></div>{items.length === 0 && <p className="hint">暂无录制。在终端工具栏点击录制按钮后开始保存。</p>}{selected && <RecordingPlayer key={selected} id={selected} />}</>
}

function Credentials() {
  const { toast, askConfirm } = useApp(), [items, setItems] = useState([]), [form, setForm] = useState({ name: '', username: 'root', auth_type: 'password', password: '', private_key: '', passphrase: '', otp: '' }), [editing, setEditing] = useState('')
  const { reload } = useResource('/credentials', null, { onData: r => setItems(r.items), onError: e => toast(e.message, true) })
  return <div className="ops-grid"><form className="ops-form" onSubmit={async e => { e.preventDefault(); try { await api(editing ? `/credentials/${editing}` : '/credentials', { method: editing ? 'PUT' : 'POST', body: form }); setEditing(''); setForm({ name: '', username: 'root', auth_type: 'password', password: '', private_key: '', passphrase: '', otp: '' }); await reload(); toast('凭据已保存，引用主机使用新凭据') } catch (e) { toast(e.message, true) } }}><h3>{editing ? '编辑凭据' : '添加凭据'}</h3><label>名称<input required value={form.name} onChange={e => setForm({ ...form, name: e.target.value })} /></label><label>登录用户<input required value={form.username} onChange={e => setForm({ ...form, username: e.target.value })} /></label><label>认证方式<select value={form.auth_type} onChange={e => setForm({ ...form, auth_type: e.target.value })}><option value="password">密码</option><option value="key">私钥</option></select></label>{form.auth_type === 'key' && <><label>私钥<textarea rows="5" required={!editing} value={form.private_key} onChange={e => setForm({ ...form, private_key: e.target.value })} /></label><label>私钥口令<input type="password" value={form.passphrase} onChange={e => setForm({ ...form, passphrase: e.target.value })} /></label></>}<label>{form.auth_type === 'key' ? '可选认证密码' : '密码'}<input type="password" required={!editing && form.auth_type === 'password'} value={form.password} onChange={e => setForm({ ...form, password: e.target.value })} placeholder={editing ? '留空保持原密码' : ''} /></label><label>键盘交互验证码（可选）<input type="password" autoComplete="one-time-code" value={form.otp} onChange={e => setForm({ ...form, otp: e.target.value })} placeholder={editing ? '留空保持原验证码' : '服务器要求 OTP 时填写'} /></label><button className="btn primary">保存凭据</button></form><div className="ops-table"><table><thead><tr><th>凭据</th><th>引用主机</th><th>操作</th></tr></thead><tbody>{items.map(c => <tr key={c.id}><td>{c.name}<small>{c.username} · {c.auth_type}</small></td><td>{c.hosts}</td><td><button className="btn ghost sm" onClick={() => { setEditing(c.id); setForm({ name: c.name, username: c.username, auth_type: c.auth_type, password: '', private_key: '', passphrase: '', otp: '' }) }}>编辑</button><button className="icon-btn" title="删除凭据" onClick={() => askConfirm({ title: '删除凭据', detail: c.name, danger: true, action: async () => { await api(`/credentials/${c.id}`, { method: 'DELETE' }); await reload() } })}><Trash2 size={14} /></button></td></tr>)}</tbody></table></div></div>
}

function Tunnels() {
  const { hosts, toast } = useApp(), [items, setItems] = useState([]), [form, setForm] = useState({ host_id: hosts[0]?.id || '', kind: 'L', listen_address: '127.0.0.1:3307', target_address: '127.0.0.1:3306' })
  const { reload } = useResource('/tunnels', null, { onData: r => setItems(r.items), onError: e => toast(e.message, true) })
  return <><form className="ops-toolbar" onSubmit={async e => { e.preventDefault(); try { await api('/tunnels', { method: 'POST', body: form }); await reload(); toast('隧道已启动') } catch (e) { toast(e.message, true) } }}><select aria-label="隧道主机" value={form.host_id} onChange={e => setForm({ ...form, host_id: e.target.value })}><option value="">选择主机</option>{hosts.filter(h => (h.protocol || 'ssh') === 'ssh').map(h => <option key={h.id} value={h.id}>{h.name}</option>)}</select><select aria-label="转发类型" value={form.kind} onChange={e => setForm({ ...form, kind: e.target.value })}><option value="L">L · 本地转发</option><option value="R">R · 远程转发</option><option value="D">D · SOCKS5</option></select><input aria-label="监听地址" value={form.listen_address} onChange={e => setForm({ ...form, listen_address: e.target.value })} required />{form.kind !== 'D' && <input aria-label="隧道目标" value={form.target_address} onChange={e => setForm({ ...form, target_address: e.target.value })} required />}<button className="btn primary">启动隧道</button></form><p className="hint">本地转发监听 WebTerm 所在机器；远程转发监听目标 SSH 主机。监听仅允许回环地址。</p><div className="ops-table"><table><thead><tr><th>主机</th><th>类型</th><th>监听 → 目标</th><th>状态</th><th>操作</th></tr></thead><tbody>{items.map(t => <tr key={t.id}><td>{hosts.find(h => h.id === t.host_id)?.name || t.host_id}</td><td>{t.kind}</td><td>{t.listen_address} → {t.target_address || 'SOCKS5'}</td><td>{t.status}</td><td><button className="btn danger sm" onClick={async () => { try { await api(`/tunnels/${t.id}`, { method: 'DELETE' }); await reload() } catch (e) { toast(e.message, true) } }}>关闭</button></td></tr>)}</tbody></table></div></>
}

function Fleet() {
  const { hosts, toast, setHostID, setPage } = useApp(), [summary, setSummary] = useState([]), [history, setHistory] = useState({}), [selected, setSelected] = useState([]), [command, setCommand] = useState('uptime'), [task, setTask] = useState(null), [reports, setReports] = useState([]), [jobName, setJobName] = useState('每日巡检'), [interval, setIntervalValue] = useState(86400), [jobs, setJobs] = useState([]), [sortMode, setSortMode] = useState('health'), [grouped, setGrouped] = useState(true), [fullscreen, setFullscreen] = useState(false)
  const { reload } = useResource('fleet', signal => Promise.all(['/dashboard/summary', '/inspections/reports', '/inspections/jobs'].map(path => api(path, { signal }))), {
    interval: 5000, onError: e => toast(e.message, true), onData: ([summary, reports, jobs]) => {
      const items = summary.items || []
      setSummary(items); setReports(reports.items); setJobs(jobs.items)
      setHistory(old => Object.fromEntries(items.map(item => [item.id, item.metrics ? [...(old[item.id] || []).slice(-29), { cpu: Number(item.metrics.cpu || 0), memory: Number(item.metrics.memory_percent || 0), disk: Number(item.metrics.disk_percent || 0) }] : old[item.id] || []])))
    },
  })
  useResource(`/batch/tasks/${task?.id}`, null, { enabled: !!task?.id && task.status === 'running', immediate: false, interval: 1000, onData: setTask, onError: e => toast(e.message, true) })
  async function batch(e) { e.preventDefault(); try { const confirmations = {}; for (const id of selected) { const check = await api(`/hosts/${id}/commands/check`, { method: 'POST', body: { command } }); if (check.danger && !window.confirm(`${hosts.find(h => h.id === id)?.name}：${check.rule.description}\n${command}\n确认执行？`)) return; if (check.token) confirmations[id] = check.token }; setTask(await api('/batch/exec', { method: 'POST', body: { host_ids: selected, command, concurrency: 10, timeout: 60, confirmations } })) } catch (e) { toast(e.message, true) } }
  const score = h => h.online ? Math.max(Number(h.metrics?.cpu || 0), Number(h.metrics?.memory_percent || 0), Number(h.metrics?.disk_percent || 0)) : 1000
  const ordered = [...summary].sort((a, b) => sortMode === 'name' ? String(a.name).localeCompare(String(b.name), 'zh-CN') : sortMode === 'cpu' ? Number(b.metrics?.cpu || 0) - Number(a.metrics?.cpu || 0) : sortMode === 'memory' ? Number(b.metrics?.memory_percent || 0) - Number(a.metrics?.memory_percent || 0) : score(b) - score(a))
  const groups = grouped ? ordered.reduce((map, item) => { const key = item.group || '未分组'; (map[key] ||= []).push(item); return map }, {}) : { '全部主机': ordered }
  const spark = (values, key, color) => values.length ? <MiniChart className="fleet-spark" values={values.map(value => value[key])} color={color} fill={false} /> : null
  return <div className={fullscreen ? 'fleet-card fullscreen' : ''}><div className="ops-toolbar"><button className="btn" onClick={() => setSelected(hosts.map(h => h.id))}>全选</button><button className="btn" onClick={() => setSelected([])}>清空选择</button><button className="btn" onClick={async () => { try { const r = await api('/inspections/run', { method: 'POST', body: { host_ids: selected } }); setReports(list => [r, ...list]); toast('巡检报告已生成') } catch (e) { toast(e.message, true) } }} disabled={!selected.length}>立即巡检</button><select aria-label="总览排序" value={sortMode} onChange={e => setSortMode(e.target.value)}><option value="health">异常优先</option><option value="cpu">CPU 降序</option><option value="memory">内存降序</option><option value="name">名称</option></select><label><input type="checkbox" checked={grouped} onChange={e => setGrouped(e.target.checked)} />按分组显示</label><button className="btn" onClick={() => setFullscreen(v => !v)}>{fullscreen ? '退出全屏' : '全屏大屏'}</button><span className="hint">已选择 {selected.length} 台 · 每 5 秒刷新</span></div><div className="fleet-grid">{Object.entries(groups).map(([group, items]) => <React.Fragment key={group}>{grouped && <div className="fleet-group">{group} · {items.length} 台</div>}{items.map(h => { const values = history[h.id] || []; const m = h.metrics || {}; return <div className="ops-card fleet-card" key={h.id}><div className="ops-toolbar"><input aria-label={`选择 ${h.name}`} type="checkbox" checked={selected.includes(h.id)} onChange={e => setSelected(list => e.target.checked ? [...list, h.id] : list.filter(id => id !== h.id))} /><button className="link" onClick={() => { setHostID(h.id); setPage('workbench') }}>{h.name}</button><span className={`dot ${h.online ? 'ok' : 'danger'}`} /></div><span className="hint">{h.address} · {h.online ? '在线' : '离线'} · {h.at ? formatTime(h.at) : '暂无采样'}</span><div className="ops-toolbar"><span>CPU {Number(m.cpu || 0).toFixed(1)}%</span><span>内存 {Number(m.memory_percent || 0).toFixed(1)}%</span><span>磁盘 {Number(m.disk_percent || 0).toFixed(1)}%</span></div>{spark(values, 'cpu', 'var(--accent)')}</div> })}</React.Fragment>)}</div><form className="ops-toolbar" onSubmit={batch} style={{ marginTop: 22 }}><input aria-label="批量命令" value={command} onChange={e => setCommand(e.target.value)} list="batch-history" required /><button className="btn primary" disabled={!selected.length || task?.status === 'running'}><Play size={14} />批量执行</button>{task?.status === 'running' && <button type="button" className="btn danger" onClick={() => api(`/batch/tasks/${task.id}`, { method: 'DELETE' })}>停止</button>}</form>{task && <div className="ops-grid">{task.items?.map(item => <div className="ops-card" key={item.host_id}><h3>{item.host_name} · {item.status}</h3><pre className="ops-output batch-result">{item.error || `${item.result?.stdout || ''}\n${item.result?.stderr || ''}`}</pre></div>)}</div>}<Suspense fallback={null}><BulkTools selected={selected} onTask={setTask} /></Suspense><form className="ops-toolbar" onSubmit={async e => { e.preventDefault(); try { await api('/inspections/jobs', { method: 'POST', body: { name: jobName, host_ids: selected, interval_seconds: interval, enabled: true } }); await reload() } catch (e) { toast(e.message, true) } }}><label>定时巡检<input value={jobName} onChange={e => setJobName(e.target.value)} /></label><label>间隔秒数<input type="number" min="300" max="2592000" value={interval} onChange={e => setIntervalValue(Number(e.target.value))} /></label><button className="btn" disabled={!selected.length}>添加计划</button></form>{jobs.map(j => <div className="ops-toolbar" key={j.id}><span>{j.name} · 下次 {formatTime(j.next_at)}</span><button className="icon-btn" title="删除巡检计划" onClick={async () => { await api(`/inspections/jobs/${j.id}`, { method: 'DELETE' }); await reload() }}><Trash2 size={14} /></button></div>)}{reports.map(r => <details className="ops-details" key={r.id}><summary>巡检报告 · {formatTime(r.at)} · {r.items?.length} 台</summary>{r.items?.map(item => <div key={item.host_id}><strong>{item.host_name} · {item.ok ? '采集完成' : '失败'}</strong><pre className="ops-output">{item.error || Object.entries(item.sections).map(([k, v]) => `${k}\n${v}`).join('\n\n')}</pre></div>)}</details>)}</div>
}

export default function OperationsPage() {
  const [tab, setTab] = useState('fleet')
  return <main className="ops-page"><div className="section-heading"><h1>运维中心</h1></div><nav className="ops-toolbar">{[['fleet', '多机与批量', Layers], ['recordings', '录制回放', Video], ['tunnels', '端口转发', Radio], ['credentials', '凭据库', KeyRound], ['agent', 'Agent 采集', Server], ['alerts', '告警通知', Radio], ['shares', '会话分享', TerminalSquare]].map(([id, label, Icon]) => <button key={id} className={`btn ${tab === id ? 'primary' : ''}`} onClick={() => setTab(id)}><Icon size={15} />{label}</button>)}</nav><Suspense fallback={<p className="hint">加载功能…</p>}>{tab === 'fleet' ? <Fleet /> : tab === 'recordings' ? <Recordings /> : tab === 'tunnels' ? <Tunnels /> : tab === 'agent' ? <AgentSettings /> : tab === 'alerts' ? <AlertSettings /> : tab === 'shares' ? <ShareSettings /> : <Credentials />}</Suspense></main>
}
