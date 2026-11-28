import { useState } from 'react'
import { Activity, ArrowRight, Folder, LoaderCircle, ShieldCheck, SquareTerminal, Zap } from 'lucide-react'
import { api } from '../api'

export default function Login({ onLogin }) {
  const [username, setUsername] = useState('admin')
  const [password, setPassword] = useState('')
  const [repeat, setRepeat] = useState('')
  const [registering, setRegistering] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [totp, setTOTP] = useState('')
  const [needTOTP, setNeedTOTP] = useState(false)

  async function submit(event) {
    event.preventDefault()
    setBusy(true); setError(''); setNotice('')
    try {
      if (registering) {
        if (password !== repeat) throw new Error('两次输入的密码不一致')
        await api('/auth/register', { method: 'POST', body: { username, password } })
        setRegistering(false); setPassword(''); setRepeat('')
        setNotice('注册成功，请登录')
      } else {
        const response = await api('/auth/login', { method: 'POST', body: { username, password, totp } })
        onLogin(response.user)
      }
    } catch (err) { if (['TOTP_REQUIRED', 'TOTP_INVALID'].includes(err.code)) setNeedTOTP(true); setError(err.message) }
    finally { setBusy(false) }
  }

  return (
    <main className="login-shell">
      <div className="login-hero">
        <div className="login-brand" style={{ marginBottom: 4 }}><span className="brand-mark"><SquareTerminal size={21} strokeWidth={2.4} /></span><span>WebTerm</span></div>
        <h1>安全连接，<em>集中管理</em>，<br />实时监控你的每一台服务器</h1>
        <p>多会话 SSH 终端、SFTP 文件管理、实时系统监控与 AI 运维助手，全部集中在一个自托管工作台中。</p>
        <div className="login-features">
          <div><span className="fi"><SquareTerminal size={17} /></span><span><strong>多会话终端</strong>跨主机终端标签、断线重连与输出回放</span></div>
          <div><span className="fi sky"><Activity size={17} /></span><span><strong>秒级实时监控</strong>CPU / 内存 / Swap / 磁盘 / 网络 SSE 推送</span></div>
          <div><span className="fi violet"><Folder size={17} /></span><span><strong>完整文件管理</strong>上传下载、在线编辑、压缩解压、批量操作</span></div>
          <div><span className="fi"><Zap size={17} /></span><span><strong>快捷命令与 AI</strong>全局/个人命令库，AI 自动执行运维任务</span></div>
        </div>
      </div>
      <div className="login-side">
        <section className="login-card fade-in">
          <h1>{registering ? '创建账户' : '欢迎回来'}</h1>
          <p className="login-sub"><ShieldCheck size={14} /> {registering ? '注册后即可管理自己的服务器' : '登录后继续管理你的服务器'}</p>
          <form onSubmit={submit} className="login-form">
            <label>用户名<input value={username} onChange={e => setUsername(e.target.value)} autoComplete="username" required /></label>
            <label>密码<input type="password" value={password} onChange={e => setPassword(e.target.value)} autoComplete={registering ? 'new-password' : 'current-password'} minLength={registering ? 10 : undefined} required /></label>
            {registering && <label>确认密码<input type="password" value={repeat} onChange={e => setRepeat(e.target.value)} autoComplete="new-password" minLength="10" required /></label>}
            {!registering && needTOTP && <label>认证器验证码或恢复码<input autoComplete="one-time-code" value={totp} maxLength="40" onChange={e => setTOTP(e.target.value.trim())} required /></label>}
            {error && <div className="form-error">{error}</div>}
            {notice && <div className="form-ok">{notice}</div>}
            <button className="btn primary login-button" disabled={busy}>
              {busy ? <LoaderCircle className="spin" size={17} /> : <ArrowRight size={17} />}
              {registering ? '注册账户' : '登录工作台'}
            </button>
          </form>
          <button className="auth-switch" onClick={() => { setRegistering(!registering); setUsername(registering ? 'admin' : ''); setPassword(''); setRepeat(''); setError(''); setNotice('') }}>
            {registering ? '已有账户？直接登录' : '没有账户？立即注册'}
          </button>
        </section>
      </div>
    </main>
  )
}
