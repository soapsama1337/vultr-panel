'use strict'
// Vultr API v2 客户端：对齐参考项目 internal/linode/client.go
// 差异：UUID 字符串 ID、cursor 分页、region/plan/os_id 字段、无 Lish 控制台

const DEFAULT_BASE = process.env.VULTR_API_BASE || 'https://api.vultr.com/v2'

class VultrError extends Error {
  constructor(status, message) {
    super(message)
    this.name = 'VultrError'
    this.status = status
  }
}

function friendlyError(status, raw) {
  let msg = ''
  try {
    const p = JSON.parse(raw)
    msg = p.error || p.message || (p.errors && p.errors[0] && (p.errors[0].reason || p.errors[0].message)) || ''
  } catch { /* 非 JSON */ }
  if (!msg) msg = raw.slice(0, 300) || `HTTP ${status}`
  if (status === 401 || status === 403) {
    msg += '（检查 API Key 是否正确，以及面板服务器出口 IP 是否在 Vultr 后台 Account → API → Access Control 白名单内）'
  }
  return new VultrError(status, `Vultr API HTTP ${status}: ${msg}`)
}

class VultrClient {
  constructor(token, opts = {}) {
    this.token = token
    this.baseURL = (opts.baseURL || DEFAULT_BASE).replace(/\/$/, '')
    this.timeout = opts.timeout || 30000
  }

  async request(method, endpoint, body) {
    const url = endpoint.startsWith('http') ? endpoint : this.baseURL + endpoint
    const controller = new AbortController()
    const timer = setTimeout(() => controller.abort(), this.timeout)
    let resp
    try {
      resp = await fetch(url, {
        method,
        headers: {
          Authorization: `Bearer ${this.token}`,
          Accept: 'application/json',
          ...(body !== undefined ? { 'Content-Type': 'application/json' } : {}),
          'User-Agent': 'vultr-panel/0.1',
        },
        body: body === undefined ? undefined : JSON.stringify(body),
        signal: controller.signal,
      })
    } catch (e) {
      clearTimeout(timer)
      throw new VultrError(0, e.name === 'AbortError' ? 'Vultr API 请求超时' : `无法连接 Vultr API：${e.message}`)
    }
    clearTimeout(timer)
    const raw = await resp.text()
    if (resp.status < 200 || resp.status >= 300) throw friendlyError(resp.status, raw)
    if (!raw) return {}
    try { return JSON.parse(raw) } catch { return {} }
  }

  // Vultr v2 分页：?per_page=100&cursor=xxx，meta.links.next 为下一页 cursor
  async paginate(endpoint, field) {
    const all = []
    let cursor = ''
    for (let guard = 0; guard < 50; guard++) {
      const sep = endpoint.includes('?') ? '&' : '?'
      let url = `${endpoint}${sep}per_page=100`
      if (cursor) url += `&cursor=${encodeURIComponent(cursor)}`
      const data = await this.request('GET', url)
      const page = Array.isArray(data[field]) ? data[field] : []
      all.push(...page)
      let next = (data.meta && data.meta.links && data.meta.links.next) || ''
      if (typeof next === 'string' && next.startsWith('http')) {
        try { next = new URL(next).searchParams.get('cursor') || '' } catch { next = '' }
      }
      if (!next || page.length === 0) break
      cursor = String(next)
    }
    return all
  }

  // ---------- 实例 ----------
  listInstances() { return this.paginate('/instances', 'instances') }
  getInstance(id) { return this.request('GET', `/instances/${encodeURIComponent(id)}`).then((d) => d.instance || d) }
  async createInstance(payload) {
    const d = await this.request('POST', '/instances', payload)
    return d.instance || d
  }
  start(id) { return this.request('POST', `/instances/${encodeURIComponent(id)}/start`) }
  halt(id) { return this.request('POST', `/instances/${encodeURIComponent(id)}/halt`) }
  reboot(id) { return this.request('POST', `/instances/${encodeURIComponent(id)}/reboot`) }
  deleteInstance(id) { return this.request('DELETE', `/instances/${encodeURIComponent(id)}`) }
  patchInstance(id, payload) { return this.request('PATCH', `/instances/${encodeURIComponent(id)}`, payload) }

  // ---------- 下拉选项 ----------
  listRegions() { return this.paginate('/regions', 'regions') }
  listPlans() { return this.paginate('/plans', 'plans') }
  listOS() { return this.paginate('/os', 'os') }
  listSSHKeys() { return this.paginate('/ssh-keys', 'ssh_keys') }
  listStartupScripts() { return this.paginate('/startup-scripts', 'startup_scripts') }
  getAccount() { return this.request('GET', '/account').then((d) => d.account || d) }

  // ---------- 防火墙（尽力而为，失败不阻塞创建）----------
  listFirewalls() { return this.paginate('/firewalls', 'firewalls') }
  createFirewallGroup(description) {
    return this.request('POST', '/firewalls', { description }).then((d) => d.firewall_group || d)
  }
  createFirewallRule(groupId, rule) {
    return this.request('POST', `/firewalls/${encodeURIComponent(groupId)}/rules`, rule)
  }

  // 找到或创建「允许全部」防火墙组
  async ensureAllowAllFirewall() {
    const list = await this.listFirewalls()
    const found = list.find((f) => f.description === 'vultr-panel-allow-all')
    if (found) return found.id
    const group = await this.createFirewallGroup('vultr-panel-allow-all')
    const gid = group.id || group.firewall_group_id
    const rules = [
      { ip_type: 'v4', protocol: 'tcp', subnet: '0.0.0.0', subnet_size: 0, port: '1:65535' },
      { ip_type: 'v4', protocol: 'udp', subnet: '0.0.0.0', subnet_size: 0, port: '1:65535' },
      { ip_type: 'v4', protocol: 'icmp', subnet: '0.0.0.0', subnet_size: 0 },
      { ip_type: 'v6', protocol: 'tcp', subnet: '::', subnet_size: 0, port: '1:65535' },
      { ip_type: 'v6', protocol: 'udp', subnet: '::', subnet_size: 0, port: '1:65535' },
      { ip_type: 'v6', protocol: 'icmp', subnet: '::', subnet_size: 0 },
    ]
    for (const r of rules) {
      try { await this.createFirewallRule(gid, r) } catch { /* 尽力而为 */ }
    }
    return gid
  }
}

function normalizeInstance(inst) {
  const v6 = inst.v6_main_ip && inst.v6_main_ip !== '' ? inst.v6_main_ip : ''
  const ip = inst.main_ip && inst.main_ip !== '0.0.0.0' ? inst.main_ip : v6
  return {
    id: inst.id,
    label: inst.label || '',
    hostname: inst.hostname || '',
    status: inst.status || '',
    powerStatus: inst.power_status || '',
    serverStatus: inst.server_status || '',
    region: inst.region || '',
    plan: inst.plan || '',
    os: inst.os || '',
    osId: inst.os_id || 0,
    mainIp: ip || '',
    v4: inst.main_ip && inst.main_ip !== '0.0.0.0' ? inst.main_ip : '',
    v6,
    defaultPassword: inst.default_password || '',
    vcpuCount: inst.vcpu_count || 0,
    ram: inst.ram || 0,
    disk: inst.disk || 0,
    tags: inst.tags || [],
    dateCreated: inst.date_created || '',
    firewallGroupId: inst.firewall_group_id || '',
    features: inst.features || [],
  }
}

function sshCommand(inst, port = 22) {
  if (!inst.mainIp) return ''
  const p = Number(port) === 22 ? '' : ` -p ${Number(port)}`
  return `ssh${p} root@${inst.mainIp}`
}

module.exports = { VultrClient, VultrError, normalizeInstance, sshCommand, DEFAULT_BASE }
