import { lazy, Suspense, useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import {
  Activity, ArrowDownLeft, ArrowUpRight, Bell, Bot, Check, ChevronRight, CircleAlert, CircleHelp, Cpu, Database,
  Folder, HardDrive, LoaderCircle, MemoryStick, Network, Plus, RefreshCw, Server, Settings2,
  ShieldCheck, ShieldQuestion, SquareTerminal, Wifi, X, Zap,
} from 'lucide-react'
import { useApp } from '../store.jsx'
import { api, formatBytes, formatClock, formatUptime } from '../api'
import { fingerprintConfirmation, isHostKeyChanged } from '../hostTrust'
import { networkBytes, networkDirectionAvailable, networkFreshness, networkRate, networkRowKey } from '../network'
import useHostStream from '../useHostStream'
import { renameTerminal, colorTerminal, dragTerminal, dropTerminal } from '../terminalTabs'
import { loadTerminal, preloadTerminal } from '../terminalModule.js'
import ProcessPanel from './ProcessPanel.jsx'
import NetworkPanel from './NetworkPanel.jsx'
import FileManager from './FileManager.jsx'
import QuickCommands from './QuickCommands.jsx'
import MiniChart from './MiniChart.jsx'
import { useListQuery } from '../useListQuery.js'

const HISTORY = 40
const TerminalPane = lazy(loadTerminal)
const OperationsPanel = lazy(() => import('./OperationsPanel.jsx'))
const DesktopPane = lazy(() => import('./DesktopPane.jsx'))
const SerialPane = lazy(() => import('./SerialPane.jsx'))

function Ring({ percent, size = 48, stroke = 4.5, color = 'var(--accent)', color2, alarm = false }) {
  const uid = useId().replace(/[^a-zA-Z0-9]/g, '')
  const center = size / 2
  const radius = (size - stroke) / 2
  const circumference = 2 * Math.PI * radius
  const value = Math.min(100, Math.max(0, Number(percent) || 0))
  const rounded = Math.round(value)
  const tone = alarm ? 'var(--danger)' : color
  const tone2 = alarm ? '#ff8f6b' : (color2 || tone)
  // 弧线末端（光珠位置）与起点（12 点方向）
  const angle = ((value / 100) * 360 - 90) * (Math.PI / 180)
  const beadX = center + radius * Math.cos(angle)
  const beadY = center + radius * Math.sin(angle)
  const arcGrad = `ringArc${uid}`
  const coreGrad = `ringCore${uid}`
  const arc = `${(value / 100) * circumference} ${circumference}`
  const rotate = `rotate(-90 ${center} ${center})`
  const on = value > 0.6
  return (
    <svg className="metric-ring" width={size} height={size} viewBox={`0 0 ${size} ${size}`} style={{ color: tone }}>
      <defs>
        {/* 彗尾渐变：从弧线起点淡出，到光珠处最亮 */}
        <linearGradient id={arcGrad} gradientUnits="userSpaceOnUse"
          x1={center} y1={center - radius} x2={beadX} y2={beadY}>
          <stop offset="0%" stopColor={tone} stopOpacity="0.3" />
          <stop offset="55%" stopColor={tone} stopOpacity="0.75" />
          <stop offset="100%" stopColor={tone2} stopOpacity="1" />
        </linearGradient>
        <radialGradient id={coreGrad}>
          <stop offset="0%" stopColor={tone} stopOpacity="0.24" />
          <stop offset="62%" stopColor={tone} stopOpacity="0.07" />
          <stop offset="100%" stopColor={tone} stopOpacity="0" />
        </radialGradient>
      </defs>
      {/* 轨道 */}
      <circle cx={center} cy={center} r={radius} fill="none" stroke="var(--chart-grid)" strokeWidth={stroke} />
      {/* 中心柔光 */}
      <circle cx={center} cy={center} r={radius - stroke} fill={`url(#${coreGrad})`} />
      {/* 告警脉冲光环 */}
      {alarm && <circle className="ring-halo" cx={center} cy={center} r={radius} fill="none" stroke="var(--danger)" strokeWidth="1.2" />}
      {/* 进度弧 */}
      <circle cx={center} cy={center} r={radius} fill="none" stroke={`url(#${arcGrad})`} strokeWidth={stroke}
        strokeLinecap="round" strokeDasharray={arc} transform={rotate}
        style={{ transition: 'stroke-dasharray 0.7s cubic-bezier(0.4, 0, 0.2, 1)' }} />
      {/* 末端光珠：扩散波纹 + 柔光 + 珠体 + 高光 */}
      {on && <circle className="ring-bead-ping" cx={beadX} cy={beadY} r={stroke} fill="none" stroke={tone} strokeWidth="1" />}
      {on && <circle className="ring-bead-glow" cx={beadX} cy={beadY} r={stroke * 1.15} fill={tone} />}
      {on && <circle cx={beadX} cy={beadY} r={stroke * 0.54} fill={tone2} />}
      {on && <circle cx={beadX} cy={beadY} r={stroke * 0.21} fill="#fff" opacity="0.95" />}
      {/* 数值 */}
      <text key={rounded} className="ring-num" x="50%" y="50%" dominantBaseline="central" textAnchor="middle"
        fill={alarm ? 'var(--danger)' : 'var(--text)'} fontSize="11" fontWeight="800">{rounded}</text>
    </svg>
  )
}

function Sparkline({ values, color = 'var(--accent)' }) {
  return <MiniChart values={values} color={color} />
}

// htop 风格的紧凑容量：4.2 GB → 4.2G
function shortBytes(value) {
  const text = formatBytes(value).replace(/\s+/g, '')
  if (text === '0B' || text === '--') return text === '--' ? '--' : '0'
  return text.replace(/B$/, '')
}

function UsageBar({ label, percent, tone = 'ok', right, title }) {
  const value = Math.min(100, Math.max(0, Number(percent) || 0))
  const level = value >= 85 ? 'hot' : value >= 60 ? 'warm' : tone
  return (
    <div className={`usage-bar ${level}`} title={title}>
      {label && <span className="usage-label">{label}</span>}
      <div className="usage-track">
        <div className="usage-fill" style={{ width: `${value}%` }} />
        <span className="usage-value">{value.toFixed(1)}%</span>
        {right && <span className="usage-total">{right}</span>}
      </div>
    </div>
  )
}

// 右侧栏整列滚动时，绝对定位的浮层会被 overflow 裁掉，
// 这种情况下改用相对视口定位，并跟随卡片位置重新计算。
function useRailPopover(open) {
  const ref = useRef(null)
  const [anchor, setAnchor] = useState(null)
  useLayoutEffect(() => {
    if (!open) { setAnchor(null); return undefined }
    const el = ref.current
    const card = el?.parentElement
    const rail = card?.closest('.side-rail')
    if (!el || !card || !rail) return undefined
    const scrolling = getComputedStyle(rail).overflowY !== 'visible' && rail.scrollHeight > rail.clientHeight + 2
    if (!scrolling) { setAnchor(null); return undefined }
    const place = () => {
      const box = card.getBoundingClientRect()
      const width = el.offsetWidth || 320
      setAnchor({
        position: 'fixed',
        top: Math.round(box.bottom + 12),
        left: Math.max(12, Math.round(box.right - width)),
        right: 'auto',
      })
    }
    place()
    window.addEventListener('scroll', place, true)
    window.addEventListener('resize', place)
    return () => {
      window.removeEventListener('scroll', place, true)
      window.removeEventListener('resize', place)
    }
  }, [open])
  return [ref, anchor]
}

// 指标卡片悬停时弹出的进程浮层
function ProcessPopover({ open, title, rows, tone, sortKey }) {
  const cache = useRef([])
  const [popRef, anchor] = useRailPopover(open)
  if (rows.length) cache.current = rows
  const list = rows.length ? rows : cache.current
  const pick = p => sortKey === 'rss' ? Number(p.rss || 0) : Number(p[sortKey] || 0)
  const maxCpu = Math.max(1, ...list.map(p => Number(p.cpu || 0)))
  const maxMem = Math.max(1, ...list.map(p => Number(p.memory || 0)))
  return (
    <div ref={popRef} style={anchor || undefined} className={`proc-pop ${open ? 'open' : ''}`} aria-hidden={!open} onClick={event => event.stopPropagation()}>
      <span className="proc-pop-caret" />
      <div className="proc-pop-head">
        <span className="proc-pop-title">{title}</span>
        <span className="proc-pop-live">
          <span className={`dot ${list.length ? 'ok pulse' : 'warn'}`} />
          {list.length ? '实时' : '采集中'}
        </span>
      </div>
      <div className="proc-pop-cols">
        <span>PID</span><span>用户</span><span>CPU</span><span>内存</span><span>名称 / 命令行</span>
      </div>
      <div className="proc-pop-body">
        {list.length === 0 && <div className="proc-pop-empty"><LoaderCircle className="spin" size={14} /> 正在采集进程数据…</div>}
        {list.map((p, i) => {
          const cpu = Number(p.cpu || 0)
          const mem = Number(p.memory || 0)
          return (
            <div className="proc-pop-row" key={p.pid} style={{ animationDelay: `${Math.min(i, 12) * 26}ms`, '--row-tone': tone }}>
              <span className="proc-pid mono">{p.pid}</span>
              <span className="proc-user" title={p.user}>{p.user}</span>
              <span className="proc-num">
                <b className="mono val-flash" key={`c${cpu.toFixed(1)}`}>{cpu.toFixed(1)}%</b>
                <i className="proc-mini"><em style={{ width: `${(cpu / maxCpu) * 100}%` }} /></i>
              </span>
              <span className="proc-num">
                <b className="mono val-flash" key={`m${mem.toFixed(1)}`}>{mem.toFixed(1)}%</b>
                <i className="proc-mini mem"><em style={{ width: `${(mem / maxMem) * 100}%` }} /></i>
              </span>
              <span className="proc-name">
                <strong>{p.name}</strong>
                <small title={p.command}>{p.command}</small>
              </span>
            </div>
          )
        })}
      </div>
      <div className="proc-pop-foot">按 {sortKey === 'rss' ? '内存占用' : 'CPU 占用'} 排序 · 悬停卡片查看</div>
    </div>
  )
}

// 网络卡片悬停时弹出的端口 / 连接浮层
function NetworkPopover({ open, rows, stream }) {
  const list = rows
  const [, setTick] = useState(0)
  useEffect(() => {
    if (!open) return
    const timer = setInterval(() => setTick(t => t + 1), 1000)
    return () => clearInterval(timer)
  }, [open])
  const freshness = networkFreshness(stream)
  const value = stream?.value
  const showUpload = list.some(row => networkDirectionAvailable(row, 'upload'))
  const showDownload = list.some(row => networkDirectionAvailable(row, 'download'))
  const gridColumns = `52px 68px minmax(0, 1fr) 52px 40px 56px${showUpload ? ' 62px' : ''}${showDownload ? ' 62px' : ''}`
  const [popRef, anchor] = useRailPopover(open)
  return (
    <div ref={popRef} style={anchor || undefined} className={`proc-pop net-pop ${open ? 'open' : ''}`} aria-hidden={!open}>
      <span className="proc-pop-caret" />
      <div className="proc-pop-head">
        <span className="proc-pop-title">端口与连接</span>
        <span className="proc-pop-live">
          <span className={`dot ${freshness.stale ? 'warn' : list.length ? 'ok pulse' : 'warn'}`} />
          {freshness.label}
        </span>
      </div>
      <div className="proc-pop-cols" style={{ '--net-grid-columns': gridColumns }}>
        <span>PID</span><span>名称</span><span>监听IP</span><span>端口</span>
        <span>IP数</span><span>连接数</span>{showUpload && <span>上传</span>}{showDownload && <span>下载</span>}
      </div>
      <div className="proc-pop-body">
        {list.length === 0 && <div className="proc-pop-empty">{value ? '当前没有监听端口或活跃连接' : <><LoaderCircle className="spin" size={14} /> 正在采集端口数据…</>}</div>}
        {list.map((s, i) => (
          <div className="proc-pop-row" key={networkRowKey(s)} style={{ animationDelay: `${Math.min(i, 16) * 22}ms`, '--row-tone': 'var(--accent-2)', '--net-grid-columns': gridColumns }}>
            <span className="proc-pid mono">{s.pid > 0 ? s.pid : '-'}</span>
            <span className="proc-user" title={s.name}>{s.name}</span>
            <span className="net-ip mono" title={s.local_ip || (s.ips || []).join(', ')}>{s.local_ip || (s.ips || [])[0] || '-'}</span>
            <span className="mono net-port">{s.port || '-'}</span>
            <span className="mono net-dim">{s.ip_count || 0}</span>
            <span className="mono net-conn">
              {s.connections > 0 && <i className="net-dot" />}
              <b>{s.connections || 0}</b>
            </span>
            {showUpload && <span className="mono net-up" title={`累计 ${networkBytes(s.total_upload, s.upload_available, s.upload_partial)}`}>{networkRate(s.upload_rate, s.upload_available, s.upload_partial)}</span>}
            {showDownload && <span className="mono net-down" title={`累计 ${networkBytes(s.total_download, s.download_available, s.download_partial)}`}>{networkRate(s.download_rate, s.download_available, s.download_partial)}</span>}
          </div>
        ))}
      </div>
      <div className="proc-pop-foot">按连接数排序 · {value?.platform || '远端'} · {freshness.label}</div>
    </div>
  )
}

// 磁盘卡片悬停时弹出的用量浮层
function DiskPopover({ open, metric, status }) {
  const used = Number(metric?.disk_used || 0)
  const total = Number(metric?.disk_total || 0)
  const free = Math.max(0, total - used)
  const percent = Number(metric?.disk_percent || 0)
  const [popRef, anchor] = useRailPopover(open)
  return (
    <div ref={popRef} style={anchor || undefined} className={`proc-pop disk-pop ${open ? 'open' : ''}`} aria-hidden={!open} onClick={event => event.stopPropagation()}>
      <span className="proc-pop-caret" />
      <div className="proc-pop-head">
        <span className="proc-pop-title">根分区容量明细</span>
        <span className="proc-pop-live">
          <span className={`dot ${metric ? 'ok pulse' : 'warn'}`} />
          {metric && !metric.stale ? '实时' : metric ? '最近有效采样' : status === 'error' ? '采集中' : '等待采集'}
        </span>
      </div>
      <div className="disk-pop-body">
        <div className="disk-pop-metrics">
          <div><small>已用</small><strong>{metric ? formatBytes(used) : '--'}</strong></div>
          <div><small>可用</small><strong className="disk-pop-free">{metric ? formatBytes(free) : '--'}</strong></div>
          <div><small>总容量</small><strong>{metric ? formatBytes(total) : '--'}</strong></div>
          <div><small>使用率</small><strong>{metric ? `${percent.toFixed(1)}%` : '--'}</strong></div>
        </div>
        {metric && (
          <div className="disk-pop-track" title={`已用 ${percent.toFixed(1)}%`}>
            <span style={{ width: `${Math.min(100, Math.max(0, percent))}%` }} />
          </div>
        )}
        <div className="disk-pop-foot">
          挂载点 <b className="mono">/</b>
          <span>·</span>
          <span>{metric ? `采集于 ${formatClock(metric.at)}` : '等待采集'}</span>
        </div>
      </div>
      <div className="proc-pop-foot">点击进入文件标签，浏览 / 目录</div>
    </div>
  )
}

function metricRate(value) {
  const number = Number(value)
  return Number.isFinite(number) ? `${formatBytes(Math.max(0, number))}/s` : '--'
}

// 详细指标使用同一帧 metrics 数据，避免为了展开详情再建立额外的 SSH 请求。
// SSH、Agent 和没有可选内核接口的主机都只渲染实际存在的字段，不伪造 0 值。
function MetricDetails({ metric, open, onToggle }) {
  const cores = Array.isArray(metric?.cpu_cores) ? metric.cpu_cores : []
  const disks = Array.isArray(metric?.disks) ? metric.disks : []
  const diskIO = Array.isArray(metric?.disk_io) ? metric.disk_io : []
  const temperatures = Array.isArray(metric?.temperatures) ? metric.temperatures : []
  const gpus = Array.isArray(metric?.gpus) ? metric.gpus : []
  const smart = Array.isArray(metric?.smart) ? metric.smart : []
  const hasMemoryIO = metric?.swap_in_rate !== undefined || metric?.swap_out_rate !== undefined || metric?.oom_kills !== undefined
  const hasHardware = temperatures.length || gpus.length || smart.length
  const hasDetails = cores.length || disks.length || diskIO.length || hasMemoryIO || hasHardware
  return (
    <div className={`metric-card compact rail-card ${open ? 'open' : ''}`}
      role="button" tabIndex={0} aria-expanded={open}
      title={open ? '收起实时指标明细' : '展开实时指标明细'}
      onClick={onToggle}
      onKeyDown={event => { if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); onToggle() } }}>
      <div className="rail-card-head">
        <span className="metric-ico"><Activity size={15} /></span>
        <span className="rail-toggle-label">实时指标明细</span>
        <span className="rail-toggle-hint">每次采样同步更新</span>
        <ChevronRight className="rail-caret" size={14} />
      </div>
      {open && (hasDetails ? (
        <div className="metric-details-grid rail-details">
          {cores.length > 0 && <section className="metric-detail-block">
            <strong>CPU 每核</strong>
            <div className="metric-core-grid">{cores.map(core => <span key={core.name} title={`${core.name} · ${Number(core.percent || 0).toFixed(1)}%`}><b>{core.name}</b><i><em style={{ width: `${Math.min(100, Math.max(0, Number(core.percent) || 0))}%` }} /></i><small>{Number(core.percent || 0).toFixed(1)}%</small></span>)}</div>
          </section>}
          {hasMemoryIO && <section className="metric-detail-block metric-memory-io">
            <strong>交换与 OOM</strong>
            <div className="metric-kv"><span>换入</span><b>{metric.swap_in_rate === undefined ? '--' : metricRate(metric.swap_in_rate)}</b></div>
            <div className="metric-kv"><span>换出</span><b>{metric.swap_out_rate === undefined ? '--' : metricRate(metric.swap_out_rate)}</b></div>
            <div className="metric-kv"><span>OOM 终止</span><b>{metric.oom_kills === undefined ? '--' : Number(metric.oom_kills).toLocaleString()}</b></div>
          </section>}
          {diskIO.length > 0 && <section className="metric-detail-block metric-io-block">
            <strong>磁盘 IO 速率</strong>
            <div className="metric-io-head"><span>设备</span><span>读取</span><span>写入</span></div>
            {diskIO.slice(0, 12).map(item => <div className="metric-io-row" key={item.name}><span className="mono" title={item.name}>{item.name}</span><b className="text-accent">{metricRate(item.read_rate)}</b><b className="text-ok">{metricRate(item.write_rate)}</b></div>)}
          </section>}
          {disks.length > 0 && <section className="metric-detail-block metric-disk-block">
            <strong>分区与 inode</strong>
            {disks.slice(0, 12).map(item => {
              const percent = Number(item.percent ?? item.used_percent)
              const inode = Number(item.inodes_percent)
              return <div className="metric-disk-row" key={`${item.device || item.filesystem}-${item.mountpoint}`}><span title={item.mountpoint || item.mount_point}>{item.mountpoint || item.mount_point || item.filesystem || '--'}</span><b>{Number.isFinite(percent) ? `${percent.toFixed(1)}%` : '--'}</b><small>{Number.isFinite(inode) ? `inode ${inode.toFixed(1)}%` : ''}</small></div>
            })}
          </section>}
          {hasHardware && <section className="metric-detail-block metric-hardware-block">
            <strong>硬件实时状态</strong>
            {gpus.map((gpu, index) => <div className="metric-kv" key={`gpu-${gpu.index ?? index}`}><span>GPU {gpu.name || gpu.index || index + 1}</span><b>{gpu.utilization_percent === undefined ? '--' : `${Number(gpu.utilization_percent).toFixed(0)}%`} {gpu.temperature_c === undefined ? '' : `· ${Number(gpu.temperature_c).toFixed(0)}℃`}</b></div>)}
            {temperatures.slice(0, 8).map(item => <div className="metric-kv" key={`temp-${item.sensor}`}><span>{item.sensor || '温度'}</span><b>{item.temperature_c === undefined ? '--' : `${Number(item.temperature_c).toFixed(1)}℃`}</b></div>)}
            {smart.slice(0, 8).map(item => <div className="metric-kv" key={`smart-${item.device}`}><span>{item.device || '磁盘健康'}</span><b>{item.health || '可用'}{item.temperature_c === undefined ? '' : ` · ${Number(item.temperature_c).toFixed(0)}℃`}</b></div>)}
          </section>}
        </div>
      ) : (
        <div className="rail-empty">当前主机没有可展开的明细指标</div>
      ))}
    </div>
  )
}

function MetricCard({ icon: Icon, iconClass, label, percent, valueText, detail, extra, history, color, color2, alarm, loading, bar, popover, popOpen, onPopEnter, onPopLeave, onActivate, hint, cardHint }) {
  return (
    <div className={`metric-card compact ${alarm ? 'alarm' : ''} ${popOpen ? 'pop-open' : ''} ${onActivate ? 'clickable' : ''}`}
      onMouseEnter={onPopEnter} onMouseLeave={onPopLeave}
      onClick={onActivate} role={onActivate ? 'button' : undefined} tabIndex={onActivate ? 0 : undefined}
      onKeyDown={onActivate ? event => { if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); onActivate() } } : undefined}
      data-hint={onActivate ? (cardHint || '点击查看进程') : undefined}
      title={onActivate ? hint : undefined}>
      <div className="metric-head"><span className={`metric-ico ${iconClass || ''}`}><Icon size={15} /></span>{label}{alarm && <span className="badge danger" style={{ marginLeft: 'auto' }}>告警</span>}
        {onActivate && !alarm && <ChevronRight className="metric-go" size={14} />}</div>
      {loading ? (
        <div className="metric-body"><div style={{ display: 'grid', gap: 8, flex: 1 }}><div className="skeleton" style={{ width: 88, height: 24 }} /><div className="skeleton" style={{ width: 140, height: 11 }} /></div><div className="skeleton" style={{ width: 52, height: 52, borderRadius: '50%', marginLeft: 'auto' }} /></div>
      ) : (
        <div className="metric-body">
          <div style={{ minWidth: 0 }}>
            <div className="metric-value">{valueText}</div>
            <div className="metric-detail" title={detail}>{detail}</div>
            {extra && <div className="metric-detail" style={{ marginTop: 2, fontSize: 10.5, opacity: 0.7 }}>{extra}</div>}
          </div>
          <Ring percent={percent} color={color} color2={color2} alarm={alarm} />
        </div>
      )}
      {!loading && bar}
      {!loading && <Sparkline values={history} color={alarm ? 'var(--danger)' : color} />}
      {popover}
    </div>
  )
}

export default function Workbench({ onEditHost, onOpenAI, visible = true }) {
  const {
    hosts, hostID, setPage, toast, askConfirm, refreshHosts,
    terminals, addTerminal, activeTerminal, setActiveTerminal,
    updateTerminal, removeTerminal, reorderTerminal, setTerminalSelection,
    thresholds, pushAlert, resolveAlert, alerts, markHostStatus, aiActivity,
  } = useApp()
  const [tab, setTabState] = useState('terminal')
  const [mountedListPanels, setMountedListPanels] = useState(() => new Set())
  const setTab = useCallback(next => {
    setTabState(next)
    if (next === 'processes' || next === 'network') {
      setMountedListPanels(current => current.has(next) ? current : new Set([...current, next]))
    }
  }, [])
  const [split, setSplit] = useState('')
  const [broadcast, setBroadcast] = useState(false)
  const [metricHistory, setMetricHistory] = useState([])
  const [sshError, setSSHError] = useState('')
  const [opening, setOpening] = useState(false)
  const [verifying, setVerifying] = useState(false)
  const [fileRefreshToken, setFileRefreshToken] = useState(0)
  // 内存 / 网络卡片是手写结构，需要各自的 ref 作为浮层锚点（浮层已 portal 到 body）
  const [sysinfoOpen, setSysinfoOpen] = useState(false)
  // 实时指标明细同样默认收起
  const [detailsOpen, setDetailsOpen] = useState(false)
  // 指标卡片悬停时弹出进程浮层（'cpu' | 'memory' | ''）
  const [procHover, setProcHover] = useState('')
  const [procWarm, setProcWarm] = useState(false)
  const procWarmTimer = useRef(null)
  // 点击 CPU / 内存卡片时，跳到进程页并按对应字段排序
  const [processSort, setProcessSort] = useState(null)
  const currentHostRef = useRef(hostID)
  currentHostRef.current = hostID
  const lastMetricAt = useRef(0)

  const selected = hosts.find(h => h.id === hostID)
  const metricsEnabled = visible && !!hostID && (selected?.collect_mode === 'agent' || !!selected?.fingerprint && (selected?.protocol || 'ssh') === 'ssh')
  useEffect(() => {
    const send = event => {
      if (!broadcast || event.detail.hostID !== hostID) return
      const ids = terminals.filter(t => t.hostID === hostID && t.id !== event.detail.id && t.status === 'connected').map(t => t.id)
      if (ids.length) window.dispatchEvent(new CustomEvent('webterm-send-input', { detail: { ids, data: event.detail.data } }))
    }
    window.addEventListener('webterm-terminal-input', send)
    return () => window.removeEventListener('webterm-terminal-input', send)
  }, [broadcast, hostID, terminals])
  useEffect(() => { const focus = e => { if (e.detail.hostID === hostID) setTab('terminal') }; window.addEventListener('webterm-focus-terminal', focus); return () => window.removeEventListener('webterm-focus-terminal', focus) }, [hostID])
  const procActive = metricsEnabled && (tab === 'processes' || !!procHover || procWarm)
  const { value: metric, error: metricError, status: metricStatus } = useHostStream(`/hosts/${hostID}/metrics`, 'metrics', 'metrics-error', 1500, metricsEnabled, selected?.fingerprint)
  const processStream = useHostStream(`/hosts/${hostID}/processes`, 'processes', 'process-error', 1500, procActive, selected?.fingerprint)
  const processPanelStream = useMemo(() => ({
    value: processStream.value, error: processStream.error, status: processStream.status, reload: processStream.reload,
  }), [processStream.value, processStream.error, processStream.status, processStream.reload])
  const processes = processStream.value?.items || []

  // 悬停进入：立刻拉取并保持数据常热
  function hoverProc(kind) {
    clearTimeout(procWarmTimer.current)
    setProcWarm(true)
    setProcHover(kind)
  }
  // 离开：12 秒后才停流，避免反复悬停时重复建连
  function leaveProc() {
    setProcHover('')
    clearTimeout(procWarmTimer.current)
    procWarmTimer.current = setTimeout(() => setProcWarm(false), 12000)
  }
  useEffect(() => () => clearTimeout(procWarmTimer.current), [])
  useEffect(() => { setProcHover(''); clearTimeout(procWarmTimer.current); setProcWarm(false) }, [hostID])

  const { items: cpuProcesses } = useListQuery(processes, { kind: 'processes', resourceKey: hostID, sort: 'cpu', limit: 12, enabled: visible && procHover === 'cpu' })
  const { items: memoryProcesses } = useListQuery(processes, { kind: 'processes', resourceKey: hostID, sort: 'rss', limit: 12, enabled: visible && procHover === 'memory' })
  const topByCpu = cpuProcesses.slice(0, 12)
  const topByMem = memoryProcesses.slice(0, 12)

  // 点击指标卡片：切到进程页，并按对应字段降序排列
  function openProcesses(sortKey, label) {
    setProcHover('')
    setProcWarm(false)
    clearTimeout(procWarmTimer.current)
    setProcessSort({ key: sortKey, label, at: Date.now() })
    setTab('processes')
  }

  // 点击网络卡片：切到网络详情标签
  function openNetwork() {
    setNetHover(false)
    setNetWarm(false)
    clearTimeout(netWarmTimer.current)
    setTab('network')
  }

  // 磁盘卡片悬停：展示容量明细浮层（数据直接来自已有的 metrics 流，无需额外请求）
  const [diskHover, setDiskHover] = useState(false)
  function enterDisk() { setDiskHover(true) }
  function leaveDisk() { setDiskHover(false) }
  useEffect(() => { setDiskHover(false) }, [hostID])

  // 点击磁盘卡片：切到文件标签，直接进到根分区挂载点
  function openFiles() {
    setDiskHover(false)
    setTab('files')
  }

  // 网络卡片悬停时的端口/连接浮层
  const [netHover, setNetHover] = useState(false)
  const [netWarm, setNetWarm] = useState(false)
  const netWarmTimer = useRef(null)
  // Hosts without /proc (Windows/BSD/macOS) still get a live network card
  // from the cross-platform socket collector when the metrics stream is not
  // available.
  const netStream = useHostStream(`/hosts/${hostID}/network`, 'network', 'network-error', 1000,
    metricsEnabled && (tab === 'network' || netHover || netWarm || !metric), selected?.fingerprint)
  const networkPanelStream = useMemo(() => ({
    path: netStream.path, value: netStream.value, error: netStream.error, status: netStream.status, reload: netStream.reload,
  }), [netStream.path, netStream.value, netStream.error, netStream.status, netStream.reload])
  const sockets = netStream.value?.items || []
  const netFreshness = networkFreshness(netStream)
  const { items: socketRows } = useListQuery(sockets, { kind: 'network', resourceKey: hostID, sort: 'connections', portTie: true, limit: 30, enabled: visible && netHover })
  const topSockets = socketRows.slice(0, 30)

  function enterNet() {
    clearTimeout(netWarmTimer.current)
    setNetWarm(true)
    setNetHover(true)
  }
  function leaveNet() {
    setNetHover(false)
    clearTimeout(netWarmTimer.current)
    netWarmTimer.current = setTimeout(() => setNetWarm(false), 12000)
  }
  useEffect(() => () => clearTimeout(netWarmTimer.current), [])
  useEffect(() => { setNetHover(false); clearTimeout(netWarmTimer.current); setNetWarm(false) }, [hostID])

  // 历史曲线
  useEffect(() => { setMetricHistory([]); setSSHError(''); lastMetricAt.current = 0 }, [hostID])
  useEffect(() => {
    if (!metric || metric.stale) return
    lastMetricAt.current = Date.now()
    setMetricHistory(items => [...items.slice(-(HISTORY - 1)), metric])
    markHostStatus(hostID, 'online')
  }, [metric, hostID, markHostStatus])
  useEffect(() => { if (metricError) markHostStatus(hostID, 'error') }, [metricError, hostID, markHostStatus])

  // 阈值告警
  useEffect(() => {
    if (!metric) return
    const checks = [
      ['cpu', Number(metric.cpu || 0), thresholds.cpu, 'CPU 使用率'],
      ['memory', Number(metric.memory_percent || 0), thresholds.memory, '内存使用率'],
      ['disk', Number(metric.disk_percent || 0), thresholds.disk, '根分区使用率'],
    ]
    for (const [kind, value, limit, label] of checks) {
      const key = `${hostID}:${kind}`
      if (value >= limit) pushAlert(key, `${selected?.name || '主机'} · ${label}过高`, `当前 ${value.toFixed(1)}%，阈值 ${limit}%`)
      else resolveAlert(key)
    }
  }, [metric, hostID, selected?.name, thresholds, pushAlert, resolveAlert])

  // 连接预热
  useEffect(() => {
    if (!visible || !hostID || !selected?.fingerprint) return
    markHostStatus(hostID, 'warming')
    const controller = new AbortController()
    const timer = setTimeout(() => { api(`/hosts/${hostID}/warm`, { method: 'POST', signal: controller.signal }).catch(() => {}) }, 120)
    return () => { clearTimeout(timer); controller.abort() }
  }, [visible, hostID, selected?.fingerprint, markHostStatus])

  useEffect(() => {
    setActiveTerminal(id => terminals.some(t => t.id === id && t.hostID === hostID) ? id : terminals.find(t => t.hostID === hostID)?.id || '')
  }, [hostID, terminals, setActiveTerminal])

  const hostTerminals = terminals.filter(t => t.hostID === hostID)
  const cpuHistory = metricHistory.map(m => Number(m.cpu || 0))
  const memoryHistory = metricHistory.map(m => Number(m.memory_percent || 0))
  const diskHistory = metricHistory.map(m => Number(m.disk_percent || 0))
  const hostAlerts = alerts.filter(a => a.kind.startsWith(`${hostID}:`) && !a.recovered)

  async function probe(host = selected) {
    if (!host || verifying) return
    setVerifying(true)
    try {
      const result = await api(`/hosts/${host.id}/probe`, { method: 'POST' })
      if (result.trusted) { toast('主机指纹匹配，连接可信'); return }
      askConfirm(fingerprintConfirmation(host, result, async () => {
        await refreshHosts()
        if (currentHostRef.current === host.id) setSSHError('')
        toast(result.changed ? '新指纹已接受，正在重新连接' : '主机指纹已保存')
      }))
    } catch (err) { toast(err.message, true) }
    finally { setVerifying(false) }
  }

  async function openTerminal() {
    preloadTerminal()
    if (!selected || opening) return
    if (['rdp', 'vnc'].includes(selected.protocol) || selected.protocol === 'serial' && selected.serial_config?.target !== 'server') { setTab('terminal'); return }
    if ((selected.protocol || 'ssh') === 'ssh' && !selected.fingerprint) { toast('请先验证并信任主机指纹', true); return }
    setOpening(true)
    try {
      let result
      let requestBody
      for (let attempt = 0; attempt < 3; attempt++) {
        try {
          result = await api(`/hosts/${selected.id}/terminal`, { method: 'POST', body: requestBody })
          break
        } catch (err) {
          if (err.code !== 'SSH_OTP_REQUIRED' || !err.challenge || attempt >= 2) throw err
          const prompts = (err.challenge.questions || []).map(question => `· ${question}`).join('\n')
          const otp = window.prompt(`SSH 服务器需要一次性验证码。验证码只用于本次连接，不会保存。\n${prompts}`, '')
          if (otp == null || !otp.trim()) throw new Error('已取消验证码输入')
          requestBody = { challenge_id: err.challenge.id, otp: otp.trim() }
        }
      }
      const seq = terminals.filter(t => t.hostID === selected.id).length + 1
      const item = { ...result, hostID: selected.id, name: `${selected.name} #${seq}` }
      addTerminal(item)
      if (currentHostRef.current === selected.id) { setActiveTerminal(item.id); setTab('terminal'); setSSHError('') }
    } catch (err) {
      if (currentHostRef.current === selected.id) setSSHError(err.message)
      toast(err.message, true)
    } finally { setOpening(false) }
  }

  async function closeTerminal(id) {
    try { await api(`/terminals/${id}`, { method: 'DELETE' }) } catch (err) { if (!err.message.includes('不存在')) toast(err.message, true) }
    removeTerminal(id)
  }

  function renderMetricCards() {
    return (
      <>
        {/* CPU 卡片 */}
        <MetricCard icon={Cpu} label="CPU 使用率" percent={metric?.cpu} alarm={cpuAlarm} loading={!metric && !metricError}
          valueText={metric ? <>{Number(metric.cpu || 0).toFixed(1)}<small>%</small></> : '--'}
          detail={metric ? `负载 ${Number(metric.load1 || 0).toFixed(2)} / ${Number(metric.load5 || 0).toFixed(2)} / ${Number(metric.load15 || 0).toFixed(2)}` : '等待采集'}
          extra={metric ? `采集于 ${formatClock(metric.at)}` : ''}
          bar={metric ? <UsageBar label="使用" percent={metric.cpu} /> : null}
          history={cpuHistory} color="var(--accent)" color2="var(--accent-2)"
          popOpen={procHover === 'cpu'} onPopEnter={() => hoverProc('cpu')} onPopLeave={leaveProc}
          onActivate={() => openProcesses('cpu', 'CPU')} hint="点击查看按 CPU 排序的进程列表" cardHint="点击查看进程"          popover={<ProcessPopover open={procHover === 'cpu'} title="CPU 占用 Top 12" rows={topByCpu} tone="var(--accent)" sortKey="cpu" />} />
        {/* 内存+Swap 合并卡片 */}
        <div className={`metric-card compact clickable ${memAlarm ? 'alarm' : ''} ${procHover === 'memory' ? 'pop-open' : ''}`}
          onMouseEnter={() => hoverProc('memory')} onMouseLeave={leaveProc}
          onClick={() => openProcesses('rss', '内存')} role="button" tabIndex={0}
          onKeyDown={event => { if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); openProcesses('rss', '内存') } }}
          data-hint="点击查看进程"
          title="点击查看按内存排序的进程列表">
          <div className="metric-head"><span className="metric-ico violet"><MemoryStick size={15} /></span>内存 / Swap
            {memAlarm ? <span className="badge danger" style={{ marginLeft: 'auto' }}>告警</span> : <ChevronRight className="metric-go" size={14} />}</div>
          {!metric && !metricError ? (
            <div className="metric-body"><div style={{ display: 'grid', gap: 8, flex: 1 }}><div className="skeleton" style={{ width: 88, height: 24 }} /><div className="skeleton" style={{ width: 140, height: 11 }} /></div><div className="skeleton" style={{ width: 52, height: 52, borderRadius: '50%', marginLeft: 'auto' }} /></div>
          ) : (
            <div className="metric-body">
              <div style={{ minWidth: 0, flex: 1 }}>
                <div className="metric-value">{metric ? <>{Number(metric.memory_percent || 0).toFixed(1)}<small>%</small></> : '--'}</div>
                <div className="metric-detail">{metric ? `可用 ${formatBytes(Number(metric.memory_total || 0) - Number(metric.memory_used || 0))} · 共 ${formatBytes(metric.memory_total)}` : '等待采集'}</div>
              </div>
              <Ring percent={metric?.memory_percent} color="#a78bfa" color2="#ff6eb4" alarm={memAlarm} />
            </div>
          )}
          {metric && (
            <div className="usage-stack">
              <UsageBar label="内存" percent={metric.memory_percent} tone="violet"
                right={`${shortBytes(metric.memory_used)}/${shortBytes(metric.memory_total)}`}
                title={`已用 ${formatBytes(metric.memory_used)} / 共 ${formatBytes(metric.memory_total)}`} />
              {swapTotal > 0
                ? <UsageBar label="交换" percent={swapPercent} tone="violet"
                    right={`${shortBytes(swapUsed)}/${shortBytes(swapTotal)}`}
                    title={`已用 ${formatBytes(swapUsed)} / 共 ${formatBytes(swapTotal)}`} />
                : <div className="usage-bar disabled"><span className="usage-label">交换</span><div className="usage-track"><span className="usage-value muted">未启用</span></div></div>}
            </div>
          )}
          {metric && <Sparkline values={memoryHistory} color={memAlarm ? 'var(--danger)' : '#a78bfa'} />}
          <ProcessPopover open={procHover === 'memory'} title="内存占用 Top 12" rows={topByMem} tone="#a78bfa" sortKey="rss" />
        </div>
        {/* 网络吞吐卡片 */}
        <div className={`metric-card compact clickable ${netHover ? 'pop-open' : ''}`}
          onMouseEnter={enterNet} onMouseLeave={leaveNet}
          onClick={openNetwork} role="button" tabIndex={0}
          onKeyDown={event => { if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); openNetwork() } }}
          data-hint="点击查看网络详情"
          title="点击查看网络详情">
          <div className="metric-head"><span className="metric-ico sky"><Wifi size={15} /></span>网络吞吐
            <ChevronRight className="metric-go" size={14} /></div>
          {!metric && !metricError && !netStream.value ? (
            <div className="metric-body"><div style={{ display: 'grid', gap: 8, flex: 1 }}><div className="skeleton" style={{ width: 100, height: 24 }} /><div className="skeleton" style={{ width: 140, height: 11 }} /></div></div>
          ) : (
            <div className="metric-body" style={{ flexDirection: 'column', alignItems: 'stretch', gap: 4 }}>
              <div className="net-pair" style={{ padding: 0 }}>
                <div className="net-rx"><ArrowDownLeft size={15} /> {netStream.value?.device_available ? networkRate(netStream.value.device_rx_rate) : metric ? formatBytes(metric.network_rx) : '--'}<small>/s</small></div>
                <div className="net-tx"><ArrowUpRight size={15} /> {netStream.value?.device_available ? networkRate(netStream.value.device_tx_rate) : metric ? formatBytes(metric.network_tx) : '--'}<small>/s</small></div>
              </div>
              <div className="metric-detail">实时速率 · {metric ? `更新于 ${formatClock(metric.at)}` : netFreshness.label}</div>
            </div>
          )}
          {metric && <Sparkline values={metricHistory.map(m => Number(m.network_rx || 0) + Number(m.network_tx || 0))} color="var(--accent-2)" />}
          <NetworkPopover open={visible && netHover} rows={topSockets} stream={netStream} />
        </div>
        {/* 磁盘卡片 */}
        <MetricCard icon={HardDrive} iconClass="warn" label="根分区" percent={metric?.disk_percent} alarm={diskAlarm} loading={!metric && !metricError}
          valueText={metric ? <>{Number(metric.disk_percent || 0).toFixed(1)}<small>%</small></> : '--'}
          detail={metric ? `可用 ${formatBytes(Number(metric.disk_total || 0) - Number(metric.disk_used || 0))} · 共 ${formatBytes(metric.disk_total)}` : '等待采集'}
          bar={metric ? <UsageBar label="已用" percent={metric.disk_percent} tone="warm"
            right={`${shortBytes(metric.disk_used)}/${shortBytes(metric.disk_total)}`} /> : null}
          history={diskHistory} color="var(--warn)" color2="#ff8f6b"
          popOpen={diskHover} onPopEnter={enterDisk} onPopLeave={leaveDisk}
          onActivate={openFiles} hint="点击进入文件标签，浏览根分区目录" cardHint="点击管理文件"
          popover={<DiskPopover open={diskHover} metric={metric} status={metricStatus} />} />
      </>
    )
  }

  if (!selected) {
    return (
      <main className="workspace">
        <div className="empty-workspace">
          <span className="empty-icon"><Server size={30} /></span>
          <h1>还没有主机</h1>
          <p>添加一台 Linux 服务器，开始连接与监控。</p>
          <button className="btn primary" onClick={() => setPage('hosts')}><Plus size={16} /> 去添加主机</button>
        </div>
      </main>
    )
  }

  const cpuAlarm = metric && Number(metric.cpu || 0) >= thresholds.cpu
  const memAlarm = metric && Number(metric.memory_percent || 0) >= thresholds.memory
  const diskAlarm = metric && Number(metric.disk_percent || 0) >= thresholds.disk
  const swapTotal = Number(metric?.swap_total || 0)
  const swapUsed = Number(metric?.swap_used || 0)
  const swapPercent = swapTotal > 0 ? (swapUsed / swapTotal) * 100 : 0
  // Keep the last sample visible, but distinguish it from fresh live data.
  const metricStale = !!metricError
  const fingerprintChanged = isHostKeyChanged([sshError, metricError, processStream.error, netStream.error].join(' '))

  return (
    <main className="workspace fixed">
      <div className="host-hero">
        <div className="host-hero-main">
          <span className="host-hero-icon"><Server size={22} /></span>
          <div style={{ minWidth: 0 }}>
            <h1>{selected.name}
              <span className={`badge ${fingerprintChanged ? 'danger' : selected.fingerprint ? 'ok' : 'warn'}`}>{fingerprintChanged ? <><ShieldQuestion size={11} /> 指纹已变化</> : selected.fingerprint ? <><ShieldCheck size={11} /> 指纹已信任</> : <><ShieldQuestion size={11} /> 待信任指纹</>}</span>
              {hostAlerts.length > 0 && <span className="badge danger"><Bell size={11} /> {hostAlerts.length} 项告警</span>}
            </h1>
            <div className="host-sub">
              <span className="mono">{selected.username}@{selected.address}:{selected.port}</span>
              <span>·</span><span>{selected.group || '未分组'}</span>
              {metric?.hostname && <><span>·</span><span>{metric.hostname}</span></>}
            </div>
          </div>
        </div>
        <div className="host-hero-actions">
          <button className="btn" onClick={() => probe()} disabled={verifying}>{verifying ? <LoaderCircle className="spin" size={15} /> : <ShieldCheck size={15} />} {verifying ? '验证中…' : fingerprintChanged ? '重新验证指纹' : '验证指纹'}</button>
          <button className="btn" onClick={() => onEditHost(selected)}><Settings2 size={15} /> 编辑</button>
          <button className="btn primary" onMouseEnter={preloadTerminal} onFocus={preloadTerminal} onClick={openTerminal} disabled={opening}>
            {opening ? <LoaderCircle className="spin" size={15} /> : <SquareTerminal size={15} />} {opening ? '连接中…' : '连接终端'}
          </button>
        </div>
      </div>

      {(selected.protocol || 'ssh') === 'ssh' && !selected.fingerprint && (
        <div className="inline-warning"><ShieldQuestion size={16} /> 该主机尚未信任 SSH 指纹，所有 SSH 功能不可用。请先点击「验证指纹」完成信任。</div>
      )}

      {fingerprintChanged && <div className="inline-warning danger"><ShieldQuestion size={16} /><span style={{ flex: 1 }}>服务器 SSH 指纹已变化。重装系统后，请重新验证并接受新指纹。</span><button className="btn sm" onClick={() => probe()} disabled={verifying}><ShieldCheck size={14} /> 重新验证指纹</button></div>}
      {metricStale && !fingerprintChanged && <div className="inline-warning danger"><CircleHelp size={16} /> 指标采集暂时失败：{metricError}；当前仍显示最近一次完整采样，正在自动重试</div>}
      {sshError && !fingerprintChanged && (
        <div className="inline-warning danger"><CircleHelp size={16} /><span style={{ flex: 1 }}>{sshError}</span>
          <button className="btn sm" onClick={() => onEditHost(selected)}><Settings2 size={14} /> 编辑认证</button>
        </div>
      )}

      <div className="workbench-body">
        <section className="work-panel">
          <div className="panel-tabs">
            <div className="tab-options">
              <button className={tab === 'terminal' ? 'active' : ''} onClick={() => setTab('terminal')}><SquareTerminal size={15} /> 终端 {hostTerminals.length > 0 && <span className="nav-count">{hostTerminals.length}</span>}</button>
              <button className={tab === 'processes' ? 'active' : ''} onClick={() => setTab('processes')}><Activity size={15} /> 进程</button>
              <button className={tab === 'network' ? 'active' : ''} onClick={() => setTab('network')}><Network size={15} /> 网络</button>
              <button className={tab === 'files' ? 'active' : ''} onClick={() => setTab('files')}><Folder size={15} /> 文件</button>
              <button className={tab === 'quick' ? 'active' : ''} onClick={() => setTab('quick')}><Zap size={15} /> 快捷命令</button>
              <button className={tab === 'ops' ? 'active' : ''} onClick={() => setTab('ops')}><Settings2 size={15} /> 运维工具</button>
              <button onClick={onOpenAI} title="打开 AI 助手"><Bot size={15} /> AI 助手</button>
            </div>
            <span className="spacer" />
            {/* 终端会话标签并入同一行，省掉一整条标签栏 */}
            {tab === 'terminal' && (
              <div className="terminal-tabs inline">
                {hostTerminals.map(t => (
                  <div className={`terminal-tab ${activeTerminal === t.id ? 'active' : ''}`} key={t.id} title={`${t.status === 'connected' ? '已连接' : t.status === 'closed' ? '已断开' : t.status === 'error' ? '连接异常' : '连接中'} · 双击重命名，右键设置颜色，拖动排序`} style={{ borderTop: t.color ? `2px solid ${t.color}` : undefined }} draggable onDragStart={e => dragTerminal(t.id, e)} onDragOver={e => e.preventDefault()} onDrop={e => dropTerminal(t.id, reorderTerminal, e)} onDoubleClick={() => renameTerminal(t, updateTerminal)} onContextMenu={e => colorTerminal(t, updateTerminal, e)}>
                    <button onClick={() => setActiveTerminal(t.id)}>
                      <span className={`dot ${t.status === 'connected' ? 'ok' : t.status === 'error' || t.status === 'closed' ? 'danger' : 'warn pulse'}`} />{t.name}
                    </button>
                    <button className="tab-close" title="关闭终端" onClick={() => closeTerminal(t.id)}><X size={12} /></button>
                  </div>
                ))}
                <button className="terminal-tab-add" title="新建终端" onClick={openTerminal}><Plus size={14} /></button>
              </div>
            )}
            <button className="icon-btn" title={tab === 'processes' ? '刷新进程' : tab === 'network' ? '刷新端口' : tab === 'files' ? '刷新文件' : tab === 'quick' ? '快捷命令' : '新建终端'}
              onClick={() => tab === 'processes' ? processStream.reload().catch(err => toast(err.message, true)) : tab === 'network' ? netStream.reload().catch(err => toast(err.message, true)) : tab === 'files' ? setFileRefreshToken(v => v + 1) : tab === 'quick' ? setTab('quick') : openTerminal()}
              disabled={tab === 'terminal' && opening}>
              {tab === 'terminal' ? <Plus size={16} /> : <RefreshCw size={16} />}
            </button>
          </div>

          <div className="terminal-workspace" style={{ display: tab === 'terminal' && !['rdp', 'vnc'].includes(selected.protocol) && !(selected.protocol === 'serial' && selected.serial_config?.target !== 'server') ? 'flex' : 'none' }}>
            <div className="ops-toolbar terminal-layout-tools"><select aria-label="终端分屏" value={split} onChange={e => setSplit(e.target.value)}><option value="">单终端</option><option value="horizontal">左右分屏</option><option value="vertical">上下分屏</option><option value="grid">网格分屏</option></select><label><input type="checkbox" checked={broadcast} onChange={e => { if (!e.target.checked || window.confirm('开启后，键盘输入会发送给当前主机的所有已连接终端。确认开启广播？')) setBroadcast(e.target.checked) }} />广播输入</label><button className="btn ghost sm" disabled={!activeTerminal} onClick={async () => { try { const writable = window.confirm('允许分享对象输入命令？点击取消创建只读分享。'); const value = await api(`/terminals/${activeTerminal}/share`, { method: 'POST', body: { writable, expires_in: 3600 } }); const link = location.origin + value.path; await navigator.clipboard.writeText(link); toast('分享链接已复制，有效期一小时。可到运维中心撤销') } catch (e) { toast(e.message, true) } }}>分享会话</button></div>
            <div className={`terminal-stack ${split ? `split-${split}` : ''}`}>
              <Suspense fallback={<div className="hint"><LoaderCircle className="spin" size={15} /> 加载终端…</div>}>{terminals.map(t => (
                <TerminalPane key={t.id} session={t}
                  active={visible && t.hostID === hostID && (split === 'grid' || (split ? t.id === activeTerminal || hostTerminals.find(s => s.id !== activeTerminal)?.id === t.id : t.id === activeTerminal)) && tab === 'terminal'}
                  onSelection={setTerminalSelection}
                  onStatus={status => updateTerminal(t.id, { status })} />
              ))}</Suspense>
              {hostTerminals.length === 0 && (
                <div className="terminal-empty">
                  <SquareTerminal size={32} />
                  <strong>终端就绪</strong>
                  <span>连接到 {selected.name} 开始操作</span>
                  <button className="btn primary" onClick={openTerminal} disabled={opening}>
                    {opening ? <LoaderCircle className="spin" size={15} /> : <SquareTerminal size={15} />} {opening ? '连接中…' : '打开终端'}
                  </button>
                </div>
              )}
            </div>
          </div>

          <Suspense fallback={<div className="hint">加载远程桌面…</div>}>{hosts.filter(h => ['rdp', 'vnc'].includes(h.protocol)).map(h => <DesktopPane key={h.id} host={h} active={visible && h.id === hostID && tab === 'terminal'} />)}</Suspense>
          <Suspense fallback={<div className="hint">加载串口终端…</div>}>{hosts.filter(h => h.protocol === 'serial' && h.serial_config?.target !== 'server').map(h => <SerialPane key={h.id} host={h} active={visible && h.id === hostID && tab === 'terminal'} />)}</Suspense>
          {visible && tab === 'ops' && <Suspense fallback={<div className="hint">加载运维工具…</div>}><OperationsPanel key={hostID} hostID={hostID} /></Suspense>}

          {mountedListPanels.has('processes') && <ProcessPanel key={`processes-${hostID}`} hostID={hostID} stream={processPanelStream} sortRequest={processSort} active={visible && tab === 'processes'} />}
          {mountedListPanels.has('network') && <NetworkPanel key={`network-${hostID}`} stream={networkPanelStream} active={visible && tab === 'network'} />}
          <FileManager key={`files-${hostID}`} hostID={hostID} active={visible && tab === 'files'} refreshToken={fileRefreshToken} />
          {tab === 'quick' && <QuickCommands active={visible} hostID={hostID} hostName={selected.name} />}
          {/* AI 助手悬浮在终端右下角；任务运行中显示执行标志 */}
          {tab === 'terminal' && (
            <button className={`inspector-ai ai-fab ${aiActivity?.phase || ''}`} onClick={onOpenAI}
              title={aiActivity?.text || '询问 AI 助手'} aria-busy={aiActivity?.phase === 'running' ? 'true' : undefined}>
              <span className="ai-icon">
                {aiActivity?.phase === 'running' ? <LoaderCircle className="spin" size={14} />
                  : aiActivity?.phase === 'done' ? <Check size={15} />
                  : aiActivity?.phase === 'error' ? <CircleAlert size={15} />
                  : <Bot size={15} />}
              </span>
              <span>
                <strong>{aiActivity?.phase === 'running' ? '执行中…' : aiActivity?.text || '询问 AI 助手'}</strong>
                <small>{aiActivity ? '点击查看详情' : '分析终端内容 · 自动执行任务'}</small>
              </span>
              {aiActivity ? <span className={`ai-mark-dot ${aiActivity.phase}`} aria-hidden="true" /> : <ChevronRight size={13} />}
            </button>
          )}
        </section>

        <aside className="side-rail">
          {/* 系统信息默认收成一个按钮，点开才展开明细 */}
          <div className="metrics-rail">
            <div className={`metric-card compact rail-card sysinfo-card ${sysinfoOpen ? 'open' : ''}`}
              role="button" tabIndex={0} aria-expanded={sysinfoOpen}
              title={sysinfoOpen ? '收起系统信息' : '展开系统信息'}
              onClick={() => setSysinfoOpen(open => !open)}
              onKeyDown={event => { if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); setSysinfoOpen(open => !open) } }}>
              <div className="rail-card-head">
                <span className="metric-ico"><Server size={15} /></span>
                <span className="rail-toggle-label">系统信息</span>
                <span className={`live-pill ${metricStatus === 'error' ? 'error' : metricStatus === 'live' && !metricError ? 'live' : ''}`}>
                  <span className={`dot ${metricStatus === 'error' ? 'danger' : metric && !metricError ? 'ok pulse' : 'warn'}`} />
                  {metricStatus === 'error' && !metric ? '采集中' : metricStatus === 'loading' ? '采集中' : metricError ? '最近有效采样' : metricStatus === 'polling' ? '定时更新' : 'SSE 实时'}
                </span>
                <ChevronRight className="rail-caret" size={14} />
              </div>
              {sysinfoOpen && (
                <div className="sysinfo-rows">
                  <div className="sysinfo-row"><span>主机名</span><strong title={metric?.hostname}>{metric?.hostname || '--'}</strong></div>
                  <div className="sysinfo-row"><span>发行版</span><strong title={metric?.os}>{metric?.os || '--'}</strong></div>
                  <div className="sysinfo-row"><span>内核</span><strong title={metric?.kernel}>{metric?.kernel || '--'}</strong></div>
                  <div className="sysinfo-row"><span>运行时间</span><strong>{metric ? formatUptime(metric.uptime_seconds) : '--'}</strong></div>
                  <div className="sysinfo-row"><span>采集时间</span><strong>{metric ? formatClock(metric.at) : '--'}</strong></div>
                </div>
              )}
            </div>
            <MetricDetails metric={metric} open={detailsOpen} onToggle={() => setDetailsOpen(open => !open)} />
            {renderMetricCards()}
          </div>
          {/* 明细卡片独立滚动，指标卡片保持常驻可见 */}
          <div className="inspector">
            <div className="inspector-card">
              <div className="section-caption">SSH 连接</div>
              <div className="detail-row"><span>地址</span><strong className="mono">{selected.address}</strong></div>
              <div className="detail-row"><span>端口</span><strong className="mono">{selected.port}</strong></div>
              <div className="detail-row"><span>用户</span><strong>{selected.username}</strong></div>
              <div className="detail-row"><span>认证</span><strong>{selected.auth_type === 'key' ? '私钥' : '密码'}</strong></div>
              <div className="detail-row"><span>终端会话</span><strong>{hostTerminals.length} 个活跃</strong></div>
            </div>
            {hostAlerts.length > 0 && (
              <div className="inspector-card">
                <div className="inspector-head"><span>当前告警</span><span className="badge danger">{hostAlerts.length}</span></div>
                <div className="alert-list">
                  {hostAlerts.map(item => (
                    <div key={item.id} className="alert-item"><Bell size={14} /><div><strong>{item.title}</strong><div>{item.detail}</div></div></div>
                  ))}
                </div>
              </div>
            )}
          </div>
        </aside>
      </div>
    </main>
  )
}
