import { api } from './api'

export function fingerprintConfirmation(host, result, onTrusted) {
  return {
    title: result.changed ? '重新接受 SSH 主机指纹' : '确认 SSH 主机指纹',
    detail: `${host.name} (${host.address}:${host.port})\n${result.changed ? '服务器指纹已变化。确认是重装系统或更换 SSH 密钥，并核对新指纹后再接受。' : '请与服务器上的指纹核对后再信任。'}`,
    previousFingerprint: result.changed ? result.previous_fingerprint : '',
    fingerprint: result.fingerprint,
    fingerprintLabel: result.changed ? '当前服务器的新指纹' : '服务器指纹',
    danger: result.changed,
    actionText: result.changed ? '接受新指纹' : '信任此指纹',
    action: async () => {
      await api(`/hosts/${host.id}/trust`, {
        method: 'POST',
        body: { fingerprint: result.fingerprint, previous_fingerprint: result.previous_fingerprint || '' },
      })
      await onTrusted()
    },
  }
}

export function isHostKeyChanged(message) {
  return /主机指纹与已信任值不符|主机指纹发生变化|host key.*changed/i.test(message || '')
}
