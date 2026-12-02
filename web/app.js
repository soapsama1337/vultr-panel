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
  accountGroups: [],
  events: [],
  filter: { text: '', status: '' },
  tasks: [],
  users: [],
  groups: [],
  pollTimer: null,
}

const PERM_LABEL = { view: '查看', power: '电源', create: '创建/删除', script: '脚本', admin: '管理' }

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

// 全部机房按大洲分组，支持按中文名/城市/id 搜索
function regionOptions(regions, filter = '') {
  const f = (filter || '').trim().toLowerCase()
  const groups = new Map()
  for (const r of regions || []) {
    const label = regionLabel(r.id, r.city, r.country)
    if (f && !`${r.id} ${label} ${r.city || ''} ${r.country || ''}`.toLowerCase().includes(f)) continue
    const c = r.continent || '其他'
    if (!groups.has(c)) groups.set(c, [])
    groups.get(c).push({ ...r, label })
  }
  return [...groups.entries()].map(([c, items]) =>
    `<optgroup label="${esc(CONTINENT_ZH[c] || c)}">${items.map((r) => `<option value="${esc(r.id)}">${esc(r.label)} · ${esc(r.id)}</option>`).join('')}</optgroup>`
  ).join('')
}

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
  return ['instances', 'accounts', 'tasks', 'events', 'users', 'login'].includes(r) ? r : 'instances'
}

function navigate(r) {
  location.hash = '#/' + r
  render()
}

const ICONS = {
  instances: '<rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01"/>',
  accounts: '<circle cx="8" cy="8" r="4"/><path d="M11.5 11.5 20 20M16 16l2.5-2.5M13.5 13.5 16 16"/>',
  tasks: '<path d="M3 12h4l3 8 4-16 3 8h4"/>',
  events: '<path d="M18 8a6 6 0 1 0-12 0c0 7-3 7-3 9h18c0-2-3-2-3-9"/><path d="M10.5 21a2 2 0 0 0 3 0"/>',
  users: '<circle cx="9" cy="8" r="3.5"/><path d="M3 20c0-3.3 2.7-6 6-6s6 2.7 6 6"/><path d="M16 5a3.5 3.5 0 0 1 0 7M18.5 20c0-2.5-1-4.5-2.5-5.5"/>',
}

function icon(name) {
  return `<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">${ICONS[name] || ''}</svg>`
}

function shell(body) {
  const r = route()
  const nav = [
    ['instances', '实例'], ['accounts', '账号'], ['tasks', '任务'], ['events', '事件'],
    ...(S.me && S.me.perms.includes('admin') ? [['users', '用户']] : []),
  ]
  return `
    <aside class="sidebar">
      <div class="side-brand"><span class="live-dot"></span><div>Vultr 面板<small>运维工作台</small></div></div>
      <nav class="side-nav">${nav.map(([k, t]) => `<a href="#/${k}" class="${r === k ? 'active' : ''}">${icon(k)}<span>${t}</span></a>`).join('')}</nav>
      <div class="side-foot">
        <div class="who">${esc(S.me.username)} <span>· ${esc(S.me.groupName)}</span></div>
        <button data-act="theme-toggle" title="切换白天/夜间">${document.documentElement.dataset.theme === 'light' ? '夜间' : '白天'}</button>
        <button data-act="change-password">修改密码</button>
        <button data-act="logout">退出</button>
      </div>
    </aside>
    <div class="main"><main class="page" id="page-body">${body}</main></div>`
}

// ---------------- 弹窗 ----------------

function openModal(html, onMount) {
  modalRoot._onConfirm = null
  modalRoot.innerHTML = `<div class="overlay" data-act="overlay-close"><div class="modal" data-stop="1">${html}</div></div>`
  const overlay = modalRoot.querySelector('.overlay')
  overlay.addEventListener('click', (e) => { if (e.target === overlay) closeModal() })
  if (onMount) onMount(modalRoot.querySelector('.modal'))
}
function openModalWide(html, onMount) {
  openModal(html, onMount)
  const m = modalRoot.querySelector('.modal')
  if (m) m.classList.add('wide')
}
function closeModal() { modalRoot.innerHTML = '' }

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
      <div class="login-left">
        <div class="login-brand"><span class="live-dot"></span>Vultr 面板</div>
        <h1>Vultr 运维工作台</h1>
        <div class="login-sub">多账号实例管理，被墙自动换 IP，账号异常自动替换</div>
        <div class="field"><label>用户名</label><input class="input" id="login-user" autocomplete="username" autofocus /></div>
        <div class="field"><label>密码</label><input class="input" id="login-pass" type="password" autocomplete="current-password" /></div>
        <button class="btn btn-primary" data-act="login">登录</button>
        <div class="login-note">API Key 以 AES-256-GCM 加密保存在本机，只回显尾 4 位，不会下发到浏览器。<br />默认仅监听 127.0.0.1，对外暴露请自行加反向代理与 TLS。</div>
        <button class="btn-link theme-link" data-act="theme-toggle">${document.documentElement.dataset.theme === 'light' ? '切换到夜间' : '切换到白天'}</button>
      </div>
      <div class="login-right">
        <div class="login-console">
          <div class="lc-head"><span class="live-dot"></span><span>实例状态</span><span class="lc-tag">实时</span></div>
          <div class="lc-table">
            <div class="lc-row lc-th"><span>实例</span><span>状态</span><span>地区</span><span>公网 IP</span></div>
            <div class="lc-row"><span>tokyo-prod-01</span><span class="st ok">运行中</span><span>东京</span><span class="mono">45.32.118.21</span></div>
            <div class="lc-row"><span>sgp-backup-01</span><span class="st">已关机</span><span>新加坡</span><span class="mono">139.180.201.7</span></div>
            <div class="lc-row"><span>fra-edge-02</span><span class="st warn">创建中</span><span>法兰克福</span><span class="mono">—</span></div>
          </div>
          <div class="lc-foot">
            <div><b>2</b><span>账号</span></div>
            <div><b>2</b><span>运行中</span></div>
            <div><b class="mono">$300.00</b><span>可用额度</span></div>
          </div>
        </div>
        <div class="login-caption"><span class="live-dot"></span><div>实例在线状态实时可见<br /><span>开机 / 关机 / 重启 / 删机重建</span></div></div>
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
  if (s === 'active' && p === 'running') return '<span class="st ok">运行中</span>'
  if (s === 'pending' || p === 'starting') return '<span class="st warn">创建中</span>'
  if (p === 'stopped') return '<span class="st">已关机</span>'
  if (s === 'resizing' || s === 'restoring') return `<span class="st accent">${esc(s)}</span>`
  return `<span class="st">${esc(i.powerStatus || i.status || '未知')}</span>`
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
    <div class="notice">
      <strong>计费提醒</strong> · Vultr 的关机（halt）不会停止计费，只有<strong>删除</strong>实例才停止扣费，预估月费用按全部实例计算。<br />
      <strong>连接失败</strong> · 若 API 报 401，检查 Vultr 后台 Account → API → Access Control 是否放行本面板服务器出口 IP。
    </div>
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
        <input class="input" id="f-region-search" placeholder="搜索更多地区：东京 / nrt / 新加坡 / 法兰克福…" style="margin-bottom:8px" />
        <select class="select" id="f-region">${regionOptions(S.options.regions)}</select>
        <div class="hint">机房来自官方 GET /v2/regions，按大洲分组，搜索可展开全部地区</div></div>
    </div>
    <div class="grid-2">
      <div class="field"><label>套餐</label><select class="select" id="f-plan"></select>
        <div class="hint">按所选地区过滤。<label class="btn-link" style="cursor:pointer"><input type="checkbox" id="f-allplans" style="accent-color:var(--accent)" /> 显示全部套餐</label></div></div>
      <div class="field"><label>系统镜像</label><select class="select" id="f-os">${osOptions(S.options.os)}</select>
        <div class="hint">来自官方 GET /v2/os，按发行商分组、组内 A-Z 排序；已排除快照 / ISO / 市场应用（它们不能用 os_id 创建）</div></div>
    </div>
    <div class="grid-2">
      <div class="field"><label>标签</label><input class="input" id="f-label" value="vultr-panel" /></div>
      <div class="field"><label>主机名</label><input class="input" id="f-host" placeholder="留空则由 Vultr 生成" /></div>
    </div>
    <div class="grid-2">
      <div class="field"><label>SSH 公钥（可选）</label><select class="select" id="f-ssh"><option value="">不注入</option>${S.options.sshKeys.map((k) => `<option value="${esc(k.id)}">${esc(k.name)}</option>`).join('')}</select></div>
      <div class="field"><label>Startup Script（可选）</label><select class="select" id="f-script"><option value="">不使用</option>${S.options.startupScripts.map((s) => `<option value="${esc(s.id)}">${esc(s.name)}</option>`).join('')}</select></div>
    </div>
    <div class="field"><label>开机脚本 / cloud-init user_data</label>
      <textarea class="textarea" id="f-userdata" placeholder="#cloud-config&#10;# 或 #!/bin/bash 脚本，创建时由 cloud-init 执行"></textarea>
      <div class="hint">Vultr没有开机脚本 只能在创建时通过 cloud-init 注入；重建时会自动带上。</div>
    </div>
    <label class="check"><input type="checkbox" id="f-savescript" checked /><span>保存此脚本到该实例（重建时自动复用）</span></label>
    <label class="check"><input type="checkbox" id="f-firewall" /><span>自动绑定「允许全部端口」防火墙组<span class="hint">尽力而为，失败不阻塞开机</span></span></label>
    <label class="check"><input type="checkbox" id="f-ipv6" /><span>启用 IPv6</span></label>
    <div class="modal-foot">
      <button class="btn" data-act="modal-close">取消</button>
      <button class="btn btn-primary" data-act="create-submit">创建并等待就绪</button>
    </div>`, (m) => {
    const region = m.querySelector('#f-region')
    const plan = m.querySelector('#f-plan')
    const all = m.querySelector('#f-allplans')
    const rs = m.querySelector('#f-region-search')
    const redraw = () => {
      plan.innerHTML = planOptions(region.value, all.checked) || '<option value="">该地区无匹配套餐，请勾选「显示全部套餐」</option>'
    }
    redraw()
    region.addEventListener('change', redraw)
    all.addEventListener('change', redraw)
    rs.addEventListener('input', () => {
      const cur = region.value
      region.innerHTML = regionOptions(S.options.regions, rs.value)
      if ([...region.options].some((o) => o.value === cur)) region.value = cur
      redraw()
    })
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
    sshkey_id: g('f-ssh') ? [g('f-ssh')] : [],
    script_id: g('f-script'),
    user_data: document.getElementById('f-userdata').value,
    saveScript: document.getElementById('f-savescript').checked,
    allowAllFirewall: document.getElementById('f-firewall').checked,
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
  const row = (k, v) => `<div class="row-item" style="padding:12px 0"><div class="grow"><div class="meta">${esc(k)}</div><div style="margin-top:2px">${v}</div></div></div>`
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
      <div class="notice">保存后，对该实例执行「重建」时会把这段 user_data 带给新实例。Vultr没有开机脚本 只能在创建时通过 cloud-init 注入；重建时会自动带上。</div>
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
        ? `<div class="notice"><span class="mono" style="font-size:16px">${esc(d.password)}</span><br /><br />密码在面板数据库中加密保存，仅此处解密展示。建议改用 SSH 公钥登录。</div>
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
        <button class="btn btn-sm" data-act="task-detail" data-id="${esc(t.id)}">查看</button>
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
    S.accountGroups = await api('GET', '/api/account-groups')
  } catch (e) { toast(e.message, true) }
  if (route() !== 'accounts') return
  const body = document.getElementById('page-body')
  if (!body) return
  const hmap = new Map(S.health.map((h) => [h.keyId, h]))

  const groupsHtml = S.accountGroups.map((g) => {
    const quarantined = Object.keys(g.quarantined || {})
    const t = g.target || {}
    return `<div class="row-item">
      <div class="grow">
        <div class="title">${esc(g.name)} ${g.enabled ? '' : '<span class="pill">已停用</span>'}</div>
        <div class="meta">成员：${(g.keyIds || []).map((kid) => esc(keyLabel(kid)) + (quarantined.includes(kid) ? '（已隔离）' : '')).join('、')}</div>
        <div class="meta">替换配置：${esc(t.region || '沿用原实例')} / ${esc(t.plan || '—')} / os_id ${esc(t.os_id || '—')} · 余额阈值 $${esc(g.balanceThreshold)}</div>
        <div class="meta">${esc(g.lastStatus || '未检测')}${g.lastCheckAt ? ' · ' + new Date(g.lastCheckAt).toLocaleString() : ''}</div>
      </div>
      <button class="btn btn-sm" data-act="group-toggle" data-id="${esc(g.id)}">${g.enabled ? '停用' : '启用'}</button>
      <button class="btn btn-sm" data-act="group-check" data-id="${esc(g.id)}">立即检测</button>
      <button class="btn btn-sm" data-act="group-edit" data-id="${esc(g.id)}">编辑</button>
      ${quarantined.length ? `<button class="btn btn-sm" data-act="group-reset" data-id="${esc(g.id)}">重置隔离</button>` : ''}
      <button class="btn btn-sm btn-danger" data-act="group-delete" data-id="${esc(g.id)}">删除</button>
    </div>`
  }).join('')

  body.innerHTML = `
    <div class="page-head"><h1>账号状态</h1><div class="page-actions"><button class="btn" data-act="health-refresh">检测状态</button></div></div>
    <div class="notice"><strong>可用额度 = -balance - pending_charges</strong>。Vultr 的 balance 为<strong>负数</strong>代表有信用额度（赠送金/预存款），不是欠费；账号替换就是按可用额度判定。<br />
      调用 API 前必须把<strong>本面板服务器的出口 IP</strong> 加入 Vultr 后台 Account → API → Access Control，否则全部 401。API Key 是全账户权限，只存后端、只回显尾 4 位。</div>
    <div class="rows">${S.keys.map((k) => {
      const h = hmap.get(k.id)
      return `<div class="row-item">
        <div class="grow"><div class="title">${esc(k.label)}</div>
          <div class="meta mono">****${esc(k.tail)} · ${esc(k.id)}</div>
          ${h ? `<div class="meta">${esc(h.reason || '')}${h.ok ? ' · balance ' + esc(h.balance) + ' · 未出账 ' + esc(h.pendingCharges) : ''}</div>` : ''}
          ${h && h.canProvision === false ? '<div class="meta" style="color:var(--danger)">该账号不能创建实例</div>' : ''}</div>
        ${healthPill(h)}
        <button class="btn btn-sm" data-act="key-check" data-id="${esc(k.id)}">检测</button>
        <button class="btn btn-sm btn-danger" data-act="key-delete" data-id="${esc(k.id)}">移除</button>
      </div>` }).join('') || '<div class="empty">还没有绑定 API Key</div>'}</div>

    <div class="page-head" style="margin-top:64px"><h1>账号组（故障自动替换）</h1>
      <div class="page-actions"><button class="btn btn-primary" data-act="group-new">新建账号组</button></div></div>
    <div class="notice">组内某账号<strong>凭证失效（401/403）</strong>或<strong>可用额度低于阈值</strong>时，面板把该账号下的实例用<strong>组里预填的配置</strong>在另一个可用账号上重建，并尝试删除旧实例。替换后该账号被<strong>隔离</strong>，不再重复触发，需人工确认后重置。同一时间只跑一个替换任务。</div>
    <div class="rows">${groupsHtml || '<div class="empty">还没有账号组。至少 2 个账号才能组建</div>'}</div>

    <div class="page-head" style="margin-top:64px"><h1>添加 API Key</h1></div>
    <div class="grid-2">
      <div class="field"><label>名称</label><input class="input" id="k-label" placeholder="例如：主账号 / 备用账号" /></div>
      <div class="field"><label>API Key</label><input class="input" id="k-key" type="password" placeholder="粘贴完整 Key" /></div>
    </div>
    <button class="btn btn-primary" data-act="key-add">添加</button>`
}

async function addKey() {
  const label = document.getElementById('k-label').value
  const key = document.getElementById('k-key').value
  if (!key.trim()) { toast('请填写 API Key', true); return }
  try {
    await api('POST', '/api/account/tokens', { label, apiKey: key })
    toast('已添加')
    loadAccounts()
  } catch (e) { toast(e.message, true) }
}

// ---------------- 被墙自愈 ----------------

function selfHealFormPayload(id) {
  return {
    enabled: document.getElementById('h-enabled').checked,
    port: Number(document.getElementById('h-port').value || 22),
    intervalSec: Number(document.getElementById('h-interval').value || 300),
    failThreshold: Number(document.getElementById('h-threshold').value || 3),
    maxRebuildPerDay: Number(document.getElementById('h-max').value || 3),
    probeUrl: document.getElementById('h-probe').value.trim(),
  }
}

async function openSelfHeal(id) {
  try {
    const c = await api('GET', `/api/instances/${encodeURIComponent(id)}/self-heal`)
    openModalWide(`
      <h2>被墙自愈 · ${esc(c.label || id)}</h2>
      <div class="notice">从观测点对实例公网 IP 的指定端口做 <strong>tcping（TCP 握手）</strong>：通则大陆访问正常，不通则计一次失败，<strong>连续失败达到阈值</strong>后自动<strong>删机重建换公网 IP</strong>。重建 = 删除旧机 + 同配置新建，<strong>磁盘数据丢失</strong>，已设每日上限防止费用失控。<br />
        默认从<strong>面板本机</strong>探测。要按大陆视角判定，在国内机跑 <strong>probe-agent.js</strong>，下方填它的地址（HTTP 2xx 视为连通）。</div>
      <label class="check"><input type="checkbox" id="h-enabled" ${c.enabled ? 'checked' : ''} /><span>启用该实例的被墙自愈</span></label>
      <div class="grid-2">
        <div class="field"><label>检测端口</label><input class="input" id="h-port" type="number" value="${esc(c.port)}" /></div>
        <div class="field"><label>检测间隔（秒）</label><input class="input" id="h-interval" type="number" value="${esc(c.intervalSec)}" /></div>
      </div>
      <div class="grid-2">
        <div class="field"><label>连续失败次数阈值</label><input class="input" id="h-threshold" type="number" value="${esc(c.failThreshold)}" /></div>
        <div class="field"><label>每日重建上限</label><input class="input" id="h-max" type="number" value="${esc(c.maxRebuildPerDay)}" /></div>
      </div>
      <div class="field"><label>国内探测机 URL（可选，支持 {ip} {port} 占位）</label>
        <input class="input" id="h-probe" value="${esc(c.probeUrl || '')}" placeholder="http://国内机:8788/probe?token=密钥&ip={ip}&port={port} 或 https://api.24kplus.com/ipcheck?host={ip}&port={port}" />
        <div class="hint">留空 = 从面板本机 tcping。要按大陆视角判定，在国内机运行 probe-agent.js，或填第三方检测 API（如 api.24kplus.com/ipcheck，支持 {ip} {port} 占位，自动解析 data.tcp 字段）。</div></div>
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

// ---------------- 账号组 ----------------

async function openGroupModal(group) {
  if (S.keys.length < 2) { toast('至少需要 2 个账号才能建组', true); return }
  try { S.options = await api('GET', '/api/account/options') } catch { S.options = S.options || { regions: [], plans: [], os: [] } }
  const g = group || { name: '', keyIds: [], balanceThreshold: 5, enabled: true, target: {} }
  const t = g.target || {}
  openModalWide(`
    <h2>${group ? '编辑账号组' : '新建账号组'}</h2>
    <div class="field"><label>组名</label><input class="input" id="g-name" value="${esc(g.name)}" placeholder="例如：生产 / 备用" /></div>
    <div class="field"><label>成员账号（至少 2 个）</label>
      ${S.keys.map((k) => `<label class="check"><input type="checkbox" class="g-member" value="${esc(k.id)}" ${(g.keyIds || []).includes(k.id) ? 'checked' : ''} /><span>${esc(k.label)} · ****${esc(k.tail)}</span></label>`).join('')}
    </div>
    <div class="grid-2">
      <div class="field"><label>可用额度阈值（美元）</label><input class="input" id="g-threshold" type="number" step="0.01" value="${esc(g.balanceThreshold)}" />
        <div class="hint">可用额度低于此值即判定账号不可用</div></div>
      <div class="field"><label>新实例标签（留空沿用原标签）</label><input class="input" id="g-label" value="${esc(t.label || '')}" /></div>
    </div>
    <div class="grid-2">
      <div class="field"><label>地区</label><input class="input" id="g-region" list="dl-region" value="${esc(t.region || '')}" placeholder="留空沿用原实例" />
        <datalist id="dl-region">${(S.options.regions || []).map((r) => `<option value="${esc(r.id)}">${esc(regionLabel(r.id, r.city, r.country))}</option>`).join('')}</datalist></div>
      <div class="field"><label>套餐</label><input class="input" id="g-plan" list="dl-plan" value="${esc(t.plan || '')}" placeholder="留空沿用原实例" />
        <datalist id="dl-plan">${(S.options.plans || []).map((p) => `<option value="${esc(p.id)}">${esc(p.vcpu)} vCPU / ${esc(p.ram)} MB · $${esc(p.price)}/月</option>`).join('')}</datalist></div>
    </div>
    <div class="grid-2">
      <div class="field"><label>系统 os_id</label><input class="input" id="g-os" list="dl-os" value="${esc(t.os_id || '')}" placeholder="留空沿用原实例" />
        <datalist id="dl-os">${osGroups(S.options.os).flatMap((g) => g.items.map((o) => `<option value="${esc(o.id)}">${esc(familyLabel(g.family))} · ${esc(o.name)}</option>`)).join('')}</datalist></div>
      <div class="field"><label>监测开关</label><label class="check"><input type="checkbox" id="g-enabled" ${g.enabled ? 'checked' : ''} /><span>启用该组的自动替换</span></label></div>
    </div>
    <div class="field"><label>开机脚本 user_data（留空则沿用各实例已保存的脚本）</label>
      <textarea class="textarea" id="g-userdata" placeholder="#cloud-config">${esc(t.user_data || '')}</textarea></div>
    <div class="modal-foot"><button class="btn" data-act="modal-close">取消</button><button class="btn btn-primary" data-act="group-save" data-id="${esc(g.id || '')}">保存</button></div>`)
}

async function submitGroup(id) {
  const members = [...document.querySelectorAll('.g-member:checked')].map((x) => x.value)
  if (members.length < 2) { toast('至少选择 2 个账号', true); return }
  const os = document.getElementById('g-os').value.trim()
  const payload = {
    name: document.getElementById('g-name').value.trim() || '未命名组',
    keyIds: members,
    balanceThreshold: Number(document.getElementById('g-threshold').value || 5),
    enabled: document.getElementById('g-enabled').checked,
    target: {
      region: document.getElementById('g-region').value.trim(),
      plan: document.getElementById('g-plan').value.trim(),
      os_id: os ? Number(os) : '',
      label: document.getElementById('g-label').value.trim(),
      user_data: document.getElementById('g-userdata').value,
    },
  }
  try {
    if (id) await api('PATCH', `/api/account-groups/${encodeURIComponent(id)}`, payload)
    else await api('POST', '/api/account-groups', payload)
    closeModal(); toast('已保存'); loadAccounts()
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
    <div class="notice">被墙自愈、账号组替换、删机重建的关键步骤都会记录。删除旧实例失败、达到每日重建上限等<strong>需要人工处理</strong>的情况会以警告标出。</div>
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
    <div class="page-head"><h1>用户</h1></div>
    <div class="notice">权限：${Object.entries(PERM_LABEL).map(([k, v]) => `<strong>${esc(k)}</strong>=${esc(v)}`).join(' · ')}</div>
    <div class="rows">${S.users.map((u) => `
      <div class="row-item">
        <div class="grow"><div class="title">${esc(u.username)}</div>
          <div class="meta">${esc(u.groupName)} · ${esc((u.perms || []).join(', '))}</div></div>
        <select class="select" style="width:160px" data-act="user-group" data-id="${esc(u.id)}">
          ${S.groups.map((g) => `<option value="${esc(g.id)}" ${g.id === u.groupId ? 'selected' : ''}>${esc(g.name)}</option>`).join('')}
        </select>
        ${u.id !== S.me.id ? `<button class="btn btn-sm btn-danger" data-act="user-delete" data-id="${esc(u.id)}">删除</button>` : '<span class="subtle">当前登录</span>'}
      </div>`).join('')}</div>
    <div class="page-head" style="margin-top:64px"><h1>新建用户</h1></div>
    <div class="grid-2">
      <div class="field"><label>用户名</label><input class="input" id="u-name" /></div>
      <div class="field"><label>密码</label><input class="input" id="u-pass" type="password" /></div>
    </div>
    <div class="field" style="max-width:280px"><label>权限组</label><select class="select" id="u-group">${S.groups.map((g) => `<option value="${esc(g.id)}">${esc(g.name)}</option>`).join('')}</select></div>
    <button class="btn btn-primary" data-act="user-add">创建</button>`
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
      case 'inst-ssh': { const i = S.instances.find((x) => x.id === id); return i && i.sshCommand ? copyText(i.sshCommand) : toast('该实例暂无公网 IP', true) }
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
      case 'group-new': return openGroupModal()
      case 'group-edit': return openGroupModal(S.accountGroups.find((g) => g.id === id))
      case 'group-save': return submitGroup(id)
      case 'group-toggle': {
        const g = S.accountGroups.find((x) => x.id === id)
        await api('PATCH', `/api/account-groups/${encodeURIComponent(id)}`, { enabled: !g.enabled })
        toast(g.enabled ? '已停用' : '已启用'); loadAccounts(); return
      }
      case 'group-check': {
        toast('正在检测账号组…（若触发替换会持续几分钟）')
        const r = await api('POST', `/api/account-groups/${encodeURIComponent(id)}/check`)
        toast(`检测完成：${r.group.lastStatus}`)
        loadAccounts(); return
      }
      case 'group-reset': {
        await api('POST', `/api/account-groups/${encodeURIComponent(id)}/reset`, {})
        toast('已重置隔离'); loadAccounts(); return
      }
      case 'group-delete': {
        confirmDialog({ title: '删除账号组', danger: true, confirmText: '删除', message: '仅删除该组的自动替换配置，不影响任何账号和实例。' }, async () => {
          closeModal()
          await api('DELETE', `/api/account-groups/${encodeURIComponent(id)}`)
          toast('已删除'); loadAccounts()
        }); return
      }
      case 'events-refresh': return loadEvents()
      case 'user-add': {
        await api('POST', '/api/users', {
          username: document.getElementById('u-name').value,
          password: document.getElementById('u-pass').value,
          groupId: document.getElementById('u-group').value,
        })
        toast('用户已创建'); loadUsers(); return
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
