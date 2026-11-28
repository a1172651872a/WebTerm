import Editor, { loader } from '@monaco-editor/react'
import * as monaco from 'monaco-editor'
import EditorWorker from 'monaco-editor/editor/editor.worker.js?worker'
import JSONWorker from 'monaco-editor/language/json/json.worker.js?worker'
import CSSWorker from 'monaco-editor/language/css/css.worker.js?worker'
import HTMLWorker from 'monaco-editor/language/html/html.worker.js?worker'
import TSWorker from 'monaco-editor/language/typescript/ts.worker.js?worker'

self.MonacoEnvironment = { getWorker(_module, label) { if (label === 'json') return new JSONWorker(); if (['css', 'scss', 'less'].includes(label)) return new CSSWorker(); if (['html', 'handlebars', 'razor'].includes(label)) return new HTMLWorker(); if (['typescript', 'javascript'].includes(label)) return new TSWorker(); return new EditorWorker() } }
loader.config({ monaco })

export default function FileEditor({ name, value, onChange, readonly }) {
  const extension = name?.split('.').at(-1)?.toLowerCase(), language = ({ js: 'javascript', jsx: 'javascript', ts: 'typescript', tsx: 'typescript', json: 'json', html: 'html', htm: 'html', css: 'css', scss: 'scss', py: 'python', go: 'go', sh: 'shell', bash: 'shell', php: 'php', lua: 'lua', sql: 'sql', md: 'markdown', yml: 'yaml', yaml: 'yaml', xml: 'xml', conf: 'ini', ini: 'ini', rs: 'rust', java: 'java', c: 'c', h: 'c', cpp: 'cpp', toml: 'ini' })[extension] || 'plaintext'
  return <div style={{ height: 'min(62vh, 650px)', minHeight: 260 }}><Editor value={value} language={language} theme="vs-dark" onChange={value => onChange(value || '')} options={{ readOnly: !!readonly, minimap: { enabled: false }, automaticLayout: true, fontSize: 13, wordWrap: 'on', scrollBeyondLastLine: false, ariaLabel: '文件内容', unicodeHighlight: { ambiguousCharacters: false } }} /></div>
}
