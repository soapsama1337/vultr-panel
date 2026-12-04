import React from 'react'
import { useApp } from '../store'
import { Icons } from './icons'

function Svg({ name }: { name: string }) {
  const C = (Icons as Record<string, React.ComponentType<Record<string, unknown>>>)[name]
  if (!C) return null
  return <C size={24} strokeWidth={1.5} color="currentColor" />
}

const NAV: { key: string; label: string; icon: keyof typeof Icons }[] = [
  { key: 'instances', label: '实例', icon: 'Server' },
  { key: 'accounts', label: '账号', icon: 'Key' },
  { key: 'tasks', label: '任务', icon: 'Activity' },
  { key: 'events', label: '事件', icon: 'Bell' },
  { key: 'users', label: '用户', icon: 'User' },
  { key: 'settings', label: '设置', icon: 'Edit' },
]

export function Sidebar() {
  const { me, route, setRoute, theme, toggleTheme, openModal, doLogout } = useApp()
  if (!me) return null
  const isAdmin = me.perms.includes('admin')
  const items = NAV.filter((n) => !isAdmin && (n.key === 'users' || n.key === 'settings') ? false : true)

  return (
    <aside className="sidebar">
      <div className="side-brand">Vultr 面板</div>
      <nav className="side-nav">
        {items.map((n) => {
          const C = Icons[n.icon]
          return (
            <a key={n.key} href={`#/${n.key}`} className={route === n.key ? 'active' : ''}>
              <C size={24} strokeWidth={1.5} color="currentColor" />
              <span>{n.label}</span>
            </a>
          )
        })}
      </nav>
      <div className="side-foot">
        <div className="who">{me.username} <span>· {me.groupName}</span></div>
        <div className="foot-btns">
          <button className="foot-btn" title="切换白天/夜间" onClick={toggleTheme}>
            <Svg name={theme === 'light' ? 'Moon' : 'Sun'} />
          </button>
          <button className="foot-btn" title="修改密码" onClick={() => openModal('changepass')}>
            <Svg name="Key" />
          </button>
          <button className="foot-btn" title="退出登录" onClick={doLogout}>
            <Svg name="Logout" />
          </button>
        </div>
      </div>
    </aside>
  )
}
