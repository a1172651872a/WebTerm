import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { AppProvider } from './store.jsx'
import App from './App.jsx'
import '@xterm/xterm/css/xterm.css'
import './theme.css'

createRoot(document.getElementById('root')).render(
  <StrictMode>
    <AppProvider>
      <App />
    </AppProvider>
  </StrictMode>,
)
