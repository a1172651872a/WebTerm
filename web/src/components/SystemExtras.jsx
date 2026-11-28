import { useEffect, useState } from 'react'
import { api } from '../api'
import { useApp } from '../store'
import useResource from '../useResource'
import useReadTask from '../useReadTask'

export default function SystemExtras({ hostID, onChange }) {
  const { askConfirm, toast } = useApp()
  const [form, setForm] = useState({ action: 'user-password', name: '', value: '', remove_home: false })
  const [config, setConfig] = useState(null)
  const [output, setOutput] = useState('')
  useEffect(() => { setConfig(null); setOutput(''); setForm({ action: 'user-password', name: '', value: '', remove_home: false }) }, [hostID])
  const configRead = useReadTask(hostID)
  const readConfig = name => configRead.run(signal => api(`/hosts/${hostID}/system/config/${name}`, { signal }), value => setConfig({ ...value, name }), e => toast(e.message, true))
  function submit(e) {
    e.preventDefault()
    askConfirm({ title: '确认用户或用户组操作', danger: true, detail: `${form.action} · ${form.name}${form.remove_home ? ' · 同时删除家目录' : ''}`, action: async () => {
      const result = await api(`/hosts/${hostID}/system/manage`, { method: 'POST', body: form })
      setForm(current => ({ ...current, value: '' })); setOutput(`${result.stdout}\n${result.stderr}`)
      if (result.exit_code !== 0) throw new Error(result.stderr || result.stdout || `退出码 ${result.exit_code}`)
      toast('操作已完成'); onChange?.()
    } })
  }
  const valueLabels = { 'user-password': '新密码', 'user-shell': '登录 shell，如 /bin/bash', 'user-primary-group': '新的主组', 'group-remove-user': '移出此组' }
  return <details className="ops-details"><summary>用户管理与系统配置</summary>
    <form className="ops-toolbar" onSubmit={submit}>
      <select aria-label="更多用户管理操作" value={form.action} onChange={e => setForm({ ...form, action: e.target.value, value: '', remove_home: false })}>{Object.entries({ 'user-password': '修改用户密码', 'user-shell': '修改登录 Shell', 'user-primary-group': '修改主组', 'group-remove-user': '从附加组移除用户', 'user-delete': '删除用户', 'group-delete': '删除用户组' }).map(([id, label]) => <option key={id} value={id}>{label}</option>)}</select>
      <input aria-label="管理用户或组名称" required placeholder="用户或组名称" value={form.name} onChange={e => setForm({ ...form, name: e.target.value })} />
      {valueLabels[form.action] && <input aria-label={valueLabels[form.action]} required type={form.action === 'user-password' ? 'password' : 'text'} autoComplete="new-password" placeholder={valueLabels[form.action]} value={form.value} onChange={e => setForm({ ...form, value: e.target.value })} />}
      {form.action === 'user-delete' && <label><input type="checkbox" checked={form.remove_home} onChange={e => setForm({ ...form, remove_home: e.target.checked })} />删除家目录</label>}
      <button className="btn danger">执行</button>
    </form>
    <div className="ops-toolbar"><button className="btn" onClick={() => readConfig('hosts')}>编辑 hosts 文件</button><button className="btn" onClick={() => readConfig('environment')}>编辑系统环境变量</button></div>
    {config && <div className="ops-form"><strong>{config.path}</strong><textarea aria-label="系统配置内容" className="ops-editor" rows={12} value={config.content} onChange={e => setConfig({ ...config, content: e.target.value })} /><div className="ops-toolbar"><button className="btn primary" onClick={() => askConfirm({ title: '保存系统配置', detail: config.path, danger: true, action: async () => { const updated = await api(`/hosts/${hostID}/system/config/${config.name}`, { method: 'PUT', body: { content: config.content, version: config.version } }); setConfig({ ...updated, name: config.name }); toast('配置已保存'); onChange?.() } })}>保存配置</button><button className="btn" onClick={() => { configRead.cancel(); setConfig(null) }}>关闭</button></div><p className="hint">环境变量在新登录会话中生效。保存时会检查文件是否已被其他操作修改。</p></div>}
    {output && <pre className="ops-output">{output}</pre>}
  </details>
}

export function PackageManager({ hostID }) {
  const { toast, askConfirm } = useApp(), [data, setData] = useState([]), [query, setQuery] = useState(''), [names, setNames] = useState(''), [action, setAction] = useState('install'), [task, setTask] = useState(null), [error, setError] = useState('')
  const { reload } = useResource(`/hosts/${hostID}/packages`, null, { onData: r => { setData(r.items); setError('') }, onError: e => setError(e.message) })
  useEffect(() => { setTask(null); setData([]); setError('') }, [hostID])
  useResource(`/batch/tasks/${task?.id}`, null, { enabled: task?.status === 'running', immediate: false, interval: 1000, onData: updated => { setTask(updated); if (updated.status !== 'running') reload() }, onError: e => setError(e.message) })
  const filtered = data.filter(p => `${p.name} ${p.version}`.toLowerCase().includes(query.toLowerCase()))
  return <div className="ops-section"><form className="ops-toolbar" onSubmit={e => { e.preventDefault(); askConfirm({ title: action === 'install' ? '安装软件包' : '卸载软件包', detail: names, danger: action === 'remove', action: async () => { const value = await api(`/hosts/${hostID}/packages/manage`, { method: 'POST', body: { action, packages: names.trim().split(/\s+/) } }); setTask(value); toast('软件包任务已启动，结果将自动更新') } }) }}><select aria-label="软件包操作" value={action} onChange={e => setAction(e.target.value)}><option value="install">安装</option><option value="remove">卸载</option></select><input aria-label="软件包名称" required placeholder="软件包名，空格分隔" value={names} onChange={e => setNames(e.target.value)} /><button className="btn primary" disabled={task?.status === 'running'}>执行</button><button type="button" className="btn" onClick={() => reload()}>刷新列表</button></form>
    {task && <div className="ops-details"><strong>任务：{task.status === 'running' ? '执行中' : task.status}</strong>{task.items?.map(item => <pre className="ops-output" key={item.host_id}>{item.status}\n{item.result?.stdout}\n{item.result?.stderr}\n{item.error}</pre>)}</div>}
    {error && <div className="form-error">{error}</div>}<input aria-label="搜索软件包" placeholder="搜索已安装软件包" value={query} onChange={e => setQuery(e.target.value)} /><div className="ops-table"><table><thead><tr><th>软件包</th><th>版本</th></tr></thead><tbody>{filtered.slice(0, 500).map((p, i) => <tr key={i}><td>{p.name}</td><td>{p.version}</td></tr>)}</tbody></table></div><span className="hint">共 {data.length} 项，匹配 {filtered.length} 项；最多展示 500 项。安装与卸载需要目标系统权限。</span>
  </div>
}
