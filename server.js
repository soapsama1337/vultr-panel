'use strict'
// Vultr 开机面板 —— 架构对齐 linode-panel：
//   单进程 + 内嵌静态前端 + 本地持久化 + 加密凭证 + 多用户/权限组
//   + 多 API Key 聚合 + 实例缓存 + 异步任务轮询
// 零外部依赖：node server.js

const http = require('node:http')
const fs = require('node:fs')
const path = require('node:path')
const net = require('node:net')
const { open: openStore } = require('./lib/store')
const { VultrClient, normalizeInstance, sshCommand, DEFAULT_BASE } = require('./lib/vultr')
const { createMonitor, availableCredit } = require('./lib/monitor')

const ROOT = __dirname
const WEB_DIR = path.join(ROOT, 'web')
const DATA_DIR = path.join(ROOT, 'data')
const STATE_PATH = process.env.PANEL_STATE || path.join(DATA_DIR, 'state.json')
const SECRET_PATH = path.join(path.dirname(STATE_PATH), path.basename(STATE_PATH, '.json') + '.key')
const BIND = process.env.PANEL_BIND || '127.0.0.1'
const PORT = Number(process.env.PANEL_PORT || 8787)
const SSH_PORT = Number(process.env.PANEL_SSH_PORT || 22)
const SESSION_TTL = 12 * 60 * 60 * 1000
const OPTIONS_TTL = 60 * 60 * 1000
const POLL_INTERVAL = 3000
const POLL_MAX = 200 // 10 分钟

const store = openStore(STATE_PATH, SECRET_PATH, process.env.VULTR_PANEL_SECRET_KEY)

// ---------------- 通用工具 ----------------

function json(res, code, obj) {
  const body = JSON.stringify(obj)
  res.writeHead(code, {
    'Content-Type': 'application/json; charset=utf-8',
    'Content-Length': Buffer.byteLength(body),
    'Cache-Control': 'no-store',
  })
  res.end(body)
}

function fail(res, code, msg) { json(res, code, { error: String(msg || '请求失败') }) }

function readBody(req) {
  return new Promise((resolve, reject) => {
    let raw = ''
    req.on('data', (c) => {
      raw += c
      if (raw.length > 1024 * 1024) { reject(new Error('请求体过大')); req.destroy() }
    })
    req.on('end', () => {
      if (!raw) return resolve({})
      try { resolve(JSON.parse(raw)) } catch { reject(new Error('JSON 格式错误')) }
    })
    req.on('error', reject)
  })
}

function parseCookies(req) {
  const out = {}
  for (const part of (req.headers.cookie || '').split(';')) {
    const i = part.indexOf('=')
    if (i > 0) out[part.slice(0, i).trim()] = decodeURIComponent(part.slice(i + 1).trim())
  }
  return out
}

function clientFor(keyId) { return new VultrClient(store.keyToken(keyId)) }

// 从当前用户的缓存里定位实例，顺便拿到它归属的 API Key。
// 这样用户不能拿自己的身份去操作别人的实例。
function resolveInstance(user, instanceId) {
  for (const k of store.keysForUser(user.id)) {
    const c = store.getCache(k.id)
    if (!c) continue
    const inst = c.instances.find((x) => x.id === instanceId)
    if (inst) return { keyId: k.id, keyLabel: k.label, inst }
  }
  const err = new Error('实例不在缓存中，请先点击「刷新」。若为刚创建的实例，请等待任务完成')
  err.status = 404
  throw err
}

function sleep(ms) { return new Promise((r) => setTimeout(r, ms)) }

function probePort(host, port, timeout = 3000) {
  return new Promise((resolve) => {
    if (!host) return resolve(false)
    const sock = new net.Socket()
    let done = false
    const finish = (ok) => { if (!done) { done = true; sock.destroy(); resolve(ok) } }
    sock.setTimeout(timeout)
    sock.once('connect', () => finish(true))
    sock.once('timeout', () => finish(false))
    sock.once('error', () => finish(false))
    try { sock.connect(Number(port) || 22, host) } catch { finish(false) }
  })
}

// 缓存里绝不落明文密码；密码单独加密存 store.passwords
function safeInstance(inst) { return { ...inst, defaultPassword: '' } }

function instanceLabel(instanceId) {
  for (const k of store.listKeys()) {
    const c = store.getCache(k.id)
    if (!c) continue
    const f = c.instances.find((x) => x.id === instanceId)
    if (f) return f.label || f.id
  }
  return ''
}

function publicInstance(inst, keyId, keyLabel) {
  return {
    ...safeInstance(inst),
    keyId,
    keyLabel,
    sshCommand: sshCommand(inst, SSH_PORT),
    hasPassword: !!store.getPassword(inst.id),
  }
}

// ---------------- 异步任务 ----------------

const tasks = new Map()
// 创建实例幂等：同一 requestId 只建一次任务，防止连点重复开真机烧钱
const createDedupe = new Map()

function newTask(keyId, label) {
  const id = require('node:crypto').randomBytes(8).toString('hex')
  const t = {
    id, keyId, label, state: 'running',
    steps: [], instanceId: '', ip: '', sshCommand: '',
    error: '', createdAt: Date.now(), finishedAt: 0,
  }
  tasks.set(id, t)
  // 只保留最近 100 个
  if (tasks.size > 100) {
    const oldest = [...tasks.values()].sort((a, b) => a.createdAt - b.createdAt)[0]
    tasks.delete(oldest.id)
  }
  return t
}

function step(t, label, status, detail = '') {
  const s = t.steps.find((x) => x.label === label)
  if (s) { s.status = status; s.detail = detail }
  else t.steps.push({ label, status, detail })
}

async function waitReady(client, instanceId, t) {
  for (let i = 0; i < POLL_MAX; i++) {
    const raw = await client.getInstance(instanceId)
    const inst = normalizeInstance(raw)
    step(t, '等待实例就绪', 'running', `status=${inst.status} power=${inst.powerStatus} ip=${inst.mainIp || '—'}`)
    const ready = inst.status === 'active' && inst.powerStatus === 'running' && inst.mainIp
    if (ready) return inst
    await sleep(POLL_INTERVAL)
  }
  throw new Error('等待实例就绪超时（10 分钟）')
}

async function finishCreate(t, client, inst) {
  step(t, '等待实例就绪', 'ok', inst.mainIp)
  // 更新缓存，让新实例立即可操作
  const c = store.getCache(t.keyId)
  const list = c ? c.instances.filter((x) => x.id !== inst.id) : []
  list.unshift(publicInstance(inst, t.keyId, ''))
  store.setCache(t.keyId, list)
  const probe = await probePort(inst.v4 || inst.v6, SSH_PORT)
  step(t, '探测 SSH 端口', probe ? 'ok' : 'fail', probe ? `${inst.mainIp}:${SSH_PORT} 可连接` : `${SSH_PORT} 端口暂不可连（可能仍在启动）`)
  t.instanceId = inst.id
  t.ip = inst.mainIp
  t.sshCommand = sshCommand(inst, SSH_PORT)
  t.state = 'done'
  t.finishedAt = Date.now()
}

async function runCreate(t, payload, opts = {}) {
  try {
    const client = clientFor(t.keyId)
    step(t, '提交创建请求', 'running')
    let inst
    try {
      inst = normalizeInstance(await client.createInstance(payload))
    } catch (e) {
      step(t, '提交创建请求', 'fail', e.message)
      throw e
    }
    step(t, '提交创建请求', 'ok', inst.id)
    // Vultr 的 default_password 只在创建响应里给一次，加密存下来
    if (inst.defaultPassword) store.setPassword(inst.id, inst.defaultPassword)
    if (opts.saveScript && payload.user_data) store.setScript(inst.id, payload.user_data)
    if (payload.user_data || payload.script_id) {
      step(t, '注入开机脚本', 'ok', payload.user_data ? 'cloud-init user_data（Vultr 无串口控制台，仅创建时注入）' : `startup script ${payload.script_id}`)
    }
    const final = await waitReady(client, inst.id, t)
    await finishCreate(t, client, { ...final, id: inst.id })
  } catch (e) {
    t.state = 'failed'
    t.error = e.message
    t.finishedAt = Date.now()
  }
}

async function runRebuild(t, oldId, overrides = {}) {
  try {
    const client = clientFor(t.keyId)
    const c = store.getCache(t.keyId)
    let old = c && c.instances.find((x) => x.id === oldId)
    if (!old) {
      // 缓存里没有（例如自愈触发时还未刷新过列表），实时拉取配置
      old = normalizeInstance(await client.getInstance(oldId))
    }
    const script = store.getScript(oldId)

    step(t, '删除旧实例', 'running')
    await client.deleteInstance(oldId)
    step(t, '删除旧实例', 'ok', '旧实例磁盘数据已销毁')

    const payload = {
      region: old.region,
      plan: old.plan,
      os_id: old.osId,
      label: old.label,
      hostname: old.hostname,
      tags: old.tags,
      ...(script ? { user_data: script } : {}),
      ...overrides,
    }
    step(t, '以相同配置创建新实例', 'running')
    const created = normalizeInstance(await client.createInstance(payload))
    step(t, '以相同配置创建新实例', 'ok', created.id)
    if (created.defaultPassword) store.setPassword(created.id, created.defaultPassword)
    store.setPassword(oldId, '')
    if (script) store.setScript(created.id, script)

    const final = await waitReady(client, created.id, t)
    store.moveScript(oldId, created.id)
    store.moveSelfHeal(oldId, created.id)
    // 从缓存移除旧实例，避免残留
    const cur = store.getCache(t.keyId)
    if (cur) store.setCache(t.keyId, cur.instances.filter((x) => x.id !== oldId))
    await finishCreate(t, client, { ...final, id: created.id })
  } catch (e) {
    t.state = 'failed'
    t.error = e.message
    t.finishedAt = Date.now()
    store.addEvent('rebuild', 'error', `${t.label} 失败：${e.message}`)
  }
}

// ---------------- 选项缓存 ----------------

async function loadOptions(force = false) {
  const cached = store.getOptions()
  if (!force && cached && Date.now() - cached.fetchedAt < OPTIONS_TTL) return cached
  const keys = store.listKeys()
  if (!keys.length) throw new Error('尚未添加任何 Vultr API Key')
  const client = clientFor(keys[0].id)
  const [regions, plans, os, sshKeys, startupScripts] = await Promise.all([
    client.listRegions(), client.listPlans(), client.listOS(),
    client.listSSHKeys().catch(() => []), client.listStartupScripts().catch(() => []),
  ])
  const out = {
    regions: regions.map((r) => ({ id: r.id, city: r.city || '', country: r.country || '', continent: r.continent || '' })),
    plans: plans.map((p) => ({ id: p.id, type: p.type || '', vcpu: p.vcpu_count || 0, ram: p.ram || 0, disk: p.disk || 0, bandwidth: p.bandwidth || 0, price: p.monthly_cost != null ? p.monthly_cost : (p.price || 0), locations: p.locations || [] })),
    os: os.map((o) => ({ id: o.id, name: o.name || '', family: o.family || '', arch: o.arch || '' })),
    sshKeys: sshKeys.map((k) => ({ id: k.id, name: k.name || '' })),
    startupScripts: startupScripts.map((s) => ({ id: s.id, name: s.name || '' })),
  }
  store.setOptions(out)
  return out
}

// ---------------- 后台监测（被墙自愈 / 账号组替换） ----------------

async function getInstanceLive(keyId, instanceId) {
  try {
    return normalizeInstance(await clientFor(keyId).getInstance(instanceId))
  } catch {
    const c = store.getCache(keyId)
    return c ? (c.instances.find((x) => x.id === instanceId) || null) : null
  }
}

async function listInstancesLive(keyId) {
  const raw = await clientFor(keyId).listInstances()
  return raw.map((i) => normalizeInstance(i))
}

// 探测接口返回 true = 连通，false = 被墙。
// 支持两种响应格式：
//   1) 自带 probe-agent：200/503 状态码 + {ok:true/false}
//   2) 外部检测 API（如 api.24kplus.com/ipcheck）：始终 200 + {code:1, data:{tcp:bool}}
//      参考 linode-panel internal/api/selfheal.go 的 parseBlockCheck
async function probeHttp(url, timeout = 8000) {
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(), timeout)
  try {
    const r = await fetch(url, {
      signal: controller.signal,
      headers: {
        // 模拟浏览器请求，避免第三方检测 API 因缺 headers 返回异常
        'Origin': 'https://www.idcoffer.com',
        'Accept-Language': 'zh-CN,zh;q=0.9,zh-TW;q=0.8,zh-HK;q=0.7,en-US;q=0.6,en;q=0.5',
        'User-Agent': 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36',
      },
    })
    if (r.status < 200 || r.status >= 400) return false
    // 2xx/3xx：尝试解析 JSON body 判断真实连通性
    try {
      const body = await r.json()
      // 外部 API 风格：{code:1, data:{ping, tcp}}
      if (body && typeof body.data === 'object' && body.data && 'tcp' in body.data) {
        return body.data.tcp === true
      }
      // probe-agent 风格：{ok: true/false}
      if (typeof body.ok === 'boolean') return body.ok
    } catch { /* 非 JSON 响应，回退到状态码判定 */ }
    return true
  } finally { clearTimeout(timer) }
}

async function waitTaskDone(taskId, maxMs = 12 * 60 * 1000) {
  const start = Date.now()
  while (Date.now() - start < maxMs) {
    const t = tasks.get(taskId)
    if (!t) throw new Error('任务不存在')
    if (t.state !== 'running') return t
    await sleep(2000)
  }
  throw new Error('等待任务完成超时')
}

const monitor = createMonitor({
  store,
  clientFor,
  getInstance: getInstanceLive,
  listInstancesLive,
  probeTcp: (host, port) => probePort(host, port, 5000),
  probeHttp,
  rebuildInstance: (keyId, instanceId, reason) => {
    const t = newTask(keyId, `${reason} ${instanceId}`)
    for (const l of ['删除旧实例', '以相同配置创建新实例', '等待实例就绪', '探测 SSH 端口']) step(t, l, 'pending')
    runRebuild(t, instanceId)
    return t.id
  },
  createOnAccount: (keyId, payload, label) => {
    const t = newTask(keyId, label)
    step(t, '提交创建请求', 'pending')
    if (payload.user_data || payload.script_id) step(t, '注入开机脚本', 'pending')
    step(t, '等待实例就绪', 'pending')
    step(t, '探测 SSH 端口', 'pending')
    runCreate(t, payload)
    return t.id
  },
  waitTask: waitTaskDone,
})

// ---------------- 路由 ----------------

const routes = []
// perm: null = 无需登录；'' = 需登录；其余 = 需该权限
function on(method, re, perm, fn) { routes.push({ method, re, perm, fn }) }

async function withHandler(ctx, fn) {
  try { await fn(ctx, ctx.match) }
  catch (e) {
    // 上游 Vultr 的 401 不能当成「面板会话过期」，否则前端会误把用户踢下线
    let code = e.status || 400
    if (e.name === 'VultrError') code = 400
    fail(ctx.res, code >= 400 && code < 600 ? code : 400, e.message)
  }
}

// ---- 认证 ----
on('POST', /^\/api\/auth\/login$/, null, async (ctx) => {
  const { username, password } = ctx.body
  const u = store.authenticate(String(username || ''), String(password || ''))
  if (!u) return fail(ctx.res, 401, '用户名或密码错误')
  const token = store.signSession({ uid: u.id, exp: Date.now() + SESSION_TTL })
  ctx.res.setHeader('Set-Cookie', `vp_session=${encodeURIComponent(token)}; HttpOnly; SameSite=Lax; Path=/; Max-Age=${SESSION_TTL / 1000}`)
  json(ctx.res, 200, u)
})

on('POST', /^\/api\/auth\/logout$/, null, (ctx) => {
  ctx.res.setHeader('Set-Cookie', 'vp_session=; HttpOnly; SameSite=Lax; Path=/; Max-Age=0')
  json(ctx.res, 200, { ok: true })
})

on('GET', /^\/api\/auth\/me$/, '', (ctx) => json(ctx.res, 200, ctx.user))

on('PUT', /^\/api\/auth\/password$/, '', (ctx) => {
  const { oldPassword, newPassword } = ctx.body
  if (!newPassword || String(newPassword).length < 6) return fail(ctx.res, 400, '新密码至少 6 位')
  if (!store.changePassword(ctx.user.id, String(oldPassword || ''), String(newPassword))) {
    return fail(ctx.res, 400, '原密码不正确')
  }
  json(ctx.res, 200, { ok: true })
})

// ---- 账号（API Key）----
on('GET', /^\/api\/account\/tokens$/, '', (ctx) => json(ctx.res, 200, store.listKeys(ctx.user.id)))

on('POST', /^\/api\/account\/tokens$/, '', (ctx) => {
  const { label, apiKey } = ctx.body
  const k = store.addKey(ctx.user.id, label, apiKey)
  json(ctx.res, 201, k)
})

on('DELETE', /^\/api\/account\/tokens\/([^/]+)$/, '', (ctx) => {
  const k = store.listKeys(ctx.user.id).find((x) => x.id === ctx.match[1])
  if (!k) return fail(ctx.res, 404, '账号不存在')
  store.deleteKey(k.id)
  json(ctx.res, 200, { ok: true })
})

// 账号健康：余额 / 可用额度 / 凭证有效性 / IP ACL 排查
on('GET', /^\/api\/account\/health$/, '', async (ctx) => {
  const ks = store.listKeys(ctx.user.id)
  const out = await Promise.all(ks.map(async (k) => {
    const s = await monitor.accountStatus(k.id)
    return { ...s, label: k.label, tail: k.tail }
  }))
  json(ctx.res, 200, out)
})

// 单个账号可用性检测：凭证 / 可用额度 / 开机权限
on('POST', /^\/api\/account\/tokens\/([^/]+)\/check$/, '', async (ctx) => {
  const k = store.listKeys(ctx.user.id).find((x) => x.id === ctx.match[1])
  if (!k) return fail(ctx.res, 404, '账号不存在')
  const s = await monitor.accountStatus(k.id)
  json(ctx.res, 200, { ...s, label: k.label, tail: k.tail })
})

on('GET', /^\/api\/account\/options$/, '', async (ctx) => {
  const force = ctx.url.searchParams.get('force') === '1'
  json(ctx.res, 200, await loadOptions(force))
})

on('POST', /^\/api\/account\/options\/refresh$/, '', async (ctx) => {
  json(ctx.res, 200, await loadOptions(true))
})

// ---- 实例列表 / 刷新 ----
on('GET', /^\/api\/instances$/, 'view', (ctx) => {
  const out = []
  for (const k of store.keysForUser(ctx.user.id)) {
    const c = store.getCache(k.id)
    if (!c) continue
    for (const inst of c.instances) {
      out.push({
        ...publicInstance(inst, k.id, k.label),
        stale: !!c.stale,
        cachedAt: c.fetchedAt,
      })
    }
  }
  json(ctx.res, 200, { instances: out, cachedAt: out.length ? Math.min(...out.map((x) => x.cachedAt)) : 0 })
})

on('POST', /^\/api\/instances\/refresh$/, 'view', async (ctx) => {
  const ks = store.listKeys(ctx.user.id)
  const only = ctx.body.keyId ? ks.filter((k) => k.id === ctx.body.keyId) : ks
  const results = await Promise.all(only.map(async (k) => {
    try {
      const raw = await clientFor(k.id).listInstances()
      const list = raw.map((i) => safeInstance(normalizeInstance(i)))
      store.setCache(k.id, list)
      return { keyId: k.id, label: k.label, ok: true, count: list.length }
    } catch (e) {
      const c = store.getCache(k.id)
      if (c) { c.stale = true; store.save() }
      return { keyId: k.id, label: k.label, ok: false, error: e.message, cached: !!c }
    }
  }))
  json(ctx.res, 200, { results })
})

on('GET', /^\/api\/instances\/([^/]+)\/status$/, 'view', async (ctx) => {
  const { keyId, inst } = resolveInstance(ctx.user, ctx.match[1])
  const raw = await clientFor(keyId).getInstance(inst.id)
  const fresh = normalizeInstance(raw)
  const c = store.getCache(keyId)
  if (c) {
    const i = c.instances.findIndex((x) => x.id === inst.id)
    if (i >= 0) c.instances[i] = safeInstance(fresh)
    store.save()
  }
  json(ctx.res, 200, publicInstance(fresh, keyId, ''))
})

// ---- 电源操作 ----
for (const [action, perm, label] of [['start', 'power', '开机'], ['halt', 'power', '关机'], ['reboot', 'power', '重启']]) {
  on('POST', new RegExp(`^/api/instances/([^/]+)/${action}$`), perm, async (ctx) => {
    const { keyId, inst } = resolveInstance(ctx.user, ctx.match[1])
    await clientFor(keyId)[action](inst.id)
    store.markStale(keyId)
    json(ctx.res, 200, { ok: true, message: `${inst.label || inst.id} 已${label}` })
  })
}

on('DELETE', /^\/api\/instances\/([^/]+)$/, 'create', async (ctx) => {
  const { keyId, inst } = resolveInstance(ctx.user, ctx.match[1])
  await clientFor(keyId).deleteInstance(inst.id)
  const c = store.getCache(keyId)
  if (c) store.setCache(keyId, c.instances.filter((x) => x.id !== inst.id))
  store.setScript(inst.id, '')
  store.setPassword(inst.id, '')
  json(ctx.res, 200, { ok: true, message: `${inst.label || inst.id} 已删除，计费停止` })
})

// ---- 开机脚本（user_data）----
on('GET', /^\/api\/instances\/([^/]+)\/script$/, 'script', (ctx) => {
  const { inst } = resolveInstance(ctx.user, ctx.match[1])
  json(ctx.res, 200, { script: store.getScript(inst.id) })
})

on('PUT', /^\/api\/instances\/([^/]+)\/script$/, 'script', (ctx) => {
  const { inst } = resolveInstance(ctx.user, ctx.match[1])
  store.setScript(inst.id, String(ctx.body.script || ''))
  json(ctx.res, 200, { ok: true })
})

on('GET', /^\/api\/instances\/([^/]+)\/password$/, 'script', (ctx) => {
  const { inst } = resolveInstance(ctx.user, ctx.match[1])
  const password = store.getPassword(inst.id)
  json(ctx.res, 200, { password, note: password ? '' : '未保存初始密码（该实例可能不是通过本面板创建的）' })
})

// ---- 创建实例 ----
on('POST', /^\/api\/account\/instances$/, 'create', async (ctx) => {
  const b = ctx.body || {}
  const k = store.listKeys(ctx.user.id).find((x) => x.id === b.keyId)
  if (!k) return fail(ctx.res, 400, '请选择有效的 Vultr 账号')
  if (!b.region || !b.plan || !b.os_id) return fail(ctx.res, 400, '地区 / 套餐 / 系统为必填')

  // 幂等：重复 requestId 直接返回原任务，不重复创建
  const reqId = b.requestId ? String(b.requestId) : ''
  if (reqId) {
    const existing = createDedupe.get(reqId)
    if (existing && tasks.has(existing)) return json(ctx.res, 200, { taskId: existing, duplicate: true })
  }

  const payload = {
    region: String(b.region),
    plan: String(b.plan),
    os_id: Number(b.os_id),
    label: String(b.label || 'vultr-panel'),
    ...(b.hostname ? { hostname: String(b.hostname) } : {}),
    ...(Array.isArray(b.sshkey_id) && b.sshkey_id.length ? { sshkey_id: b.sshkey_id } : {}),
    ...(b.script_id ? { script_id: String(b.script_id) } : {}),
    ...(b.user_data ? { user_data: String(b.user_data) } : {}),
    ...(Array.isArray(b.tags) && b.tags.length ? { tags: b.tags } : {}),
    ...(b.enable_ipv6 ? { enable_ipv6: true } : {}),
    ...(b.backups === 'enabled' ? { backups: 'enabled' } : {}),
    ...(b.ddos_protection ? { ddos_protection: true } : {}),
    ...(b.firewall_group_id ? { firewall_group_id: String(b.firewall_group_id) } : {}),
    activation_email: false,
  }

  if (b.allowAllFirewall) {
    try {
      payload.firewall_group_id = await clientFor(k.id).ensureAllowAllFirewall()
    } catch (e) {
      // 尽力而为：防火墙失败不阻塞开机，但把原因回给前端
      ctx.firewallWarning = e.message
    }
  }

  const t = newTask(k.id, `创建 ${payload.label}`)
  step(t, '提交创建请求', 'pending')
  if (payload.user_data || payload.script_id) step(t, '注入开机脚本', 'pending')
  step(t, '等待实例就绪', 'pending')
  step(t, '探测 SSH 端口', 'pending')
  runCreate(t, payload, { saveScript: !!b.saveScript }) // 后台执行
  if (reqId) {
    createDedupe.set(reqId, t.id)
    if (createDedupe.size > 500) createDedupe.delete(createDedupe.keys().next().value)
  }
  json(ctx.res, 202, { taskId: t.id, firewallWarning: ctx.firewallWarning || '' })
})

// ---- 删机重建 ----
on('POST', /^\/api\/instances\/([^/]+)\/rebuild$/, 'create', async (ctx) => {
  const { keyId, inst } = resolveInstance(ctx.user, ctx.match[1])
  const t = newTask(keyId, `重建 ${inst.label || inst.id}`)
  for (const l of ['删除旧实例', '以相同配置创建新实例', '等待实例就绪', '探测 SSH 端口']) step(t, l, 'pending')
  runRebuild(t, inst.id)
  json(ctx.res, 202, { taskId: t.id })
})

// ---- 任务 ----
on('GET', /^\/api\/tasks$/, 'view', (ctx) => {
  const list = [...tasks.values()].sort((a, b) => b.createdAt - a.createdAt).slice(0, 50)
  json(ctx.res, 200, list)
})
on('GET', /^\/api\/tasks\/([^/]+)$/, 'view', (ctx) => {
  const t = tasks.get(ctx.match[1])
  if (!t) return fail(ctx.res, 404, '任务不存在')
  json(ctx.res, 200, t)
})

// ---- 被墙自愈（按实例）----
const SELF_HEAL_FIELDS = ['enabled', 'port', 'intervalSec', 'failThreshold', 'maxRebuildPerDay', 'probeUrl']

on('GET', /^\/api\/self-heal$/, 'view', (ctx) => {
  const list = store.listSelfHeal().map((c) => {
    const found = instanceLabel(c.instanceId)
    return { ...c, label: found }
  })
  json(ctx.res, 200, list)
})

on('GET', /^\/api\/instances\/([^/]+)\/self-heal$/, 'view', (ctx) => {
  const { keyId, inst } = resolveInstance(ctx.user, ctx.match[1])
  const cfg = store.getSelfHeal(inst.id) || { instanceId: inst.id, enabled: false, port: 22, intervalSec: 300, failThreshold: 3, maxRebuildPerDay: 3, probeUrl: '', failCount: 0, lastStatus: '未配置' }
  json(ctx.res, 200, { ...cfg, keyId, label: inst.label })
})

on('PUT', /^\/api\/instances\/([^/]+)\/self-heal$/, 'create', (ctx) => {
  const { keyId, inst } = resolveInstance(ctx.user, ctx.match[1])
  const patch = { keyId }
  for (const f of SELF_HEAL_FIELDS) if (ctx.body[f] !== undefined) patch[f] = ctx.body[f]
  if (patch.port) patch.port = Number(patch.port)
  if (patch.intervalSec) patch.intervalSec = Math.max(30, Number(patch.intervalSec))
  if (patch.failThreshold) patch.failThreshold = Math.min(20, Math.max(1, Number(patch.failThreshold)))
  if (patch.maxRebuildPerDay) patch.maxRebuildPerDay = Math.min(20, Math.max(0, Number(patch.maxRebuildPerDay)))
  const cfg = store.setSelfHeal(inst.id, patch)
  store.addEvent('self-heal', 'info', `${inst.label || inst.id} 自愈配置已${cfg.enabled ? '开启' : '关闭'}（端口 ${cfg.port}，阈值 ${cfg.failThreshold} 次，每日上限 ${cfg.maxRebuildPerDay} 次）`)
  json(ctx.res, 200, cfg)
})

on('DELETE', /^\/api\/instances\/([^/]+)\/self-heal$/, 'create', (ctx) => {
  const { inst } = resolveInstance(ctx.user, ctx.match[1])
  store.deleteSelfHeal(inst.id)
  json(ctx.res, 200, { ok: true })
})

on('POST', /^\/api\/instances\/([^/]+)\/self-heal\/check$/, 'create', async (ctx) => {
  const { inst } = resolveInstance(ctx.user, ctx.match[1])
  const r = await monitor.checkInstanceNow(inst.id)
  json(ctx.res, 200, { result: r, config: store.getSelfHeal(inst.id) })
})

// ---- 账号组（故障替换）----
on('GET', /^\/api\/account-groups$/, 'view', (ctx) => json(ctx.res, 200, store.listAccountGroups()))

on('POST', /^\/api\/account-groups$/, 'create', (ctx) => {
  const b = ctx.body || {}
  if (!Array.isArray(b.keyIds) || b.keyIds.length < 2) return fail(ctx.res, 400, '账号组至少需要 2 个账号')
  const owned = store.listKeys(ctx.user.id).map((k) => k.id)
  if (!b.keyIds.every((kid) => owned.includes(kid))) return fail(ctx.res, 403, '只能把自己的账号加入组')
  json(ctx.res, 201, store.createAccountGroup(b))
})

on('PATCH', /^\/api\/account-groups\/([^/]+)$/, 'create', (ctx) => {
  json(ctx.res, 200, store.updateAccountGroup(ctx.match[1], ctx.body || {}))
})

on('DELETE', /^\/api\/account-groups\/([^/]+)$/, 'create', (ctx) => {
  store.deleteAccountGroup(ctx.match[1])
  json(ctx.res, 200, { ok: true })
})

on('POST', /^\/api\/account-groups\/([^/]+)\/check$/, 'create', async (ctx) => {
  const r = await monitor.checkGroupNow(ctx.match[1])
  json(ctx.res, 200, { result: r, group: store.getAccountGroup(ctx.match[1]) })
})

on('POST', /^\/api\/account-groups\/([^/]+)\/reset$/, 'create', (ctx) => {
  store.resetQuarantine(ctx.match[1], ctx.body && ctx.body.keyId)
  json(ctx.res, 200, { ok: true })
})

on('GET', /^\/api\/events$/, 'view', (ctx) => {
  const limit = Math.min(300, Number(ctx.url.searchParams.get('limit') || 100))
  json(ctx.res, 200, store.listEvents(limit))
})

// ---- 用户与权限组（admin）----
on('GET', /^\/api\/users$/, 'admin', (ctx) => json(ctx.res, 200, store.listUsers()))
on('GET', /^\/api\/groups$/, 'admin', (ctx) => json(ctx.res, 200, store.listGroups()))
on('POST', /^\/api\/users$/, 'admin', (ctx) => {
  const { username, password, groupId } = ctx.body
  if (!username || !password) return fail(ctx.res, 400, '用户名和密码必填')
  json(ctx.res, 201, store.createUser(String(username), String(password), String(groupId)))
})
on('PATCH', /^\/api\/users\/([^/]+)$/, 'admin', (ctx) => {
  json(ctx.res, 200, store.updateUser(ctx.match[1], ctx.body || {}))
})
on('DELETE', /^\/api\/users\/([^/]+)$/, 'admin', (ctx) => {
  store.deleteUser(ctx.match[1])
  json(ctx.res, 200, { ok: true })
})

// ---------------- 静态资源 ----------------

const MIME = { '.html': 'text/html; charset=utf-8', '.js': 'text/javascript; charset=utf-8', '.css': 'text/css; charset=utf-8', '.svg': 'image/svg+xml', '.ico': 'image/x-icon' }

function serveStatic(req, res, pathname) {
  let rel = decodeURIComponent(pathname).replace(/^\/+/, '')
  if (!rel) rel = 'index.html'
  const full = path.resolve(WEB_DIR, rel)
  if (!full.startsWith(WEB_DIR + path.sep) && full !== path.join(WEB_DIR, 'index.html')) {
    return fail(res, 403, '禁止访问')
  }
  let file = full
  try {
    if (!fs.existsSync(file) || fs.statSync(file).isDirectory()) file = path.join(WEB_DIR, 'index.html')
  } catch { file = path.join(WEB_DIR, 'index.html') }
  fs.readFile(file, (err, data) => {
    if (err) return fail(res, 404, '页面不存在')
    res.writeHead(200, { 'Content-Type': MIME[path.extname(file)] || 'application/octet-stream', 'Cache-Control': 'no-cache' })
    res.end(data)
  })
}

// ---------------- HTTP 入口 ----------------

const server = http.createServer(async (req, res) => {
  const url = new URL(req.url, `http://${req.headers.host || 'localhost'}`)
  const pathname = url.pathname
  if (!pathname.startsWith('/api/')) return serveStatic(req, res, pathname)

  let body = {}
  if (req.method !== 'GET' && req.method !== 'DELETE') {
    try { body = await readBody(req) } catch (e) { return fail(res, 400, e.message) }
  }

  const token = parseCookies(req).vp_session
  const user = store.verifySession(token)

  for (const r of routes) {
    if (r.method !== req.method) continue
    const m = pathname.match(r.re)
    if (!m) continue
    if (r.perm !== null && !user) return fail(res, 401, '未登录或登录已过期')
    if (r.perm && !user.perms.includes(r.perm)) return fail(res, 403, `缺少 ${r.perm} 权限`)
    const ctx = { req, res, url, body, user, match: m, firewallWarning: '' }
    return withHandler(ctx, r.fn)
  }
  fail(res, 404, '接口不存在')
})

// 后台监测：被墙自愈 + 账号组替换。设 PANEL_MONITOR=0 可关闭（调试用）
if (process.env.PANEL_MONITOR !== '0') {
  const tickMs = Number(process.env.PANEL_MONITOR_TICK || 60000)
  monitor.start(tickMs)
  console.log(`后台监测已启动（被墙自愈 / 账号组替换，tick=${tickMs}ms）`)
  if (!process.env.PANEL_SELF_HEAL_PROBE) {
    console.log('自愈探测方式：面板本机 TCP 直连。要从国内探测被墙，设置 PANEL_SELF_HEAL_PROBE（支持 {ip} {port} 占位，可用自带 probe-agent 或第三方 API 如 api.24kplus.com/ipcheck）')
  }
}

server.listen(PORT, BIND, () => {
  console.log(`vultr-panel 已启动: http://${BIND}:${PORT}`)
  console.log(`Vultr API: ${DEFAULT_BASE}`)
  console.log(`状态文件: ${STATE_PATH}`)
  if (store.initialAdminPassword) {
    console.log(`初始管理员账号：admin / 密码：${store.initialAdminPassword}（请尽快登录修改）`)
  }
  console.log('提示：Vultr 后台 Account → API → Access Control 需放行本面板服务器出口 IP')
})

function shutdown() {
  console.log('正在关闭…')
  server.close(() => process.exit(0))
  setTimeout(() => process.exit(0), 3000).unref()
}
process.on('SIGINT', shutdown)
process.on('SIGTERM', shutdown)
