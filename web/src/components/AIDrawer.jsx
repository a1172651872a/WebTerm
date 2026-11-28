import { Children, isValidElement, lazy, memo, Suspense, useEffect, useRef, useState } from 'react'
import { Bot, Check, Gift, KeyRound, LoaderCircle, MessageCircle, Play, RefreshCw, Send, SquareTerminal, StopCircle, Trash2, X } from 'lucide-react'
import ReactMarkdown from 'react-markdown'
import { useApp } from '../store.jsx'
import { api } from '../api'
import { modelsOf, reasoningChoices, quotaSourceLabel } from '../aiConfig'
import { QuotaDetails } from './AIQuota.jsx'
import useResource from '../useResource'
import { AI_MEMBERSHIP_CHANGED } from '../aiMembership'
import useMembershipExpiry from '../useMembershipExpiry'

const AIPersonalSettings = lazy(() => import('./AIPersonalSettings.jsx'))
const AIRedeem = lazy(() => import('./AIRedeem.jsx'))

let nextMessageID = 0

function selectableProfiles(config) {
  return [
    ...(config.global_profiles || []).map(profile => ({ ...profile, source: 'global' })),
    ...(config.personal_profiles || []).map(profile => ({ ...profile, source: 'personal' })),
  ]
}

function platformModels(profiles) {
  const items = new Map()
  for (const profile of profiles.filter(item => item.source === 'global')) {
    for (const model of modelsOf(profile)) {
      const item = items.get(model.id)
      if (item) item.apiCount++
      else items.set(model.id, { ...model, apiCount: 1 })
    }
  }
  return [...items.values()]
}

async function streamTask(hostID, body, signal, onEvent) {
  const response = await fetch(`/api/v1/hosts/${encodeURIComponent(hostID)}/ai/task`, {
    method: 'POST', credentials: 'same-origin', signal,
    headers: { 'Content-Type': 'application/json', 'X-WebTerm-Request': '1' },
    body: JSON.stringify(body),
  })
  if (!response.ok) {
    const result = await response.json().catch(() => null)
    throw new Error(result?.error?.message || `请求失败 (${response.status})`)
  }
  if (!response.body) throw new Error('浏览器无法接收任务执行进度')
  const reader = response.body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''
  let ended = false
  try {
    while (true) {
      const { value, done } = await reader.read()
      buffer += decoder.decode(value || new Uint8Array(), { stream: !done })
      let newline
      while ((newline = buffer.indexOf('\n')) !== -1) {
        const line = buffer.slice(0, newline).trim()
        buffer = buffer.slice(newline + 1)
        if (!line) continue
        const event = JSON.parse(line)
        onEvent(event)
        if (event.type === 'done' || event.type === 'error') ended = true
      }
      if (done) break
      if (buffer.length > 200000) throw new Error('任务响应过大')
    }
    if (!ended) throw new Error('任务连接中断，请检查已执行的操作')
  } finally {
    if (!ended) await reader.cancel().catch(() => {})
  }
}

function taskHistory(messages) {
  const history = messages.filter(item => (item.role === 'user' || item.role === 'assistant') && item.final !== false).slice(-12).map(item => ({ role: item.role, content: item.text }))
  while (history.length && history.reduce((total, item) => total + item.content.length, 0) > 12000) history.shift()
  return history
}

const toolLabel = name => ({ run_command: '执行命令', list_directory: '查看目录', read_file: '读取文件', write_file: '写入文件', replace_in_file: '修改文件', load_skill: '加载操作指引' }[name] || name)
const completedToolLabel = name => ({ run_command: '已执行命令', list_directory: '已查看目录', read_file: '已读取文件', write_file: '已写入文件', replace_in_file: '已修改文件', load_skill: '已加载操作指引' }[name] || name)

function ToolActivity({ item }) {
  const args = item.arguments || {}
  const target = args.command || args.path || args.name || ''
  const result = item.result
  return (
    <div className={`chat-tool ${result?.error ? 'failed' : ''}`}>
      <div className="chat-tool-head">
        {result?.error ? <X size={14} /> : result ? <Check size={14} /> : <LoaderCircle className="spin" size={14} />}
        <strong>{result && !result.error ? completedToolLabel(item.name) : toolLabel(item.name)}</strong>
        <span>步骤 {item.step}</span>
      </div>
      {target && <code className="chat-tool-target">{target}</code>}
      {result && (
        <details open={Boolean(result.error || result.exit_code || item.name === 'run_command')}>
          <summary>{result.error ? '执行失败' : result.exit_code != null ? `退出码 ${result.exit_code}` : '查看结果'}</summary>
          {result.stdout && <pre>{result.stdout}</pre>}
          {result.stderr && <pre className="command-stderr">{result.stderr}</pre>}
          {!result.stdout && !result.stderr && <pre>{JSON.stringify(result, null, 2).slice(0, 6000)}</pre>}
        </details>
      )}
    </div>
  )
}

function AssistantText({ text, onExecute, commandBusy }) {
  return (
    <ReactMarkdown components={{
      pre({ children }) {
        const code = Children.toArray(children)[0]
        if (!isValidElement(code)) return <pre>{children}</pre>
        const raw = String(code.props.children || '').replace(/\n$/, '')
        const language = /^language-(bash|sh|shell|zsh)$/.test(code.props.className || '')
        return (
          <div className="chat-code">
            <div className="chat-code-head">
              <span>{(code.props.className || '').replace('language-', '') || '代码'}</span>
              {language && <button className="btn sm" type="button" disabled={commandBusy} onClick={() => onExecute(raw)} title="在当前主机执行命令"><Play size={13} /> 执行命令</button>}
            </div>
            <pre><code>{raw}</code></pre>
          </div>
        )
      },
    }}>{text}</ReactMarkdown>
  )
}

function AIDrawer({ open, onClose }) {
  const { user, hostID, hosts, terminalSelection: selection, setAIActivity, aiActivity } = useApp()
  const host = hosts.find(h => h.id === hostID)
  const hostName = host?.name
  const hostAddress = host?.address
  const [messages, setMessages] = useState([])
  const [prompt, setPrompt] = useState('')
  const [mode, setMode] = useState('agent')
  const [showPersonal, setShowPersonal] = useState(false)
  const [showRedeem, setShowRedeem] = useState(false)
  const [membership, setMembership] = useState(null)
  const [includeSelection, setIncludeSelection] = useState(false)
  const [busy, setBusy] = useState(false)
  const [commandBusy, setCommandBusy] = useState(false)

  // 最近一次执行的结局：'ok' | 'error' | 'abort'，用于结束后区分「完成」和「失败」
  const outcome = useRef('')
  const wasRunning = useRef(false)
  // 把运行状态上报到全局：抽屉关掉后，顶栏与终端悬浮卡仍能显示标志
  useEffect(() => {
    const running = busy || commandBusy
    if (running) {
      wasRunning.current = true
      setAIActivity({ phase: 'running', text: busy ? (mode === 'agent' ? '正在执行任务' : '正在回复') : '正在执行命令' })
      return
    }
    // 执行刚结束：成功的留在外部图标上提示一段时间，失败标红，主动中断不打扰
    if (wasRunning.current) {
      wasRunning.current = false
      if (outcome.current === 'ok') setAIActivity({ phase: 'done', text: mode === 'agent' ? '任务已完成' : '回复已完成' })
      else if (outcome.current === 'error') setAIActivity({ phase: 'error', text: '执行失败' })
      else setAIActivity(null)
    }
  }, [busy, commandBusy, mode, setAIActivity])
  // 「完成」标志几秒后自动收起，避免一直挂着
  useEffect(() => {
    if (aiActivity?.phase !== 'done' && aiActivity?.phase !== 'error') return undefined
    const timer = setTimeout(() => setAIActivity(null), 6000)
    return () => clearTimeout(timer)
  }, [aiActivity, setAIActivity])
  // 打开抽屉即视为已查看，收起「完成 / 失败」标志
  useEffect(() => {
    if (open) setAIActivity(current => (current && current.phase !== 'running' ? null : current))
  }, [open, setAIActivity])
  useEffect(() => () => setAIActivity(null), [setAIActivity])
  const [pendingCommand, setPendingCommand] = useState('')
  const [pendingTask, setPendingTask] = useState(null)
  const [model, setModel] = useState('')
  const [profiles, setProfiles] = useState([])
  const [profileID, setProfileID] = useState('')
  const [reasoning, setReasoning] = useState('auto')
  const [source, setSource] = useState('')
  const [savingModels, setLoadingModels] = useState(false)
  const [modelError, setModelError] = useState('')
  const [usage, setUsage] = useState(null)
  const chatAbort = useRef(null)
  const commandAbort = useRef(null)
  const generation = useRef(0)
  const messageBox = useRef(null)
  function applyConfig(config) {
    setMembership(config.membership || null)
    const saved = selectableProfiles(config)
    const active = saved.find(profile => profile.id === config.active_config_id)
    const selected = modelsOf(active).find(item => item.id === config.active_model) || modelsOf(active)[0]
    setProfiles(saved); setSource(config.source)
    setProfileID(active?.id || ''); setModel(selected?.id || '')
    setReasoning(selected?.reasoning_effort || 'auto'); setUsage(config.active_usage || selected?.usage || null)
  }

  const { loading: readingModels, reload: reloadConfig } = useResource('/ai/config', undefined, {
    enabled: open && !savingModels,
    onData: config => {
      setModelError('')
      setMembership(config.membership || null)
      if (!busy && !commandBusy) { applyConfig(config); return }
      const saved = selectableProfiles(config)
      setProfiles(saved)
      const selected = modelsOf(saved.find(item => item.id === profileID)).find(item => item.id === model)
      if (selected) setUsage(selected.usage || null)
    },
    onError: error => setModelError(error.message),
  })
  const loadingModels = savingModels || readingModels
  useMembershipExpiry(membership, reloadConfig, open && !savingModels)
  useEffect(() => {
    if (!open) return
    const refresh = () => reloadConfig()
    window.addEventListener(AI_MEMBERSHIP_CHANGED, refresh)
    return () => window.removeEventListener(AI_MEMBERSHIP_CHANGED, refresh)
  }, [open, reloadConfig])

  useEffect(() => () => { generation.current++; chatAbort.current?.abort(); commandAbort.current?.abort() }, [])

  useEffect(() => {
    if (open && messageBox.current) messageBox.current.scrollTop = messageBox.current.scrollHeight
  }, [messages, busy, commandBusy, open])

  useEffect(() => {
    if (!open || busy || commandBusy) return
    const changed = event => {
      if (event.detail?.type?.startsWith('ai.') || event.detail?.type === 'reset') reloadConfig()
    }
    window.addEventListener('webterm-cluster-change', changed)
    return () => window.removeEventListener('webterm-cluster-change', changed)
  }, [open, busy, commandBusy, reloadConfig])

  function newConversation() {
    cancelPending()
    chatAbort.current?.abort()
    commandAbort.current?.abort()
    generation.current++
    setMessages([]); setPrompt(''); setPendingCommand('')
    setBusy(false); setCommandBusy(false)
  }

  function cancelPending() {
    if (pendingTask) api(`/hosts/${pendingTask.hostID}/ai/task`, { method: 'DELETE', body: { resume_token: pendingTask.token } }).catch(() => {})
    setPendingTask(null); setPendingCommand('')
  }

  function handleTaskEvent(event, epoch, targetID, targetLabel) {
    if (epoch !== generation.current) return
    const data = event.data || {}
    if (event.type === 'assistant') setMessages(old => [...old, { id: ++nextMessageID, role: 'assistant', text: data.text, final: data.final }])
    if (event.type === 'tool_start') setMessages(old => old.some(item => item.role === 'tool' && item.step === data.step)
      ? old.map(item => item.role === 'tool' && item.step === data.step ? { ...item, ...data, result: null } : item)
      : [...old, { id: ++nextMessageID, role: 'tool', ...data }])
    if (event.type === 'tool_result') setMessages(old => old.map(item => item.role === 'tool' && item.step === data.step ? { ...item, result: data.result } : item))
    if (event.type === 'confirmation_required') {
      setPendingCommand(String(data.command || ''))
      setPendingTask({ token: data.resume_token, hostID: targetID, label: targetLabel })
      setMessages(old => [...old, { id: ++nextMessageID, role: 'confirmation', text: `危险命令需要确认：${data.description || '请检查命令后再执行'}。确认后继续原任务，已完成的步骤不会重复。` }])
    }
    if (event.type === 'done') {
      setUsage(data.selection_usage || null)
      setMessages(old => [...old, { id: ++nextMessageID, role: 'task_done', text: data.waiting_for_confirmation ? '任务已暂停 · 等待确认（30 分钟内有效）' : data.tools ? `任务结束 · ${data.rounds} 轮 · ${data.tools} 次工具调用` : '任务结束 · 未调用工具' }])
    }
    if (event.type === 'error') setMessages(old => [...old, { id: ++nextMessageID, role: 'error', text: data.message || '任务执行失败' }])
  }

  async function send(event) {
    event.preventDefault()
    const question = prompt.trim()
    if (!question || busy || commandBusy || loadingModels || !model || (usage && !usage.unlimited && usage.remaining === 0) || (mode === 'agent' && !hostID)) return
    const epoch = generation.current
    const history = taskHistory(messages)
    const controller = new AbortController()
    chatAbort.current = controller
    setMessages(old => [...old, { id: ++nextMessageID, role: 'user', text: question }])
    setPrompt('')
    outcome.current = ''
    setBusy(true)
    try {
      const body = { prompt: question, context: includeSelection ? selection : '', source, model, ...(source === 'personal' ? { profile_id: profileID } : {}), reasoning_effort: reasoning, history }
      if (mode === 'agent') {
        await streamTask(hostID, body, controller.signal, event => handleTaskEvent(event, epoch, hostID, hostName || hostID))
      } else {
        const result = await api('/ai/chat', { method: 'POST', signal: controller.signal, body })
        if (epoch === generation.current) { setUsage(result.selection_usage || null); setMessages(old => [...old, { id: ++nextMessageID, role: 'assistant', text: result.answer }]) }
      }
      outcome.current = 'ok'
    } catch (error) {
      outcome.current = error.name === 'AbortError' ? 'abort' : 'error'
      if (epoch === generation.current) setMessages(old => [...old.map(item => (item.role === 'tool' && !item.result ? { ...item, result: { error: '已中断' } } : item)), { id: ++nextMessageID, role: 'error', text: error.name === 'AbortError' ? (mode === 'agent' ? '已停止任务' : '已停止回复') : error.message }])
    } finally {
      if (epoch === generation.current) await reloadConfig()
      if (epoch === generation.current) setBusy(false)
      if (chatAbort.current === controller) chatAbort.current = null
    }
  }

  async function execute() {
    const command = pendingCommand
    const task = pendingTask
    const targetID = task?.hostID || hostID
    if (!command || !targetID || commandBusy || busy) return
    const epoch = generation.current
    const controller = new AbortController()
    commandAbort.current = controller
    outcome.current = ''
    setCommandBusy(true)
    try {
      if (task) {
        setPendingTask(null); setPendingCommand(''); setBusy(true)
        chatAbort.current = controller
        await streamTask(targetID, { resume_token: task.token, accept: true }, controller.signal, event => handleTaskEvent(event, epoch, targetID, task.label))
        outcome.current = 'ok'
        return
      }
      const check = await api(`/hosts/${hostID}/commands/check`, { method: 'POST', signal: controller.signal, body: { command } })
      let confirmation = ''
      if (check.danger) {
        const detail = `${check.rule?.description || '危险命令'}\n\n${command}\n\n确认在 ${hostName || '当前主机'} 上执行？`
        if (!window.confirm(detail)) return
        confirmation = check.token || ''
      }
      setPendingCommand('')
      const result = await api(`/hosts/${hostID}/commands`, { method: 'POST', signal: controller.signal, body: { command, confirmation } })
      if (epoch === generation.current) setMessages(old => [...old, { id: ++nextMessageID, role: 'result', command, ...result }])
      outcome.current = 'ok'
    } catch (error) {
      outcome.current = error.name === 'AbortError' ? 'abort' : 'error'
      if (epoch === generation.current) setMessages(old => [...old, { id: ++nextMessageID, role: 'error', text: error.name === 'AbortError' ? '命令已停止' : `命令执行失败：${error.message}` }])
    } finally {
      if (epoch === generation.current) { setCommandBusy(false); if (task) setBusy(false) }
      if (commandAbort.current === controller) commandAbort.current = null
      if (chatAbort.current === controller) chatAbort.current = null
    }
  }

  async function chooseService(value) {
    const global = value === 'global'
    const selected = global ? null : profiles.find(item => item.source === 'personal' && item.id === value)
    if ((!global && !selected) || (global ? source === 'global' : source === 'personal' && value === profileID)) return
    setLoadingModels(true)
    setModelError('')
    try {
      const models = platformModels(profiles)
      const result = await api('/ai/config', { method: 'PUT', body: global
        ? { source: 'global', model: models.find(item => item.id === model)?.id || models[0]?.id }
        : { source: 'personal', profile_id: selected.id } })
      applyConfig(result)
    } catch (error) { setModelError(error.message) }
    finally { setLoadingModels(false) }
  }

  async function chooseModel(id) {
    if (id === model) return
    setLoadingModels(true); setModelError('')
    try { applyConfig(await api('/ai/config', { method: 'PUT', body: { source, ...(source === 'personal' ? { profile_id: profileID } : {}), model: id } })) }
    catch (error) { setModelError(error.message) }
    finally { setLoadingModels(false) }
  }

  const choices = reasoningChoices(model)
  const selectedProfile = profiles.find(item => item.id === profileID)
  const globalModels = platformModels(profiles)
  const selectedModels = source === 'personal' ? modelsOf(selectedProfile) : globalModels
  const selectedModel = selectedModels.find(item => item.id === model)
  const hostLabel = hostName ? `${hostName}${hostAddress ? ` (${hostAddress})` : ''}` : '未选择服务器'
  return (
    <div className="drawer-backdrop" style={{ display: open ? 'flex' : 'none' }} aria-hidden={!open} onMouseDown={event => { if (event.target === event.currentTarget) onClose() }}>
      <aside className="ai-drawer" role="dialog" aria-modal="true" aria-label="AI 助手">
        <div className="drawer-head">
          <div className="drawer-title">
            <span className="ai-icon"><Bot size={16} /></span>
            <div>
              <strong>AI 助手</strong>
              {/* 副标题两行并成一行，省出约 18px */}
              <small title={`${source === 'personal' ? '个人 AI 服务' : '管理员提供的 AI 服务'} · 当前服务器 ${hostLabel}`}>
                {source === 'personal' ? '个人 AI 服务' : '管理员服务'} · {hostLabel}
              </small>
            </div>
          </div>
          <div className="drawer-actions">
            <button className="icon-btn" title="清除对话" aria-label="清除对话" disabled={!messages.length && !busy && !commandBusy} onClick={newConversation}><Trash2 size={17} /></button>
            <button className="icon-btn" title="关闭面板" aria-label="关闭面板" onClick={onClose}><X size={17} /></button>
          </div>
        </div>
        <div className="ai-mode-bar" role="group" aria-label="AI 助手功能">
          <button type="button" className={!showPersonal && !showRedeem && mode === 'agent' ? 'selected' : ''} aria-pressed={!showPersonal && !showRedeem && mode === 'agent'} onClick={() => { setShowPersonal(false); setShowRedeem(false); setMode('agent') }} disabled={busy || commandBusy}><Bot size={14} /> 自动任务</button>
          <button type="button" className={!showPersonal && !showRedeem && mode === 'chat' ? 'selected' : ''} aria-pressed={!showPersonal && !showRedeem && mode === 'chat'} onClick={() => { setShowPersonal(false); setShowRedeem(false); setMode('chat') }} disabled={busy || commandBusy}><MessageCircle size={14} /> 问答</button>
          <button type="button" className={showPersonal ? 'selected' : ''} aria-pressed={showPersonal} onClick={() => { setShowPersonal(true); setShowRedeem(false) }} disabled={busy || commandBusy || Boolean(pendingTask)}><KeyRound size={14} /> 自定义 API</button>
          {user.role !== 'admin' && <button type="button" className={showRedeem ? 'selected' : ''} aria-pressed={showRedeem} onClick={() => { setShowPersonal(false); setShowRedeem(true) }} disabled={busy || commandBusy || Boolean(pendingTask)}><Gift size={14} /> 兑换码</button>}
        </div>
        {showPersonal || showRedeem ? <div className="ai-personal-panel">
          <Suspense fallback={<p className="hint">正在加载…</p>}>{showRedeem ? <AIRedeem membership={membership} /> : <AIPersonalSettings enabled={open} onChanged={applyConfig} />}</Suspense>
        </div> : <>
        {/* 三行选择器压成一行：label 缩到极小，服务来源不再独占一行 */}
        <div className="ai-model-bar">
          <label className="ai-profile-select">来源
            <select aria-label="AI 服务来源" title="AI 服务来源" value={source === 'personal' ? profileID : 'global'} onChange={event => chooseService(event.target.value)} disabled={busy || commandBusy || loadingModels}>
              {/* 额度信息在下方的用量区已显示，这里只留来源名，避免窄列被截断 */}
              <option value="global" disabled={!globalModels.length}>平台模型{!globalModels.length ? ' · 暂无可用模型' : ''}</option>
              <optgroup label="个人 API · 不占平台额度">
                {profiles.filter(item => item.source === 'personal').map(item => <option key={item.id} value={item.id}>{item.name}</option>)}
              </optgroup>
            </select>
          </label>
          <label>模型<select aria-label="使用模型" title={model} value={model} onChange={event => chooseModel(event.target.value)} disabled={busy || commandBusy || loadingModels || !selectedModels.length}>
            {!model && <option value="">未配置可用模型</option>}
            {selectedModels.map(item => <option key={item.id} value={item.id}>{item.name ? `${item.name} · ` : ''}{item.id}{item.apiCount > 1 ? ` · ${item.apiCount} 个 API` : ''}</option>)}
          </select></label>
          <label>思考
            <select aria-label="推理强度" title="推理强度" value={reasoning} onChange={event => setReasoning(event.target.value)} disabled={busy || commandBusy || choices.length === 1}>
              {choices.map(([value, label]) => <option key={value} value={value}>{label}</option>)}
            </select>
          </label>
          <button className="icon-btn" title="刷新配置、模型与用量" disabled={loadingModels || busy || commandBusy} onClick={() => reloadConfig()}>{loadingModels ? <LoaderCircle className="spin" size={15} /> : <RefreshCw size={15} />}</button>
        </div>
        {/* 原来这里有三行明细，信息与上方选择器重复，收成一行并可悬停看全 */}
        {selectedModel && <div className="ai-selected-detail"
          title={[
            source === 'personal' ? `个人 API · ${selectedProfile?.name || ''}` : `平台模型 · ${selectedModel.apiCount} 个 API 配置`,
            `${selectedModel.name || '模型'}：${model}`,
            source === 'global' && selectedModel.apiCount > 1 ? '随机选择可用 API，错误或上游额度不足时自动切换。' : '',
            `思考：${choices.find(([value]) => value === reasoning)?.[1] || '自动'} · ${quotaSourceLabel(usage?.source)}`,
          ].filter(Boolean).join('\n')}>
          <strong>{source === 'personal' ? `个人 · ${selectedProfile?.name || ''}` : `平台 · ${selectedModel.apiCount} API`}</strong>
          <span>{selectedModel.name || '模型'}</span>
          <span>思考 {choices.find(([value]) => value === reasoning)?.[1] || '自动'} · {quotaSourceLabel(usage?.source)}</span>
        </div>}
        <QuotaDetails usage={usage} membership={membership} />
        {modelError && <div className="ai-model-error" title={modelError}>{modelError}</div>}
        <div className="chat-messages" ref={messageBox}>
          {messages.length === 0 ? (
            <div className="chat-empty"><Bot size={28} /><h3>{!model ? '添加模型后即可开始' : mode === 'agent' ? '有什么任务需要处理？' : '有什么需要分析？'}</h3>{!model && <button type="button" className="btn" onClick={() => setShowPersonal(true)}><KeyRound size={14} /> 添加自定义 API</button>}</div>
          ) : messages.map(item => item.role === 'tool' ? <ToolActivity key={item.id} item={item} /> : (
            <div className={`chat-bubble ${item.role}`} key={item.id}>
              {item.role === 'assistant' ? <AssistantText text={item.text} commandBusy={commandBusy || busy} onExecute={command => { cancelPending(); setPendingCommand(command) }} />
                : item.role === 'result' ? (<>
                  <div className="command-result-head"><SquareTerminal size={14} /> 执行结果 · 退出码 {item.exit_code}</div>
                  <code className="command-result-command">{item.command}</code>
                  {item.stdout && <pre>{item.stdout}</pre>}
                  {item.stderr && <pre className="command-stderr">{item.stderr}</pre>}
                  {!item.stdout && !item.stderr && <span>命令没有输出</span>}
                  {item.truncated && <small>输出已截断</small>}
                </>) : item.text}
            </div>
          ))}
          {busy && <div className="chat-bubble assistant chat-progress"><LoaderCircle className="spin" size={16} /> {mode === 'agent' ? '正在执行任务' : '正在回复'} <button className="icon-btn" title={mode === 'agent' ? '停止任务' : '停止回复'} onClick={() => chatAbort.current?.abort()}><StopCircle size={16} /></button></div>}
          {commandBusy && !busy && <div className="chat-bubble result chat-progress"><LoaderCircle className="spin" size={16} /> 正在执行命令 <button className="icon-btn" title="停止命令" onClick={() => commandAbort.current?.abort()}><StopCircle size={16} /></button></div>}
        </div>
        <form className="chat-compose" onSubmit={send}>
          {selection && <label className="selection-toggle"><input type="checkbox" checked={includeSelection} onChange={event => setIncludeSelection(event.target.checked)} />附带已选中的终端内容</label>}
          <div className="chat-input-row">
            <textarea value={prompt} onChange={event => setPrompt(event.target.value)} placeholder={mode === 'agent' ? '输入要完成的任务…' : '输入问题或描述异常…'} rows="2"
              onKeyDown={event => { if (event.key === 'Enter' && !event.shiftKey) { event.preventDefault(); send(event) } }} />
            <button className="btn primary square" title={usage && !usage.unlimited && usage.remaining === 0 ? '本月平台额度已用完，可使用个人 API' : '发送'} disabled={busy || commandBusy || loadingModels || !prompt.trim() || !model || (usage && !usage.unlimited && usage.remaining === 0) || (mode === 'agent' && !hostID)}><Send size={16} /></button>
          </div>
        </form>
        </>}
      </aside>
      {pendingCommand && (
        <div className="ai-command-confirm" onMouseDown={event => { if (event.target === event.currentTarget) cancelPending() }}>
          <div className="modal" role="alertdialog" aria-modal="true" aria-label="确认执行命令">
            <div className="modal-head"><h2>在 {pendingTask?.label || hostName || '当前主机'} 执行命令</h2><button className="icon-btn" title="取消" onClick={cancelPending}><X size={17} /></button></div>
            <div className="modal-body"><pre className="command-confirm-text">{pendingCommand}</pre>{pendingTask && <p className="hint">确认后继续原任务；只执行此命令一次，并将结果交给 AI 继续处理后续步骤。取消会停止此任务。</p>}</div>
            <div className="modal-actions">
              <button className="btn ghost" onClick={cancelPending}>取消</button>
              <button className="btn primary" onClick={execute} disabled={!(pendingTask?.hostID || hostID) || commandBusy || busy}><Check size={15} /> {pendingTask ? '确认并继续任务' : '确认执行'}</button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}

export default memo(AIDrawer)
