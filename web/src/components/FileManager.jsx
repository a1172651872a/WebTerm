import { lazy, Suspense, memo, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import useResource from '../useResource'
import useReadTask from '../useReadTask'
import {
  Archive, ArchiveRestore, ArrowLeft, ArrowRight, Check, ClipboardPaste, Copy, Download,
  File, FilePenLine, Folder, FolderPlus, KeyRound, LoaderCircle, Pencil, Plus, RefreshCw,
  Ruler, Scissors, Search, Trash2, Upload, UserCog, X,
} from 'lucide-react'
import { useApp } from '../store.jsx'
import { api, formatBytes } from '../api'
import { uploadResumable } from '../upload'
import { useVirtualWindow, VirtualSpacer } from './VirtualRows.jsx'
import { useListQuery } from '../useListQuery.js'

const FileEditor = lazy(() => import('./FileEditor'))

function remoteJoin(dir, name) { return `${dir === '/' ? '' : dir}/${name}` }
function archiveFormat(name) { return /\.(?:zip|tar|tgz|gz)$/i.test(name) }

const FileTableRow = memo(function FileTableRow({ item, selected, cut, busy, actions }) {
  return (
    <tr className={`${selected ? 'selected' : ''} ${cut ? 'cut' : ''}`}>
      <td className="file-check"><input type="checkbox" aria-label={`选择 ${item.name}`} checked={selected} onChange={() => actions.toggle(item.path)} /></td>
      <td><button className="file-name" title={item.target || item.name} onClick={() => actions.open(item)}>
        {item.directory ? <Folder size={17} /> : <File size={17} />}<span>{item.name}</span></button></td>
      <td>{item.directory ? '--' : formatBytes(item.size)}</td>
      <td className="mono">{item.mode_octal || item.mode}</td>
      <td className="mono">{item.uid != null ? `${item.uid}:${item.gid}` : '--'}</td>
      <td>{new Date(item.modified * 1000).toLocaleString('zh-CN')}</td>
      <td><div className="row-actions">
        {!item.directory && <>
          <button className="icon-btn" title="编辑文本" disabled={busy} onClick={() => actions.edit(item)}><FilePenLine size={15} /></button>
          <button className="icon-btn" title="下载" disabled={busy} onClick={() => actions.download(item)}><Download size={15} /></button>
          {archiveFormat(item.name) && <button className="icon-btn" title="解压" disabled={busy} onClick={() => actions.dialog('extract', item)}><ArchiveRestore size={15} /></button>}
        </>}
        {item.directory && <button className="icon-btn" title="计算目录大小 (du -sb)" disabled={busy} onClick={() => actions.size(item)}><Ruler size={15} /></button>}
        <button className="icon-btn" title="重命名" disabled={busy} onClick={() => actions.dialog('rename', item)}><Pencil size={15} /></button>
        <button className="icon-btn" title="修改权限" disabled={busy} onClick={() => actions.dialog('chmod', item)}><KeyRound size={15} /></button>
        <button className="icon-btn" title="修改属主" disabled={busy} onClick={() => actions.dialog('chown', item)}><UserCog size={15} /></button>
        <button className="icon-btn danger" title="删除" disabled={busy} onClick={() => actions.dialog('delete', item)}><Trash2 size={15} /></button>
      </div></td>
    </tr>
  )
})

const FileIconRow = memo(function FileIconRow({ item, selected, busy, actions }) {
  return <div className="file-icon-item">
    <input type="checkbox" aria-label={'图标选择 ' + item.name} checked={selected} onChange={() => actions.toggle(item.path)} />
    <button className="file-name" onClick={() => actions.open(item)}>{item.directory ? <Folder size={32} /> : <File size={32} />}<span>{item.name}{item.symlink ? ' ↗' : ''}</span></button>
    <small>{item.directory ? '目录' : formatBytes(item.size)}</small>
    <div className="row-actions"><button className="icon-btn" title="重命名" disabled={busy} onClick={() => actions.dialog('rename', item)}><Pencil size={14} /></button><button className="icon-btn danger" title="删除" disabled={busy} onClick={() => actions.dialog('delete', item)}><Trash2 size={14} /></button></div>
  </div>
})

const FileSearchRow = memo(function FileSearchRow({ item, onOpen }) {
  return <tr>
    <td><button className="file-name" onClick={() => onOpen(item.directory ? item.path : item.path.slice(0, item.path.lastIndexOf('/')) || '/')}>
      {item.directory ? <Folder size={16} /> : <File size={16} />}<span>{item.name}{item.symlink ? ' ↗' : ''}</span></button></td>
    <td className="mono" style={{ color: 'var(--text-3)' }}>{item.path}</td>
    <td>{item.directory ? '--' : formatBytes(item.size)}</td>
    <td>{item.modified ? new Date(item.modified * 1000).toLocaleString('zh-CN') : '--'}</td>
  </tr>
})

function FileDialog({ title, children, onClose, onSubmit, busy, action = '保存', danger = false }) {
  return (
    <div className="modal-backdrop" onMouseDown={event => { if (event.target === event.currentTarget && !busy) onClose() }}>
      <div className="modal file-dialog" role="dialog" aria-modal="true" aria-label={title}>
        <div className="modal-head"><h2>{title}</h2><button className="icon-btn" title="关闭" disabled={busy} onClick={onClose}><X size={18} /></button></div>
        <form onSubmit={onSubmit} style={{ display: 'flex', flexDirection: 'column', minHeight: 0, flex: 1 }}>
          <div className="modal-body">{children}</div>
          <div className="modal-actions">
            <button type="button" className="btn ghost" disabled={busy} onClick={onClose}>取消</button>
            <button className={`btn ${danger ? 'danger' : 'primary'}`} disabled={busy}>{busy ? <LoaderCircle className="spin" size={15} /> : <Check size={15} />}{action}</button>
          </div>
        </form>
      </div>
    </div>
  )
}

function PermissionMatrix({ value, onChange }) {
  const current = parseInt(value.replace(/^0/, '') || '0', 8)
  return (
    <div className="permission-matrix">
      <div /><strong>读取</strong><strong>写入</strong><strong>执行</strong>
      {['所有者', '用户组', '其他用户'].map((label, row) => (
        <div className="permission-row" key={label}>
          <span>{label}</span>
          {[4, 2, 1].map(bit => {
            const mask = bit << ((2 - row) * 3)
            return <label key={bit}><input type="checkbox" aria-label={`${label}${bit === 4 ? '读取' : bit === 2 ? '写入' : '执行'}`} checked={!!(current & mask)} onChange={() => onChange((current ^ mask).toString(8).padStart(4, '0'))} /></label>
          })}
        </div>
      ))}
    </div>
  )
}

function FileManager({ hostID, active, refreshToken }) {
  const { toast, activeTerminal, terminals } = useApp()
  const activeTerminalConnected = terminals.some(t => t.id === activeTerminal && t.hostID === hostID && t.status === 'connected')
  const [path, setPath] = useState('/')
  const [icons, setIcons] = useState(false), [linked, setLinked] = useState(false)
  const [linkHint, setLinkHint] = useState('')
  const linkAbort = useRef(null)
  const uploadAbort = useRef(null)
  const [pathInput, setPathInput] = useState('/')
  const [files, setFiles] = useState([])
  const [loading, setLoading] = useState(false)
  const [working, setWorking] = useState('')
  const [error, setError] = useState('')
  const [search, setSearch] = useState('')
  const [showHidden, setShowHidden] = useState(false)
  const [sort, setSort] = useState('name')
  const [selected, setSelected] = useState(new Set())
  const [clipboard, setClipboard] = useState(null)
  const [dialog, setDialog] = useState(null)
  const [nameInput, setNameInput] = useState('')
  const [modeInput, setModeInput] = useState('0644')
  const [uidInput, setUidInput] = useState('')
  const [gidInput, setGidInput] = useState('')
  const [archiveFormatInput, setArchiveFormatInput] = useState('tar.gz')
  const [searchInput, setSearchInput] = useState('')
  const [searchResults, setSearchResults] = useState(null)
  const [sizeInfo, setSizeInfo] = useState(null)
  const [uploadProgress, setUploadProgress] = useState(0)
  const [dropActive, setDropActive] = useState(false)
  const [content, setContent] = useState('')
  const [modified, setModified] = useState(0)
  const [dirty, setDirty] = useState(false)
  const requestRef = useRef(null)
  const currentPath = useRef('/')
  const directoryCache = useRef(new Map())
  const uploadRef = useRef(null)
  const activeRef = useRef(active)
  activeRef.current = active
  const fileRead = useReadTask(`${hostID}:${active}`)
  useEffect(() => {
    activeRef.current = active
    return () => { activeRef.current = false }
  }, [active])

  const load = useCallback(async (target = currentPath.current, syncTerminal = true) => {
    if (!hostID || !activeRef.current) return
    const cacheKey = `${hostID}\0${target}`
    requestRef.current?.abort()
    const controller = new AbortController()
    requestRef.current = controller
    const previous = currentPath.current
    const cached = directoryCache.current.get(cacheKey)
    setLoading(!cached)
    setError('')
    setSearchResults(null)
    if (target !== previous) {
      setPath(target); setPathInput(target)
      setFiles(cached?.items || [])
      setSelected(new Set())
    }
    try {
      const result = await api(`/hosts/${hostID}/files?path=${encodeURIComponent(target)}`, { signal: controller.signal })
      if (requestRef.current !== controller || controller.signal.aborted) return
      currentPath.current = result.path
      setPath(result.path); setPathInput(result.path)
      setFiles(result.items || [])
      setSelected(new Set())
      const resultKey = `${hostID}\0${result.path}`
      directoryCache.current.delete(resultKey)
      directoryCache.current.set(resultKey, { items: result.items || [] })
      if (directoryCache.current.size > 30) directoryCache.current.delete(directoryCache.current.keys().next().value)
      if (linked && syncTerminal && target !== previous && activeTerminalConnected) {
        linkAbort.current?.abort()
        const link = new AbortController(); linkAbort.current = link
        api(`/terminals/${activeTerminal}/cwd`, { method: 'POST', signal: link.signal, body: { path: result.path } })
          .then(() => { if (linkAbort.current === link) setLinkHint('已同步到终端') })
          .catch(err => { if (linkAbort.current === link && err.name !== 'AbortError') setLinkHint(err.message) })
      }
    } catch (err) {
      if (requestRef.current === controller) {
        setPath(currentPath.current); setPathInput(currentPath.current)
        setFiles(directoryCache.current.get(`${hostID}\0${currentPath.current}`)?.items || [])
        if (err.name !== 'AbortError') setError(err.message)
      }
    } finally {
      if (requestRef.current === controller) setLoading(false)
    }
  }, [hostID, linked, activeTerminal, activeTerminalConnected])

  useResource(`/terminals/${activeTerminal}/cwd`, null, { enabled: active && linked && terminals.some(t => t.id === activeTerminal && t.hostID === hostID), interval: 5000, onData: r => { if (r.path && r.path !== currentPath.current) load(r.path, false) } })
  useEffect(() => {
    if (!active || !linked || !activeTerminal) return
    const moved = e => { if (e.detail.id === activeTerminal && e.detail.hostID === hostID) load(e.detail.path, false) }
    const focus = e => { if (e.detail.hostID === hostID) load() }
    window.addEventListener('webterm-terminal-cwd', moved)
    window.addEventListener('webterm-focus-terminal', focus)
    return () => { window.removeEventListener('webterm-terminal-cwd', moved); window.removeEventListener('webterm-focus-terminal', focus) }
  }, [active, linked, activeTerminal, hostID, load])
  useEffect(() => () => { linkAbort.current?.abort(); linkAbort.current = null }, [hostID, active])

  useEffect(() => {
    if (active) load()
    else setWorking(current => ['reading', 'sizing', 'searching'].includes(current) ? '' : current)
    return () => { requestRef.current?.abort(); requestRef.current = null }
  }, [active, hostID, refreshToken, load])

  useEffect(() => {
    let timer
    const changed = event => {
      if (event.detail.type !== 'reset' && (event.detail.type !== 'files.changed' || event.detail.host_id !== hostID)) return
      directoryCache.current.clear()
      if (active && !working && !dialog && !dirty) { clearTimeout(timer); timer = setTimeout(() => load(), 200) }
    }
    window.addEventListener('webterm-cluster-change', changed)
    return () => { clearTimeout(timer); window.removeEventListener('webterm-cluster-change', changed) }
  }, [active, hostID, load, working, dialog, dirty])

  const { items: visible, pending: filtering } = useListQuery(files, { kind: 'files', resourceKey: `${hostID}:${path}`, search, showHidden, sort, enabled: active, keepWorker: true })
  const fileRows = searchResults || visible
  const virtualFiles = useVirtualWindow(fileRows, { rowHeight: 48, overscan: 8, enabled: active && (!icons || !!searchResults), retainItemsWhileDisabled: true, offset: 45 })
  const virtualIcons = useVirtualWindow(visible, { rowHeight: 174, overscan: 5, enabled: active && icons && !searchResults, retainItemsWhileDisabled: true, grid: true, offset: 12 })
  const allSelected = useMemo(() => visible.length > 0 && visible.every(item => selected.has(item.path)), [visible, selected])
  const clipboardPaths = useMemo(() => new Set(clipboard?.paths || []), [clipboard])
  const crumbs = path === '/' ? [] : path.split('/').filter(Boolean).map((name, index, parts) => ({ name, path: '/' + parts.slice(0, index + 1).join('/') }))

  const toggle = useCallback(value => setSelected(old => { const next = new Set(old); if (next.has(value)) next.delete(value); else next.add(value); return next }), [])
  const selectAll = () => setSelected(allSelected ? new Set() : new Set(visible.map(item => item.path)))

  const perform = useCallback(async (label, action) => {
    if (working) return
    setWorking(label); setError('')
    try { await action() } catch (err) { setError(err.message); toast(err.message, true) }
    finally { setWorking('') }
  }, [working, toast])

  function cutItems(paths) {
    if (!paths.length) return
    setClipboard({ hostID, paths, mode: 'cut' })
    setSelected(new Set())
    toast(`已剪切 ${paths.length} 项，进入目标目录后点击「粘贴」`)
  }
  function copyItems(paths) {
    if (!paths.length) return
    setClipboard({ hostID, paths, mode: 'copy' })
    setSelected(new Set())
    toast(`已复制 ${paths.length} 项，进入目标目录后点击「粘贴」`)
  }
  async function pasteItems() {
    if (!clipboard?.paths.length || clipboard.hostID !== hostID || loading) return
    await perform('moving', async () => {
      const action = clipboard.mode === 'copy' ? 'copy' : 'move'
      const result = await api(`/hosts/${hostID}/files/${action}`, { method: 'POST', body: { paths: clipboard.paths, destination: path } })
      const completed = new Set(result[action === 'copy' ? 'copied' : 'moved'] || [])
      const remaining = clipboard.paths.filter(source => !completed.has(source))
      setClipboard(remaining.length ? { hostID, paths: remaining, mode: clipboard.mode } : null)
      directoryCache.current.clear()
      await load(path)
      const failures = Object.entries(result.errors || {})
      if (failures.length) throw new Error(`已${action === 'copy' ? '复制' : '移动'} ${completed.size} 项，${failures.length} 项失败：${failures[0][1]}`)
      toast(`已${action === 'copy' ? '复制' : '移动'} ${completed.size} 项到 ${path}`)
    })
  }

  const openDialog = useCallback((type, item = null, paths = null) => {
    setError('')
    setNameInput(type === 'rename' ? item.name : '')
    setModeInput(type === 'chmod' ? (item?.mode_octal || '0644') : '0644')
    setUidInput(type === 'chown' && item?.uid != null ? String(item.uid) : '')
    setGidInput(type === 'chown' && item?.gid != null ? String(item.gid) : '')
    setArchiveFormatInput('tar.gz')
    setSizeInfo(null)
    setDialog({ type, item, paths })
  }, [])

  async function submitName(event) {
    event.preventDefault()
    const name = nameInput.trim()
    if (!name || name === '.' || name === '..' || name.includes('/')) { setError('名称不能包含斜杠，也不能为 . 或 ..'); return }
    await perform('saving', async () => {
      if (dialog.type === 'rename') await api(`/hosts/${hostID}/files/rename`, { method: 'PUT', body: { path: dialog.item.path, name } })
      else if (dialog.type === 'folder') await api(`/hosts/${hostID}/files/mkdir`, { method: 'POST', body: { path: remoteJoin(path, name) } })
      else await api(`/hosts/${hostID}/files/create`, { method: 'POST', body: { path: remoteJoin(path, name) } })
      setDialog(null); directoryCache.current.clear(); await load()
      toast(dialog.type === 'rename' ? '重命名完成' : '创建完成')
    })
  }

  async function submitAdvanced(event) {
    event.preventDefault()
    const paths = dialog.paths?.length ? dialog.paths : dialog.item ? [dialog.item.path] : [...selected]
    await perform('processing', async () => {
      if (dialog.type === 'chmod') {
        if (!/^0?[0-7]{3,4}$/.test(modeInput.trim())) throw new Error('权限必须是 0000 到 7777')
        await api(`/hosts/${hostID}/files/chmod`, { method: 'POST', body: { paths, mode: modeInput.trim() } })
      } else if (dialog.type === 'chown') {
        const uid = Number(uidInput); const gid = Number(gidInput)
        if (!Number.isInteger(uid) || uid < 0 || !Number.isInteger(gid) || gid < 0) throw new Error('UID 和 GID 必须是非负整数')
        await api(`/hosts/${hostID}/files/chown`, { method: 'POST', body: { path: paths[0], uid, gid } })
      } else if (dialog.type === 'compress') {
        const result = await api(`/hosts/${hostID}/files/compress`, { method: 'POST', body: { paths, format: archiveFormatInput } })
        setDialog(null); directoryCache.current.clear(); await load()
        toast(`已创建压缩包 ${result.path}`); return
      } else if (dialog.type === 'extract') {
        const result = await api(`/hosts/${hostID}/files/extract`, { method: 'POST', body: { path: paths[0] } })
        setDialog(null); directoryCache.current.clear(); await load()
        toast(`已解压到 ${result.path}`); return
      }
      setDialog(null); directoryCache.current.clear(); await load()
      toast(dialog.type === 'chmod' ? '权限已更新' : '属主已更新')
    })
  }

  async function deleteItems(event) {
    event.preventDefault()
    const targets = dialog.type === 'delete' ? [dialog.item.path] : [...selected]
    await perform('deleting', async () => {
      const result = await api(`/hosts/${hostID}/files/batch-delete`, { method: 'POST', body: { paths: targets } })
      setDialog(null); directoryCache.current.clear(); await load()
      const failures = Object.entries(result.errors || {})
      if (failures.length) throw new Error(`${result.deleted.length} 项已删除，${failures.length} 项失败：${failures[0][1]}`)
      toast(`已删除 ${result.deleted.length} 项`)
    })
  }

  const edit = useCallback(async item => {
    await perform('reading', () => fileRead.run(signal => api(`/hosts/${hostID}/files/${item.size > 1048576 ? 'preview' : 'text'}?path=${encodeURIComponent(item.path)}`, { signal }), result => {
      setContent(result.content)
      setModified(result.modified)
      setDirty(false)
      setDialog({ type: 'edit', item, readonly:result.readonly, truncated:result.truncated })
    }, err => { setError(err.message); toast(err.message, true) }))
  }, [hostID, perform, fileRead.run, toast])

  async function saveText(event) {
    event.preventDefault()
    if (dialog.readonly) return
    await perform('saving', async () => {
      await api(`/hosts/${hostID}/files/text`, { method: 'PUT', body: { path: dialog.item.path, content, modified } })
      setDialog(null); setDirty(false); directoryCache.current.clear(); await load()
      toast('文件已保存')
    })
  }

  const download = useCallback(item => {
    const link = document.createElement('a')
    link.href = `/api/v1/hosts/${hostID}/files/download?path=${encodeURIComponent(item.path)}`
    link.download = item.name; link.click()
  }, [hostID])

  const calcSize = useCallback(async item => {
    await perform('sizing', () => fileRead.run(signal => api(`/hosts/${hostID}/files/size?path=${encodeURIComponent(item.path)}`, { signal }), result => {
      setSizeInfo({ path: result.path, size: result.size })
    }, err => { setError(err.message); toast(err.message, true) }))
  }, [hostID, perform, fileRead.run, toast])

  const openItem = useCallback(item => item.directory ? load(item.path) : edit(item), [load, edit])
  const rowActions = useMemo(() => ({ open: openItem, edit, download, size: calcSize, dialog: openDialog, toggle }), [openItem, edit, download, calcSize, openDialog, toggle])

  async function runSearch(event) {
    event.preventDefault()
    const q = searchInput.trim()
    if (!q) return
    await perform('searching', () => fileRead.run(signal => api(`/hosts/${hostID}/files/search?root=${encodeURIComponent(path)}&q=${encodeURIComponent(q)}`, { signal }), result => {
      setSearchResults(result.items || [])
      if ((result.items || []).length === 0) toast('没有找到匹配的文件', true)
    }, err => { setError(err.message); toast(err.message, true) }))
  }

  function uploadOne(file, overwrite, index, total) {
    return uploadResumable(hostID, remoteJoin(path, file.name), file, overwrite, progress => setUploadProgress(Math.round((index + progress) / total * 100)), uploadAbort.current?.signal)
  }

  async function uploadFiles(items) {
    uploadAbort.current = new AbortController()
    if (!items.length || working) return
    setError('')
    setUploadProgress(0)
    try {
      for (let index = 0; index < items.length; index++) {
        setWorking(`上传 ${index + 1}/${items.length}`)
        const existing = files.some(item => item.name === items[index].name)
        if (existing && !window.confirm(`“${items[index].name}”已存在，确定覆盖？`)) continue
        await uploadOne(items[index], existing, index, items.length)
      }
      directoryCache.current.clear(); await load()
      toast(`已上传 ${items.length} 个文件`)
    } catch (err) { setError(err.message); toast(err.message, true); await load() }
    finally { setWorking(''); setUploadProgress(0) }
  }

  async function upload(event) {
    const items = Array.from(event.target.files || [])
    event.target.value = ''
    await uploadFiles(items)
  }

  return (
    <div className="data-panel file-manager" style={{ display: active ? 'flex' : 'none', minHeight: 520 }}>
      <div className="file-pathbar">
        <button className="icon-btn" title="上级目录" disabled={path === '/' || loading} onClick={() => load(path.split('/').slice(0, -1).join('/') || '/')}><ArrowLeft size={16} /></button>
        <div className="file-crumbs"><button onClick={() => load('/')} title="根目录">/</button>{crumbs.map(item => <button key={item.path} onClick={() => load(item.path)} title={item.path}>{item.name}</button>)}</div>
        <form className="file-address" onSubmit={event => { event.preventDefault(); if (pathInput.startsWith('/')) load(pathInput); else setError('请输入绝对路径') }}>
          <input aria-label="目录路径" value={pathInput} onChange={event => setPathInput(event.target.value)} spellCheck={false} />
          <button className="icon-btn" title="跳转路径" disabled={loading}><ArrowRight size={15} /></button>
        </form>
      </div>
      <div className="file-actions">
        <div className="input-search"><Search size={15} /><input aria-label="过滤当前目录" value={search} onChange={event => setSearch(event.target.value)} placeholder="过滤当前目录" /></div>
        <form className="input-search" style={{ maxWidth: 260 }} onSubmit={runSearch} title="在当前目录递归搜索文件（find -iname）">
          <Search size={15} /><input aria-label="远程搜索文件" value={searchInput} onChange={event => setSearchInput(event.target.value)} placeholder="远程递归搜索…" />
        </form>
        <select aria-label="排序方式" value={sort} onChange={event => setSort(event.target.value)}>
          <option value="name">按名称</option><option value="modified">按修改时间</option><option value="size">按大小</option>
        </select>
        <label className="hidden-toggle"><input type="checkbox" checked={showHidden} onChange={event => setShowHidden(event.target.checked)} /> 显示隐藏文件</label>
        <label className="hidden-toggle"><input type="checkbox" checked={icons} onChange={e=>setIcons(e.target.checked)} />图标视图</label><label className="hidden-toggle"><input type="checkbox" checked={linked} onChange={e=>setLinked(e.target.checked)} />目录联动</label>{linked && <button className="btn sm" disabled={!terminals.some(t=>t.id===activeTerminal&&t.hostID===hostID&&t.status==='connected')} onClick={()=>window.dispatchEvent(new CustomEvent('webterm-send-input',{detail:{ids:[activeTerminal],data:'cd -- '+"'"+path.replaceAll("'","'\"'\"'")+"'\r"}}))}>终端进入当前目录</button>}{linked && linkHint && <small className="hint" title={linkHint}>{linkHint}</small>}<span style={{ flex: 1 }} />
        <button className="icon-btn" title="刷新" disabled={loading || !!working} onClick={() => load()}><RefreshCw className={loading ? 'spin' : ''} size={16} /></button>
        <button className="btn sm" title={clipboard ? `将 ${clipboard.paths.length} 项${clipboard.mode === 'copy' ? '复制' : '移动'}到 ${path}` : '先复制或剪切文件'} onClick={pasteItems} disabled={!clipboard || loading || !!working}><ClipboardPaste size={14} /> 粘贴{clipboard ? ` (${clipboard.paths.length})` : ''}</button>
        <button className="btn sm" onClick={() => openDialog('folder')} disabled={!!working}><FolderPlus size={14} /> 新建目录</button>
        <button className="btn sm" onClick={() => openDialog('file')} disabled={!!working}><Plus size={14} /> 新建文件</button>
        <button className="btn primary sm" onClick={() => uploadRef.current?.click()} disabled={!!working}><Upload size={14} /> 上传</button>
        <input ref={uploadRef} type="file" multiple hidden onChange={upload} />
      </div>
      {selected.size > 0 && (
        <div className="file-selection">
          <span>已选择 {selected.size} 项</span>
          <button className="btn sm" disabled={!!working} onClick={() => copyItems([...selected])}><Copy size={13} /> 复制</button>
          <button className="btn sm" disabled={!!working} onClick={() => cutItems([...selected])}><Scissors size={13} /> 剪切</button>
          <button className="btn sm" disabled={!!working} onClick={() => openDialog('chmod', null, [...selected])}><KeyRound size={13} /> 权限</button>
          <button className="btn sm" disabled={!!working} onClick={() => openDialog('compress', null, [...selected])}><Archive size={13} /> 压缩</button><a className="btn sm" href={'/api/v1/hosts/'+hostID+'/files/download-archive?'+[...selected].map(p=>'path='+encodeURIComponent(p)).join('&')}><Download size={13} />打包下载</a>
          <button className="btn danger sm" disabled={!!working} onClick={() => openDialog('batch-delete')}><Trash2 size={13} /> 删除</button>
          <button className="icon-btn" title="清除选择" onClick={() => setSelected(new Set())}><X size={15} /></button>
        </div>
      )}
      {searchResults && (
        <div className="file-selection" style={{ background: 'var(--accent-2-soft)', color: 'var(--accent-2)' }}>
          <span>搜索到 {searchResults.length} 个结果（双击行内目录可跳转）</span>
          <button className="icon-btn" title="清除搜索结果" onClick={() => setSearchResults(null)}><X size={15} /></button>
        </div>
      )}
      {sizeInfo && (
        <div className="file-selection" style={{ background: 'var(--warn-soft)', color: 'var(--warn)' }}>
          <Ruler size={13} /> <span className="mono">{sizeInfo.path}</span> 实际占用 <strong>{formatBytes(sizeInfo.size)}</strong>
          <button className="icon-btn" title="关闭" onClick={() => setSizeInfo(null)}><X size={15} /></button>
        </div>
      )}
      {error && <div className="file-error">{error}<button className="icon-btn" title="关闭错误" onClick={() => setError('')}><X size={14} /></button></div>}

      {searchResults ? (
        <div ref={virtualFiles.containerRef} className="table-scroll file-table">
          <table>
            <thead><tr><th>名称</th><th>路径</th><th>大小</th><th>修改时间</th></tr></thead>
            <tbody>
              <VirtualSpacer height={virtualFiles.top} colSpan={4} />
              {virtualFiles.items.map(item => <FileSearchRow key={item.path} item={item} onOpen={load} />)}
              <VirtualSpacer height={virtualFiles.bottom} colSpan={4} />
            </tbody>
          </table>
          {searchResults.length === 0 && <div className="table-empty">没有匹配的文件</div>}
        </div>
      ) : (
        <div ref={icons ? virtualIcons.containerRef : virtualFiles.containerRef} className={`table-scroll file-table ${loading ? 'is-loading' : ''} ${dropActive ? 'drop-active' : ''}`}
          onDragEnter={event => { event.preventDefault(); setDropActive(true) }}
          onDragOver={event => event.preventDefault()}
          onDragLeave={event => { if (event.currentTarget === event.target) setDropActive(false) }}
          onDrop={event => { event.preventDefault(); setDropActive(false); uploadFiles(Array.from(event.dataTransfer.files || [])) }}>
          {icons && <div className="file-icon-grid">{virtualIcons.top > 0 && <div style={{ gridColumn: '1 / -1', height: Math.max(0, virtualIcons.top - 10) }} aria-hidden="true" />}{virtualIcons.items.map(item => <FileIconRow key={item.path} item={item} selected={selected.has(item.path)} busy={!!working} actions={rowActions} />)}{virtualIcons.bottom > 0 && <div style={{ gridColumn: '1 / -1', height: Math.max(0, virtualIcons.bottom - 10) }} aria-hidden="true" />}</div>}{!icons && <table>
            <thead><tr>
              <th className="file-check"><input type="checkbox" aria-label="选择全部可见文件" checked={allSelected} onChange={selectAll} /></th>
              <th>名称</th><th>大小</th><th>权限</th><th>属主</th><th>修改时间</th><th>操作</th>
            </tr></thead>
            <tbody>
              <VirtualSpacer height={virtualFiles.top} colSpan={7} />
              {virtualFiles.items.map(item => <FileTableRow key={item.path} item={item} selected={selected.has(item.path)} cut={clipboardPaths.has(item.path)} busy={!!working} actions={rowActions} />)}
              <VirtualSpacer height={virtualFiles.bottom} colSpan={7} />
            </tbody>
          </table>}
          {visible.length === 0 && !loading && !filtering && <div className="table-empty">目录为空 · 可直接拖拽文件到此处上传</div>}
        </div>
      )}

      <div className="file-status">
        <span>{working || (filtering ? '筛选中…' : `${visible.length} 项 · ${path}`)}</span>
        {working.startsWith('上传') && <><progress value={uploadProgress} max="100" /><span>{uploadProgress}%</span><button className="btn sm" onClick={()=>{uploadAbort.current?.abort();toast('上传已暂停，重新选择同一文件可继续')}}>暂停上传</button></>}
      </div>

      {dialog && ['rename', 'folder', 'file', 'delete', 'batch-delete'].includes(dialog.type) && (
        <FileDialog title={dialog.type === 'rename' ? '重命名' : dialog.type === 'folder' ? '新建目录' : dialog.type === 'file' ? '新建文件' : '删除文件'}
          onClose={() => setDialog(null)} onSubmit={dialog.type.includes('delete') ? deleteItems : submitName} busy={!!working}
          action={dialog.type.includes('delete') ? '删除' : '确认'} danger={dialog.type.includes('delete')}>
          {dialog.type.includes('delete')
            ? <p className="confirm-detail">确定删除 {dialog.type === 'batch-delete' ? `${selected.size} 项` : `“${dialog.item.name}”`}？目录内所有文件也会被删除，此操作无法撤销。</p>
            : <label className="file-dialog-label">{dialog.type === 'rename' ? '新名称' : '名称'}<input autoFocus value={nameInput} onChange={event => setNameInput(event.target.value)} maxLength={255} required /></label>}
        </FileDialog>
      )}
      {dialog && ['chmod', 'chown', 'compress', 'extract'].includes(dialog.type) && (
        <FileDialog title={dialog.type === 'chmod' ? '文件权限' : dialog.type === 'chown' ? '文件属主' : dialog.type === 'compress' ? '压缩文件' : '解压文件'}
          onClose={() => setDialog(null)} onSubmit={submitAdvanced} busy={!!working}
          action={dialog.type === 'extract' ? '解压' : dialog.type === 'compress' ? '压缩' : '保存'}>
          {dialog.type === 'chmod' && <div style={{ display: 'grid', gap: 16 }}>
            <label className="file-dialog-label">八进制权限<input value={modeInput} onChange={event => setModeInput(event.target.value)} maxLength="4" pattern="[0-7]{3,4}" required /></label>
            <PermissionMatrix value={modeInput} onChange={setModeInput} />
          </div>}
          {dialog.type === 'chown' && <div className="form-grid">
            <label className="file-dialog-label">用户 UID<input type="number" min="0" required value={uidInput} onChange={event => setUidInput(event.target.value)} /></label>
            <label className="file-dialog-label">用户组 GID<input type="number" min="0" required value={gidInput} onChange={event => setGidInput(event.target.value)} /></label>
          </div>}
          {dialog.type === 'compress' && <label className="file-dialog-label">压缩格式
            <select value={archiveFormatInput} onChange={event => setArchiveFormatInput(event.target.value)}>
              <option value="tar.gz">tar.gz</option><option value="tar">tar</option><option value="zip">ZIP</option>
            </select></label>}
          {dialog.type === 'extract' && <p className="confirm-detail">将“{dialog.item.name}”解压到同名目录。</p>}
        </FileDialog>
      )}
      {dialog?.type === 'edit' && (
        <FileDialog title={`编辑 ${dialog.item.name}`} onClose={() => { if (!dirty || window.confirm('放弃未保存的修改？')) setDialog(null) }}
          onSubmit={dialog.readonly ? e=>{e.preventDefault();setDialog(null)} : saveText} busy={!!working} action={dialog.readonly?'关闭预览':'保存文件'}>
          {dialog.truncated && <p className="hint">大文件只读预览：显示前 1 MB，下载可获取完整内容。</p>}<Suspense fallback={<p className="hint">加载编辑器…</p>}><FileEditor name={dialog.item.name} value={content} readonly={dialog.readonly} onChange={value=>{setContent(value);setDirty(true)}} /></Suspense>
        </FileDialog>
      )}
    </div>
  )
}

export default memo(FileManager)
