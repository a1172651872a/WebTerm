import { formatTime } from './api'

export const AI_USER_TYPES = [
  { id: 'free', name: '免费用户' },
  { id: 'vip', name: 'VIP用户' },
  { id: 'svip', name: 'SVIP用户' },
  { id: 'starlight', name: '星耀用户' },
]

export const membershipID = id => id === 'member' ? 'vip' : AI_USER_TYPES.some(item => item.id === id) ? id : 'free'
export const membershipName = id => AI_USER_TYPES.find(item => item.id === membershipID(id)).name
export const membershipDuration = duration => duration === 'year' ? '1 年' : '永久'
export function membershipValidity(membership) {
  if (Number(membership?.plan_expires_at) > 0) return `${formatTime(membership.plan_expires_at)} 到期`
  return membershipID(membership?.plan_id) === 'free' ? '免费身份' : '永久有效'
}

export const AI_MEMBERSHIP_CHANGED = 'webterm-ai-membership-changed'
