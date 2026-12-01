'use strict'
// 持久化层：对齐参考项目 internal/store
//  - SQLite → 单文件 JSON（原子写 + 0600）
//  - AES-256-GCM 加密 API Key / 开机脚本；scrypt 哈希密码
//  - 用户 / 权限组 / 多账号聚合 / 实例缓存 / 选项缓存

const crypto = require('node:crypto')
const fs = require('node:fs')
const path = require('node:path')

const PERMS = ['view', 'power', 'create', 'script', 'admin']
const BUILTIN_GROUPS = [
  { name: '管理员', perms: [...PERMS] },
  { name: '只读', perms: ['view'] },
  { name: '运维', perms: ['view', 'power', 'create', 'script'] },
]

function uid() {
  return crypto.randomBytes(8).toString('hex')
}

function randomPassword() {
  return crypto.randomBytes(12).toString('base64url')
}

// ---------- 加密 ----------

function deriveKeys(secret) {
  return {
    enc: crypto.createHash('sha256').update('vultr-panel:enc:').update(secret).digest(),
    session: crypto.createHash('sha256').update('vultr-panel:session:').update(secret).digest(),
  }
}

function encrypt(text, key) {
  const iv = crypto.randomBytes(12)
  const cipher = crypto.createCipheriv('aes-256-gcm', key, iv)
  const data = Buffer.concat([cipher.update(String(text), 'utf8'), cipher.final()])
  return {
    iv: iv.toString('base64'),
    tag: cipher.getAuthTag().toString('base64'),
    data: data.toString('base64'),
  }
}

function decrypt(blob, key) {
  const decipher = crypto.createDecipheriv('aes-256-gcm', key, Buffer.from(blob.iv, 'base64'))
  decipher.setAuthTag(Buffer.from(blob.tag, 'base64'))
  return Buffer.concat([
    decipher.update(Buffer.from(blob.data, 'base64')),
    decipher.final(),
  ]).toString('utf8')
}

function hashPassword(password, salt) {
  return crypto.scryptSync(password, salt, 64).toString('hex')
}

function verifyPassword(password, salt, hash) {
  const actual = Buffer.from(hashPassword(password, salt), 'hex')
  const expected = Buffer.from(hash, 'hex')
  return actual.length === expected.length && crypto.timingSafeEqual(actual, expected)
}

// ---------- 状态 ----------

function emptyState() {
  const groups = BUILTIN_GROUPS.map((g, i) => ({ id: `g${i + 1}`, ...g }))
  return {
    version: 1,
    groups,
    users: [],
    keys: [],
    scripts: {},        // instanceId -> user_data 文本
    passwords: {},      // instanceId -> 加密后的初始 root 密码
    selfHeal: {},       // instanceId -> 被墙自愈配置 + 运行时状态
    accountGroups: [],  // 账号组（故障替换）
    events: [],         // 事件日志（最近 300 条）
    cache: {},          // keyId -> { instances, fetchedAt, stale }
    options: null,      // { regions, plans, os, sshKeys, startupScripts, fetchedAt }
  }
}

function loadSecret(secretPath, envSecret) {
  if (envSecret && envSecret.trim()) return envSecret.trim()
  try {
    const v = fs.readFileSync(secretPath, 'utf8').trim()
    if (v) return v
  } catch (e) {
    if (e.code !== 'ENOENT') throw e
  }
  const secret = crypto.randomBytes(32).toString('hex')
  fs.mkdirSync(path.dirname(secretPath), { recursive: true })
  fs.writeFileSync(secretPath, secret, { mode: 0o600 })
  fs.chmodSync(secretPath, 0o600)
  return secret
}

function open(statePath, secretPath, envSecret) {
  const secret = loadSecret(secretPath, envSecret)
  const keys = deriveKeys(secret)
  let state
  try {
    state = JSON.parse(fs.readFileSync(statePath, 'utf8'))
  } catch (e) {
    if (e.code !== 'ENOENT') throw e
    state = emptyState()
  }
  // 补齐字段，兼容旧数据
  state.groups = state.groups || emptyState().groups
  state.users = state.users || []
  state.keys = state.keys || []
  state.scripts = state.scripts || {}
  state.passwords = state.passwords || {}
  state.selfHeal = state.selfHeal || {}
  state.accountGroups = state.accountGroups || []
  state.events = state.events || []
  state.cache = state.cache || {}
  state.options = state.options || null

  let initialAdminPassword = ''
  if (state.users.length === 0) {
    initialAdminPassword = randomPassword()
    const salt = crypto.randomBytes(16).toString('hex')
    state.users.push({
      id: uid(),
      username: 'admin',
      salt,
      hash: hashPassword(initialAdminPassword, salt),
      groupId: state.groups[0].id,
      createdAt: Date.now(),
    })
  }

  function save() {
    fs.mkdirSync(path.dirname(statePath), { recursive: true })
    const tmp = `${statePath}.${process.pid}.tmp`
    fs.writeFileSync(tmp, JSON.stringify(state, null, 2), { mode: 0o600 })
    fs.chmodSync(tmp, 0o600)
    fs.renameSync(tmp, statePath)
  }

  save()

  // ---------- 用户 / 权限组 ----------

  function publicUser(u) {
    const g = state.groups.find((x) => x.id === u.groupId)
    return {
      id: u.id,
      username: u.username,
      groupId: u.groupId,
      groupName: g ? g.name : '',
      perms: g ? g.perms : [],
      createdAt: u.createdAt,
    }
  }

  function findUser(username) {
    return state.users.find((u) => u.username === username)
  }

  function findUserById(id) {
    return state.users.find((u) => u.id === id)
  }

  function authenticate(username, password) {
    const u = findUser(username)
    if (!u) return null
    if (!verifyPassword(password, u.salt, u.hash)) return null
    return publicUser(u)
  }

  function changePassword(userId, oldPassword, newPassword) {
    const u = findUserById(userId)
    if (!u || !verifyPassword(oldPassword, u.salt, u.hash)) return false
    u.salt = crypto.randomBytes(16).toString('hex')
    u.hash = hashPassword(newPassword, u.salt)
    save()
    return true
  }

  function createUser(username, password, groupId) {
    if (findUser(username)) throw new Error('用户名已存在')
    if (!state.groups.some((g) => g.id === groupId)) throw new Error('权限组不存在')
    const salt = crypto.randomBytes(16).toString('hex')
    const u = {
      id: uid(), username, salt,
      hash: hashPassword(password, salt),
      groupId, createdAt: Date.now(),
    }
    state.users.push(u)
    save()
    return publicUser(u)
  }

  function updateUser(id, { password, groupId }) {
    const u = findUserById(id)
    if (!u) throw new Error('用户不存在')
    if (groupId) {
      if (!state.groups.some((g) => g.id === groupId)) throw new Error('权限组不存在')
      u.groupId = groupId
    }
    if (password) {
      u.salt = crypto.randomBytes(16).toString('hex')
      u.hash = hashPassword(password, u.salt)
    }
    save()
    return publicUser(u)
  }

  function deleteUser(id) {
    const i = state.users.findIndex((u) => u.id === id)
    if (i < 0) throw new Error('用户不存在')
    if (state.users.length === 1) throw new Error('不能删除最后一个用户')
    state.users.splice(i, 1)
    // 连带删除该用户的 API Key
    state.keys = state.keys.filter((k) => k.ownerId !== id)
    for (const kid of Object.keys(state.cache)) {
      if (!state.keys.some((k) => k.id === kid)) delete state.cache[kid]
    }
    save()
  }

  // ---------- API Key（加密存储，只回显尾 4 位）----------

  function listKeys(ownerId) {
    return state.keys
      .filter((k) => ownerId == null || k.ownerId === ownerId)
      .map((k) => ({
        id: k.id,
        ownerId: k.ownerId,
        label: k.label,
        tail: k.tail,
        createdAt: k.createdAt,
      }))
  }

  function addKey(ownerId, label, apiKey) {
    const key = String(apiKey || '').trim()
    if (!key) throw new Error('API Key 不能为空')
    const k = {
      id: uid(),
      ownerId,
      label: String(label || '').trim() || '未命名账号',
      enc: encrypt(key, keys.enc),
      tail: key.slice(-4),
      createdAt: Date.now(),
    }
    state.keys.push(k)
    save()
    return { id: k.id, label: k.label, tail: k.tail, ownerId }
  }

  function keyToken(keyId) {
    const k = state.keys.find((x) => x.id === keyId)
    if (!k) throw new Error('账号不存在')
    return decrypt(k.enc, keys.enc)
  }

  function keysForUser(userId) {
    return state.keys.filter((k) => k.ownerId === userId)
  }

  function deleteKey(keyId) {
    const i = state.keys.findIndex((k) => k.id === keyId)
    if (i < 0) throw new Error('账号不存在')
    state.keys.splice(i, 1)
    delete state.cache[keyId]
    save()
  }

  // ---------- 实例缓存 / 选项缓存 ----------

  function getCache(keyId) { return state.cache[keyId] || null }
  function setCache(keyId, instances) {
    state.cache[keyId] = { instances, fetchedAt: Date.now(), stale: false }
    save()
  }
  function markStale(keyId) {
    if (state.cache[keyId]) { state.cache[keyId].stale = true; save() }
  }
  function getOptions() { return state.options }
  function setOptions(o) {
    state.options = { ...o, fetchedAt: Date.now() }
    save()
  }

  // ---------- 开机脚本（user_data）----------

  function getScript(instanceId) { return state.scripts[instanceId] || '' }
  function setScript(instanceId, text) {
    if (text) state.scripts[instanceId] = text
    else delete state.scripts[instanceId]
    save()
  }
  function moveScript(oldId, newId) {
    if (state.scripts[oldId]) {
      state.scripts[newId] = state.scripts[oldId]
      delete state.scripts[oldId]
      save()
    }
  }

  // ---------- 初始 root 密码（Vultr 创建时一次性返回，加密保存）----------

  function getPassword(instanceId) {
    const blob = state.passwords[instanceId]
    if (!blob) return ''
    try { return decrypt(blob, keys.enc) } catch { return '' }
  }
  function setPassword(instanceId, text) {
    if (text) state.passwords[instanceId] = encrypt(text, keys.enc)
    else delete state.passwords[instanceId]
    save()
  }
  function movePassword(oldId, newId) {
    if (state.passwords[oldId]) {
      state.passwords[newId] = state.passwords[oldId]
      delete state.passwords[oldId]
      save()
    }
  }

  // ---------- 被墙自愈（按实例）----------

  const SELF_HEAL_DEFAULTS = {
    enabled: false, port: 22, intervalSec: 300, failThreshold: 3,
    maxRebuildPerDay: 3, probeUrl: '',
    failCount: 0, lastCheckAt: 0, lastStatus: 'unknown', lastError: '',
    lastActionAt: 0, rebuildsToday: 0, rebuildDay: '',
  }
  // 重启后清掉运行锁，避免上次异常退出导致永久「重建中」
  for (const id of Object.keys(state.selfHeal)) delete state.selfHeal[id].rebuilding

  function getSelfHeal(id) {
    return state.selfHeal[id] ? { instanceId: id, ...SELF_HEAL_DEFAULTS, ...state.selfHeal[id] } : null
  }
  function listSelfHeal() {
    return Object.keys(state.selfHeal).map((id) => getSelfHeal(id))
  }
  function setSelfHeal(id, cfg) {
    const cur = state.selfHeal[id] || {}
    state.selfHeal[id] = { ...SELF_HEAL_DEFAULTS, ...cur, ...cfg, instanceId: undefined }
    delete state.selfHeal[id].instanceId
    save()
    return getSelfHeal(id)
  }
  // 运行时状态更新：默认只改内存，由监测循环批量落盘，避免每分钟多次写文件
  function patchSelfHeal(id, patch, persist = false) {
    if (!state.selfHeal[id]) state.selfHeal[id] = { ...SELF_HEAL_DEFAULTS }
    Object.assign(state.selfHeal[id], patch)
    if (persist) save()
    return getSelfHeal(id)
  }
  function deleteSelfHeal(id) { delete state.selfHeal[id]; save() }
  function moveSelfHeal(oldId, newId) {
    if (state.selfHeal[oldId]) {
      state.selfHeal[newId] = state.selfHeal[oldId]
      delete state.selfHeal[oldId]
      save()
    }
  }

  // ---------- 账号组（故障替换）----------

  function listAccountGroups() { return state.accountGroups.map((g) => ({ ...g })) }
  function getAccountGroup(id) { return state.accountGroups.find((g) => g.id === id) || null }
  function createAccountGroup(data) {
    const g = {
      id: uid(),
      name: String(data.name || '未命名组'),
      keyIds: Array.isArray(data.keyIds) ? data.keyIds : [],
      enabled: data.enabled !== false,
      balanceThreshold: Number(data.balanceThreshold != null ? data.balanceThreshold : 5),
      target: data.target || {},
      quarantined: {},
      lastCheckAt: 0,
      lastStatus: '未检测',
    }
    state.accountGroups.push(g)
    save()
    return { ...g }
  }
  function updateAccountGroup(id, data) {
    const g = getAccountGroup(id)
    if (!g) throw new Error('账号组不存在')
    for (const k of ['name', 'keyIds', 'enabled', 'balanceThreshold', 'target']) {
      if (data[k] !== undefined) g[k] = data[k]
    }
    save()
    return { ...g }
  }
  function deleteAccountGroup(id) {
    const i = state.accountGroups.findIndex((g) => g.id === id)
    if (i < 0) throw new Error('账号组不存在')
    state.accountGroups.splice(i, 1)
    save()
  }
  function resetQuarantine(id, keyId) {
    const g = getAccountGroup(id)
    if (!g) throw new Error('账号组不存在')
    if (keyId) delete g.quarantined[keyId]
    else g.quarantined = {}
    save()
  }

  // ---------- 事件日志 ----------

  function addEvent(type, level, message) {
    state.events.unshift({ id: uid(), at: Date.now(), type, level, message: String(message) })
    if (state.events.length > 300) state.events.length = 300
    save()
  }
  function listEvents(limit = 100) { return state.events.slice(0, limit) }

  // ---------- Session 签名 ----------

  function signSession(payload) {
    const body = Buffer.from(JSON.stringify(payload)).toString('base64url')
    const mac = crypto.createHmac('sha256', keys.session).update(body).digest('base64url')
    return `${body}.${mac}`
  }

  function verifySession(token) {
    if (!token || typeof token !== 'string') return null
    const [body, mac] = token.split('.')
    if (!body || !mac) return null
    const expected = crypto.createHmac('sha256', keys.session).update(body).digest('base64url')
    const a = Buffer.from(mac), b = Buffer.from(expected)
    if (a.length !== b.length || !crypto.timingSafeEqual(a, b)) return null
    try {
      const payload = JSON.parse(Buffer.from(body, 'base64url').toString('utf8'))
      if (!payload.exp || payload.exp < Date.now()) return null
      const u = findUserById(payload.uid)
      return u ? publicUser(u) : null
    } catch { return null }
  }

  return {
    raw: state,
    save,
    PERMS,
    // users
    publicUser, findUser, findUserById, authenticate, changePassword,
    createUser, updateUser, deleteUser,
    listUsers: () => state.users.map(publicUser),
    listGroups: () => state.groups.map((g) => ({ ...g })),
    // keys
    listKeys, addKey, keyToken, keysForUser, deleteKey,
    // cache
    getCache, setCache, markStale, getOptions, setOptions,
    // scripts / passwords
    getScript, setScript, moveScript, getPassword, setPassword, movePassword,
    // self-heal / account groups / events
    getSelfHeal, listSelfHeal, setSelfHeal, patchSelfHeal, deleteSelfHeal, moveSelfHeal,
    listAccountGroups, getAccountGroup, createAccountGroup, updateAccountGroup, deleteAccountGroup, resetQuarantine,
    addEvent, listEvents,
    // session
    signSession, verifySession,
    initialAdminPassword,
  }
}

module.exports = { open, PERMS, encrypt, decrypt, hashPassword, verifyPassword }
