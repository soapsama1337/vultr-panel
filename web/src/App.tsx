import React, { useEffect } from 'react'
import { useApp } from './store'
import { Sidebar } from './components/Sidebar'
import { ModalHost } from './modals/Modals'
import { ToastHost } from './components/ui'
import { Login } from './pages/Login'
import { Instances } from './pages/Instances'
import { Accounts } from './pages/Accounts'
import { Tasks } from './pages/Tasks'
import { Events } from './pages/Events'
import { Users } from './pages/Users'
import { Settings } from './pages/Settings'

function parseHash(): string {
  const h = location.hash.replace(/^#\/?/, '')
  return h || 'instances'
}

export default function App() {
  const { me, route, setRoute, boot, toasts } = useApp()

  useEffect(() => {
    boot()
    const onHash = () => setRoute(parseHash())
    window.addEventListener('hashchange', onHash)
    setRoute(parseHash())
    return () => window.removeEventListener('hashchange', onHash)
  }, [])

  if (!me) return <Login />

  const page = (() => {
    switch (route) {
      case 'accounts': return <Accounts />
      case 'tasks': return <Tasks />
      case 'events': return <Events />
      case 'users': return <Users />
      case 'settings': return <Settings />
      default: return <Instances />
    }
  })()

  return (
    <>
      <Sidebar />
      <main className="main">
        <div className="page">{page}</div>
      </main>
      <ModalHost />
      <ToastHost items={toasts} />
    </>
  )
}
