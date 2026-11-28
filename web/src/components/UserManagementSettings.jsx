import { useEffect, useState } from 'react'
import { Ban, ChevronLeft, ChevronRight, LoaderCircle, RefreshCw, Search, ShieldCheck, Users } from 'lucide-react'
import { api, formatTime } from '../api'
import { AI_MEMBERSHIP_CHANGED, AI_USER_TYPES, membershipID, membershipName, membershipValidity } from '../aiMembership'
import { useApp } from '../store.jsx'
import useResource from '../useResource'

export default function UserManagementSettings() {
  const { user, askConfirm, toast: show } = useApp()
  const [search, setSearch] = useState('')
  const [filters, setFilters] = useState({ search: '', plan_id: '', role: '', status: '', page: 1, page_size: 25 })
  const [saving, setSaving] = useState('')
  const [jump, setJump] = useState('')
  const key = `/admin/users?${new URLSearchParams(filters)}`
  const { data, error, loading, reload } = useResource(key)
  const items = data?.items || []
  const page = data?.page || filters.page
  const pages = data?.pages || 1
  const updateFilter = (name, value) => { setFilters(current => ({ ...current, [name]: value, page: 1 })); setJump('') }

  useEffect(() => {
    const timer = setTimeout(() => setFilters(current => current.search === search.trim() ? current : { ...current, search: search.trim(), page: 1 }), 300)
    return () => clearTimeout(timer)
  }, [search])
  useEffect(() => {
    const refresh = () => reload()
    window.addEventListener(AI_MEMBERSHIP_CHANGED, refresh)
    return () => window.removeEventListener(AI_MEMBERSHIP_CHANGED, refresh)
  }, [reload])

  async function changeUserType(item, planID) {
    setSaving(item.id)
    try {
      await api(`/admin/users/${encodeURIComponent(item.id)}/plan`, { method: 'PUT', body: { plan_id: planID } })
      await reload()
      show(`已将 ${item.username} 设为永久${membershipName(planID)}`)
    } catch (err) { show(err.message, true) }
    finally { setSaving('') }
  }
  function changeStatus(item) {
    const disabled = !item.disabled
    askConfirm({
      title: disabled ? '封禁用户' : '解封用户',
      detail: disabled ? `封禁 ${item.username} 后，该用户会退出所有登录会话，无法登录和使用服务。等级、月用量和兑换次数会保留。` : `解封 ${item.username} 后，该用户可重新登录。原有登录会话不会恢复。`,
      danger: disabled,
      actionText: disabled ? '确认封禁' : '确认解封',
      action: async () => {
        setSaving(item.id)
        try {
          await api(`/admin/users/${encodeURIComponent(item.id)}/status`, { method: 'PUT', body: { disabled } })
          await reload()
          show(`已${disabled ? '封禁' : '解封'} ${item.username}`)
        } finally { setSaving('') }
      },
    })
  }
  function changePage(next) {
    setFilters(current => ({ ...current, page: Math.min(pages, Math.max(1, next)) }))
    setJump('')
  }
  function reset() {
    setSearch(''); setJump('')
    setFilters(current => ({ search: '', plan_id: '', role: '', status: '', page: 1, page_size: current.page_size }))
  }

  return <section className="settings-section user-management" aria-label="用户管理">
    <h2><Users size={17} /> 用户管理</h2>
    <p className="hint">搜索账户、筛选等级、角色和封禁状态，按页管理用户。修改等级立即设为永久并替换年卡有效期；封禁会使所有登录会话失效，等级、月用量和兑换次数继续保留。</p>
    <div className="user-management-toolbar">
      <label className="user-management-search">搜索用户名<div><Search size={16} /><input aria-label="搜索用户名" type="search" placeholder="输入用户名搜索" maxLength="80" value={search} onChange={event => setSearch(event.target.value)} /></div></label>
      <label>用户等级<select aria-label="筛选用户等级" value={filters.plan_id} onChange={event => updateFilter('plan_id', event.target.value)}><option value="">全部等级</option>{AI_USER_TYPES.map(type => <option key={type.id} value={type.id}>{type.name}</option>)}</select></label>
      <label>账户角色<select aria-label="筛选账户角色" value={filters.role} onChange={event => updateFilter('role', event.target.value)}><option value="">全部角色</option><option value="user">普通用户</option><option value="admin">管理员</option></select></label>
      <label>账户状态<select aria-label="筛选账户状态" value={filters.status} onChange={event => updateFilter('status', event.target.value)}><option value="">全部状态</option><option value="active">正常</option><option value="banned">已封禁</option></select></label>
      <label>每页显示<select aria-label="每页显示用户数" value={filters.page_size} onChange={event => updateFilter('page_size', Number(event.target.value))}><option value="25">25 人</option><option value="50">50 人</option><option value="100">100 人</option></select></label>
    </div>
    <div className="user-management-results-head">
      <span role="status">{loading ? '正在加载用户…' : data ? `共 ${data.total} 个账户 · 本页 ${items.length} 个` : '用户列表'}{data && ` · ${data.period} 月用量`}</span>
      <div><button type="button" className="btn sm ghost" disabled={loading || Boolean(saving)} onClick={reset}>清空筛选</button><button type="button" className="btn sm" disabled={loading || Boolean(saving)} onClick={reload}><RefreshCw size={14} className={loading ? 'spin' : ''} /> 刷新</button></div>
    </div>
    {error && <p className="ai-model-error" role="alert">{error}<button type="button" className="btn sm" onClick={reload}>重试</button></p>}
    <div className="user-management-list" aria-busy={loading}>
      {items.map(item => <article className="user-management-row" key={item.id} aria-label={`用户 ${item.username}`}>
        <div className="user-management-account"><strong>{item.username}</strong><span className={`user-management-badge ${item.role === 'admin' ? 'admin' : ''}`}>{item.role === 'admin' ? '管理员' : membershipName(item.plan_id)}</span>{item.disabled && <span className="user-management-badge banned">已封禁</span>}<button type="button" className={`btn sm ${item.disabled ? 'ghost' : 'danger'}`} aria-label={`${item.disabled ? '解封' : '封禁'}${item.username}`} title={item.id === user.id ? '不能封禁当前登录账户' : undefined} disabled={item.id === user.id || loading || Boolean(saving)} onClick={() => changeStatus(item)}>{saving === item.id ? <LoaderCircle size={13} className="spin" /> : item.disabled ? <ShieldCheck size={13} /> : <Ban size={13} />} {item.disabled ? '解封' : '封禁'}</button></div>
        <div className="user-management-info">
          <div><span>本月请求</span><strong>{item.used || 0} 次</strong><small>{item.role === 'admin' ? '平台额度不限量' : `月额度已用 ${item.monthly_used || 0} / ${item.unlimited ? '不限量' : item.quota} 次`}</small></div>
          <div><span>兑换次数余额</span><strong>{item.role === 'admin' ? '不限额' : `${item.bonus_remaining || 0} 次`}</strong><small>{item.role === 'admin' ? '独立管理员账户' : item.bonus_next_expiry > 0 ? `最近到期：${formatTime(item.bonus_next_expiry)}` : item.bonus_remaining > 0 ? '永久有效' : '暂无有效兑换次数'}</small></div>
          <div className="user-management-type">
            {item.role === 'admin' ? <span className="unlimited-label">全部平台模型 · 不限额度</span> : <><label>用户类型<select aria-label={`${item.username}用户类型`} value={membershipID(item.plan_id)} disabled={loading || Boolean(saving)} onChange={event => changeUserType(item, event.target.value)}>{AI_USER_TYPES.map(type => <option key={type.id} value={type.id}>{type.name}</option>)}</select></label><small>{membershipValidity(item)}{Number(item.plan_expires_at) > 0 ? ` · 到期恢复${membershipName(item.permanent_plan_id)}` : ''}</small>{Number(item.plan_expires_at) > 0 && <button type="button" className="btn sm ghost" aria-label={`${item.username}设为永久`} disabled={loading || Boolean(saving)} onClick={() => changeUserType(item, membershipID(item.plan_id))}>{saving === item.id && <LoaderCircle size={13} className="spin" />} 设为永久</button>}</>}
          </div>
        </div>
        <details className="ai-account-usage"><summary>查看模型用量</summary>{item.model_usage?.length ? item.model_usage.map(model => <div key={`${model.profile_id}/${model.model_id}`}><span>{model.profile_name} / {model.model_id}</span><b>{model.used} 次</b></div>) : <p>本月暂无平台模型请求。</p>}</details>
      </article>)}
      {!loading && !error && !items.length && <p className="user-management-empty">没有找到符合条件的用户，试试其他用户名或清空筛选。</p>}
    </div>
    <div className="user-management-pagination">
      <span>第 {page} / {pages} 页</span>
      <div><button type="button" className="btn sm" disabled={loading || Boolean(saving) || !data?.has_prev} onClick={() => changePage(page - 1)}><ChevronLeft size={14} /> 上一页</button><button type="button" className="btn sm" disabled={loading || Boolean(saving) || !data?.has_next} onClick={() => changePage(page + 1)}>下一页 <ChevronRight size={14} /></button></div>
      <form onSubmit={event => { event.preventDefault(); if (Number.isInteger(Number(jump)) && Number(jump) > 0) changePage(Number(jump)) }}><label>跳至<input aria-label="跳至用户页码" type="number" min="1" max={pages} step="1" value={jump} placeholder={String(page)} onChange={event => setJump(event.target.value)} /></label><button className="btn sm ghost" disabled={loading || Boolean(saving) || !jump}>跳转</button></form>
    </div>
  </section>
}
