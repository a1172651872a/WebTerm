export function renameTerminal(session, update) {
  const name = window.prompt('终端标签名称（最多 100 字）', session.name)
  if (name?.trim()) update(session.id, { name: name.trim().slice(0, 100) })
}
export function colorTerminal(session, update, event) {
  event.preventDefault()
  const color = window.prompt('终端标签颜色，例如 #2dd4bf；留空清除颜色', session.color || '#2dd4bf')
  if (color === '' || /^#[0-9a-f]{6}$/i.test(color || '')) update(session.id, { color })
}
export function dragTerminal(id, event) { event.dataTransfer.setData('application/webterm-session', id); event.dataTransfer.effectAllowed = 'move' }
export function dropTerminal(beforeID, reorder, event) { event.preventDefault(); const id = event.dataTransfer.getData('application/webterm-session'); if (id) reorder(id, beforeID) }
