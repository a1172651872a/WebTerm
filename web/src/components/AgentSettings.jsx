import { useState } from 'react'
import { api, formatTime } from '../api'
import { useApp } from '../store'
import useResource from '../useResource'

export default function AgentSettings() {
  const { hosts, toast } = useApp(), [hostID, setHostID] = useState(hosts[0]?.id || ''), [key, setKey] = useState(null)
  const { data: status } = useResource(`/hosts/${hostID}/agent-status`, null, { enabled: !!hostID, interval: 5000, onError: e => toast(e.message, true) })
  return <section className="ops-card ops-form"><h3>Agent 采集</h3><label>主机<select value={hostID} onChange={e => { setHostID(e.target.value); setKey(null) }}><option value="">选择主机</option>{hosts.map(h => <option key={h.id} value={h.id}>{h.name}</option>)}</select></label><p className="hint">在主机配置里选择 Agent 采集模式。Agent 使用主机独立令牌，采集间隔支持 100 毫秒至 60 秒；不会影响已有终端连接。</p><div className="ops-toolbar"><button className="btn primary" disabled={!hostID} onClick={async () => { try { setKey(await api(`/hosts/${hostID}/agent-key`, { method: 'POST' })); toast('新令牌已生成，旧令牌立即失效') } catch (e) { toast(e.message, true) } }}>生成 / 轮换令牌</button><button className="btn danger" disabled={!hostID} onClick={async () => { try { await api(`/hosts/${hostID}/agent-key`, { method: 'DELETE' }); setKey(null); toast('Agent 令牌已撤销') } catch (e) { toast(e.message, true) } }}>撤销令牌</button><span>{status?.online ? '正在上报' : '尚未上报或已离线'} · {formatTime(status?.at)}</span></div>{key && <><label>令牌（仅本次显示）<input readOnly value={key.token} /></label><label>上报地址<input readOnly value={`${location.origin}/api/v1/agent/v1/hosts/${hostID}/metrics`} /></label><pre className="ops-output">{`把令牌保存到目标主机的 /etc/webterm-agent.token（权限 600）\nwebterm-agent --url '${location.origin}/api/v1/agent/v1/hosts/${hostID}/metrics' --token-file /etc/webterm-agent.token --interval 1s`}</pre></>}{status?.metrics && <details className="ops-details"><summary>最新采样</summary><pre className="ops-output">{JSON.stringify(status.metrics, null, 2)}</pre></details>}</section>
}
