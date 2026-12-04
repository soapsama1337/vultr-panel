'use strict'
// 前端：单页、零依赖、hash 路由。对齐参考项目的页面划分与极简交互规范。

const app = document.getElementById('app')
const modalRoot = document.getElementById('modal-root')
const toastRoot = document.getElementById('toast-root')

const S = {
  me: null,
  keys: [],
  options: null,
  instances: [],
  health: [],
  events: [],
  filter: { text: '', status: '' },
  tasks: [],
  users: [],
  groups: [],
  tg: null,
  cf: null,
  pollTimer: null,
}

// 主题：白天/夜间，刷新后保持。启动时同步设置，避免先闪一帧深色
function initTheme() {
  let t = null
  try { t = localStorage.getItem('vultr-panel-theme') } catch { /* 隐私模式 */ }
  if (t !== 'light' && t !== 'dark') {
    t = window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark'
  }
  document.documentElement.dataset.theme = t
}
function toggleTheme() {
  const next = document.documentElement.dataset.theme === 'light' ? 'dark' : 'light'
  document.documentElement.dataset.theme = next
  try { localStorage.setItem('vultr-panel-theme', next) } catch { /* 隐私模式 */ }
  render()
}
initTheme()

function esc(v) {
  return String(v == null ? '' : v)
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;').replace(/'/g, '&#39;')
}

// 地区 id → 中文名。仅是展示层翻译；机房清单本身来自官方 GET /v2/regions，
// 未覆盖到的新机房会回退显示 API 返回的英文城市/国家，不会消失
const REGION_ZH = {
  ams: '阿姆斯特丹（荷兰）', atl: '亚特兰大（美国）', blr: '班加罗尔（印度）',
  bom: '孟买（印度）', cdg: '巴黎（法国）', del: '德里（印度）',
  dfw: '达拉斯（美国）', ewr: '新泽西（美国）', fra: '法兰克福（德国）',
  hnl: '檀香山（美国）', icn: '首尔（韩国）', itm: '大阪（日本）',
  jnb: '约翰内斯堡（南非）', lax: '洛杉矶（美国）', lhr: '伦敦（英国）',
  mad: '马德里（西班牙）', man: '曼彻斯特（英国）', mel: '墨尔本（澳大利亚）',
  mex: '墨西哥城（墨西哥）', mia: '迈阿密（美国）', mxp: '米兰（意大利）', nrt: '东京（日本）',
  ord: '芝加哥（美国）', sao: '圣保罗（巴西）', scl: '圣地亚哥（智利）',
  sea: '西雅图（美国）', sgp: '新加坡', sjc: '硅谷（美国）',
  sto: '斯德哥尔摩（瑞典）', syd: '悉尼（澳大利亚）', tlv: '特拉维夫（以色列）',
  waw: '华沙（波兰）', yto: '多伦多（加拿大）', zrh: '苏黎世（瑞士）',
}

function regionLabel(id, city, country) {
  if (REGION_ZH[id]) return REGION_ZH[id]
  const fallback = [city, country].filter(Boolean).join(' ')
  return fallback || id || ''
}

const OS_FAMILY_ZH = {
  ubuntu: 'Ubuntu', debian: 'Debian', centos: 'CentOS', rocky: 'Rocky Linux', rockylinux: 'Rocky Linux',
  almalinux: 'AlmaLinux', fedora: 'Fedora', 'fedora-coreos': 'Fedora CoreOS',
  windows: 'Windows', freebsd: 'FreeBSD', openbsd: 'OpenBSD', netbsd: 'NetBSD',
  arch: 'Arch Linux', archlinux: 'Arch Linux', alpine: 'Alpine Linux', alpinelinux: 'Alpine Linux',
  opensuse: 'openSUSE', flatcar: 'Flatcar Container Linux', openshift: 'OpenShift',
  application: '应用镜像', marketplace_app: 'Marketplace 应用',
  backup: '备份', snapshot: '快照', iso: 'ISO', other: '其他',
}

// 这些 family 不能用 os_id 创建实例（快照/备份/ISO/市场应用各有自己的参数）
const NON_OS_FAMILIES = new Set(['backup', 'snapshot', 'iso', 'application', 'marketplace_app'])

function familyLabel(f) { return OS_FAMILY_ZH[f] || (f.charAt(0).toUpperCase() + f.slice(1)) }

// 按发行商分组，组内按名称 A-Z，组间也按名称排序
function osGroups(list, includeNonOS = false) {
  const map = new Map()
  for (const o of list || []) {
    const fam = (o.family || 'other').toLowerCase()
    if (!includeNonOS && NON_OS_FAMILIES.has(fam)) continue
    if (!map.has(fam)) map.set(fam, [])
    map.get(fam).push(o)
  }
  return [...map.keys()].sort((a, b) => familyLabel(a).localeCompare(familyLabel(b)))
    .map((f) => ({ family: f, items: map.get(f).slice().sort((a, b) => String(a.name).localeCompare(String(b.name))) }))
}

function osOptions(list) {
  return osGroups(list).map((g) =>
    `<optgroup label="${esc(familyLabel(g.family))}">${g.items.map((o) => `<option value="${esc(o.id)}">${esc(o.name)}</option>`).join('')}</optgroup>`
  ).join('')
}

const CONTINENT_ZH = {
  Asia: '亚洲', Europe: '欧洲', 'North America': '北美洲',
  'South America': '南美洲', Africa: '非洲',
  // Vultr 官方把澳大利亚单列成 Australia 洲（不是 Oceania），两种都映射以防 API 变动
  Australia: '大洋洲', Oceania: '大洋洲',
}

// 全部机房按大洲分组（融合式下拉在 openCreate 内联渲染）

function toast(msg, bad = false) {
  const el = document.createElement('div')
  el.className = 'toast' + (bad ? ' bad' : '')
  el.textContent = msg
  toastRoot.appendChild(el)
  setTimeout(() => el.remove(), 4500)
}

async function api(method, path, body) {
  let res
  try {
    res = await fetch(path, {
      method,
      headers: body !== undefined ? { 'Content-Type': 'application/json' } : {},
      body: body !== undefined ? JSON.stringify(body) : undefined,
      credentials: 'same-origin',
    })
  } catch (e) { throw new Error('无法连接面板后端：' + e.message) }
  let data = {}
  try { data = await res.json() } catch { /* 空响应 */ }
  if (res.status === 401 && S.me) {
    S.me = null
    location.hash = '#/login'
    render()
  }
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`)
  return data
}

function route() {
  const r = (location.hash || '').replace(/^#\/?/, '').split('/')[0]
  const adminOnly = ['users', 'settings']
  const allowed = ['instances', 'accounts', 'tasks', 'events', 'login']
  if (adminOnly.includes(r) && S.me && S.me.perms.includes('admin')) return r
  return allowed.includes(r) ? r : 'instances'
}

function navigate(r) {
  location.hash = '#/' + r
  render()
}

// Reicon 图标（icons.js 提供 window.REICON，24×24 viewBox / 18px 视觉重量 / 1.5px 描边 / currentColor）
function icon(name, size = 18) {
  const g = (window.REICON || {})[name] || ''
  return `<svg width="${size}" height="${size}" viewBox="0 0 24 24" fill="none" aria-hidden="true">${g}</svg>`
}

function shell(body) {
  const r = route()
  const nav = [
    ['instances', '实例'], ['accounts', '账号'], ['tasks', '任务'], ['events', '事件'],
    ...(S.me && S.me.perms.includes('admin') ? [['users', '用户'], ['settings', '设置']] : []),
  ]
  const NAV_ICON = { instances: 'Server', accounts: 'Key', tasks: 'Activity', events: 'Bell', users: 'User', settings: 'Edit' }
  return `
    <aside class="sidebar">
      <div class="side-brand">Vultr 面板</div>
      <nav class="side-nav">${nav.map(([k, t]) => `<a href="#/${k}" class="${r === k ? 'active' : ''}">${icon(NAV_ICON[k])}<span>${t}</span></a>`).join('')}</nav>
      <div class="side-foot">
        <div class="who">${esc(S.me.username)} <span>· ${esc(S.me.groupName)}</span></div>
        <div class="foot-btns">
          <button class="foot-btn" data-act="theme-toggle" title="切换白天/夜间">${icon(document.documentElement.dataset.theme === 'light' ? 'Moon' : 'Sun')}</button>
          <button class="foot-btn" data-act="change-password" title="修改密码">${icon('Key')}</button>
          <button class="foot-btn" data-act="logout" title="退出登录">${icon('Logout')}</button>
        </div>
      </div>
    </aside>
    <div class="main"><main class="page" id="page-body">${body}</main></div>`
}

// ---------------- 弹窗 ----------------

function openModal(html, onMount) {
  modalRoot._onConfirm = null
  modalRoot.innerHTML = `<div class="overlay" data-act="overlay-close"><div class="modal" data-stop="1">${html}</div></div>`
  document.documentElement.classList.add('modal-open') // 锁背景页面滚动（class + 内联双保险）
  document.body.style.overflow = 'hidden'
  document.documentElement.style.overflow = 'hidden'
  const overlay = modalRoot.querySelector('.overlay')
  overlay.addEventListener('click', (e) => { if (e.target === overlay) closeModal() })
  if (onMount) onMount(modalRoot.querySelector('.modal'))
}
function openModalWide(html, onMount) {
  openModal(html, onMount)
  const m = modalRoot.querySelector('.modal')
  if (m) m.classList.add('wide')
}
function closeModal() {
  modalRoot.innerHTML = ''
  document.documentElement.classList.remove('modal-open')
  document.body.style.overflow = ''
  document.documentElement.style.overflow = ''
}

function confirmDialog({ title, message, confirmText = '确认', danger = false }, onConfirm) {
  openModal(`
    <h2>${esc(title)}</h2>
    <div class="notice ${danger ? 'danger' : ''}">${message}</div>
    <div class="modal-foot">
      <button class="btn" data-act="modal-close">取消</button>
      <button class="btn ${danger ? 'btn-danger' : 'btn-primary'}" data-act="confirm-ok">${esc(confirmText)}</button>
    </div>`)
  modalRoot._onConfirm = onConfirm
}

async function copyText(text) {
  try { await navigator.clipboard.writeText(text); toast('已复制') }
  catch {
    const ta = document.createElement('textarea')
    ta.value = text; document.body.appendChild(ta); ta.select()
    try { document.execCommand('copy'); toast('已复制') } catch { toast('复制失败，请手动选择', true) }
    ta.remove()
  }
}

// ---------------- 登录 ----------------

function renderLogin() {
  app.innerHTML = `
    <div class="login-wrap">
      <div class="login-card">
        <div class="login-brand">Vultr 面板</div>
        <h1>登录</h1>
        <div class="field"><label>用户名</label><input class="input" id="login-user" autocomplete="username" autofocus /></div>
        <div class="field"><label>密码</label><input class="input" id="login-pass" type="password" autocomplete="current-password" /></div>
        <button class="btn btn-primary" data-act="login">登录</button>
      </div>
    </div>`
  const pass = document.getElementById('login-pass')
  if (pass) pass.addEventListener('keydown', (e) => { if (e.key === 'Enter') document.querySelector('[data-act="login"]').click() })
}

async function doLogin() {
  const username = document.getElementById('login-user').value
  const password = document.getElementById('login-pass').value
  try {
    S.me = await api('POST', '/api/auth/login', { username, password })
    location.hash = '#/instances'
    render()
  } catch (e) { toast(e.message, true) }
}

// ---------------- 实例页 ----------------

function statusPill(i) {
  const s = (i.status || '').toLowerCase()
  const p = (i.powerStatus || '').toLowerCase()
  if (s === 'active' && p === 'running') return '<span class="pill ok">运行中</span>'
  if (s === 'pending' || p === 'starting') return '<span class="pill warn">创建中</span>'
  if (p === 'stopped') return '<span class="pill">已关机</span>'
  if (s === 'resizing' || s === 'restoring') return `<span class="pill accent">${esc(s)}</span>`
  return `<span class="pill">${esc(i.powerStatus || i.status || '未知')}</span>`
}

function instanceTable(rows) {
  return `<table><thead><tr>
    <th style="width:24%">实例</th><th>状态</th><th>地区</th><th>套餐</th><th>系统</th><th>公网 IP</th>
    <th style="text-align:right">操作</th>
  </tr></thead><tbody>${rows.map((i) => `
    <tr>
      <td>
        <div class="cell-main">${esc(i.label || i.id)}</div>
        <div class="cell-sub mono">${esc(i.id)}</div>
      </td>
      <td>${statusPill(i)}${i.stale ? '<div class="cell-sub">缓存数据</div>' : ''}</td>
      <td style="white-space:nowrap"><div>${esc(regionLabel(i.region))}</div><div class="cell-sub mono">${esc(i.region)}</div></td>
      <td style="white-space:nowrap"><div>${esc(i.plan)}</div><div class="cell-sub">${esc(i.vcpuCount)} vCPU · ${esc(i.ram)} MB</div></td>
      <td>${esc(i.os)}</td>
      <td class="mono" style="white-space:nowrap">${esc(i.mainIp || '—')}</td>
      <td><div class="row-actions">
        <button class="btn btn-sm" data-act="inst-start" data-id="${esc(i.id)}" title="开机">开机</button>
        <button class="btn btn-sm" data-act="inst-halt" data-id="${esc(i.id)}" title="关机">关机</button>
        <button class="btn btn-sm" data-act="inst-reboot" data-id="${esc(i.id)}" title="重启">重启</button>
        <button class="btn btn-sm" data-act="inst-manage" data-id="${esc(i.id)}">管理</button>
        <button class="btn btn-sm btn-danger" data-act="inst-delete" data-id="${esc(i.id)}">删除</button>
      </div></td>
    </tr>`).join('')}</tbody></table>`
}

function filteredInstances() {
  const f = S.filter || { text: '', status: '' }
  const t = (f.text || '').trim().toLowerCase()
  return S.instances.filter((i) => {
    const running = i.status === 'active' && i.powerStatus === 'running'
    const stopped = i.powerStatus === 'stopped'
    const pending = (i.status || '').toLowerCase() === 'pending'
    if (f.status === 'running' && !running) return false
    if (f.status === 'stopped' && !stopped) return false
    if (f.status === 'pending' && !pending) return false
    if (!t) return true
    return [i.label, i.id, i.mainIp, i.region, regionLabel(i.region), i.plan, i.os, i.keyLabel]
      .join(' ').toLowerCase().includes(t)
  })
}

function monthlyCost() {
  const plans = (S.options && S.options.plans) || []
  const map = new Map(plans.map((p) => [p.id, Number(p.price) || 0]))
  let total = 0, unknown = 0
  for (const i of S.instances) {
    const p = map.get(i.plan)
    if (p == null) unknown++
    else total += p
  }
  return { total, unknown }
}

function statsHtml() {
  const running = S.instances.filter((i) => i.status === 'active' && i.powerStatus === 'running').length
  const { total, unknown } = monthlyCost()
  const stat = (num, label) => `<div class="stat"><div class="stat-num">${esc(num)}</div><div class="stat-label">${esc(label)}</div></div>`
  return `<div class="stats">
    ${stat(S.keys.length, '账号')}
    ${stat(S.instances.length, '实例')}
    ${stat(running, '运行中')}
    ${stat('$' + total.toFixed(2), '预估月费用' + (unknown ? `（${unknown} 台价格未知）` : ''))}
  </div>`
}

function instGroupsHtml(rows) {
  const groups = new Map()
  for (const k of S.keys) groups.set(k.id, { label: k.label, rows: [] })
  for (const i of rows) {
    if (!groups.has(i.keyId)) groups.set(i.keyId, { label: i.keyLabel || '未知账号', rows: [] })
    groups.get(i.keyId).rows.push(i)
  }
  const sections = [...groups.entries()].filter(([, g]) => g.rows.length).map(([kid, g]) => `
    <section class="group">
      <div class="group-head"><h2>${esc(g.label)}</h2><span class="group-count">${g.rows.length} 台</span>
        <button class="btn btn-sm" data-act="refresh-one" data-id="${esc(kid)}">刷新此账号</button></div>
      ${instanceTable(g.rows)}
    </section>`).join('')
  return sections || '<div class="empty">没有匹配的实例</div>'
}

function renderInstGroups() {
  const el = document.getElementById('inst-groups')
  if (el) el.innerHTML = instGroupsHtml(filteredInstances())
}

async function loadInstances(silent = false) {
  try {
    const d = await api('GET', '/api/instances')
    S.instances = d.instances || []
    S.keys = await api('GET', '/api/account/tokens')
    if (!S.options) { try { S.options = await api('GET', '/api/account/options') } catch { /* 价格可选 */ } }
  } catch (e) { if (!silent) toast(e.message, true); return }
  if (route() !== 'instances') return
  const body = document.getElementById('page-body')
  if (!body) return
  const f = S.filter
  body.innerHTML = `
    <div class="page-head">
      <h1>实例</h1>
      <div class="page-actions">
        <button class="btn" data-act="refresh">刷新</button>
        <button class="btn btn-primary" data-act="create-open">新建实例</button>
      </div>
    </div>
    ${S.instances.length ? statsHtml() : ''}
    ${S.keys.length ? `
      <div class="toolbar">
        <input class="input" id="inst-search" placeholder="搜索标签 / IP / 地区 / 套餐 / 系统" value="${esc(f.text)}" />
        <select class="select" id="inst-status">
          <option value="" ${!f.status ? 'selected' : ''}>全部状态</option>
          <option value="running" ${f.status === 'running' ? 'selected' : ''}>运行中</option>
          <option value="stopped" ${f.status === 'stopped' ? 'selected' : ''}>已关机</option>
          <option value="pending" ${f.status === 'pending' ? 'selected' : ''}>创建中</option>
        </select>
      </div>
      <div id="inst-groups"></div>` : '<div class="empty">还没有绑定 Vultr API Key。<br /><br /><a href="#/accounts" class="btn btn-primary">去添加账号</a></div>'}
  `
  if (S.keys.length) {
    renderInstGroups()
    if (!S.instances.length) document.getElementById('inst-groups').innerHTML = '<div class="empty">列表为空，点击「刷新」从 Vultr 拉取实例</div>'
  }
}

async function refresh(keyId) {
  toast('正在从 Vultr 拉取实例…')
  try {
    const d = await api('POST', '/api/instances/refresh', keyId ? { keyId } : {})
    const bad = d.results.filter((r) => !r.ok)
    if (bad.length) toast(`${bad.length} 个账号拉取失败：${bad[0].error}`, true)
    else toast(`已刷新 ${d.results.reduce((n, r) => n + (r.count || 0), 0)} 台实例`)
    await loadInstances(true)
  } catch (e) { toast(e.message, true) }
}

async function powerAction(action, id, label) {
  try {
    const d = await api('POST', `/api/instances/${encodeURIComponent(id)}/${action}`)
    toast(d.message || '操作成功')
    setTimeout(() => loadInstances(true), 1200)
  } catch (e) { toast(e.message, true) }
}

// ---------------- 新建实例弹窗 ----------------

function planOptions(region, all) {
  const list = all ? S.options.plans : S.options.plans.filter((p) => !region || !p.locations.length || p.locations.includes(region))
  return list.map((p) => `<option value="${esc(p.id)}">${esc(p.id)} · ${esc(p.vcpu)} vCPU / ${esc(p.ram)} MB / ${esc(p.disk)} GB · $${esc(p.price)}/月</option>`).join('')
}

async function openCreate() {
  if (!S.keys.length) { toast('请先添加 Vultr API Key', true); return navigate('accounts') }
  try { S.options = await api('GET', '/api/account/options') }
  catch (e) { toast('获取选项失败：' + e.message, true); return }
  creating = false                          // 新开表单时重置连点保护
  openModalWide(`
    <h2>新建实例</h2>
    <div class="grid-2">
      <div class="field"><label>Vultr 账号</label><select class="select" id="f-key">${S.keys.map((k) => `<option value="${esc(k.id)}">${esc(k.label)} · ****${esc(k.tail)}</option>`).join('')}</select></div>
      <div class="field"><label>地区</label>
        <div class="dd" id="f-region-dd">
          <button class="dd-trigger" type="button" data-act="region-dd-toggle"><span id="f-region-label">请选择地区</span></button>
          <input type="hidden" id="f-region" />
          <div class="dd-panel" id="f-region-panel">
            <input class="input dd-search" id="f-region-search" placeholder="搜索：东京 / nrt / 新加坡…" />
            <div class="dd-list" id="f-region-list"></div>
          </div>
        </div></div>
    </div>
    <div class="grid-2">
      <div class="field"><label>套餐</label><select class="select" id="f-plan"></select>
        <label class="check" style="margin-top:8px"><input type="checkbox" id="f-allplans" style="accent-color:var(--accent)" /><span>显示全部套餐</span></label></div>
      <div class="field"><label>系统镜像</label><select class="select" id="f-os">${osOptions(S.options.os)}</select></div>
    </div>
    <div class="grid-2">
      <div class="field"><label>标签</label><input class="input" id="f-label" value="vultr-panel" /></div>
      <div class="field"><label>主机名</label><input class="input" id="f-host" placeholder="留空则由 Vultr 生成" /></div>
    </div>
    <div class="field"><label>开机脚本 / cloud-init user_data</label>
      <textarea class="textarea" id="f-userdata" placeholder="#cloud-config&#10;# 或 #!/bin/bash 脚本，创建时由 cloud-init 执行"></textarea>
    </div>
    <div class="grid-3">
      <label class="check"><input type="checkbox" id="f-savescript" checked /><span>保存此脚本到该实例（重建时自动复用）</span></label>
      <label class="check"><input type="checkbox" id="f-ipv6" checked /><span>启用 IPv6（默认开启）</span></label>
    </div>
    <div class="modal-foot">
      <button class="btn" data-act="modal-close">取消</button>
      <button class="btn btn-primary" data-act="create-submit">创建并等待就绪</button>
    </div>`, (m) => {
    const region = m.querySelector('#f-region')
    const plan = m.querySelector('#f-plan')
    const all = m.querySelector('#f-allplans')
    const redraw = () => {
      plan.innerHTML = planOptions(region.value, all.checked) || '<option value="">该地区无匹配套餐，请勾选「显示全部套餐」</option>'
    }
    redraw()
    all.addEventListener('change', redraw)
    // 融合式地区下拉：trigger + 内嵌搜索 + 分组列表
    const dd = m.querySelector('#f-region-dd')
    const trigger = m.querySelector('[data-act="region-dd-toggle"]')
    const panel = m.querySelector('#f-region-panel')
    const list = m.querySelector('#f-region-list')
    const search = m.querySelector('#f-region-search')
    const labelEl = m.querySelector('#f-region-label')
    const renderList = () => {
      const f = (search.value || '').trim().toLowerCase()
      const groups = new Map()
      for (const r of S.options.regions || []) {
        const label = regionLabel(r.id, r.city, r.country)
        if (f && !`${r.id} ${label} ${r.city || ''} ${r.country || ''}`.toLowerCase().includes(f)) continue
        const c = r.continent || '其他'
        if (!groups.has(c)) groups.set(c, [])
        groups.get(c).push(r)
      }
      list.innerHTML = [...groups.entries()].map(([c, items]) =>
        `<div class="dd-group">${esc(CONTINENT_ZH[c] || c)}</div>` +
        items.map((r) => {
          const lb = regionLabel(r.id, r.city, r.country)
          return `<button class="dd-item" data-id="${esc(r.id)}" data-label="${esc(lb)}">${esc(lb)} · ${esc(r.id)}</button>`
        }).join('')
      ).join('') || '<div class="dd-empty">无匹配地区</div>'
    }
    const openPanel = () => { renderList(); search.value = ''; panel.classList.add('open'); setTimeout(() => search.focus(), 0) }
    const closePanel = () => panel.classList.remove('open')
    trigger.addEventListener('click', (e) => { e.stopPropagation(); panel.classList.contains('open') ? closePanel() : openPanel() })
    list.addEventListener('click', (e) => {
      const btn = e.target.closest('.dd-item')
      if (!btn) return
      region.value = btn.dataset.id
      labelEl.textContent = btn.dataset.label
      closePanel()
      redraw()
    })
    search.addEventListener('input', renderList)
    document.addEventListener('click', (e) => { if (!dd.contains(e.target)) closePanel() })
  })
}

let creating = false
async function submitCreate() {
  if (creating) return                       // 连点保护：请求未结束前直接忽略
  const g = (id) => (document.getElementById(id) || {}).value || ''
  const payload = {
    requestId: (crypto.randomUUID ? crypto.randomUUID() : String(Date.now()) + '-' + Math.random()),
    keyId: g('f-key'), region: g('f-region'), plan: g('f-plan'), os_id: Number(g('f-os')),
    label: g('f-label'), hostname: g('f-host'),
    user_data: document.getElementById('f-userdata').value,
    saveScript: document.getElementById('f-savescript').checked,
    enable_ipv6: document.getElementById('f-ipv6').checked,
  }
  if (!payload.plan) { toast('所选地区没有可用套餐，请勾选「显示全部套餐」', true); return }
  creating = true
  const btn = document.querySelector('[data-act="create-submit"]')
  if (btn) { btn.disabled = true; btn.textContent = '提交中…' }
  try {
    const d = await api('POST', '/api/account/instances', payload)
    closeModal()
    if (d.firewallWarning) toast('防火墙绑定失败（不影响开机）：' + d.firewallWarning, true)
    toast('创建任务已提交')
    navigate('tasks')
    showTask(d.taskId)
  } catch (e) {
    toast(e.message, true)
    creating = false
    if (btn && btn.isConnected) { btn.disabled = false; btn.textContent = '创建并等待就绪' }
  }
}

// ---------------- 实例管理弹窗 ----------------

function openManage(id) {
  const i = S.instances.find((x) => x.id === id)
  if (!i) return toast('实例不在列表中，请先刷新', true)
  const row = (k, v) => `<div class="row-item" style="padding:16px 0"><div class="grow"><div class="meta">${esc(k)}</div><div style="margin-top:4px">${v}</div></div></div>`
  openModalWide(`
    <h2>${esc(i.label || i.id)}</h2>
    <div style="margin-bottom:24px">${statusPill(i)}</div>
    <div class="rows">
      ${row('实例 ID', `<span class="mono">${esc(i.id)}</span>`)}
      ${row('地区', esc(regionLabel(i.region)) + ' · ' + esc(i.region))}
      ${row('套餐', esc(i.plan) + ' · ' + esc(i.vcpuCount) + ' vCPU / ' + esc(i.ram) + ' MB')}
      ${row('系统', esc(i.os))}
      ${row('公网 IP', `<span class="mono">${esc(i.mainIp || '—')}</span>`)}
      ${row('SSH 命令', `<span class="mono">${esc(i.sshCommand || '—')}</span>`)}
    </div>
    <div class="modal-foot" style="justify-content:flex-start;flex-wrap:wrap">
      ${i.sshCommand ? `<button class="btn" data-act="copy" data-text="${esc(i.sshCommand)}">复制 SSH 命令</button>` : ''}
      <button class="btn" data-act="inst-password" data-id="${esc(id)}">初始密码</button>
      <button class="btn" data-act="inst-script" data-id="${esc(id)}">开机脚本</button>
      <button class="btn" data-act="inst-selfheal" data-id="${esc(id)}">自愈设置</button>
      <button class="btn" data-act="inst-ddns" data-id="${esc(id)}">DDNS 设置</button>
      <button class="btn" data-act="inst-rebuild" data-id="${esc(id)}">删机重建</button>
      <button class="btn btn-danger" data-act="inst-delete" data-id="${esc(id)}">删除实例</button>
    </div>`)
}

// ---------------- 脚本 / 密码 / SSH ----------------

async function openScript(id) {
  try {
    const d = await api('GET', `/api/instances/${encodeURIComponent(id)}/script`)
    openModal(`
      <h2>开机脚本</h2>
      <div class="field"><textarea class="textarea" id="s-text" placeholder="#cloud-config">${esc(d.script)}</textarea></div>
      <div class="modal-foot"><button class="btn" data-act="modal-close">取消</button><button class="btn btn-primary" data-act="script-save" data-id="${esc(id)}">保存</button></div>`)
  } catch (e) { toast(e.message, true) }
}

async function openPassword(id) {
  try {
    const d = await api('GET', `/api/instances/${encodeURIComponent(id)}/password`)
    openModal(`
      <h2>初始 root 密码</h2>
      ${d.password
        ? `<div class="notice"><span class="mono" style="font-size:16px">${esc(d.password)}</span></div>
           <div class="modal-foot"><button class="btn" data-act="copy" data-text="${esc(d.password)}">复制密码</button><button class="btn btn-primary" data-act="modal-close">关闭</button></div>`
        : `<div class="empty">${esc(d.note || '未保存初始密码')}</div><div class="modal-foot"><button class="btn" data-act="modal-close">关闭</button></div>`}
    `)
  } catch (e) { toast(e.message, true) }
}

// ---------------- 重建 / 删除 ----------------

function askRebuild(id) {
  const inst = S.instances.find((x) => x.id === id)
  confirmDialog({
    title: '删机重建',
    danger: true,
    confirmText: '删除并重建',
    message: `<strong>这是破坏性操作。</strong>旧实例 ${esc(inst ? inst.label : id)} 会被删除，磁盘数据全部丢失，公网 IP 会更换。<br /><br />
      面板会用相同的地区 / 套餐 / 系统重新创建，并自动带上该实例已保存的开机脚本。旧实例的初始密码不会保留（Vultr 会生成新密码）。`,
  }, async () => {
    closeModal()
    try {
      const d = await api('POST', `/api/instances/${encodeURIComponent(id)}/rebuild`)
      toast('重建任务已提交')
      navigate('tasks')
      showTask(d.taskId)
    } catch (e) { toast(e.message, true) }
  })
}

function askDelete(id) {
  const inst = S.instances.find((x) => x.id === id)
  confirmDialog({
    title: '删除实例',
    danger: true,
    confirmText: '确认删除',
    message: `将永久删除 ${esc(inst ? inst.label : id)} 及其磁盘数据。<br /><br /><strong>只有删除才会停止计费</strong>，关机仍然扣费。删除后请点击「刷新」更新列表。`,
  }, async () => {
    closeModal()
    try {
      const d = await api('DELETE', `/api/instances/${encodeURIComponent(id)}`)
      toast(d.message || '已删除')
      loadInstances(true)
    } catch (e) { toast(e.message, true) }
  })
}

// ---------------- 任务页 ----------------

function taskPill(t) {
  const map = { running: ['accent', '进行中'], done: ['ok', '完成'], failed: ['bad', '失败'] }
  const [c, s] = map[t.state] || ['', t.state]
  return `<span class="pill ${c}">${s}</span>`
}

async function loadTasks() {
  try { S.tasks = await api('GET', '/api/tasks') } catch (e) { toast(e.message, true); return }
  if (route() !== 'tasks') return
  const body = document.getElementById('page-body')
  if (!body) return
  body.innerHTML = `
    <div class="page-head"><h1>任务</h1><div class="page-actions"><button class="btn" data-act="tasks-refresh">刷新</button></div></div>
    ${S.tasks.length ? `<div class="rows">${S.tasks.map((t) => `
      <div class="row-item">
        <div class="grow"><div class="title">${esc(t.label)}</div>
          <div class="meta">${new Date(t.createdAt).toLocaleString()} · ${esc(t.id)}</div></div>
        ${taskPill(t)}
        <div class="row-actions"><button class="btn btn-sm" data-act="task-detail" data-id="${esc(t.id)}">查看</button></div>
      </div>`).join('')}</div>` : '<div class="empty">暂无任务</div>'}`
}

let taskPoll = null
async function showTask(id) {
  clearInterval(taskPoll)
  const draw = async () => {
    let t
    try { t = await api('GET', `/api/tasks/${encodeURIComponent(id)}`) } catch (e) { toast(e.message, true); return }
    if (!modalRoot.querySelector('.modal')) return
    const steps = t.steps.map((s) => `
      <li><span class="step-dot ${s.status === 'ok' ? 'ok' : s.status === 'running' ? 'running' : s.status === 'fail' ? 'fail' : ''}"></span>
      <div><div>${esc(s.label)}</div>${s.detail ? `<div class="step-detail mono">${esc(s.detail)}</div>` : ''}</div></li>`).join('')
    modalRoot.querySelector('.modal').innerHTML = `
      <h2>${esc(t.label)}</h2>
      <div style="margin-bottom:24px">${taskPill(t)}</div>
      ${t.error ? `<div class="notice danger">${esc(t.error)}</div>` : ''}
      <ul class="steps">${steps}</ul>
      ${t.ip ? `<div class="notice" style="margin-top:24px"><strong>公网 IP</strong> <span class="mono">${esc(t.ip)}</span><br /><strong>SSH</strong> <span class="mono">${esc(t.sshCommand)}</span></div>` : ''}
      <div class="modal-foot">
        ${t.sshCommand ? `<button class="btn" data-act="copy" data-text="${esc(t.sshCommand)}">复制 SSH 命令</button>` : ''}
        <button class="btn" data-act="modal-close">关闭</button>
      </div>`
    if (t.state !== 'running') clearInterval(taskPoll)
    loadTasks()
  }
  openModal('<h2>任务详情</h2><div class="empty">加载中…</div>')
  await draw()
  taskPoll = setInterval(draw, 2000)
}

// ---------------- 账号页 ----------------

function healthPill(h) {
  if (!h) return '<span class="pill">未检测</span>'
  if (h.verdict === '可用') return `<span class="pill ok">可用 · $${esc(h.available.toFixed(2))}</span>`
  const cls = h.verdict === '检测失败' ? 'warn' : 'bad'
  return `<span class="pill ${cls}">${esc(h.verdict || '异常')}</span>`
}

function keyLabel(kid) { const k = S.keys.find((x) => x.id === kid); return k ? k.label : kid }

async function loadAccounts() {
  try {
    S.keys = await api('GET', '/api/account/tokens')
    S.health = await api('GET', '/api/account/health')
  } catch (e) { toast(e.message, true) }
  if (route() !== 'accounts') return
  const body = document.getElementById('page-body')
  if (!body) return
  const hmap = new Map(S.health.map((h) => [h.keyId, h]))

  body.innerHTML = `
    <div class="page-head"><h1>账号状态</h1><div class="page-actions"><button class="btn" data-act="health-refresh">检测全部</button><button class="btn btn-primary" data-act="key-add-open">添加 API Key</button></div></div>
    <div class="notice">调用 API 前需把面板出口 IP 加进 Vultr 后台的 API Access Control，否则会全部 401。</div>
    <div class="rows">${S.keys.map((k) => {
      const h = hmap.get(k.id)
      const promo = k.promoExpireAt ? `<div class="meta">赠金到期：${new Date(k.promoExpireAt).toLocaleDateString()}${promoDaysLeft(k.promoExpireAt) !== null ? `（剩 ${promoDaysLeft(k.promoExpireAt)} 天）` : ''}</div>` : ''
      const promoAmt = k.promoTotal > 0 ? `<div class="meta">预估赠金剩余 $${(k.promoTotal - k.promoSpent).toFixed(2)} / $${k.promoTotal.toFixed(2)}（按实例月费自估）</div>` : ''
      return `<div class="row-item">
        <div class="grow"><div class="title">${esc(k.label)} ${k.invalidated ? '<span class="pill bad">已作废</span>' : ''}</div>
          <div class="meta mono">****${esc(k.tail)} · ${esc(k.id)}</div>
          ${k.pendingReplace ? '<div class="meta" style="color:var(--warn)">账号不可用，实例配置已保存本地——配置替代 Token 后自动迁移</div>' : ''}
          ${h ? `<div class="meta">${esc(h.reason || '')}${h.ok ? ' · balance ' + esc(h.balance) + ' · 未出账 ' + esc(h.pendingCharges) : ''}</div>` : ''}
          ${h && h.canProvision === false ? '<div class="meta" style="color:var(--danger)">该账号不能创建实例</div>' : ''}
          ${k.hasReplacement ? '<div class="meta">替代 Token：已配置（赠金耗尽 / 过期 / API 失效时实例自动迁移过去）</div>' : ''}
          ${promo}${promoAmt}</div>
        ${healthPill(h)}
        <div class="row-actions">
          <button class="btn btn-sm" data-act="key-check" data-id="${esc(k.id)}">检测</button>
          <button class="btn btn-sm" data-act="key-promo" data-id="${esc(k.id)}">赠金登记</button>
          ${k.hasReplacement ? `<button class="btn btn-sm btn-danger" data-act="key-replace-now" data-id="${esc(k.id)}">立即迁移</button>` : `<button class="btn btn-sm" data-act="key-repl-open" data-id="${esc(k.id)}">替代 Token</button>`}
          <button class="btn btn-sm btn-danger" data-act="key-delete" data-id="${esc(k.id)}">移除</button>
        </div>
      </div>` }).join('') || '<div class="empty">还没有绑定 API Key</div>'}</div>

    <div class="page-head" style="margin-top:64px"><h1>替代 Token（故障迁移）</h1></div>
    <div class="notice">为账号配置替代 Token 后，监测循环发现原账号不可用（赠金消耗完 / 赠金过期 / 401 / 网络失败）时会立即把其实例按原配置（地区/套餐/镜像/开机脚本）全部迁移到替代账号，创建成功并删旧实例后原 Token 自动作废。替代 Token 可指向另一个 Vultr 账号或同一个账号的新 Key。</div>`
}

// ---------------- 设置页（全局：Cloudflare 凭证 / Telegram 通知，仅管理员） ----------------

async function loadSettings() {
  try {
    const [cf, tg] = await Promise.all([
      api('GET', '/api/cf'),
      api('GET', '/api/tg'),
    ])
    S.cf = cf
    S.tg = tg
  } catch (e) { toast(e.message, true); return }
  if (route() !== 'settings') return
  const body = document.getElementById('page-body')
  if (!body) return
  const cf = S.cf || {}
  const t = S.tg || {}
  body.innerHTML = `
    <div class="page-head"><h1>全局设置</h1></div>
    <div class="notice">Cloudflare 凭证与 Telegram 通知是全局配置：所有实例的 DDNS 共用同一份 Cloudflare 凭证，通知配置全局生效。</div>

    <div class="page-head" style="margin-top:64px"><h1>Cloudflare（DDNS）</h1>
      <div class="page-actions"><button class="btn btn-primary" data-act="cf-save">保存凭证</button></div></div>
    <div class="rows"><div class="row-item">
      <div class="grow">
        <div class="title">${cf.configured ? `<span class="pill ok">已配置</span>` : '<span class="pill">未配置</span>'}</div>
        <div class="meta">邮箱：${cf.email ? esc(cf.email) : '未设置'} · API Key：${cf.configured ? '已配置（******）' : '未配置'}</div>
        <div class="meta">实例 DDNS 在「实例 → 管理 → DDNS 设置」里配置 Zone / 主机名 / TTL，凭证在此统一管理</div>
      </div>
      <div class="row-actions">
        <button class="btn btn-sm" data-act="cf-edit">编辑凭证</button>
        <button class="btn btn-sm" data-act="cf-zones">载入 Zone</button>
      </div>
    </div></div>

    <div class="page-head" style="margin-top:64px"><h1>Telegram 通知</h1>
      <div class="page-actions"><button class="btn btn-primary" data-act="tg-save">保存</button></div></div>
    <div class="rows"><div class="row-item">
      <div class="grow">
        <div class="title">${t.enabled ? `<span class="pill ok">已启用</span>` : '<span class="pill">未启用</span>'}</div>
        <div class="meta">Bot Token：${t.configured ? '已配置（******）' : '未配置'} · Chat ID：${esc(t.chatId || '未设置')}</div>
        <div class="meta">额度告警阈值 $${esc(t.lowCredit ?? 10)} · 赠金到期前 ${esc(t.expireWarnDays ?? 3)} 天告警 · 赠金剩 ${esc(t.promoRemainPercent ?? 10)}% 或还能撑 ${esc(t.promoRunwayDays ?? 5)} 天告警</div>
        <div class="meta">告警内容：账号可用额度不足 / 赠金即将过期（需在账号页为各账号登记赠金过期时间）</div>
      </div>
      <div class="row-actions">
        <button class="btn btn-sm" data-act="tg-edit">编辑</button>
      </div>
    </div></div>`
}

function openCFModal() {
  const cf = S.cf || {}
  openModalWide(`
    <h2>Cloudflare 凭证（全局）</h2>
    <div class="grid-2">
      <div class="field"><label>Cloudflare 邮箱</label><input class="input" id="c-email" value="${esc(cf.email || '')}" placeholder="Global API Key 模式必填；Token 模式可留空" /></div>
      <div class="field"><label>API Key / Token</label><input class="input" id="c-key" type="password" value="" placeholder="${cf.configured ? '已配置（******），留空不修改' : 'Global API Key 或 scoped Token（Edit zone DNS 权限）'}" /></div>
    </div>
    <div class="hint">邮箱 + Global API Key，或直接填 scoped Token（Edit zone DNS 权限）。留空保存 = 保留原值；两个都留空则不提交凭证。</div>
    <div class="modal-foot"><button class="btn" data-act="modal-close">取消</button><button class="btn btn-primary" data-act="cf-modal-save">保存</button></div>`)
}

async function saveCFModal() {
  const email = document.getElementById('c-email').value.trim()
  const apiKey = document.getElementById('c-key').value
  if (!email && !apiKey) { toast('邮箱或 Key 至少填一项（留空 = 保留原值）', true); return }
  try {
    S.cf = await api('PUT', '/api/cf', { email, apiKey })
    toast('Cloudflare 凭证已保存')
    closeModal()
    loadSettings()
  } catch (e) { toast(e.message, true) }
}

async function saveTGModal() {
  const payload = {
    enabled: document.getElementById('t-enabled').checked,
    chatId: document.getElementById('t-chat').value.trim(),
    lowCredit: Number(document.getElementById('t-low').value || 10),
    expireWarnDays: Number(document.getElementById('t-days').value || 3),
    promoRemainPercent: Number(document.getElementById('t-pct').value || 10),
    promoRunwayDays: Number(document.getElementById('t-runway').value || 5),
    botToken: document.getElementById('t-token').value,
  }
  try {
    S.tg = await api('PUT', '/api/tg', payload)
    toast('已保存')
    closeModal()
    loadSettings()
  } catch (e) { toast(e.message, true) }
}

// 赠金剩余天数（null = 未登记 / 已过期由调用方显示）
function promoDaysLeft(expireAt) {
  if (!expireAt) return null
  const days = Math.ceil((expireAt - Date.now()) / 86400000)
  return days < 0 ? 0 : days
}

async function addKey() {
  const label = document.getElementById('k-label').value
  const key = document.getElementById('k-key').value
  if (!key.trim()) { toast('请填写 API Key', true); return }
  const promoInput = document.getElementById('k-promo')
  let promoExpireAt = 0
  if (promoInput && promoInput.value) {
    const d = new Date(promoInput.value)
    if (!isNaN(d.getTime())) promoExpireAt = d.getTime()
  }
  const promoTotal = Number(document.getElementById('k-total').value || 0)
  try {
    await api('POST', '/api/account/tokens', { label, apiKey: key, promoExpireAt, promoTotal })
    toast('已添加')
    loadAccounts()
  } catch (e) { toast(e.message, true) }
}

function openAddKeyModal() {
  openModal(`
    <h2>添加 API Key</h2>
    <div class="grid-2">
      <div class="field"><label>名称</label><input class="input" id="k-label" placeholder="例如：主账号 / 备用账号" /></div>
      <div class="field"><label>API Key</label><input class="input" id="k-key" type="password" placeholder="粘贴完整 Key" /></div>
    </div>
    <div class="grid-2">
      <div class="field"><label>赠金到期时间（可选）</label><input class="input" id="k-promo" type="date" />
        <div class="hint">Vultr API 不返回赠金过期日。试用赠金一般 30 天、匹配赠金 12 个月；到期后实例按真钱计费，务必登记以便提前告警</div></div>
      <div class="field"><label>赠金总额（美元，可选）</label><input class="input" id="k-total" type="number" step="0.01" placeholder="如试用赠金 100" />
        <div class="hint">配合实例月费自估剩余赠金（Vultr API 不返回赠金余额）</div></div>
    </div>
    <div class="modal-foot"><button class="btn" data-act="modal-close">取消</button><button class="btn btn-primary" data-act="key-add">添加</button></div>`)
  document.getElementById('k-key')?.focus()
}

// ---------------- 赠金到期编辑 ----------------

async function openPromoModal(keyId) {
  const k = S.keys.find((x) => x.id === keyId)
  if (!k) return
  openModal(`
    <h2>赠金登记 · ${esc(k.label)}</h2>
    <div class="grid-2">
      <div class="field"><label>到期日期（留空清除登记）</label><input class="input" id="p-date" type="date" value="${k.promoExpireAt ? new Date(k.promoExpireAt).toISOString().slice(0, 10) : ''}" /></div>
      <div class="field"><label>赠金总额（美元）</label><input class="input" id="p-total" type="number" step="0.01" value="${k.promoTotal > 0 ? k.promoTotal : ''}" placeholder="如试用赠金 100" /></div>
    </div>
    <div class="hint">到期后实例若仍在运行将按真钱计费。登记后监测循环会在到期前 ${esc((S.tg && S.tg.expireWarnDays) || 3)} 天推送告警；赠金总额配合实例月费自估剩余赠金（Vultr API 不返回赠金余额）</div>
    <div class="modal-foot"><button class="btn" data-act="modal-close">取消</button><button class="btn btn-primary" data-act="promo-save" data-id="${esc(keyId)}">保存</button></div>`)
}

async function savePromo(keyId) {
  const v = document.getElementById('p-date').value
  let promoExpireAt = 0
  if (v) {
    const d = new Date(v)
    if (!isNaN(d.getTime())) promoExpireAt = d.getTime()
  }
  const total = Number(document.getElementById('p-total').value || 0)
  try {
    await api('PATCH', `/api/account/tokens/${encodeURIComponent(keyId)}`, { promoExpireAt, promoTotal: total })
    toast('已保存')
    closeModal()
    loadAccounts()
  } catch (e) { toast(e.message, true) }
}

// ---------------- Telegram 通知 ----------------

function openTGModal() {
  const t = S.tg || {}
  openModalWide(`
    <h2>Telegram 通知配置</h2>
    <label class="check"><input type="checkbox" id="t-enabled" ${t.enabled ? 'checked' : ''} /><span>启用通知（额度不足 / 赠金到期告警）</span></label>
    <div class="grid-2">
      <div class="field"><label>Bot Token</label><input class="input" id="t-token" type="password" placeholder="${t.configured ? '已配置，留空不修改' : '向 @BotFather 申请后粘贴'}" /></div>
      <div class="field"><label>Chat ID</label><input class="input" id="t-chat" value="${esc(t.chatId || '')}" placeholder="与机器人对话后从消息里拿，或用 userinfo bot" /></div>
    </div>
    <div class="grid-2">
      <div class="field"><label>额度告警阈值（美元）</label><input class="input" id="t-low" type="number" step="0.01" value="${esc(t.lowCredit ?? 10)}" />
        <div class="hint">可用额度低于此值时告警</div></div>
      <div class="field"><label>赠金到期前 N 天告警</label><input class="input" id="t-days" type="number" value="${esc(t.expireWarnDays ?? 3)}" /></div>
    </div>
    <div class="grid-2">
      <div class="field"><label>赠金剩余告警（%）</label><input class="input" id="t-pct" type="number" step="1" value="${esc(tg.promoRemainPercent ?? 10)}" />
        <div class="hint">预估赠金剩余低于总额此百分比时告警（如 10 = 剩 10% 时）</div></div>
      <div class="field"><label>赠金 runway 告警（天）</label><input class="input" id="t-runway" type="number" value="${esc(tg.promoRunwayDays ?? 5)}" />
        <div class="hint">按当前消耗速度，赠金还能撑的天数低于此值时告警（如 5 = 还能撑 5 天内）</div></div>
    </div>
    <div class="hint">获取 Chat ID：给机器人发一条消息后访问 <span class="mono">https://api.telegram.org/bot&lt;TOKEN&gt;/getUpdates</span>，从 "chat":{"id":...} 里取</div>
    <div class="modal-foot"><button class="btn" data-act="modal-close">取消</button><button class="btn btn-primary" data-act="tg-modal-save">保存</button></div>`)
}


// ---------------- 被墙自愈 ----------------

function selfHealFormPayload(id) {
  return {
    enabled: document.getElementById('h-enabled').checked,
    port: Number(document.getElementById('h-port').value || 22),
    intervalSec: Number(document.getElementById('h-interval').value || 300),
    failThreshold: Number(document.getElementById('h-threshold').value || 3),
    maxRebuildPerDay: Number(document.getElementById('h-max').value || 3),
  }
}

async function openSelfHeal(id) {
  try {
    const c = await api('GET', `/api/instances/${encodeURIComponent(id)}/self-heal`)
    openModalWide(`
      <h2>被墙自愈 · ${esc(c.label || id)}</h2>
      <label class="check"><input type="checkbox" id="h-enabled" ${c.enabled ? 'checked' : ''} /><span>启用该实例的被墙自愈</span></label>
      <div class="grid-2">
        <div class="field"><label>检测端口</label><input class="input" id="h-port" type="number" value="${esc(c.port)}" /></div>
        <div class="field"><label>检测间隔（秒）</label><input class="input" id="h-interval" type="number" value="${esc(c.intervalSec)}" /></div>
      </div>
      <div class="grid-2">
        <div class="field"><label>连续失败次数阈值</label><input class="input" id="h-threshold" type="number" value="${esc(c.failThreshold)}" /></div>
        <div class="field"><label>每日重建上限</label><input class="input" id="h-max" type="number" value="${esc(c.maxRebuildPerDay)}" /></div>
      </div>
      <div class="notice">当前状态：<strong>${esc(c.lastStatus || '未检测')}</strong>${c.lastError ? '<br />' + esc(c.lastError) : ''}<br />
        连续失败 ${esc(c.failCount || 0)} 次 · 今日已重建 ${esc(c.rebuildsToday || 0)}/${esc(c.maxRebuildPerDay)} 次${c.lastCheckAt ? '<br />上次检测 ' + new Date(c.lastCheckAt).toLocaleString() : ''}</div>
      <div class="modal-foot">
        <button class="btn btn-danger" data-act="selfheal-delete" data-id="${esc(id)}">删除配置</button>
        <button class="btn" data-act="selfheal-check" data-id="${esc(id)}">保存并立即检测</button>
        <button class="btn btn-primary" data-act="selfheal-save" data-id="${esc(id)}">保存</button>
      </div>`)
  } catch (e) { toast(e.message, true) }
}

async function saveSelfHeal(id, thenCheck = false) {
  try {
    await api('PUT', `/api/instances/${encodeURIComponent(id)}/self-heal`, selfHealFormPayload(id))
    if (thenCheck) {
      toast('配置已保存，正在探测…')
      const r = await api('POST', `/api/instances/${encodeURIComponent(id)}/self-heal/check`)
      toast(`检测完成：${r.config.lastStatus}`)
      if (r.result && r.result.status === 'rebuilding') { closeModal(); navigate('tasks'); return }
    } else toast('自愈配置已保存')
    closeModal()
  } catch (e) { toast(e.message, true) }
}

// ---------------- DDNS ----------------

async function openDDNS(id) {
  try {
    const [c, cf] = await Promise.all([
      api('GET', `/api/instances/${encodeURIComponent(id)}/ddns`),
      api('GET', '/api/cf'),
    ])
    S.cf = cf
    openModalWide(`
      <h2>DDNS · ${esc(c.label || id)}</h2>
      ${cf.configured
        ? `<div class="notice">Cloudflare 凭证已在「设置」页配置（邮箱 ${esc(cf.email || '—')}），此处只管本实例的 Zone / 主机名。</div>`
        : `<div class="notice" style="color:var(--warn)">尚未配置 Cloudflare 凭证——请先到「设置」页配置，否则同步会失败。</div>`}
      <div class="field"><label>Zone（域名）</label><input class="input" id="c-zone" list="dl-zone" value="${esc(c.zoneId)}" placeholder="Cloudflare 后台域名页复制 Zone ID，或在下方选择" />
        <datalist id="dl-zone"><option value="${esc(c.zoneId)}">${esc(c.zoneName || '')}</option></datalist></div>
      <div class="grid-2">
        <div class="field"><label>主机名（如 node1）</label><input class="input" id="c-host" value="${esc(c.hostname)}" placeholder="最终记录 node1.你的域名" /></div>
        <div class="field"><label>TTL（秒，1=Auto）</label><input class="input" id="c-ttl" type="number" value="${esc(c.ttl || 300)}" /></div>
      </div>
      <label class="check"><input type="checkbox" id="c-proxied" ${c.proxied ? 'checked' : ''} /><span>橙云代理（Proxied）：流量经 Cloudflare，隐藏源站 IP</span></label>
      <div class="notice">当前状态：<strong>${esc(c.lastStatus || '未配置')}</strong>${c.lastError ? '<br />' + esc(c.lastError) : ''}${c.lastSyncAt ? '<br />上次同步 ' + new Date(c.lastSyncAt).toLocaleString() : ''}</div>
      <div class="notice">实例当前 IP：<span class="mono">${esc(ipOf(id)) || '未知'}</span></div>
      <div class="modal-foot">
        <button class="btn btn-danger" data-act="ddns-delete" data-id="${esc(id)}">删除配置</button>
        <button class="btn" data-act="ddns-load-zones">载入 Zone</button>
        <button class="btn" data-act="ddns-sync" data-id="${esc(id)}">立即同步</button>
        <button class="btn btn-primary" data-act="ddns-save" data-id="${esc(id)}">保存</button>
      </div>`)
    if (cf.configured) loadCFZones()
  } catch (e) { toast(e.message, true) }
}

function ipOf(id) {
  const i = S.instances.find((x) => x.id === id)
  return i ? (i.mainIp || i.v4) : ''
}

async function loadSettingsZones() {
  try {
    const zones = await api('GET', '/api/cf/zones')
    toast(`Cloudflare 账号下共 ${zones.length} 个 Zone：在实例 DDNS 设置里选 Zone 时可载入`)
  } catch (e) { toast(e.message, true) }
}

async function loadCFZones() {
  const zone = document.getElementById('c-zone')
  if (!zone) return
  try {
    const zones = await api('GET', '/api/cf/zones')
    const dl = document.getElementById('dl-zone')
    dl.innerHTML = zones.map((z) => `<option value="${esc(z.id)}">${esc(z.name)}</option>`).join('')
    zone.value = ''
    toast(`已载入 ${zones.length} 个 Zone`)
  } catch (e) { toast(e.message, true) }
}

async function saveDDNS(id) {
  const zoneId = document.getElementById('c-zone').value.trim()
  const hostname = document.getElementById('c-host').value.trim()
  if (!zoneId || !hostname) { toast('Zone ID 与主机名必填', true); return }
  // 凭证在「设置」页统一管理，此处只存 DDNS 配置
  const payload = {
    enabled: true,
    zoneId,
    hostname,
    ttl: Number(document.getElementById('c-ttl').value || 300),
    proxied: document.getElementById('c-proxied').checked,
  }
  try {
    await api('PUT', `/api/instances/${encodeURIComponent(id)}/ddns`, payload)
    toast('DDNS 配置已保存')
    closeModal()
  } catch (e) { toast(e.message, true) }
}

// ---------------- 账号组 ----------------

async function openReplacementModal(keyId) {
  const k = S.keys.find((x) => x.id === keyId)
  if (!k) return
  openModal(`
    <h2>替代 Token · ${esc(k.label)}</h2>
    <div class="field"><label>替代 Token（迁移目标账号的 API Key）</label><input class="input" id="r-token" type="password" placeholder="${k.hasReplacement ? '已配置（******），留空不修改；填新值则覆盖' : '粘贴替代账号的 API Key'}" /></div>
    <div class="hint">留空保存 = 清除替代 Token。赠金消耗完、赠金过期或原账号 API 失效（401 / 网络失败）时，其实例会按原配置（地区/套餐/镜像/开机脚本）全部迁移到该 Token 账号，迁移完成后原 Token 自动作废。同一账号重复配置会覆盖。</div>
    <div class="modal-foot"><button class="btn" data-act="modal-close">取消</button><button class="btn btn-primary" data-act="repl-save" data-id="${esc(keyId)}">保存</button></div>`)
}

async function saveReplacement(keyId) {
  const token = document.getElementById('r-token').value
  try {
    await api('PUT', `/api/account/tokens/${encodeURIComponent(keyId)}/replacement`, { replacementToken: token })
    closeModal()
    toast(token ? '替代 Token 已保存' : '已清除替代 Token')
    loadAccounts()
  } catch (e) { toast(e.message, true) }
}

// ---------------- 事件页 ----------------

async function loadEvents() {
  try { S.events = await api('GET', '/api/events?limit=200') } catch (e) { toast(e.message, true); return }
  if (route() !== 'events') return
  const body = document.getElementById('page-body')
  if (!body) return
  body.innerHTML = `
    <div class="page-head"><h1>事件</h1><div class="page-actions"><button class="btn" data-act="events-refresh">刷新</button></div></div>
    ${S.events.length ? `<div class="rows">${S.events.map((e) => `
      <div class="row-item"><div class="grow">
        <div class="title">${esc(e.message)}</div>
        <div class="meta">${new Date(e.at).toLocaleString()} · ${esc(e.type)}</div>
      </div><span class="pill ${e.level === 'error' ? 'bad' : e.level === 'warn' ? 'warn' : 'ok'}">${esc(e.level)}</span></div>`).join('')}</div>` : '<div class="empty">暂无事件</div>'}`
}

// ---------------- 用户页 ----------------

async function loadUsers() {
  try {
    S.users = await api('GET', '/api/users')
    S.groups = await api('GET', '/api/groups')
  } catch (e) { toast(e.message, true); return }
  if (route() !== 'users') return
  const body = document.getElementById('page-body')
  if (!body) return
  body.innerHTML = `
    <div class="page-head"><h1>用户</h1>
      <div class="page-actions"><button class="btn btn-primary" data-act="user-add-open">新建用户</button></div></div>
    <div class="rows">${S.users.map((u) => `
      <div class="row-item">
        <div class="grow"><div class="title">${esc(u.username)}</div>
          <div class="meta">${esc(u.groupName)} · ${esc((u.perms || []).join(', '))}</div></div>
        <select class="select" style="width:160px" data-act="user-group" data-id="${esc(u.id)}">
          ${S.groups.map((g) => `<option value="${esc(g.id)}" ${g.id === u.groupId ? 'selected' : ''}>${esc(g.name)}</option>`).join('')}
        </select>
        ${u.id !== S.me.id ? `<div class="row-actions">
          <button class="btn btn-sm" data-act="user-edit" data-id="${esc(u.id)}">编辑</button>
          <button class="btn btn-sm btn-danger" data-act="user-delete" data-id="${esc(u.id)}">删除</button>
        </div>` : ''}
      </div>`).join('')}</div>`
}

function openUserModal() {
  openModal(`
    <h2>新建用户</h2>
    <div class="grid-2">
      <div class="field"><label>用户名</label><input class="input" id="u-name" /></div>
      <div class="field"><label>密码</label><input class="input" id="u-pass" type="password" /></div>
    </div>
    <div class="field" style="max-width:280px"><label>权限组</label><select class="select" id="u-group">${S.groups.map((g) => `<option value="${esc(g.id)}">${esc(g.name)}</option>`).join('')}</select></div>
    <div class="modal-foot"><button class="btn" data-act="modal-close">取消</button><button class="btn btn-primary" data-act="user-add">创建</button></div>`)
}

function openUserEditModal(id) {
  const u = S.users.find((x) => x.id === id)
  if (!u) return
  openModal(`
    <h2>编辑用户</h2>
    <div class="field"><label>用户名</label><input class="input" id="ue-name" value="${esc(u.username)}" disabled /></div>
    <div class="field"><label>新密码（留空则不修改）</label><input class="input" id="ue-pass" type="password" /></div>
    <div class="field" style="max-width:280px"><label>权限组</label><select class="select" id="ue-group">${S.groups.map((g) => `<option value="${esc(g.id)}" ${g.id === u.groupId ? 'selected' : ''}>${esc(g.name)}</option>`).join('')}</select></div>
    <div class="modal-foot"><button class="btn" data-act="modal-close">取消</button><button class="btn btn-primary" data-act="user-edit-save" data-id="${esc(id)}">保存</button></div>`)
}

function changePasswordModal() {
  openModal(`
    <h2>修改密码</h2>
    <div class="field"><label>原密码</label><input class="input" id="p-old" type="password" /></div>
    <div class="field"><label>新密码</label><input class="input" id="p-new" type="password" /></div>
    <div class="modal-foot"><button class="btn" data-act="modal-close">取消</button><button class="btn btn-primary" data-act="password-save">保存</button></div>`)
}

// ---------------- 事件委托 ----------------

document.addEventListener('click', async (e) => {
  const el = e.target.closest('[data-act]')
  if (!el) return
  const act = el.dataset.act
  const id = el.dataset.id
  try {
    switch (act) {
      case 'theme-toggle': return toggleTheme()
      case 'login': return doLogin()
      case 'logout': await api('POST', '/api/auth/logout'); S.me = null; navigate('login'); return
      case 'overlay-close': return
      case 'modal-close': closeModal(); return
      case 'confirm-ok': { const f = modalRoot._onConfirm; if (f) await f(); return }
      case 'copy': return copyText(el.dataset.text)
      case 'change-password': return changePasswordModal()
      case 'password-save': {
        await api('PUT', '/api/auth/password', {
          oldPassword: document.getElementById('p-old').value,
          newPassword: document.getElementById('p-new').value,
        })
        closeModal(); toast('密码已修改'); return
      }
      case 'refresh': return refresh()
      case 'refresh-one': return refresh(id)
      case 'inst-start': return powerAction('start', id)
      case 'inst-halt': return powerAction('halt', id)
      case 'inst-reboot': return powerAction('reboot', id)
      case 'inst-manage': return openManage(id)
      case 'inst-password': return openPassword(id)
      case 'inst-script': return openScript(id)
      case 'script-save': {
        await api('PUT', `/api/instances/${encodeURIComponent(id)}/script`, { script: document.getElementById('s-text').value })
        closeModal(); toast('脚本已保存'); return
      }
      case 'inst-rebuild': return askRebuild(id)
      case 'inst-delete': return askDelete(id)
      case 'create-open': return openCreate()
      case 'create-submit': return submitCreate()
      case 'tasks-refresh': return loadTasks()
      case 'task-detail': return showTask(id)
      case 'key-add-open': return openAddKeyModal()
      case 'key-add': return addKey()
      case 'key-check': {
        toast('正在检测该账号…')
        const s = await api('POST', `/api/account/tokens/${encodeURIComponent(id)}/check`)
        toast(`${s.label}：${s.verdict} — ${s.reason}`, s.verdict !== '可用')
        loadAccounts(); return
      }
      case 'key-delete': {
        confirmDialog({ title: '移除账号', danger: true, confirmText: '移除', message: '仅从面板移除该 API Key，不会影响 Vultr 上的任何实例。' }, async () => {
          closeModal()
          await api('DELETE', `/api/account/tokens/${encodeURIComponent(id)}`)
          toast('已移除'); loadAccounts()
        }); return
      }
      case 'health-refresh': toast('正在检测…'); await loadAccounts(); return
      case 'inst-selfheal': return openSelfHeal(id)
      case 'selfheal-save': return saveSelfHeal(id, false)
      case 'selfheal-check': return saveSelfHeal(id, true)
      case 'selfheal-delete': {
        await api('DELETE', `/api/instances/${encodeURIComponent(id)}/self-heal`)
        closeModal(); toast('自愈配置已删除'); return
      }
      case 'inst-ddns': return openDDNS(id)
      case 'ddns-load-zones': return loadCFZones()
      case 'ddns-save': return saveDDNS(id)
      case 'ddns-sync': {
        try {
          const c = await api('POST', `/api/instances/${encodeURIComponent(id)}/ddns/sync`)
          toast(`同步完成：${c.lastStatus}`)
          closeModal()
        } catch (e) { toast(e.message, true) }
        return
      }
      case 'ddns-delete': {
        confirmAction(`删除 ${id} 的 DDNS 配置？Vultr 后台的 DNS 记录本身保留。`, async () => {
          await api('DELETE', `/api/instances/${encodeURIComponent(id)}/ddns`)
          toast('已删除'); closeModal(); loadInstances()
        })
        return
      }
      case 'key-promo': return openPromoModal(id)
      case 'promo-save': return savePromo(id)
      case 'tg-edit': return openTGModal()
      case 'tg-save': return openTGModal()
      case 'tg-modal-save': return saveTGModal()
      case 'cf-edit': return openCFModal()
      case 'cf-save': return openCFModal()
      case 'cf-zones': return loadSettingsZones()
      case 'cf-modal-save': return saveCFModal()
      case 'key-repl-open': return openReplacementModal(id)
      case 'repl-save': return saveReplacement(id)
      case 'key-replace-now': {
        confirmDialog({ title: '立即迁移', danger: true, confirmText: '迁移', message: '确认原账号已不可用？将立即把其实例全部迁移到替代 Token 账号，完成后原 Token 自动作废。' }, async () => {
          try {
            const r = await api('POST', `/api/account/tokens/${encodeURIComponent(id)}/replace`)
            toast(r.reason || '已开始迁移')
            loadAccounts()
          } catch (e) { toast(e.message, true) }
        }); return
      }
      case 'events-refresh': return loadEvents()
      case 'user-add-open': return openUserModal()
      case 'user-add': {
        await api('POST', '/api/users', {
          username: document.getElementById('u-name').value,
          password: document.getElementById('u-pass').value,
          groupId: document.getElementById('u-group').value,
        })
        toast('用户已创建'); loadUsers(); return
      }
      case 'user-edit': return openUserEditModal(el.dataset.id)
      case 'user-edit-save': {
        const pass = document.getElementById('ue-pass')?.value || ''
        const groupId = document.getElementById('ue-group')?.value || ''
        try {
          await api('PATCH', `/api/users/${el.dataset.id}`, pass ? { password: pass, groupId } : { groupId })
          toast('已保存')
          closeModal()
          loadUsers()
        } catch (e) { toast(e.message, true) }
        return
      }
      case 'user-delete': {
        confirmDialog({ title: '删除用户', danger: true, confirmText: '删除', message: '该用户及其绑定的 API Key 会一并从面板移除。' }, async () => {
          closeModal()
          await api('DELETE', `/api/users/${encodeURIComponent(id)}`)
          toast('已删除'); loadUsers()
        }); return
      }
    }
  } catch (err) { toast(err.message, true) }
})

document.addEventListener('change', async (e) => {
  if (e.target.id === 'inst-status') { S.filter.status = e.target.value; renderInstGroups(); return }
  const el = e.target.closest('[data-act="user-group"]')
  if (!el) return
  try {
    await api('PATCH', `/api/users/${encodeURIComponent(el.dataset.id)}`, { groupId: el.value })
    toast('权限组已更新')
  } catch (err) { toast(err.message, true) }
})

document.addEventListener('input', (e) => {
  if (e.target.id === 'inst-search') { S.filter.text = e.target.value; renderInstGroups() }
})

window.addEventListener('hashchange', () => { clearInterval(taskPoll); if (route() !== 'login') render() })

// ---------------- 启动 ----------------

async function render() {
  if (!S.me) { renderLogin(); return }
  app.innerHTML = shell('<div class="empty">加载中…</div>')
  const r = route()
  try {
    if (r === 'instances') await loadInstances()
    else if (r === 'accounts') await loadAccounts()
    else if (r === 'tasks') await loadTasks()
    else if (r === 'events') await loadEvents()
    else if (r === 'users') await loadUsers()
    else if (r === 'settings') await loadSettings()
  } catch (e) { toast(e.message, true) }
}

async function boot() {
  try { S.me = await api('GET', '/api/auth/me') } catch { S.me = null }
  if (!S.me && route() !== 'login') location.hash = '#/login'
  render()
  // 实例页每 20 秒静默刷新；有 pending 实例时额外拉实时状态
  S.pollTimer = setInterval(async () => {
    if (!S.me || document.hidden) return
    if (route() !== 'instances') return
    const pending = S.instances.filter((i) => (i.status || '').toLowerCase() === 'pending')
    for (const p of pending.slice(0, 5)) {
      try { await api('GET', `/api/instances/${encodeURIComponent(p.id)}/status`) } catch { /* 忽略 */ }
    }
    await loadInstances(true)
  }, 20000)
}

boot()
