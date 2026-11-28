import { useEffect, useState } from 'react'
import TerminalPane from './TerminalPane'
import { api } from '../api'

export default function SharedTerminal() {
  const [session, setSession] = useState(null), [error, setError] = useState('')
  useEffect(() => {
    const id = location.pathname.split('/')[2], token = location.hash.slice(1), c = new AbortController()
    api(`/shares/${id}/join`, { method: 'POST', body: { token }, signal: c.signal }).then(value => setSession({ ...value, shareID: id, shareToken: token, readonly: !value.writable })).catch(e => { if (e.name !== 'AbortError') setError(e.message) })
    return () => c.abort()
  }, [])
  return <main className="shared-terminal"><div className="ops-toolbar"><strong>WebTerm · 共享会话</strong><span className="hint">{session?.readonly ? '只读观看' : '可写会话'}</span></div>{error && <div className="form-error">{error}</div>}{session && <div className="terminal-stack"><TerminalPane session={session} active /></div>}</main>
}
