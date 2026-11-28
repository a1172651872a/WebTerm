import { api, formatTime } from '../api'
import { useApp } from '../store'
import useResource from '../useResource'

export default function ShareSettings() {
  const { toast, askConfirm } = useApp()
  const { data, reload } = useResource('/shares', null, { interval: 10000, onError: e => toast(e.message, true) })
  const items = data?.items || []
  return <section className="ops-card"><h3>会话分享</h3><p className="hint">从终端工具栏生成链接。链接到期或撤销后，观看者连接会自动结束；原终端保持连接。</p><div className="ops-table"><table><thead><tr><th>会话</th><th>权限</th><th>到期时间</th><th>状态</th><th>操作</th></tr></thead><tbody>{items.map(s => <tr key={s.id}><td>{s.session_id}</td><td>{s.writable ? '可输入命令' : '只读观看'}</td><td>{formatTime(s.expires_at)}</td><td>{s.revoked ? '已撤销' : s.expires_at * 1000 <= Date.now() ? '已到期' : '有效'}</td><td><button className="btn danger sm" disabled={s.revoked || s.expires_at * 1000 <= Date.now()} onClick={() => askConfirm({ title: '撤销会话分享', detail: '所有使用此链接的观看者会立即失去访问权限。', action: async () => { await api(`/shares/${s.id}`, { method: 'DELETE' }); await reload() } })}>撤销</button></td></tr>)}</tbody></table></div>{!items.length && <p className="hint">暂无分享链接。</p>}</section>
}
