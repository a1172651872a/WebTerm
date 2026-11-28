import Zmodem from 'zmodem.js'

// Files are sent in bounded chunks. In-memory downloads have an explicit cap;
// larger transfers use the resumable SFTP file manager.
export function createTransfer({ send, ready, control, status }) {
  let session, detection, files = [], disposed = false, terminalChunks = []
  const finish = () => { session = null; detection = null; files = []; control(); if (!disposed) status('') }
  const fail = e => { try { session?.abort() } catch {} finish(); if (!disposed) status(e.message || String(e)) }
  async function upload() {
    const current = session
    try {
      for (const file of files) {
        if (disposed || session !== current) return
        const transfer = await current.send_offer({ name: file.name, size: file.size, mtime: new Date(file.lastModified), files_remaining: files.length })
        if (!transfer) continue
        for (let offset = 0; offset < file.size; offset += 64 * 1024) {
          await ready()
          if (disposed || session !== current) return
          transfer.send(new Uint8Array(await file.slice(offset, offset + 64 * 1024).arrayBuffer()))
          status(`上传 ${file.name} · ${Math.min(100, Math.round((offset + 65536) / Math.max(1, file.size) * 100))}%`)
        }
        await transfer.end()
      }
      await current.close()
    } catch (e) { fail(e) }
  }
  function confirm() {
    if (!detection) return
    session = detection.confirm(); detection = null
    session.on('session_end', finish)
    if (session.type === 'send') { if (files.length) upload(); else status('远端请求上传，请选择文件') }
    else {
      session.on('offer', offer => {
        const details = offer.get_details(), name = String(details.name || 'download').split(/[/\\]/).at(-1).replace(/[:*?"<>|\x00-\x1f]/g, '_') || 'download'
        if (details.size > 64 * 1024 * 1024 || !window.confirm(`接收远端文件：${name}\n大小：${details.size ?? '未知'} 字节\n超过 64 MB 的文件请用文件管理下载。`)) { offer.skip(); status('已跳过文件'); return }
        let received = 0; const parts = []
        offer.accept({ on_input: octets => { received += octets.length; if (received > 64 * 1024 * 1024) { fail(new Error('文件超过 64 MB，请改用 SFTP 下载')); return }; parts.push(new Uint8Array(octets)); status(`下载 ${name} · ${received} 字节`) } }).then(() => {
          if (disposed || received > 64 * 1024 * 1024) return
          const url = URL.createObjectURL(new Blob(parts)), anchor = document.createElement('a'); anchor.href = url; anchor.download = name; anchor.click(); setTimeout(() => URL.revokeObjectURL(url), 1000)
        }).catch(fail)
      })
      session.start()
    }
  }
  const sentry = new Zmodem.Sentry({ sender: octets => { if (!disposed) send(new Uint8Array(octets)) }, to_terminal: octets => terminalChunks.push(new Uint8Array(octets)), on_detect: found => { detection = found; confirm() }, on_retract: () => { detection = null; if (!session) status('') } })
  return {
    consume(bytes) { terminalChunks = []; try { sentry.consume(bytes) } catch (e) { fail(e) }; const output = new Uint8Array(terminalChunks.reduce((n, b) => n + b.length, 0)); let position = 0; for (const b of terminalChunks) { output.set(b, position); position += b.length }; return output },
    select(selected) { files = [...selected]; if (!files.length) return; if (session?.type === 'send') upload(); else if (!session) send(new TextEncoder().encode('rz\r')) },
    abort() { try { session?.abort() } catch {}; finish() },
    dispose() { disposed = true; try { session?.abort() } catch {}; session = null; files = [] },
  }
}
