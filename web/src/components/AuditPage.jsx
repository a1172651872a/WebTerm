import { useEffect, useMemo, useState } from 'react'
import { RefreshCw, Search } from 'lucide-react'
import { useApp } from '../store.jsx'
import { api, formatTime } from '../api'
import useResource from '../useResource'
import useReadTask from '../useReadTask'
import { actionLabel, actionTone, detailView } from '../auditLabels'

export default function AuditPage() {
  const { toast } = useApp()
  const [audit, setAudit] = useState([])
  const [users, setUsers] = useState([])
  const [search, setSearch] = useState('')
  const [verification, setVerification] = useState(null)
  const [offset, setOffset] = useState(0), [total, setTotal] = useState(0), [from, setFrom] = useState(''), [to, setTo] = useState(''), [action, setAction] = useState('')
  const query = new URLSearchParams({ q: search, action, limit: '100', offset: String(offset), ...(from ? { from: String(Math.floor(new Date(from).getTime() / 1000)) } : {}), ...(to ? { to: String(Math.floor(new Date(to).getTime() / 1000)) } : {}) }).toString()

  const { reload, loading } = useResource(`audit:${query}`, signal => Promise.all([api(`/audit?${query}`, { signal }), api('/admin/users', { signal }).catch(() => ({ items: [] }))]), { immediate: false, onData: ([a, u]) => { setAudit(a.items); setTotal(a.total); setUsers(u.items || []) }, onError: err => toast(err.message, true) })
  useEffect(() => { const timer = setTimeout(reload, 250); return () => clearTimeout(timer) }, [reload])
  const verificationRead = useReadTask()
  const verify = () => verificationRead.run(signal => api('/audit/verify', { signal }), setVerification, e => toast(e.message, true))

  const userNames = useMemo(() => Object.fromEntries(users.map(u => [u.id, u.username])), [users])
  const filtered = audit

  return (
    <main className="list-page">
      <div className="section-heading">
        <div><div className="eyebrow">安全记录</div><h1>操作审计</h1><p>登录与运维操作，支持筛选、分页和导出。</p></div>
        <div className="ops-toolbar"><button className="btn" onClick={verify}>校验审计哈希链</button><button className="btn" onClick={() => reload()} disabled={loading}><RefreshCw size={15} className={loading ? 'spin' : ''} /> 刷新</button></div>
      </div>
      <div className="list-toolbar">
        <div className="input-search"><Search size={15} /><input placeholder="搜索操作、详情或用户" value={search} onChange={e => { setSearch(e.target.value); setOffset(0) }} /></div>
        <input aria-label="筛选审计操作" placeholder="精确操作名" value={action} onChange={e => { setAction(e.target.value); setOffset(0) }} />
        <label>开始<input type="datetime-local" value={from} onChange={e => { setFrom(e.target.value); setOffset(0) }} /></label><label>结束<input type="datetime-local" value={to} onChange={e => { setTo(e.target.value); setOffset(0) }} /></label>
        <a className="btn" href={`/api/v1/audit/export?${query}&format=csv`}>导出 CSV</a><a className="btn" href={`/api/v1/audit/export?${query}&format=jsonl`}>导出 JSONL</a><span>共 {total} 条记录</span>
      </div>
      <div className="panel-card table-scroll">
        {verification && <div className={`inline-warning ${verification.valid ? '' : 'danger'}`}>{verification.valid ? `哈希链完整，已验证 ${verification.checked} 条记录` : `审计链异常，断点序号 ${verification.broken_at}`}</div>}
        <table>
          <thead><tr><th>时间</th><th>用户</th><th>来源 IP</th><th>操作</th><th>主机 ID</th><th>详情</th><th>结果</th></tr></thead>
          <tbody>
            {filtered.map((entry, index) => {
              const view = detailView(entry.detail, entry.action)
              return (
                <tr key={index}>
                  <td style={{ whiteSpace: 'nowrap' }}>{formatTime(entry.at)}</td>
                  <td>{entry.username || userNames[entry.user_id] || <span className="mono" title={entry.user_id}>{(entry.user_id || '').slice(0, 8) || '--'}</span>}</td><td className="mono">{entry.ip || '--'}</td>
                  {/* 中文为主，原始操作名保留在小字副行 */}
                  <td>
                    <div className={`audit-action tone-${actionTone(entry.action)}`} title={entry.action}>
                      <strong>{actionLabel(entry.action)}</strong>
                      <small className="mono">{entry.action}</small>
                    </div>
                  </td>
                  <td className="mono" title={entry.host_id}>{entry.host_id ? entry.host_id.slice(0, 8) : '--'}</td>
                  {/* 详情可视化；原始值保留在副行和悬停提示里 */}
                  <td style={{ maxWidth: 340 }} title={entry.detail || ''}>
                    <div className={`audit-detail ${view.tone ? `tone-${view.tone}` : ''}`}>
                      <span className="audit-detail-text">{view.text}</span>
                      {view.raw && view.raw !== view.text && <small className="mono">{view.raw}</small>}
                    </div>
                  </td>
                  <td><span className={`badge result-badge ${entry.success ? 'success' : 'failed'}`}>{entry.success ? '成功' : '失败'}</span></td>
                </tr>
              )
            })}
          </tbody>
        </table>
        {filtered.length === 0 && <div className="table-empty">暂无操作记录</div>}
      </div>
      <div className="ops-toolbar"><button className="btn" disabled={!offset || loading} onClick={() => setOffset(Math.max(0, offset - 100))}>上一页</button><span>第 {Math.floor(offset / 100) + 1} / {Math.max(1, Math.ceil(total / 100))} 页</span><button className="btn" disabled={offset + 100 >= total || loading} onClick={() => setOffset(offset + 100)}>下一页</button></div>
    </main>
  )
}
