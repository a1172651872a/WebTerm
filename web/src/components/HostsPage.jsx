import { Fragment, useCallback, useMemo } from 'react'
import { ChevronRight, Folder, Plus, Search, Server, Settings2, ShieldCheck, ShieldQuestion, Trash2 } from 'lucide-react'
import { useApp } from '../store.jsx'
import { api } from '../api'
import { fingerprintConfirmation } from '../hostTrust'

export default function HostsPage({ onEditHost, onAddHost }) {
  const {
    hosts, hostSearch, setHostSearch, setHostID, setPage, refreshHosts, askConfirm, toast, hostStatus,
    collapsedGroups, toggleGroupCollapsed,
  } = useApp()

  const filtered = useMemo(() => hosts.filter(h => `${h.name} ${h.address} ${h.group}`.toLowerCase().includes(hostSearch.toLowerCase())), [hosts, hostSearch])
  const groups = useMemo(() => {
    const map = new Map()
    filtered.forEach(host => {
      const name = host.group?.trim() || '未分组'
      if (!map.has(name)) map.set(name, [])
      map.get(name).push(host)
    })
    return [...map.entries()].sort(([a], [b]) => (a === '未分组' ? 1 : b === '未分组' ? -1 : a.localeCompare(b, 'zh-CN'))).map(([name, items]) => ({ name, items }))
  }, [filtered])

  // 搜索时自动展开命中的分组，否则匹配到的主机会被折叠状态藏起来。
  const searching = hostSearch.trim() !== ''
  const isCollapsed = useCallback(name => !searching && collapsedGroups.includes(name), [searching, collapsedGroups])
  const collapsedCount = groups.filter(group => isCollapsed(group.name)).length

  async function probe(host) {
    try {
      const result = await api(`/hosts/${host.id}/probe`, { method: 'POST' })
      if (result.trusted) { toast('主机指纹匹配，连接可信'); return }
      askConfirm(fingerprintConfirmation(host, result, async () => {
        await refreshHosts()
        toast(result.changed ? '新指纹已接受，正在重新连接' : '主机指纹已保存')
      }))
    } catch (err) { toast(err.message, true) }
  }

  function removeHost(host) {
    askConfirm({
      title: '删除主机',
      detail: `确定删除“${host.name}”？保存的连接凭据也会一起删除，且会关闭该主机的所有终端。`,
      danger: true,
      actionText: '删除主机',
      action: async () => {
        await api(`/hosts/${host.id}`, { method: 'DELETE' })
        await refreshHosts()
        toast('主机已删除')
      },
    })
  }

  return (
    <main className="list-page">
      <div className="section-heading">
        <div><div className="eyebrow">基础设施</div><h1>主机管理</h1><p>统一管理 SSH 连接凭据与主机指纹。</p></div>
        <button className="btn primary" onClick={onAddHost}><Plus size={16} /> 添加主机</button>
      </div>
      <div className="list-toolbar">
        <div className="input-search"><Search size={15} /><input placeholder="搜索主机名称、地址或分组" value={hostSearch} onChange={e => setHostSearch(e.target.value)} /></div>
        <span>{filtered.length} 台主机 · {groups.length} 个分组{collapsedCount > 0 ? ` · ${collapsedCount} 个已折叠` : ''}</span>
      </div>
      <div className="panel-card table-scroll">
        <table>
          <thead><tr><th>主机</th><th>主机 ID</th><th>地址</th><th>分组</th><th>认证</th><th>指纹</th><th>状态</th><th>操作</th></tr></thead>
          <tbody>
            {groups.map(group => {
              const closed = isCollapsed(group.name)
              return (
                <Fragment key={group.name}>
                  <tr className={`group-row ${closed ? 'collapsed' : ''}`}>
                    <td colSpan="8">
                      <button type="button" className="group-row-toggle" aria-expanded={!closed}
                        title={closed ? `展开「${group.name}」` : `折叠「${group.name}」`}
                        onClick={() => toggleGroupCollapsed(group.name)}>
                        <ChevronRight className="group-caret" size={13} />
                        <span className="group-row-label"><Folder size={13} /> {group.name}</span>
                        <span className="group-row-count">{group.items.length} 台主机{closed ? ' · 已折叠' : ''}</span>
                      </button>
                    </td>
                  </tr>
                  {!closed && group.items.map(h => (
                    <tr key={h.id}>
                      <td><button className="host-table-name" onClick={() => { setHostID(h.id); setPage('workbench') }}><span className={`host-avatar ${h.fingerprint ? 'trusted' : ''}`}><Server size={15} /></span><strong>{h.name}</strong></button></td>
                      {/* 与审计日志的「主机 ID」列使用同一 8 位前缀，便于对照 */}
                      <td className="mono host-id-cell" title={h.id}>{h.id ? h.id.slice(0, 8) : '--'}</td>
                      <td className="mono">{h.address}:{h.port}</td>
                      <td>{h.group || '未分组'}</td>
                      <td>{h.auth_type === 'key' ? '私钥' : '密码'}</td>
                      <td><span className={`badge ${h.fingerprint ? 'ok' : 'warn'}`}>{h.fingerprint ? <><ShieldCheck size={11} /> 已信任</> : <><ShieldQuestion size={11} /> 待确认</>}</span></td>
                      <td><span className={`dot ${hostStatus[h.id] === 'online' ? 'ok' : hostStatus[h.id] === 'error' ? 'danger' : ''}`} title={hostStatus[h.id] || '未知'} /></td>
                      <td><div className="row-actions">
                        <button className="icon-btn" title="验证指纹" onClick={() => probe(h)}><ShieldCheck size={15} /></button>
                        <button className="icon-btn" title="编辑" onClick={() => onEditHost(h)}><Settings2 size={15} /></button>
                        <button className="icon-btn danger" title="删除" onClick={() => removeHost(h)}><Trash2 size={15} /></button>
                      </div></td>
                    </tr>
                  ))}
                </Fragment>
              )
            })}
          </tbody>
        </table>
        {filtered.length === 0 && <div className="table-empty">暂无主机</div>}
      </div>
    </main>
  )
}
