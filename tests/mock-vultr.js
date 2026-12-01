'use strict'
// 本地 Vultr API v2 模拟器：离线跑通「刷新 → 创建 → 轮询 → 电源 → 重建 → 删除」全流程，
// 以及「被墙自愈」「账号组替换」。不需要真实 API Key，也不会产生任何费用。
// 用法：node tests/mock-vultr.js  （默认监听 127.0.0.1:8788）
//
// 按 token 隔离账号空间；token 里含特定字符串可模拟账号状态：
//   含 POOR → /account 返回 balance=100（可用额度 -100，触发余额不足替换）
//   含 BAD  → 所有请求返回 401（模拟凭证失效）

const http = require('node:http')
const PORT = Number(process.env.MOCK_PORT || 8788)
const spaces = new Map() // token -> Map<instanceId, instance>
const getCount = new Map()
let seq = 0

function spaceFor(token) {
  if (!spaces.has(token)) spaces.set(token, new Map())
  return spaces.get(token)
}

function body(req) {
  return new Promise((resolve) => {
    let raw = ''
    req.on('data', (c) => { raw += c })
    req.on('end', () => { try { resolve(raw ? JSON.parse(raw) : {}) } catch { resolve({}) } })
  })
}

function send(res, code, obj) {
  const s = JSON.stringify(obj)
  res.writeHead(code, { 'Content-Type': 'application/json' })
  res.end(s)
}

function paged(items, field) {
  return { [field]: items, meta: { total: items.length, links: { next: '', prev: '' } } }
}

function makeInstance(payload, pending) {
  const id = `mock-${Date.now().toString(36)}-${++seq}`
  const inst = {
    id,
    os: 'Ubuntu 24.04 x64',
    os_id: payload.os_id || 1743,
    ram: 2048, disk: 55, vcpu_count: 1,
    region: payload.region || 'nrt',
    plan: payload.plan || 'vc2-1c-2gb',
    label: payload.label || 'vultr-panel',
    hostname: payload.hostname || '',
    main_ip: pending ? '0.0.0.0' : `203.0.113.${10 + seq}`,
    v6_main_ip: '',
    default_password: `MockPass-${seq}`,
    date_created: new Date().toISOString(),
    status: pending ? 'pending' : 'active',
    power_status: pending ? 'starting' : 'running',
    server_status: pending ? 'installing' : 'ok',
    tags: payload.tags || [],
    firewall_group_id: payload.firewall_group_id || '',
    features: [],
  }
  getCount.set(id, 0)
  return inst
}

const server = http.createServer(async (req, res) => {
  const u = new URL(req.url, 'http://localhost')
  const p = u.pathname.replace(/^\/v2/, '')
  // 公开的连通性探测端点：模拟"从国内探测"。TEST-NET-3 地址一律判定为被墙
  if (p === '/probe') {
    const ip = u.searchParams.get('ip') || ''
    const blocked = ip.startsWith('203.0.113.')
    return send(res, blocked ? 500 : 200, { ok: !blocked, ip })
  }
  const auth = req.headers.authorization || ''
  if (!auth) return send(res, 401, { error: 'Invalid API token.' })
  const token = auth.replace(/^Bearer\s+/i, '')
  if (token.includes('BAD')) return send(res, 401, { error: 'Invalid API token.' })
  const instances = spaceFor(token)

  // ---- 选项（公开数据，各账号共享）----
  if (p === '/regions' && req.method === 'GET') return send(res, 200, paged([
    { id: 'nrt', city: 'Tokyo', country: 'JP', continent: 'Asia' },
    { id: 'sgp', city: 'Singapore', country: 'SG', continent: 'Asia' },
  ], 'regions'))
  if (p === '/plans' && req.method === 'GET') return send(res, 200, paged([
    { id: 'vc2-1c-2gb', type: 'vc2', vcpu_count: 1, ram: 2048, disk: 55, bandwidth: 2048, monthly_cost: 12, locations: ['nrt', 'sgp'] },
    { id: 'vhf-1c-2gb', type: 'vhf', vcpu_count: 1, ram: 2048, disk: 64, bandwidth: 2048, monthly_cost: 12, locations: ['nrt'] },
  ], 'plans'))
  if (p === '/os' && req.method === 'GET') return send(res, 200, paged([
    { id: 1743, name: 'Ubuntu 24.04 x64', family: 'ubuntu', arch: 'x64' },
    { id: 387, name: 'Ubuntu 22.04 x64', family: 'ubuntu', arch: 'x64' },
  ], 'os'))
  if (p === '/ssh-keys' && req.method === 'GET') return send(res, 200, paged([{ id: 'ssh-1', name: 'my-key' }], 'ssh_keys'))
  if (p === '/startup-scripts' && req.method === 'GET') return send(res, 200, paged([{ id: 'sc-1', name: 'init' }], 'startup_scripts'))

  if (p === '/account' && req.method === 'GET') {
    // balance 为负 = 有信用额度；POOR 账号模拟欠费（可用额度为负）
    const poor = token.includes('POOR')
    return send(res, 200, { account: {
      balance: poor ? 100 : -300,
      pending_charges: poor ? 0 : 0,
      email: 'mock@example.com', name: poor ? 'Poor Account' : 'Mock',
    } })
  }

  // ---- 防火墙 ----
  if (p === '/firewalls' && req.method === 'GET') return send(res, 200, paged([{ id: 'fw-1', description: 'vultr-panel-allow-all' }], 'firewalls'))
  if (p === '/firewalls' && req.method === 'POST') return send(res, 202, { firewall_group: { id: 'fw-new' } })
  if (/^\/firewalls\/[^/]+\/rules$/.test(p) && req.method === 'POST') return send(res, 202, { firewall_rule: {} })

  // ---- 实例 ----
  if (p === '/instances' && req.method === 'GET') return send(res, 200, paged([...instances.values()], 'instances'))
  if (p === '/instances' && req.method === 'POST') {
    const b = await body(req)
    const inst = makeInstance(b, true)
    instances.set(inst.id, inst)
    return send(res, 202, { instance: inst })
  }
  const m = p.match(/^\/instances\/([^/]+)(?:\/(start|halt|reboot))?$/)
  if (m) {
    const id = decodeURIComponent(m[1])
    const inst = instances.get(id)
    if (!inst) return send(res, 404, { error: 'Instance not found' })
    if (req.method === 'GET') {
      // 第一次 GET 仍 pending，第二次起转 active：模拟创建后的状态收敛
      const n = (getCount.get(id) || 0) + 1
      getCount.set(id, n)
      if (n >= 2 && inst.status === 'pending') {
        inst.status = 'active'; inst.power_status = 'running'; inst.server_status = 'ok'
        inst.main_ip = `203.0.113.${10 + (seq % 200)}`
      }
      return send(res, 200, { instance: { ...inst } })
    }
    if (req.method === 'DELETE') { instances.delete(id); return send(res, 204, {}) }
    if (req.method === 'POST' && m[2]) {
      inst.power_status = m[2] === 'halt' ? 'stopped' : 'running'
      return send(res, 204, {})
    }
  }
  return send(res, 404, { error: 'Not found: ' + p })
})

server.listen(PORT, '127.0.0.1', () => console.log(`mock-vultr 已启动: http://127.0.0.1:${PORT}/v2（POOR=欠费账号，BAD=失效凭证）`))
