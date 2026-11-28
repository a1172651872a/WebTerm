import { api } from './api'

// Persist only the resumable upload identity; file contents stay in the
// user's browser and remote .webterm-upload-* file. Re-selecting the same
// file resumes after transport loss or a page reload.
export async function uploadResumable(hostID, target, file, overwrite, onProgress = () => {}, signal) {
  const forget = key => { try { localStorage.removeItem(key) } catch {} }
  const head = await file.slice(0, 65536).arrayBuffer(), tail = await file.slice(Math.max(0, file.size - 65536)).arrayBuffer()
  const signature = await crypto.subtle.digest('SHA-256', new Uint8Array([...new Uint8Array(head), ...new Uint8Array(tail)]))
  const fingerprint = Array.from(new Uint8Array(signature), n => n.toString(16).padStart(2, '0')).join('')
  const key = `webterm.upload.${hostID}.${target}.${file.size}.${file.lastModified}.${fingerprint}`
  let session, stored
  try { stored = JSON.parse(localStorage.getItem(key) || 'null') } catch { /* stale identity */ }
  if (stored?.id) {
    try { session = await api(`/hosts/${hostID}/files/uploads/${stored.id}`, { signal }) }
    catch (error) { if (error.status !== 404) throw error; forget(key) }
  }
  if (!session) {
    session = await api(`/hosts/${hostID}/files/uploads`, { method: 'POST', body: { path: target, size: file.size, overwrite }, signal })
    try { localStorage.setItem(key, JSON.stringify({ id: session.id, path: target, size: file.size })) } catch {}
  }
  const endpoint = `/hosts/${hostID}/files/uploads/${session.id}`
  let failures = 0
  while (session.offset < file.size) {
    signal?.throwIfAborted()
    const end = Math.min(file.size, session.offset + session.chunk_size)
    try {
      const response = await fetch(`/api/v1${endpoint}`, { method: 'PUT', credentials: 'same-origin', signal, headers: { 'X-WebTerm-Request': '1', 'Content-Type': 'application/octet-stream', 'Upload-Offset': String(session.offset) }, body: file.slice(session.offset, end) })
      const result = await response.json()
      if (!response.ok) throw Object.assign(new Error(result.error?.message || '上传分片失败'), { status: response.status, code: result.error?.code })
      session = result; failures = 0; onProgress(file.size ? session.offset / file.size : 1)
    } catch (error) {
      if (signal?.aborted || ++failures > 4 || [400, 401, 403, 404].includes(error.status)) throw error
      await new Promise(resolve => setTimeout(resolve, Math.min(failures * 1000, 4000)))
      session = await api(endpoint, { signal })
    }
  }
  for (let attempt = 0; !session.completed; attempt++) {
    try { await api(`${endpoint}/complete`, { method: 'POST', signal }); break }
    catch (e) { if (signal?.aborted || attempt >= 3 || [400, 401, 403, 404].includes(e.status)) throw e; session = await api(endpoint, { signal }); await new Promise(r => setTimeout(r, 500)) }
  }
  forget(key); onProgress(1)
}
