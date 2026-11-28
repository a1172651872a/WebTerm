import { useEffect } from 'react'

// Refresh open AI views at the membership boundary, even without another request.
export default function useMembershipExpiry(membership, refresh, enabled = true) {
  const expiresAt = Number(membership?.plan_expires_at) || 0
  useEffect(() => {
    if (!enabled || !expiresAt) return
    let timer
    const schedule = () => {
      const remaining = expiresAt * 1000 - Date.now() + 500
      if (remaining <= 0) { refresh(); return }
      timer = setTimeout(schedule, Math.min(remaining, 2147483647))
    }
    schedule()
    return () => clearTimeout(timer)
  }, [expiresAt, refresh, enabled])
}
