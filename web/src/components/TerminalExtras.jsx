import { useEffect, useRef, useState } from 'react'
import { api } from '../api'
import useResource from '../useResource'

export default function TerminalExtras({ session, send, preferences, applyPreference, focus }) {
  const [command, setCommand] = useState(''), [suggestions, setSuggestions] = useState([]), [modifier, setModifier] = useState('')
  const field = useRef(null), section = useRef(null)
  const { reload } = useResource(`terminal-completion:${session.id}`, signal => Promise.all([api('/commands/history', { signal }), api('/snippets', { signal })]), { enabled: !session.shareID, immediate: false, onData: ([history, snippets]) => setSuggestions([...new Set([...history.items, ...snippets.items].map(s => s.command))].filter(s => s && !/[\r\n]/.test(s)).slice(0, 300)) })
  useEffect(() => {
    const complete = e => { if (e.detail.id !== session.id) return; reload(); setCommand(e.detail.prefix || ''); section.current.open = true; field.current?.focus() }
    const reset = e => { if (e.detail.id === session.id) setModifier('') }
    window.addEventListener('webterm-terminal-complete', complete); window.addEventListener('webterm-terminal-modifier-reset', reset)
    return () => { window.removeEventListener('webterm-terminal-complete', complete); window.removeEventListener('webterm-terminal-modifier-reset', reset) }
  }, [session.id])
  const press = value => { send.current?.(value); focus() }
  function toggleModifier(value) { const next = modifier === value ? '' : value; setModifier(next); window.dispatchEvent(new CustomEvent('webterm-terminal-modifier', { detail: { id: session.id, modifier: next } })); focus() }
  return <details ref={section} className="terminal-extras" onToggle={e => { if (e.currentTarget.open) reload() }}><summary>补全、键盘与终端外观</summary><div className="ops-toolbar">
    {!session.shareID && <><input ref={field} aria-label="终端命令补全" placeholder="历史与片段补全（Ctrl+Space）" autoComplete="off" list={`commands-${session.id}`} value={command} onChange={e => setCommand(e.target.value)} /><datalist id={`commands-${session.id}`}>{suggestions.filter(s => !command || s.toLowerCase().startsWith(command.toLowerCase())).map(s => <option key={s} value={s} />)}</datalist><button className="btn sm" disabled={!command || session.readonly} onClick={() => press(`\x15${command}`)}>填入终端</button></>}
    <input aria-label="终端字体" placeholder="字体名称" value={preferences.fontFamily || 'Consolas, monospace'} onChange={e => applyPreference({ fontFamily: e.target.value })} />
    <select aria-label="终端行高" value={preferences.lineHeight} onChange={e => applyPreference({ lineHeight: Number(e.target.value) })}>{[1, 1.15, 1.35, 1.5, 1.75, 2].map(v => <option key={v} value={v}>行高 {v}</option>)}</select>
    <select aria-label="终端光标" value={preferences.cursorStyle} onChange={e => applyPreference({ cursorStyle: e.target.value })}>{[['block', '方块'], ['underline', '下划线'], ['bar', '竖线']].map(([id, label]) => <option key={id} value={id}>{label}光标</option>)}</select>
    <label>背景透明度<input aria-label="终端背景透明度" type="range" min="0.3" max="1" step="0.05" value={preferences.opacity ?? 1} onChange={e => applyPreference({ opacity: Number(e.target.value) })} /></label>
  </div><div className="ops-toolbar mobile-terminal-keys">{[['Esc', '\x1b'], ['Tab', '\t'], ['Ctrl+C', '\x03'], ['Ctrl+D', '\x04'], ['Ctrl+L', '\x0c'], ['↑', '\x1b[A'], ['↓', '\x1b[B'], ['←', '\x1b[D'], ['→', '\x1b[C'], ['Home', '\x1b[H'], ['End', '\x1b[F']].map(([name, value]) => <button className="btn sm" key={name} disabled={session.readonly} onClick={() => press(value)}>{name}</button>)}{['ctrl', 'alt'].map(value => <button className={`btn sm ${modifier === value ? 'primary' : ''}`} key={value} disabled={session.readonly} onClick={() => toggleModifier(value)}>{value.toUpperCase()}</button>)}</div></details>
}
