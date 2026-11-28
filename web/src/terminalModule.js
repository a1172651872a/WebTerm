let modulePromise

export function loadTerminal() {
  return modulePromise ||= import('./components/TerminalPane.jsx').catch(error => { modulePromise = null; throw error })
}

export function preloadTerminal() {
  loadTerminal().catch(() => {})
}
