import React, { createContext, useCallback, useContext, useEffect, useRef, useState } from 'react'
import { api } from './lib/api'
import type {
  CfConfig, EventItem, Group, Health, Instance, Key, Me,
  Options, Task, TgConfig, User,
} from './lib/types'

export interface ToastItem { id: number; msg: string; bad: boolean }

export type ModalKind =
  | 'create' | 'manage' | 'script' | 'password' | 'selfheal' | 'ddns'
  | 'replacement' | 'addkey' | 'cf' | 'tg' | 'user' | 'useredit' | 'changepass'
  | 'confirm' | 'task' | 'os'

export interface ModalState {
  kind: ModalKind
  payload?: Record<string, unknown>
}

interface ConfirmPayload {
  title: string
  message: string
  confirmText?: string
  danger?: boolean
  onConfirm: () => void | Promise<void>
}

const AppContext = createContext<AppValue | null>(null)

export interface AppValue {
  me: Me | null
  theme: 'light' | 'dark'
  toggleTheme: () => void

  route: string
  setRoute: (r: string) => void

  keys: Key[]
  instances: Instance[]
  options: Record<string, Options>
  health: Health[]
  events: EventItem[]
  tasks: Task[]
  users: User[]
  groups: Group[]
  cf: CfConfig | null
  tg: TgConfig | null
  filter: { text: string; status: string }
  instancesLoading: boolean
  accountsLoading: boolean
  tasksLoading: boolean
  eventsLoading: boolean
  usersLoading: boolean
  settingsLoading: boolean

  toasts: ToastItem[]
  pushToast: (msg: string, bad?: boolean) => void

  modal: ModalState | null
  openModal: (kind: ModalKind, payload?: Record<string, unknown>) => void
  closeModal: () => void
  confirm: (p: ConfirmPayload) => void

  boot: () => Promise<void>
  doLogin: (username: string, password: string) => Promise<void>
  doLogout: () => Promise<void>
  changePassword: (oldPassword: string, newPassword: string) => Promise<void>

  loadInstances: (silent?: boolean) => Promise<void>
  loadOptions: (providerId: string, force?: boolean) => Promise<void>
  refresh: (keyId?: string) => Promise<void>
  powerAction: (action: string, id: string) => Promise<void>
  loadAccounts: () => Promise<void>
  loadTasks: () => Promise<void>
  loadEvents: () => Promise<void>
  loadUsers: () => Promise<void>
  loadSettings: () => Promise<void>
}

export function useApp(): AppValue {
  const v = useContext(AppContext)
  if (!v) throw new Error('useApp must be used within AppProvider')
  return v
}

export function AppProvider({ children }: { children: React.ReactNode }) {
  const [me, setMe] = useState<Me | null>(null)
  const [theme, setTheme] = useState<'light' | 'dark'>('dark')
  const [route, setRouteState] = useState('instances')

  const [keys, setKeys] = useState<Key[]>([])
  const [instances, setInstances] = useState<Instance[]>([])
  const [options, setOptions] = useState<Record<string, Options>>({})
  const [health, setHealth] = useState<Health[]>([])
  const [events, setEvents] = useState<EventItem[]>([])
  const [tasks, setTasks] = useState<Task[]>([])
  const [users, setUsers] = useState<User[]>([])
  const [groups, setGroups] = useState<Group[]>([])
  const [cf, setCf] = useState<CfConfig | null>(null)
  const [tg, setTg] = useState<TgConfig | null>(null)
  const [filter, setFilter] = useState({ text: '', status: '' })
  const [instancesLoading, setInstancesLoading] = useState(false)
  const [accountsLoading, setAccountsLoading] = useState(false)
  const [tasksLoading, setTasksLoading] = useState(false)
  const [eventsLoading, setEventsLoading] = useState(false)
  const [usersLoading, setUsersLoading] = useState(false)
  const [settingsLoading, setSettingsLoading] = useState(false)

  const [toasts, setToasts] = useState<ToastItem[]>([])
  const toastId = useRef(0)
  const pushToast = useCallback((msg: string, bad = false) => {
    const id = ++toastId.current
    setToasts((t) => [...t, { id, msg, bad }])
    setTimeout(() => setToasts((t) => t.filter((x) => x.id !== id)), 4500)
  }, [])

  const [modal, setModal] = useState<ModalState | null>(null)

  // 主题：启动同步，避免闪一帧
  useEffect(() => {
    let t: string | null = null
    try { t = localStorage.getItem('vultr-panel-theme') } catch { /* 隐私模式 */ }
    if (t !== 'light' && t !== 'dark') {
      t = window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark'
    }
    setTheme(t as 'light' | 'dark')
  }, [])

  useEffect(() => {
    document.documentElement.dataset.theme = theme
    try { localStorage.setItem('vultr-panel-theme', theme) } catch { /* 隐私模式 */ }
  }, [theme])

  const toggleTheme = useCallback(() => setTheme((t) => (t === 'light' ? 'dark' : 'light')), [])

  const openModal = useCallback((kind: ModalKind, payload?: Record<string, unknown>) => setModal({ kind, payload }), [])
  const closeModal = useCallback(() => setModal(null), [])
  const confirm = useCallback((p: ConfirmPayload) => setModal({ kind: 'confirm', payload: p as unknown as Record<string, unknown> }), [])

  const setRoute = useCallback((r: string) => {
    setRouteState(r)
    if (location.hash !== '#/' + r) location.hash = '#/' + r
  }, [])

  const loadOptions = useCallback(async (providerId: string, force = false) => {
    try {
      const d = await api<Options>('GET', `/api/account/options?provider=${encodeURIComponent(providerId)}${force ? '&force=1' : ''}`)
      setOptions((prev) => ({ ...prev, [providerId]: d }))
    } catch { /* 选项可选：没有账号或接口暂不可用时不影响实例列表 */ }
  }, [])

  const loadInstances = useCallback(async (silent = false) => {
    // silent=true（自动轮询/刷新/电源操作后）只更新数据，不闪骨架屏
    if (!silent) setInstancesLoading(true)
    try {
      const d = await api<{ instances: Instance[] }>('GET', '/api/instances')
      setInstances(d.instances || [])
      const ks = await api<Key[]>('GET', '/api/account/tokens')
      setKeys(ks)
      const providers = [...new Set(ks.map((k) => k.provider || 'vultr'))]
      for (const p of providers) await loadOptions(p)
    } catch (e) { if (!silent) pushToast((e as Error).message, true); return }
    finally { setInstancesLoading(false) }
  }, [loadOptions, pushToast])

  const refresh = useCallback(async (keyId?: string) => {
    pushToast('正在从云厂商拉取实例…')
    try {
      const d = await api<{ results: { ok: boolean; count?: number; error?: string }[] }>('POST', '/api/instances/refresh', keyId ? { keyId } : {})
      const bad = d.results.filter((r) => !r.ok)
      if (bad.length) pushToast(`${bad.length} 个账号拉取失败：${bad[0].error}`, true)
      else pushToast(`已刷新 ${d.results.reduce((n, r) => n + (r.count || 0), 0)} 台实例`)
      await loadInstances(true)
    } catch (e) { pushToast((e as Error).message, true) }
  }, [loadInstances, pushToast])

  const powerAction = useCallback(async (action: string, id: string) => {
    try {
      const d = await api<{ message?: string }>('POST', `/api/instances/${encodeURIComponent(id)}/${action}`)
      pushToast(d.message || '操作成功')
      setTimeout(() => loadInstances(true), 1200)
    } catch (e) { pushToast((e as Error).message, true) }
  }, [loadInstances, pushToast])

  const loadAccounts = useCallback(async () => {
    setAccountsLoading(true)
    try {
      const ks = await api<Key[]>('GET', '/api/account/tokens')
      setKeys(ks)
      setHealth(await api<Health[]>('GET', '/api/account/health'))
    } catch (e) { pushToast((e as Error).message, true) }
    finally { setAccountsLoading(false) }
  }, [pushToast])

  const loadTasks = useCallback(async () => {
    setTasksLoading(true)
    try { setTasks(await api<Task[]>('GET', '/api/tasks')) } catch (e) { pushToast((e as Error).message, true) }
    finally { setTasksLoading(false) }
  }, [pushToast])

  const loadEvents = useCallback(async () => {
    setEventsLoading(true)
    try { setEvents(await api<EventItem[]>('GET', '/api/events?limit=200')) } catch (e) { pushToast((e as Error).message, true) }
    finally { setEventsLoading(false) }
  }, [pushToast])

  const loadUsers = useCallback(async () => {
    setUsersLoading(true)
    try {
      setUsers(await api<User[]>('GET', '/api/users'))
      setGroups(await api<Group[]>('GET', '/api/groups'))
    } catch (e) { pushToast((e as Error).message, true) }
    finally { setUsersLoading(false) }
  }, [pushToast])

  const loadSettings = useCallback(async () => {
    setSettingsLoading(true)
    try {
      const [c, t] = await Promise.all([api<CfConfig>('GET', '/api/cf'), api<TgConfig>('GET', '/api/tg')])
      setCf(c); setTg(t)
    } catch (e) { pushToast((e as Error).message, true) }
    finally { setSettingsLoading(false) }
  }, [pushToast])

  const doLogin = useCallback(async (username: string, password: string) => {
    const m = await api<Me>('POST', '/api/auth/login', { username, password })
    setMe(m)
    setRoute('instances')
  }, [setRoute])

  const doLogout = useCallback(async () => {
    try { await api('POST', '/api/auth/logout') } catch { /* 忽略 */ }
    setMe(null)
    setRoute('login')
  }, [setRoute])

  const changePassword = useCallback(async (oldPassword: string, newPassword: string) => {
    await api('PUT', '/api/auth/password', { oldPassword, newPassword })
    pushToast('密码已修改')
    closeModal()
  }, [pushToast, closeModal])

  const boot = useCallback(async () => {
    try { setMe(await api<Me>('GET', '/api/auth/me')) } catch { setMe(null) }
    if (!me && route !== 'login') setRoute('login')
  }, [me, route, setRoute])

  // 已登录却停在登录页（如收藏夹直达 #/login）：直接回实例页
  useEffect(() => {
    if (me && route === 'login') setRoute('instances')
  }, [me, route, setRoute])

  // 401 全局兜底：会话过期回登录
  useEffect(() => {
    const onUnload = () => {}
    window.addEventListener('unload', onUnload)
    return () => window.removeEventListener('unload', onUnload)
  }, [])

  // 实例页静默轮询
  useEffect(() => {
    const t = setInterval(async () => {
      if (!me || document.hidden || route !== 'instances') return
      const pending = instances.filter((i) => (i.status || '').toLowerCase() === 'pending')
      for (const p of pending.slice(0, 5)) {
        try { await api('GET', `/api/instances/${encodeURIComponent(p.id)}/status`) } catch { /* 忽略 */ }
      }
      await loadInstances(true)
    }, 20000)
    return () => clearInterval(t)
  }, [me, route, instances, loadInstances])

  // 路由变化触发数据加载
  useEffect(() => {
    if (!me) return
    if (route === 'instances') loadInstances()
    else if (route === 'accounts') loadAccounts()
    else if (route === 'tasks') loadTasks()
    else if (route === 'events') loadEvents()
    else if (route === 'users') loadUsers()
    else if (route === 'settings') loadSettings()
  }, [me, route, loadInstances, loadAccounts, loadTasks, loadEvents, loadUsers, loadSettings])

  const value: AppValue = {
    me, theme, toggleTheme,
    route, setRoute,
    keys, instances, options, health, events, tasks, users, groups, cf, tg, filter,
    instancesLoading, accountsLoading, tasksLoading, eventsLoading, usersLoading, settingsLoading,
    toasts, pushToast,
    modal, openModal, closeModal, confirm,
    boot, doLogin, doLogout, changePassword,
    loadInstances, loadOptions, refresh, powerAction, loadAccounts, loadTasks, loadEvents, loadUsers, loadSettings,
  }

  return <AppContext.Provider value={value}>{children}</AppContext.Provider>
}


