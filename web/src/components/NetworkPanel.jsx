import { memo, useEffect, useMemo, useRef, useState } from 'react'
import { ArrowDown, ArrowUp, CircleHelp, Search, X } from 'lucide-react'
import { networkBytes, networkFreshness, networkRate, networkRowKey } from '../network'
import { lookupPeerGeo, normalizePeerIP, peerLocation } from '../peerGeo'
import { useListQuery } from '../useListQuery.js'
import { emptyNetworkTotals } from '../listQuery.js'
import { useVirtualWindow, VirtualSpacer } from './VirtualRows.jsx'

const PAGE = 200

function NetworkPanel({ stream, active = true }) {
  const { value, error } = stream
  const [search, setSearch] = useState('')
  const [groupBy, setGroupBy] = useState('port')
  const [sort, setSort] = useState('connections')
  const [sortAsc, setSortAsc] = useState(false)
  const [selectedKey, setSelectedKey] = useState('')
  const [peerSort, setPeerSort] = useState('upload_rate')
  const [limit, setLimit] = useState(PAGE)
  const [, setTick] = useState(0)
  const cachedSockets = useRef([])
  const liveSockets = (groupBy === 'process' ? value?.processes : value?.items) || []
  if (active) cachedSockets.current = liveSockets
  // Keep the EventSource alive while the panel is hidden, but do not push
  // every incoming frame through the expensive filter/sort/virtual-window
  // path until the panel is visible again.
  const sockets = active ? liveSockets : cachedSockets.current
  const freshness = networkFreshness(stream)
  const selected = sockets.find(row => networkRowKey(row) === selectedKey)
  const { items: peers, showUpload: showPeerUpload, showDownload: showPeerDownload } = useListQuery(selected?.peers || [], { kind: 'peers', resourceKey: `${stream.path}:${selectedKey}`, sort: peerSort, enabled: active && !!selectedKey, keepWorker: true })
  const virtualPeers = useVirtualWindow(peers, { rowHeight: 43, overscan: 8, offset: 30, enabled: active && !!selectedKey, retainItemsWhileDisabled: true })
  const peerIPs = useMemo(() => [...new Set(virtualPeers.items.map(peer => normalizePeerIP(peer.remote)).filter(Boolean))].sort(), [virtualPeers.items])
  const peerIPKey = peerIPs.join('|')
  const [peerGeo, setPeerGeo] = useState({})

  useEffect(() => {
    if (!active) return undefined
    const timer = setInterval(() => setTick(t => t + 1), 1000)
    return () => clearInterval(timer)
  }, [active])
  useEffect(() => { setLimit(PAGE) }, [search, sort, sortAsc])
  useEffect(() => { setSelectedKey('') }, [stream.path])
  useEffect(() => { setSelectedKey(''); setLimit(PAGE) }, [groupBy])
  useEffect(() => {
    if (!selectedKey) return
    const onKey = event => { if (event.key === 'Escape') setSelectedKey('') }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [selectedKey])
  useEffect(() => {
    const ips = peerIPKey ? peerIPKey.split('|') : []
    setPeerGeo(previous => Object.fromEntries(ips.filter(ip => previous[ip]).map(ip => [ip, previous[ip]])))
    if (!active || !ips.length) return
    const controller = new AbortController()
    let timer
    const refresh = async () => {
      await Promise.allSettled(ips.map(async ip => {
        const info = await lookupPeerGeo(ip, { signal: controller.signal })
        if (!controller.signal.aborted) setPeerGeo(previous => previous[ip] === info ? previous : { ...previous, [ip]: info })
      }))
      if (!controller.signal.aborted) timer = setTimeout(refresh, 30000)
    }
    refresh()
    return () => { controller.abort(); clearTimeout(timer) }
  }, [active, peerIPKey])

  const { items: filtered, totals = emptyNetworkTotals, showUpload, showDownload, pending: filtering } = useListQuery(sockets, { kind: 'network', resourceKey: `${stream.path}:${groupBy}`, search, sort, sortAsc, enabled: active, keepWorker: true })
  const visibleCount = Math.min(filtered.length, limit)
  const virtualSockets = useVirtualWindow(filtered, { rowHeight: 43, overscan: 8, offset: 30, limit, enabled: active, retainItemsWhileDisabled: true })

  function toggleSort(key) {
    if (sort === key) setSortAsc(v => !v)
    else { setSort(key); setSortAsc(false) }
  }
  function heading(label, key) {
    return <th className={'net-th ' + (sort === key ? 'active' : '')} aria-sort={sort === key ? sortAsc ? 'ascending' : 'descending' : 'none'}>
      <button className="net-sort-button" onClick={() => toggleSort(key)}>
        {label}{sort === key && (sortAsc ? <ArrowUp size={11} /> : <ArrowDown size={11} />)}
      </button>
    </th>
  }
  function peerHeading(label, field) {
    return <th className={'net-th ' + (peerSort === field ? 'active' : '')}>
      <button className="net-sort-button" onClick={() => setPeerSort(field)}>
        {label}{peerSort === field && <ArrowDown size={11} />}
      </button>
    </th>
  }

  return (
    <div className="data-panel net-panel" style={{ display: active ? undefined : 'none' }}>
      <div className="data-toolbar">
        <div className="input-search"><Search size={15} /><input value={search} onChange={e => setSearch(e.target.value)} placeholder="搜索 PID、进程、端口或 IP" /></div>
        <select aria-label="网络分组" value={groupBy} onChange={e => setGroupBy(e.target.value)}><option value="port">按端口显示</option><option value="process">按进程汇总</option></select>
        <select aria-label="排序方式" value={sort} onChange={e => { setSort(e.target.value); setSortAsc(false) }}>
          <option value="connections">连接数排序</option>
          <option value="download">下载速率排序</option>
          <option value="upload">上传速率排序</option>
          <option value="port">端口排序</option>
          <option value="pid">PID 排序</option>
        </select>
        <span className="toolbar-count net-live-state" aria-busy={filtering}>
          <span className={'dot ' + (freshness.stale ? 'warn' : value ? 'ok' : 'warn')} />
          {filtered.length} 个端口 / 进程 · {totals.conns} 连接 · {filtering ? '筛选中…' : freshness.label}
        </span>
      </div>
      <div className="data-toolbar net-summary">
        {showDownload && <span className="net-sum-item"><ArrowDown size={13} className="net-down" />实时下载 <b className="mono">{value ? networkRate(totals.down, totals.downAvailable || totals.conns === 0, totals.downPartial) : '--'}</b></span>}
        {showUpload && <span className="net-sum-item"><ArrowUp size={13} className="net-up" />实时上传 <b className="mono">{value ? networkRate(totals.up, totals.upAvailable || totals.conns === 0, totals.upPartial) : '--'}</b></span>}
        {value?.device_available && (Number(value.device_rx_rate || 0) > 0 || Number(value.device_tx_rate || 0) > 0) && <span className="net-sum-item net-sum-device" title="网卡总吞吐">
          网卡 {Number(value.device_rx_rate || 0) > 0 && <>收 <b className="mono">{networkRate(value.device_rx_rate)}</b></>}{Number(value.device_rx_rate || 0) > 0 && Number(value.device_tx_rate || 0) > 0 && ' · '}{Number(value.device_tx_rate || 0) > 0 && <>发 <b className="mono">{networkRate(value.device_tx_rate)}</b></>}
        </span>}
      </div>
      {value && (totals.upPartial || totals.downPartial) && <div className="proc-pop-foot">服务器未提供部分连接的流量计数；≥ 表示已采集到的流量，网卡收发速率独立更新。</div>}
      {value?.connections_partial && <div className="proc-pop-foot">部分网络协议暂时无法采集，正在显示已获取的连接。</div>}
      {error && <div className="inline-warning danger" style={{ margin: '10px 12px 0' }}><CircleHelp size={15} />正在恢复网络采集：{error}</div>}
      <div ref={virtualSockets.containerRef} className="table-scroll net-main-table">
        <table>
          <thead><tr>
            {heading('PID', 'pid')}<th>名称</th><th>监听 IP</th>{heading('端口', 'port')}
            <th>IP 数</th>{heading('连接数', 'connections')}
          {showUpload && heading('上传速率', 'upload')}{showDownload && heading('下载速率', 'download')}<th>状态</th>
          </tr></thead>
          <tbody><VirtualSpacer height={virtualSockets.top} colSpan={7 + Number(!!showUpload) + Number(!!showDownload)} />{virtualSockets.items.map(row => (
            <tr key={networkRowKey(row)} className={'proc-row ' + (selectedKey === networkRowKey(row) ? 'active' : '')}
              onClick={() => setSelectedKey(networkRowKey(row))} title="连接明细" aria-selected={selectedKey === networkRowKey(row)}>
              <td className="mono">{row.pid > 0 ? row.pid : '-'}</td>
              <td className="net-name">{row.name}</td>
              <td className="mono net-ip" title={row.local_ip}>{row.local_ip || row.ips?.[0] || '-'}</td>
              <td className="mono net-port-cell" title={row.listening_ports?.join(', ')}><b>{groupBy === 'process' ? row.listening_ports?.join(', ') || '-' : row.port || '-'}</b></td>
              <td className="mono net-dim">{row.ip_count || 0}</td>
              <td><span className="net-conn">{row.connections > 0 && <i className="net-dot" />}<b>{row.connections || 0}</b></span></td>
              {showUpload && <td className="mono net-up" title={'累计 ' + networkBytes(row.total_upload, row.upload_available, row.upload_partial)}>{networkRate(row.upload_rate, row.upload_available, row.upload_partial)}</td>}
              {showDownload && <td className="mono net-down" title={'累计 ' + networkBytes(row.total_download, row.download_available, row.download_partial)}>{networkRate(row.download_rate, row.download_available, row.download_partial)}</td>}
              <td><span className="state-badge">{row.state || '-'}</span></td>
            </tr>
          ))}<VirtualSpacer height={virtualSockets.bottom} colSpan={7 + Number(!!showUpload) + Number(!!showDownload)} /></tbody>
        </table>
        {visibleCount === 0 && !filtering && <div className="table-empty">{!value ? error ? '连接中（自动重试）' : '正在采集端口数据…' : search ? '暂无匹配的端口' : '当前没有监听端口或活跃连接'}</div>}
        {filtered.length > limit && <div className="table-more">
          <button className="btn ghost sm" onClick={() => setLimit(v => v + PAGE)}>显示更多（已显示 {visibleCount} / {filtered.length}）</button>
        </div>}
      </div>
      {selectedKey && <section className="net-details" aria-label="连接明细">
        <div className="proc-detail-tabs">
          <span className="proc-tab active">
            {selected ? selected.port ? selected.local_ip + ':' + selected.port : selected.name + ' · 出站连接' : '连接已关闭'}
            <button className="proc-tab-x" aria-label="关闭连接明细" title="关闭" onClick={() => setSelectedKey('')}><X size={12} /></button>
          </span>
          <span className="proc-modal-spacer" />
          <span className="proc-modal-hint">{selected?.name} · PID {selected?.pid || '-'} · {freshness.label}</span>
        </div>
        <div ref={virtualPeers.containerRef} className="table-scroll net-peer-table">
          <table><thead><tr>
            <th>位置</th><th>IP</th><th>端口</th>
            {showPeerUpload && peerHeading('上传', 'upload_rate')}{showPeerDownload && peerHeading('下载', 'download_rate')}
          </tr></thead>
          <tbody><VirtualSpacer height={virtualPeers.top} colSpan={3 + Number(!!showPeerUpload) + Number(!!showPeerDownload)} />{virtualPeers.items.map(peer => {
            const ip = normalizePeerIP(peer.remote)
            const geo = peerGeo[ip]
            const fallback = peerLocation(peer.remote)
            return <tr key={peer.id}>
            <td className="net-loc" title={geo?.title || fallback}>{geo?.display || (ip && !geo ? '查询位置…' : fallback)}</td>
            <td className="mono net-peer-ip">{peer.remote}</td>
            <td className="mono net-dim">{peer.peer_port}</td>
            {showPeerUpload && <td className="mono net-up" title={'累计 ' + networkBytes(peer.upload, peer.upload_available)}>{networkRate(peer.upload_rate, peer.upload_available)}</td>}
            {showPeerDownload && <td className="mono net-down" title={'累计 ' + networkBytes(peer.download, peer.download_available)}>{networkRate(peer.download_rate, peer.download_available)}</td>}
          </tr>
          })}<VirtualSpacer height={virtualPeers.bottom} colSpan={3 + Number(!!showPeerUpload) + Number(!!showPeerDownload)} /></tbody></table>
          {peers.length === 0 && <div className="proc-pop-empty">{selected ? '该端口当前没有活跃连接' : '该监听端口或进程已关闭'}</div>}
        </div>
        <div className="proc-pop-foot">共 {peers.length} 条连接 · {freshness.label}</div>
      </section>}
    </div>
  )
}

function areNetworkPanelPropsEqual(previous, next) {
  // Keep the EventSource alive while hidden, while avoiding a render for each
  // sample. The next active render receives the latest stream snapshot.
  if (!previous.active && !next.active) return true
  return previous.active === next.active && previous.stream === next.stream
}

export default memo(NetworkPanel, areNetworkPanelPropsEqual)
