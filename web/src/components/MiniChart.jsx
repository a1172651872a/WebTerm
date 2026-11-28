import { memo, useEffect, useRef } from 'react'
import uPlot from 'uplot'
import 'uplot/dist/uPlot.min.css'

// A single canvas per curve, bounded to the recent 300 samples. Updating data
// and dimensions on one frame keeps metrics from forcing synchronous layouts.
function MiniChart({ values, color = 'var(--accent)', className = 'metric-spark', height, fill = true }) {
  const element = useRef(null)
  const chart = useRef(null)
  const latest = useRef(values)
  latest.current = values

  useEffect(() => {
    const target = element.current
    if (!target) return undefined
    let frame = 0
    let stroke = getComputedStyle(target).color
    const chartHeight = () => Math.max(8, height || target.clientHeight)
    const plot = new uPlot({
      width: Math.max(1, target.clientWidth), height: chartHeight(),
      padding: [2, 0, 2, 0],
      legend: { show: false }, cursor: { show: false }, select: { show: false },
      axes: [{ show: false }, { show: false }],
      scales: { x: { time: false }, y: { range: (_plot, _min, max) => [0, Math.max(100, max || 0)] } },
      series: [{}, { stroke: () => stroke, width: 1.6, points: { show: false }, fill: fill ? plot => {
        const gradient = plot.ctx.createLinearGradient(0, plot.bbox.top, 0, plot.bbox.top + plot.bbox.height)
        gradient.addColorStop(0, stroke.replace(/^rgb\((.*)\)$/, 'rgba($1,0.25)'))
        gradient.addColorStop(1, 'transparent')
        return gradient
      } : undefined }],
    }, [[], []], target)
    chart.current = plot
    const resize = () => {
      cancelAnimationFrame(frame)
      frame = requestAnimationFrame(() => {
        if (target.clientWidth) plot.setSize({ width: target.clientWidth, height: chartHeight() })
      })
    }
    const observer = new ResizeObserver(resize)
    observer.observe(target)
    const themeChanged = () => { stroke = getComputedStyle(target).color; plot.redraw() }
    const themeObserver = new MutationObserver(themeChanged)
    themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme', 'class', 'style'] })
    return () => { cancelAnimationFrame(frame); observer.disconnect(); themeObserver.disconnect(); plot.destroy(); chart.current = null }
  }, [height, fill, color])

  useEffect(() => {
    const frame = requestAnimationFrame(() => {
      const plot = chart.current
      if (!plot) return
      const bounded = latest.current.slice(-300).map(value => Math.max(0, Number(value) || 0))
      const data = bounded.length > 1 ? bounded : [0, 0]
      plot.setData([data.map((_value, index) => index), data])
    })
    return () => cancelAnimationFrame(frame)
  }, [values, height, fill, color])

  return <div ref={element} className={className} style={{ color, height }} aria-hidden="true" />
}

export default memo(MiniChart)
