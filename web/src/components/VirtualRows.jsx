import { memo, useEffect, useMemo, useRef, useState } from 'react'
import { virtualRange } from '../listQuery.js'

// Small dependency-free virtual window for the two high-cardinality tables.
// The lists use fixed, compact rows, so keeping only the visible slice avoids
// mounting thousands of React nodes while preserving the existing table and
// keyboard interactions.
export function useVirtualWindow(items, { rowHeight = 48, overscan = 8, threshold = 100, enabled = true, retainItemsWhileDisabled = false, grid = false, minColumnWidth = 145, gap = 10, padding = 12, offset = 0, limit = Infinity } = {}) {
  const containerRef = useRef(null)
  const [scrollTop, setScrollTop] = useState(0)
  const [viewportHeight, setViewportHeight] = useState(520)
  const [columns, setColumns] = useState(1)
  const [measuredRowHeight, setMeasuredRowHeight] = useState(rowHeight)
  const effectiveRowHeight = grid ? rowHeight : measuredRowHeight
  const renderEnabled = enabled || retainItemsWhileDisabled
  const count = Math.min(items.length, limit)
  const virtualized = renderEnabled && count > threshold

  useEffect(() => {
    const element = containerRef.current
    if (!element || !enabled) return undefined
    let frame = 0
    const measure = () => {
      if (grid) return
      const rows = element.querySelectorAll('tbody tr:not(.virtual-spacer)')
      // Boundary rows share half a collapsed border with spacers/header.
      const row = rows[Math.min(1, rows.length - 1)]
      if (!row) return
      const height = row.getBoundingClientRect().height
      if (height > 0) setMeasuredRowHeight(height)
    }
    const update = () => {
      setScrollTop(element.scrollTop)
      setViewportHeight(Math.max(1, element.clientHeight || 520))
      setColumns(grid ? Math.max(1, Math.floor((element.clientWidth - padding * 2 + gap) / (minColumnWidth + gap))) : 1)
    }
    const onScroll = () => {
      if (!frame) frame = requestAnimationFrame(() => { frame = 0; update() })
    }
    const resize = () => { update(); measure() }
    update()
    measure()
    element.addEventListener('scroll', onScroll, { passive: true })
    let observer
    if (typeof ResizeObserver !== 'undefined') {
      observer = new ResizeObserver(resize)
      observer.observe(element)
    }
    const rows = !grid && element.querySelectorAll('tbody tr:not(.virtual-spacer)')
    const row = rows && rows[Math.min(1, rows.length - 1)]
    let rowObserver
    if (row) {
      if (typeof ResizeObserver !== 'undefined') { rowObserver = new ResizeObserver(measure); rowObserver.observe(row) }
    }
    return () => {
      cancelAnimationFrame(frame)
      element.removeEventListener('scroll', onScroll)
      observer?.disconnect()
      rowObserver?.disconnect()
    }
  }, [count, virtualized, enabled, grid, gap, padding, minColumnWidth, rowHeight])

  useEffect(() => {
    const element = containerRef.current
    if (!element || !enabled || !virtualized) return
    const maximum = Math.max(0, Math.ceil(count / columns) * effectiveRowHeight + offset - element.clientHeight)
    if (element.scrollTop > maximum) { element.scrollTop = maximum; setScrollTop(maximum) }
  }, [count, columns, effectiveRowHeight, virtualized, enabled, offset])

  const windowed = useMemo(() => {
    if (!renderEnabled) return { start: 0, end: 0, top: 0, bottom: 0, items: [] }
    if (!virtualized) return { start: 0, end: count, top: 0, bottom: 0, items: items.slice(0, count) }
    const range = virtualRange(count, { rowHeight: effectiveRowHeight, columns, overscan, scrollTop, viewportHeight, offset })
    return {
      ...range,
      items: items.slice(range.start, range.end),
    }
  }, [items, count, renderEnabled, virtualized, effectiveRowHeight, overscan, scrollTop, viewportHeight, columns, offset])

  return { containerRef, ...windowed, virtualized, columns }
}

export const VirtualSpacer = memo(function VirtualSpacer({ height, colSpan }) {
  if (!height) return null
  return <tr className="virtual-spacer" aria-hidden="true"><td colSpan={colSpan} style={{ height, padding: 0, border: 0 }} /></tr>
})
