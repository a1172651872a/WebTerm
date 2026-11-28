import { useEffect, useRef, useState } from 'react'
import { api } from '../api'
import { uploadResumable } from '../upload'
import { useApp } from '../store'

export default function BulkTools({ selected, onTask }) {
  const { hosts, toast, askConfirm } = useApp(), abortRef = useRef(null)
  const [files, setFiles] = useState([]), [directory, setDirectory] = useState('/tmp'), [overwrite, setOverwrite] = useState(false), [uploading, setUploading] = useState(false), [results, setResults] = useState({})
  const [unit, setUnit] = useState(''), [action, setAction] = useState('restart')
  useEffect(() => () => abortRef.current?.abort(), [])
  async function upload() {
    const ids = [...selected], batchFiles = [...files], folder = directory.replace(/\/+$/, '')
    if (!directory.startsWith('/') || directory.includes('\0') || !batchFiles.length || !ids.length) { toast('请选择主机和文件，并填写绝对目录路径', true); return }
    if (batchFiles.some(file => !file.name || /[/\\\0]/.test(file.name) || ['.', '..'].includes(file.name))) { toast('文件名无效', true); return }
    const abort = new AbortController(); abortRef.current = abort; setUploading(true); setResults({})
    const queue = ids.flatMap(id => batchFiles.map(file => ({ id, file })))
    const report = (key, patch) => setResults(current => ({ ...current, [key]: { ...current[key], ...patch } }))
    async function worker() {
      while (queue.length && !abort.signal.aborted) {
        const { id, file } = queue.shift(), key = `${id}/${file.name}`
        report(key, { host: hosts.find(h => h.id === id)?.name || id, name: file.name, status: '上传中', progress: 0 })
        try { await uploadResumable(id, `${folder}/${file.name}`, file, overwrite, progress => report(key, { progress }), abort.signal); report(key, { status: '完成' }) }
        catch (e) { report(key, { status: e.name === 'AbortError' ? '已暂停，可重选同一文件继续' : e.message }) }
      }
    }
    try { await Promise.all(Array.from({ length: Math.min(3, queue.length) }, worker)) } finally { if (abortRef.current === abort) { abortRef.current = null; setUploading(false) } }
  }
  async function service() {
    const confirmations = {}, command = `systemctl ${action} -- '${unit.replaceAll("'", "'\\''")}'`
    for (const id of selected) { const check = await api(`/hosts/${id}/commands/check`, { method: 'POST', body: { command } }); if (check.danger && !window.confirm(`${hosts.find(h => h.id === id)?.name}：${check.rule.description}\n${command}`)) return; if (check.token) confirmations[id] = check.token }
    onTask(await api('/batch/services', { method: 'POST', body: { host_ids: selected, unit, action, confirmations, concurrency: 5, timeout: 120 } }))
  }
  return <details className="ops-details"><summary>批量上传文件与服务操作</summary>
    <form className="ops-toolbar" onSubmit={e => { e.preventDefault(); askConfirm({ title: '批量上传文件', detail: `${selected.length} 台主机 · ${files.length} 个文件 · ${directory}${overwrite ? ' · 覆盖同名文件' : ''}`, danger: overwrite, action: upload }) }}>
      <input aria-label="批量上传文件" type="file" multiple disabled={uploading} onChange={e => setFiles([...e.target.files])} /><input aria-label="批量上传目标目录" required value={directory} onChange={e => setDirectory(e.target.value)} disabled={uploading} /><label><input type="checkbox" checked={overwrite} disabled={uploading} onChange={e => setOverwrite(e.target.checked)} />覆盖同名文件</label><button className="btn primary" disabled={!selected.length || !files.length || uploading}>上传到所选主机</button>{uploading && <button type="button" className="btn" onClick={() => abortRef.current?.abort()}>暂停上传</button>}
    </form><p className="hint">目标目录需已存在；最多同时处理 3 个文件。暂停或中断后，重新选择相同文件即可续传。</p>
    {Object.entries(results).map(([id, value]) => <div className="ops-toolbar" key={id}><span>{value.host} · {value.name}</span><progress max={1} value={value.progress || 0} /><span>{value.status}</span></div>)}
    <form className="ops-toolbar" onSubmit={e => { e.preventDefault(); askConfirm({ title: '批量操作服务', detail: `${selected.length} 台主机 · ${unit} · ${action}`, danger: true, action: service }) }}><input aria-label="批量服务名称" required placeholder="如 nginx.service" value={unit} onChange={e => setUnit(e.target.value)} /><select aria-label="批量服务操作" value={action} onChange={e => setAction(e.target.value)}>{[['restart', '重启'], ['start', '启动'], ['stop', '停止'], ['reload', '重载'], ['enable', '启用开机启动'], ['disable', '关闭开机启动']].map(([id, label]) => <option key={id} value={id}>{label}</option>)}</select><button className="btn" disabled={!selected.length}>操作所选主机</button></form>
  </details>
}
