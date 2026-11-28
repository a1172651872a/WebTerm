import { memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { ArrowDownWideNarrow, CircleHelp, LoaderCircle, Search, Trash2, X } from 'lucide-react'
import { useApp } from '../store.jsx'
import { api, formatBytes } from '../api'
import { useVirtualWindow, VirtualSpacer } from './VirtualRows.jsx'
import { useListQuery } from '../useListQuery.js'

function Percent({ value }) {
  const num = Number(value || 0)
  return (
    <span className={`pct-bar ${num >= 80 ? 'hot' : ''}`}>
      <span className="mono val-flash" key={num.toFixed(1)} style={{ minWidth: 46, display: 'inline-block' }}>{num.toFixed(1)}%</span>
      <span className="bar"><i style={{ width: `${Math.min(100, num)}%` }} /></span>
    </span>
  )
}

const ProcessRow = memo(function ProcessRow({ process: p, active, checked, tree, exe, actions }) {
  return <tr className={'proc-row ' + (active ? 'active' : '')} onClick={() => actions.detail(p)} title="点击查看进程详情">
    <td onClick={event => event.stopPropagation()}><input aria-label={'选择进程 ' + p.pid} type="checkbox" checked={checked} disabled={p.pid <= 1} onChange={event => actions.select(p.pid, event.target.checked)} /></td>
    <td className="process-name" style={{ paddingLeft: tree ? (p.depth || 0) * 16 + 8 : undefined }}><strong>{tree && p.hasChildren && <button type="button" className="tree-toggle" aria-label={p.collapsed ? '展开子进程' : '折叠子进程'} onClick={event => { event.stopPropagation(); actions.collapse(p.pid) }}>{p.collapsed ? '▸' : '▾'}</button>}{p.name}</strong><small title={p.command}>{p.command}</small></td>
    <td className="mono">{p.pid}</td>
    <td>{p.user}</td>
    <td><Percent value={p.cpu} /></td>
    <td><Percent value={p.memory} /></td>
    <td className="mono"><span className="val-flash" key={p.rss} style={{ display: 'inline-block' }}>{formatBytes(p.rss)}</span></td>
    <td className="process-exe" title={exe}>{exe ? <span className="exe-path"><span className="exe-dir">{exe.replace(/\/[^/]*$/, '/')}</span><span className="exe-base">{exe.replace(/^.*\//, '')}</span></span> : <span className="exe-none">-</span>}</td>
    <td><span className="state-badge">{p.state}</span></td>
    <td><div className="row-actions" onClick={event => event.stopPropagation()}>
      <select aria-label={'进程 ' + p.pid + ' 信号'} defaultValue="" onChange={event => { const value = event.target.value; event.target.value = ''; if (value) actions.signal(p, value) }}><option value="">信号</option>{['INT', 'HUP', 'STOP', 'CONT'].map(value => <option key={value}>{value}</option>)}</select>
      <button className="btn ghost sm" onClick={() => actions.renice(p)}>优先级</button>
      <button className="icon-btn" title="结束进程 (SIGTERM)" onClick={() => actions.signal(p, 'TERM')}><X size={15} /></button>
      <button className="icon-btn danger" title="强制结束 (SIGKILL)" onClick={() => actions.signal(p, 'KILL')}><Trash2 size={15} /></button>
    </div></td>
  </tr>
})

function DetailList({ title, items, empty = '暂无可读取数据' }) {
  const values = Array.isArray(items) ? items : []
  return <section className="proc-detail-extra"><h4>{title} <small>{values.length}</small></h4>{values.length ? <div className="proc-detail-list">{values.map((value, index) => <div className="proc-detail-list-row mono selectable" key={`${index}-${value}`}>{value}</div>)}</div> : <p className="proc-env-reason">{empty}</p>}</section>
}

function DetailMap({ title, values }) {
  const entries = values && typeof values === 'object' ? Object.entries(values) : []
  return <section className="proc-detail-extra"><h4>{title}</h4>{entries.length ? <div className="proc-detail-list">{entries.map(([key, value]) => <div className="proc-detail-list-row" key={key}><span className="proc-env-key mono">{key}</span><span className="proc-env-val mono selectable">{String(value)}</span></div>)}</div> : <p className="proc-env-reason">暂无可读取数据</p>}</section>
}

function ProcessPanel({ hostID, stream, sortRequest, active = true }) {
  const { askConfirm, toast } = useApp()
  const [search, setSearch] = useState('')
  const [sort, setSort] = useState('cpu')
  const [pids, setPids] = useState([]), [tree, setTree] = useState(false), [userFilter, setUserFilter] = useState(''), [watch, setWatch] = useState(false)
  const [updatedAt, setUpdatedAt] = useState(0)
  const [, setTick] = useState(0)
  const [selected, setSelected] = useState(null)
  const [detail, setDetail] = useState(null)
  const [detailLoading, setDetailLoading] = useState(false)
  const [detailError, setDetailError] = useState('')
  // 按 PID 缓存可执行路径，供表格“位置”列显示（避免每行都发请求）。
  const exeCache = useRef({})
  const detailRequest = useRef(null)

  // 可执行路径来自进程列表本身（后端已附带）；点击详情后会用详情接口的
  // 精确值覆盖，作为更权威的来源。
  function exeOf(process) { return exeCache.current[process.pid] || process.exe || '' }

  const openDetail = useCallback(process => {
    setWatch(false)
    setSelected(process)
    setDetail(null)
    setDetailError('')
    setDetailLoading(true)
  }, [])
  const closeDetail = useCallback(() => { detailRequest.current?.abort(); setWatch(false); setSelected(null); setDetail(null); setDetailError(''); setDetailLoading(false) }, [])

  useEffect(() => {
    if (!selected || !active) return undefined
    let disposed = false, timer
    const read = async () => {
      const controller = new AbortController()
      detailRequest.current = controller
      try {
        const value = await api(`/hosts/${hostID}/processes/${selected.pid}`, { signal: controller.signal })
        if (disposed || controller.signal.aborted) return
        setDetail(value)
        setDetailError('')
        if (value?.exe) exeCache.current = { ...exeCache.current, [selected.pid]: value.exe }
      } catch (err) {
        if (!disposed && err.name !== 'AbortError') setDetailError(err.message || '读取进程详情失败')
      } finally {
        if (!disposed) {
          setDetailLoading(false)
          if (watch) timer = setTimeout(read, 1500)
        }
      }
    }
    read()
    return () => { disposed = true; clearTimeout(timer); detailRequest.current?.abort() }
  }, [hostID, selected, watch, active])

  // Esc 关闭详情弹窗
  useEffect(() => {
    if (!selected || !active) return
    const onKey = event => { if (event.key === 'Escape') closeDetail() }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [selected, closeDetail, active])
  const { value, error, reload, status } = stream
  // 记住最后一次非空列表：即使某一帧传输丢失或远端返回空采样，表格也
  // 继续显示上一次的结果，不会闪成“暂无匹配的进程”。
  const lastGood = useRef([])
  useEffect(() => { exeCache.current = {}; lastGood.current = []; closeDetail(); setPids([]) }, [hostID, closeDetail])
  // Keep hidden panels on their last published sample. The stream remains
  // mounted for continuity, but filtering, row indexing and virtualization
  // only need to see a new sample when the panel becomes visible again.
  if (active && value?.items?.length) lastGood.current = value.items
  const liveProcesses = value?.items?.length ? value.items : (status === 'loading' ? [] : lastGood.current)
  const processes = active ? liveProcesses : lastGood.current

  useEffect(() => { if (value?.items?.length) setUpdatedAt(Date.now()) }, [value])
  // 每秒刷新一次"N 秒前更新"指示
  useEffect(() => {
    if (!active) return undefined
    const timer = setInterval(() => setTick(t => t + 1), 1000)
    return () => clearInterval(timer)
  }, [active])

  // 从指标卡片跳转过来时，应用请求的排序并高亮提示
  const [jumpNote, setJumpNote] = useState('')
  useEffect(() => {
    if (!sortRequest) return
    setSort(sortRequest.key)
    setJumpNote(sortRequest.label)
    const timer = setTimeout(() => setJumpNote(''), 4200)
    return () => clearTimeout(timer)
  }, [sortRequest])

  const [collapsed, setCollapsed] = useState(() => new Set())
  const { items: displayRows, count: filteredCount, users, pending: filtering } = useListQuery(processes, { kind: 'processes', resourceKey: hostID, search, sort, userFilter, tree, collapsed: [...collapsed], enabled: active, keepWorker: true })

  const signal = useCallback((process, signalName) => {
    askConfirm({
      title: signalName === 'KILL' ? '强制结束进程' : '结束进程',
      detail: `${process.name} · PID ${process.pid} · ${process.user}\n${process.command}\n\n发送 SIG${signalName} 后可能影响服务。`,
      danger: true,
      actionText: `发送 SIG${signalName}`,
      action: async () => {
        await api(`/hosts/${hostID}/processes/${process.pid}/signal`, { method: 'POST', body: { signal: signalName, starttime: process.starttime || '' } })
        await reload()
        toast(`已向 PID ${process.pid} 发送 SIG${signalName}`)
      },
    })
  }, [askConfirm, hostID, reload, toast])

  const renice = useCallback(process => {
    const value = window.prompt('优先级（-20 至 19）', '0')
    if (value == null) return
    const nice = Number(value)
    if (!Number.isInteger(nice) || nice < -20 || nice > 19) { toast('优先级无效', true); return }
    askConfirm({ title: '调整进程优先级', detail: process.name + ' · PID ' + process.pid + ' · nice ' + nice, action: async () => {
      await api(`/hosts/${hostID}/processes/${process.pid}/renice`, { method: 'POST', body: { nice, starttime: process.starttime || '' } })
      toast('优先级已调整')
    } })
  }, [askConfirm, hostID, toast])
  const selectPID = useCallback((pid, checked) => setPids(list => checked ? [...list, pid] : list.filter(value => value !== pid)), [])
  const collapsePID = useCallback(pid => setCollapsed(old => { const next = new Set(old); if (next.has(pid)) next.delete(pid); else next.add(pid); return next }), [])
  const rowActions = useMemo(() => ({ detail: openDetail, select: selectPID, collapse: collapsePID, signal, renice }), [openDetail, selectPID, collapsePID, signal, renice])
  const selectedPIDs = useMemo(() => new Set(pids), [pids])
  const virtualProcesses = useVirtualWindow(displayRows, { rowHeight: 43, overscan: 10, offset: 30, enabled: active, retainItemsWhileDisabled: true })
  async function batchSignal(signalName) { const selected = processes.filter(p=>pids.includes(p.pid)); const starttimes=Object.fromEntries(selected.map(p=>[String(p.pid),p.starttime||'']));askConfirm({ title:'批量发送 SIG'+signalName,danger:signalName==='KILL',detail:selected.map(p=>p.name+' · PID '+p.pid+' · '+p.user+'\n'+p.command).join('\n\n'),action:async()=>{const result=await api(`/hosts/${hostID}/processes/batch-signal`,{method:'POST',body:{pids:selected.map(p=>p.pid),starttimes,signal:signalName}}); const failed=result.items.filter(p=>!p.ok);if(failed.length)throw new Error(failed.map(p=>p.pid+': '+p.error).join('\n'));setPids([]);await reload();toast('批量操作完成')}}) }
  const agoSeconds = updatedAt ? Math.max(0, Math.round((Date.now() - updatedAt) / 1000)) : null
  return (
    <div className="data-panel process-panel" style={{ display: active ? undefined : 'none' }}>
      <div className="data-toolbar">
        <div className="input-search"><Search size={15} /><input value={search} onChange={e => setSearch(e.target.value)} placeholder="搜索 PID、用户或命令" /></div>
        <select aria-label="排序方式" value={sort} onChange={e => setSort(e.target.value)}>
          <option value="cpu">CPU 排序</option>
          <option value="memory">内存排序</option>
          <option value="rss">RSS 排序</option>
          <option value="pid">PID 排序</option>
        </select>
        <select aria-label="进程用户过滤" value={userFilter} onChange={e=>setUserFilter(e.target.value)}><option value="">全部用户</option>{users.map(u=><option key={u}>{u}</option>)}</select><label><input type="checkbox" checked={tree} onChange={e=>setTree(e.target.checked)} />进程树</label>{pids.length>0 && <><button className="btn sm" onClick={()=>batchSignal('TERM')}>终止 {pids.length} 项</button><button className="btn danger sm" onClick={()=>batchSignal('KILL')}>强制终止</button></>}<span className="toolbar-count" style={{ display: 'inline-flex', alignItems: 'center', gap: 7 }}>
          <span className={`dot ${error ? 'danger' : status === 'live' || status === 'polling' ? 'ok pulse' : 'warn'}`} />
          {filteredCount} 个进程 · {filtering ? '筛选中…' : error ? '更新失败（重试中）' : agoSeconds == null ? '采集中' : agoSeconds <= 2 ? '刚刚更新 · 实时' : `${agoSeconds} 秒前更新`}
        </span>
      </div>
      {jumpNote && (
        <div className="jump-banner">
          <ArrowDownWideNarrow size={15} />
          已按 <strong>{jumpNote}</strong> 占用从高到低排序
          <span className="jump-tip">（来自指标卡片跳转 · 共 {filteredCount} 个进程）</span>
        </div>
      )}
      {error && <div className="inline-warning danger" style={{ margin: '10px 12px 0' }}><CircleHelp size={15} /> 进程数据暂时不可用，正在自动重试：{error}</div>}
      <div ref={virtualProcesses.containerRef} className="table-scroll">
        <table>
          <thead><tr><th>选择</th><th>进程</th><th>PID</th><th>用户</th><th>CPU</th><th>内存</th><th>RSS</th><th>位置</th><th>状态</th><th>操作</th></tr></thead>
          <tbody>
            <VirtualSpacer height={virtualProcesses.top} colSpan={10} />
            {virtualProcesses.items.map(p => <ProcessRow key={p.pid} process={p} active={selected?.pid === p.pid} checked={selectedPIDs.has(p.pid)} tree={tree} exe={exeOf(p)} actions={rowActions} />)}
            <VirtualSpacer height={virtualProcesses.bottom} colSpan={10} />
          </tbody>
        </table>
        {filteredCount === 0 && !filtering && <div className="table-empty">{error ? '进程数据不可用（自动重试中）' : '暂无匹配的进程'}</div>}
      </div>
      {selected && (
        <div className="proc-modal-mask" onClick={closeDetail}>
          <div className="proc-modal" role="dialog" aria-modal="true" onClick={e => e.stopPropagation()}><label className="ops-toolbar"><input type="checkbox" checked={watch} onChange={e=>setWatch(e.target.checked)} />持续监控此进程</label>
            <div className="proc-detail-tabs">
              <span className="proc-tab active">
                {selected.pid}-{selected.name}
                <button className="proc-tab-x" onClick={closeDetail} title="关闭"><X size={12} /></button>
              </span>
              <span className="proc-modal-spacer" />
              <span className="proc-modal-hint">进程详情 · 实时</span>
            </div>
          {detailError && <div className="inline-warning danger" style={{ margin: '10px 12px' }}><CircleHelp size={15} /> {detailError}</div>}
          {detailLoading && !detail && <div className="proc-detail-loading"><LoaderCircle className="spin" size={16} /> 正在读取进程详情…</div>}
          {detail && (
            <>
            <div className="proc-detail-grid">
              <div className="proc-detail-left">
                <div className="proc-detail-row"><label>PID</label><span className="mono">{detail.pid}</span></div>
                <div className="proc-detail-row"><label>名称</label><span>{detail.status?.Name || selected.name}</span></div>
                <div className="proc-detail-row"><label>位置</label><span className="mono selectable">{detail.exe || '-'}</span></div>
                <div className="proc-detail-row"><label>工作目录</label><span className="mono selectable">{detail.cwd || '-'}</span></div>
                <div className="proc-detail-cmd mono selectable">{detail.cmdline || selected.command}</div>
              </div>
              <div className="proc-detail-right">
                <div className="proc-env-head">环境变量</div>
                <div className="proc-env-list">
                  {(detail.environ || []).length === 0 && (
                    <div className="proc-env-empty">
                      <div>无法读取环境变量</div>
                      <div className="proc-env-reason">
                        {detail.status?.Uid
                          ? `目标进程属主 UID ${detail.status.Uid.split(/\s+/)[0]}`
                          : '目标进程属主未知'}
                        {detail.remote_user ? ` · 当前登录 ${detail.remote_user}` : ''}
                      </div>
                      <div className="proc-env-reason">Linux 仅允许属主或 root 读取 /proc/PID/environ。</div>
                    </div>
                  )}
                  {(detail.environ || []).map(item => (
                    <div className="proc-env-row" key={item.key}>
                      <span className="proc-env-key mono">{item.key}</span>
                      <span className="proc-env-val mono selectable" title={item.value}>{item.value}</span>
                    </div>
                  ))}
                </div>
              </div>
            </div>
            <div className="proc-detail-extra-grid">
              <DetailMap title="运行状态" values={detail.status} />
              <DetailMap title="IO 统计" values={detail.io} />
              <DetailMap title="资源限制" values={Object.fromEntries((detail.limits || []).map((value, index) => [String(index + 1), value]))} />
              <DetailList title="线程" items={detail.threads} empty="目标机未允许读取线程目录" />
              <DetailList title="打开的文件" items={detail.files} empty="目标机未允许读取文件描述符" />
              <DetailList title="网络连接" items={detail.connections} empty="未发现连接，或目标机缺少 ss" />
              <div className="proc-detail-extra"><h4>句柄与分组</h4><div className="proc-detail-list"><div className="proc-detail-list-row"><span className="proc-env-key">文件描述符</span><span className="mono">{detail.fd_count || '-'}</span></div><div className="proc-detail-list-row"><span className="proc-env-key">Socket</span><span className="mono">{detail.socket_count || '-'}</span></div><div className="proc-detail-list-row"><span className="proc-env-key">Cgroup</span><span className="mono selectable">{detail.cgroup || '-'}</span></div><div className="proc-detail-list-row"><span className="proc-env-key">运行用户</span><span className="mono">{detail.remote_user || '-'}</span></div></div></div>
            </div>
            </>
          )}
          </div>
        </div>
      )}
    </div>
  )
}

function areProcessPanelPropsEqual(previous, next) {
  // Hidden panels keep their stream mounted for continuity, but do not need a
  // React render for every incoming sample. Re-render when they become visible
  // (or when the host changes so cleanup/reset effects can run).
  if (!previous.active && !next.active) return previous.hostID === next.hostID
  return previous.hostID === next.hostID && previous.active === next.active && previous.stream === next.stream && previous.sortRequest === next.sortRequest
}

export default memo(ProcessPanel, areProcessPanelPropsEqual)
