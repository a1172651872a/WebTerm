import { useEffect, useMemo, useState } from 'react'
import useResource from '../useResource'
import { Check, ChevronDown, CircleHelp, Folder, KeyRound, LoaderCircle, LockKeyhole, Plus, X } from 'lucide-react'
import { useApp } from '../store.jsx'
import { api } from '../api'

export function Modal({ title, children, onClose, actions, wide = false }) {
  return (
    <div className="modal-backdrop" onMouseDown={e => { if (e.target === e.currentTarget) onClose() }}>
      <div className="modal" style={wide ? { width: 'min(720px, 100%)' } : undefined} role="dialog" aria-modal="true" aria-label={title}>
        <div className="modal-head"><h2>{title}</h2><button className="icon-btn" title="关闭" onClick={onClose}><X size={18} /></button></div>
        <div className="modal-body">{children}</div>
        {actions && <div className="modal-actions">{actions}</div>}
      </div>
    </div>
  )
}

export function ConfirmModal() {
  const { confirm, closeConfirm, toast } = useApp()
  const [busy, setBusy] = useState(false)
  if (!confirm) return null
  async function run() {
    setBusy(true)
    try { await confirm.action(); closeConfirm() }
    catch (err) { toast(err.message, true) }
    finally { setBusy(false) }
  }
  return (
    <Modal title={confirm.title} onClose={closeConfirm} actions={<>
      <button className="btn ghost" onClick={closeConfirm}>取消</button>
      <button className={`btn ${confirm.danger ? 'danger' : 'primary'}`} onClick={run} disabled={busy}>
        {busy ? <LoaderCircle className="spin" size={15} /> : <Check size={15} />} {confirm.actionText || '确认'}
      </button>
    </>}>
      <p className="confirm-detail">{confirm.detail}</p>
      {confirm.previousFingerprint && <div className="fingerprint-box"><small className="fingerprint-label">原来信任的指纹</small>{confirm.previousFingerprint}</div>}
      {confirm.fingerprint && <div className="fingerprint-box"><small className="fingerprint-label">{confirm.fingerprintLabel || '服务器指纹'}</small>{confirm.fingerprint}</div>}
    </Modal>
  )
}

export function ToastStack() {
  const { toasts } = useApp()
  return (
    <div className="toast-stack">
      {toasts.map(item => (
        <div key={item.id} className={`toast ${item.error ? 'error' : 'ok'}`}>
          {item.error ? <CircleHelp size={16} /> : <Check size={16} />}{item.text}
        </div>
      ))}
    </div>
  )
}

const emptyHost = {
  name: '', address: '', port: 22, username: 'root', auth_type: 'password',
  group: '', notes: '', password: '', private_key: '', passphrase: '', otp: '',
  clear_password: false, clear_passphrase: false, clear_otp: false,
  protocol: 'ssh', jump_host_ids: [], credential_id: '', tags: [], favorite: false, collect_mode: 'ssh', forward_agent: false,
  serial_config: { target: 'browser', device: '', baud_rate: 115200, data_bits: 8, stop_bits: 1, parity: 'none' },
}

// 分组选择器：可从已有分组中挑选，也可直接输入新分组名。
// 分组在数据层仍是主机上的自由文本，这里只提供历史分组作为快捷项。
function GroupPicker({ value, onChange, groups }) {
  const [open, setOpen] = useState(false)
  const keyword = (value || '').trim().toLowerCase()
  const options = useMemo(
    () => groups.filter(name => !keyword || name.toLowerCase().includes(keyword)),
    [groups, keyword],
  )
  const isNew = (value || '').trim() !== '' && !groups.some(name => name.toLowerCase() === keyword)

  function pick(name) {
    onChange(name)
    setOpen(false)
  }

  return (
    <div className={`group-picker ${open ? 'open' : ''}`}
      onBlur={event => { if (!event.currentTarget.contains(event.relatedTarget)) setOpen(false) }}>
      <div className="group-input">
        <Folder size={14} />
        <input value={value} onChange={e => { onChange(e.target.value); setOpen(true) }}
          onFocus={() => setOpen(true)} placeholder="生产环境（可选）" aria-label="分组"
          aria-expanded={open} autoComplete="off" />
        <button type="button" className="group-toggle" title={open ? '收起分组列表' : '选择已有分组'}
          onClick={() => setOpen(o => !o)} tabIndex={-1}>
          <ChevronDown size={14} />
        </button>
      </div>
      {open && (
        <div className="group-menu" role="listbox">
          {/* 输入关键字时隐藏「未分组」，避免它混在筛选结果里造成误解 */}
          {!keyword && (
            <button type="button" className="group-option"
              onClick={() => pick('')} role="option" aria-selected={false}>
              <span className="group-option-name">未分组</span>
            </button>
          )}
          {options.map(name => (
            <button type="button" key={name}
              className={`group-option ${name.toLowerCase() === keyword ? 'active' : ''}`}
              onClick={() => pick(name)} role="option" aria-selected={name.toLowerCase() === keyword}>
              <Folder size={12} /><span className="group-option-name">{name}</span>
            </button>
          ))}
          {options.length === 0 && !keyword && <div className="group-empty">还没有分组，直接输入即可新建</div>}
          {isNew && (
            <button type="button" className="group-option create" onClick={() => pick((value || '').trim())}>
              <Plus size={12} /><span className="group-option-name">新建分组「{(value || '').trim()}」</span>
            </button>
          )}
        </div>
      )}
    </div>
  )
}

export function HostEditor({ initial, onClose, onSave }) {
  const { hosts, user } = useApp()
  const [form, setForm] = useState(initial ? { ...emptyHost, ...initial } : emptyHost)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [credentials, setCredentials] = useState([])
  useResource('/credentials', null, { onData: r => setCredentials(r.items) })
  const set = (key, value) => setForm(current => ({ ...current, [key]: value }))
  // 已有分组（去重、排序），作为分组选择器的候选
  const groups = useMemo(() => [...new Set(
    hosts.map(h => (h.group || '').trim()).filter(Boolean),
  )].sort((a, b) => a.localeCompare(b, 'zh-CN')), [hosts])

  async function submit(event) {
    event.preventDefault()
    setBusy(true); setError('')
    try { await onSave(form); onClose() }
    catch (err) { setError(err.message) }
    finally { setBusy(false) }
  }

  return (
    <Modal title={initial ? `编辑主机 · ${initial.name}` : '添加主机'} onClose={onClose} wide actions={<>
      <button className="btn ghost" onClick={onClose}>取消</button>
      <button className="btn primary" type="submit" form="host-form" disabled={busy}>
        {busy ? <LoaderCircle size={15} className="spin" /> : <Check size={15} />} 保存主机
      </button>
    </>}>
      <form id="host-form" onSubmit={submit} className="form-grid">
        <label className="field full">显示名称<input value={form.name} onChange={e => set('name', e.target.value)} placeholder="例如：生产服务器 01" required /></label>
        <label className="field full">连接协议<select value={form.protocol || 'ssh'} onChange={e => { const protocol = e.target.value; setForm(current => ({ ...current, protocol, ...(protocol === 'local' ? { address: 'localhost', username: 'local', auth_type: 'password', password: '', private_key: '', credential_id: '', jump_host_ids: [] } : {}), ...(protocol === 'serial' ? { address: 'localhost', username: 'local', auth_type: 'password', password: '', private_key: '', credential_id: '', jump_host_ids: [], serial_config: { ...emptyHost.serial_config, ...(current.serial_config || {}) } } : {}), port: { ssh: 22, telnet: 23, rdp: 3389, vnc: 5900, local: 1, serial: 1 }[protocol] })) }}><option value="ssh">SSH</option><option value="telnet">Telnet</option><option value="rdp">RDP</option><option value="vnc">VNC</option><option value="local" disabled={user.role !== 'admin'}>部署机本地 Shell（管理员）</option><option value="serial">串口</option></select></label>
        {form.protocol === 'serial' && <><label className="field">串口连接位置<select value={form.serial_config?.target || 'browser'} onChange={e => { const target = e.target.value; setForm(current => ({ ...current, address: target === 'server' ? (current.serial_config?.device || '') : 'localhost', serial_config: { ...emptyHost.serial_config, ...(current.serial_config || {}), target } })) }}><option value="browser">当前浏览器（Web Serial）</option><option value="server" disabled={user.role !== 'admin'}>WebTerm 服务端设备（管理员）</option></select></label>{form.serial_config?.target === 'server' && <label className="field">设备路径<input value={form.serial_config?.device || ''} onChange={e => setForm(current => ({ ...current, address: e.target.value, serial_config: { ...current.serial_config, device: e.target.value } }))} placeholder="/dev/ttyUSB0 或 COM3" required /></label>}<label className="field">波特率<select value={form.serial_config?.baud_rate || 115200} onChange={e => setForm(current => ({ ...current, serial_config: { ...current.serial_config, baud_rate: Number(e.target.value) } }))}>{[9600, 19200, 38400, 57600, 115200, 230400, 460800, 921600].map(n => <option key={n} value={n}>{n}</option>)}</select></label></>}
        <label className="field">连接地址<input value={form.address} onChange={e => set('address', e.target.value)} placeholder="192.0.2.10 / example.com" required /></label>
        <label className="field">连接端口<input type="number" min="1" max="65535" value={form.port} onChange={e => set('port', Number(e.target.value))} required /></label>
        {form.protocol === 'ssh' && <><label className="field full">凭据库<select value={form.credential_id || ''} onChange={e => set('credential_id', e.target.value)}><option value="">单独保存此主机凭据</option>{credentials.map(c => <option key={c.id} value={c.id}>{c.name} · {c.username} · {c.auth_type}</option>)}</select></label><label className="field full">SSH 跳板链（按选择顺序）<select value="" onChange={e => { if (e.target.value) set('jump_host_ids', [...(form.jump_host_ids || []), e.target.value]) }}><option value="">添加一跳</option>{hosts.filter(h => h.id !== form.id && (h.protocol || 'ssh') === 'ssh' && !(form.jump_host_ids || []).includes(h.id)).map(h => <option key={h.id} value={h.id}>{h.name} · {h.address}</option>)}</select><span className="row-actions">{(form.jump_host_ids || []).map((id, i) => <button className="btn ghost sm" type="button" key={id} title="移除此跳板" onClick={() => set('jump_host_ids', form.jump_host_ids.filter(j => j !== id))}>{i + 1}：{hosts.find(h => h.id === id)?.name || id}<X size={12} /></button>)}</span></label><label className="field">指标采集<select value={form.collect_mode} onChange={e => set('collect_mode', e.target.value)}><option value="ssh">SSH 采集</option><option value="agent">Agent 采集</option></select></label><label className="credential-clear"><input type="checkbox" checked={Boolean(form.forward_agent)} onChange={e => set('forward_agent', e.target.checked)} /> 转发服务端 SSH Agent</label></>}
        <label className="field">标签<input value={(form.tags || []).join(',')} onChange={e => set('tags', e.target.value.split(',').map(s => s.trim()).filter(Boolean))} placeholder="逗号分隔" /></label><label className="credential-clear"><input type="checkbox" checked={form.favorite} onChange={e => set('favorite', e.target.checked)} /> 收藏主机</label>
        <label className="field">登录用户<input value={form.username} onChange={e => set('username', e.target.value)} required /></label>
        <div className="field">分组<GroupPicker value={form.group} onChange={v => set('group', v)} groups={groups} /></div>
        <div className="full field-label">认证方式</div>
        <div className="segmented full">
          <button type="button" className={form.auth_type === 'password' ? 'selected' : ''} onClick={() => set('auth_type', 'password')}><LockKeyhole size={14} /> 密码认证</button>
          <button type="button" className={form.auth_type === 'key' ? 'selected' : ''} onClick={() => set('auth_type', 'key')}><KeyRound size={14} /> 私钥认证</button>
        </div>
        {form.auth_type === 'password' ? (
          <><label className="field full">SSH 密码
            <input type="password" value={form.password} onChange={e => set('password', e.target.value)}
              placeholder={initial?.auth_type === 'password' ? '留空则保持原密码' : '输入密码'}
              required={form.protocol === 'ssh' && !form.credential_id && (!initial || initial.auth_type !== 'password')} autoComplete="new-password" />
          </label><label className="field full">键盘交互验证码（可选）<input type="password" value={form.otp} onChange={e => set('otp', e.target.value)} placeholder={initial ? '留空则保持原验证码' : '服务器要求 OTP / 动态码时填写'} autoComplete="one-time-code" /></label>{initial?.otp && <label className="credential-clear full"><input type="checkbox" checked={form.clear_otp} onChange={e => set('clear_otp', e.target.checked)} /> 清除已保存的验证码</label>}</>
        ) : (<>
          <label className="field full">私钥内容
            <textarea rows="5" value={form.private_key} onChange={e => set('private_key', e.target.value)}
              placeholder={initial?.auth_type === 'key' ? '留空则保持原私钥' : '粘贴 OpenSSH 私钥'}
              required={form.protocol === 'ssh' && !form.credential_id && (!initial || initial.auth_type !== 'key')} />
          </label>
          <label className="field full">私钥口令（如有）
            <input type="password" value={form.passphrase} onChange={e => set('passphrase', e.target.value)}
              placeholder={initial?.auth_type === 'key' ? '留空则保持原口令' : ''} />
          </label>
          {initial?.auth_type === 'key' && (
            <label className="credential-clear full"><input type="checkbox" checked={form.clear_passphrase} onChange={e => set('clear_passphrase', e.target.checked)} /> 清除已保存的私钥口令</label>
          )}
          <label className="field full">二次认证密码（如需要）
            <input type="password" value={form.password} onChange={e => set('password', e.target.value)}
              placeholder={initial?.auth_type === 'key' ? '留空则保持原密码' : ''} autoComplete="new-password" />
          </label>
          {initial?.auth_type === 'key' && (
            <label className="credential-clear full"><input type="checkbox" checked={form.clear_password} onChange={e => set('clear_password', e.target.checked)} /> 清除已保存的二次认证密码</label>
          )}
          <label className="field full">键盘交互验证码（可选）<input type="password" value={form.otp} onChange={e => set('otp', e.target.value)} placeholder={initial ? '留空则保持原验证码' : '服务器要求 OTP / 动态码时填写'} autoComplete="one-time-code" /></label>
          {initial?.otp && <label className="credential-clear full"><input type="checkbox" checked={form.clear_otp} onChange={e => set('clear_otp', e.target.checked)} /> 清除已保存的验证码</label>}
        </>)}
        <label className="field full">备注<input value={form.notes} onChange={e => set('notes', e.target.value)} placeholder="可选" /></label>
        {error && <div className="form-error full">{error}</div>}
      </form>
    </Modal>
  )
}
