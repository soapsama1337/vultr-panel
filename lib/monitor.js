'use strict'
// 后台监测：被墙自愈（换 IP）+ 账号组故障替换
// 对齐参考项目 internal/api/selfheal.go 的判定思路，但适配 Vultr：
//  - 只有 DELETE 才停计费，所以"换 IP"= 删机重建，必须有每日上限防止费用失控
//  - 账号不可用判定用「可用额度 = -balance - pending_charges」，不是 balance < 0

const REBUILD_COOLDOWN = 15 * 60 * 1000 // 触发重建后的冷却期，期间不再探测该机
const GROUP_INTERVAL = 60 * 1000

function today() { return new Date().toISOString().slice(0, 10) }

// Vultr 的 balance 为负数表示有信用额度（赠送金/预存款）
function availableCredit(account) {
  const balance = Number(account.balance || 0)
  const pending = Number(account.pending_charges || 0)
  return -balance - pending
}

function createMonitor(deps) {
  const { store, clientFor } = deps
  const groupLocks = new Set()
  let ticking = false

  // ---------------- 被墙自愈 ----------------

  async function probe(cfg, ip) {
    const url = cfg.probeUrl || process.env.PANEL_SELF_HEAL_PROBE || ''
    if (url) {
      const u = url.replaceAll('{ip}', ip).replaceAll('{port}', String(cfg.port))
      return deps.probeHttp(u)
    }
    return deps.probeTcp(ip, cfg.port)
  }

  async function checkOne(cfg, { force = false } = {}) {
    const now = Date.now()
    if (!force) {
      if (now - (cfg.lastCheckAt || 0) < cfg.intervalSec * 1000) return null
      if (now - (cfg.lastActionAt || 0) < REBUILD_COOLDOWN) return null
    }
    const keyId = cfg.keyId
    if (!keyId) return null

    const inst = await deps.getInstance(keyId, cfg.instanceId)
    if (!inst) {
      store.patchSelfHeal(cfg.instanceId, { lastCheckAt: now, lastStatus: '实例不存在', lastError: '实例已被删除或不在该账号下' })
      return { status: 'missing' }
    }
    if (inst.powerStatus !== 'running' || !inst.v4) {
      store.patchSelfHeal(cfg.instanceId, { lastCheckAt: now, lastStatus: '跳过', lastError: '实例未运行或无公网 IPv4，不判定被墙', failCount: 0 })
      return { status: 'skipped' }
    }

    let ok = false
    let probeError = ''
    try { ok = await probe(cfg, inst.v4) } catch (e) { probeError = e.message }

    if (probeError) {
      // 探测接口自身出错不计入失败次数，避免误判导致误删机
      store.patchSelfHeal(cfg.instanceId, { lastCheckAt: now, lastStatus: '检测出错', lastError: probeError })
      return { status: 'error', error: probeError }
    }

    if (ok) {
      store.patchSelfHeal(cfg.instanceId, { lastCheckAt: now, lastStatus: '连通', failCount: 0, lastError: '' })
      return { status: 'ok' }
    }

    const failCount = (cfg.failCount || 0) + 1
    if (failCount < cfg.failThreshold) {
      store.patchSelfHeal(cfg.instanceId, { lastCheckAt: now, lastStatus: '疑似被墙', failCount, lastError: `连续 ${failCount}/${cfg.failThreshold} 次探测失败` })
      return { status: 'failing', failCount }
    }

    // 达到阈值：检查每日重建上限
    const day = today()
    const used = cfg.rebuildDay === day ? (cfg.rebuildsToday || 0) : 0
    if (used >= cfg.maxRebuildPerDay) {
      store.patchSelfHeal(cfg.instanceId, {
        lastCheckAt: now, failCount, lastStatus: '已达每日重建上限',
        lastError: `今日已重建 ${used} 次，上限 ${cfg.maxRebuildPerDay}，停止自动换 IP 以免费用失控`,
      })
      store.addEvent('self-heal', 'warn', `${inst.label || cfg.instanceId} 疑似被墙，但已达每日重建上限（${used}/${cfg.maxRebuildPerDay}），未执行重建`)
      return { status: 'capped' }
    }

    store.patchSelfHeal(cfg.instanceId, {
      lastCheckAt: now, failCount: 0, lastStatus: '重建换 IP 中',
      lastActionAt: now, rebuildDay: day, rebuildsToday: used + 1,
      lastError: `连续 ${failCount} 次失败，触发删机重建`,
    }, true)
    store.addEvent('self-heal', 'info', `${inst.label || cfg.instanceId}（${inst.v4}）连续 ${failCount} 次探测失败，开始删机重建换 IP（今日第 ${used + 1} 次）`)
    deps.rebuildInstance(keyId, cfg.instanceId, '被墙自愈换 IP')
    return { status: 'rebuilding' }
  }

  async function selfHealTick() {
    const items = store.listSelfHeal().filter((x) => x.enabled)
    for (const cfg of items) {
      try { await checkOne(cfg) } catch (e) {
        store.patchSelfHeal(cfg.instanceId, { lastCheckAt: Date.now(), lastStatus: '检测出错', lastError: e.message })
      }
    }
    if (items.length) store.save()
  }

  // ---------------- 账号状态 ----------------

  async function accountStatus(keyId) {
    try {
      const a = await clientFor(keyId).getAccount()
      const available = availableCredit(a)
      const acls = Array.isArray(a.acls) ? a.acls : []
      // root 或 provisioning 才能创建实例
      const canProvision = acls.includes('root') || acls.includes('provisioning')
      const s = {
        keyId, ok: true, balance: a.balance, pendingCharges: a.pending_charges,
        available, email: a.email, name: a.name, acls, canProvision,
      }
      return { ...s, ...verdictFor(s) }
    } catch (e) {
      const s = { keyId, ok: false, credentialInvalid: e.status === 401 || e.status === 403, error: e.message, available: 0 }
      return { ...s, ...verdictFor(s) }
    }
  }

  // 账号是否可用：凭证有效 + 有可用额度 + 有开机权限
  function verdictFor(s) {
    if (!s.ok) {
      return s.credentialInvalid
        ? { verdict: '不可用', reason: '凭证失效（401/403）：API Key 错误/被吊销，或面板出口 IP 不在 Vultr Access Control 白名单' }
        : { verdict: '检测失败', reason: s.error || '无法连接 Vultr API' }
    }
    if (s.available < 0) return { verdict: '欠费', reason: `可用额度 $${s.available.toFixed(2)}，无法新开实例，需先充值` }
    if (!s.canProvision) return { verdict: '受限', reason: '账号缺少 provisioning（创建实例）权限' }
    return { verdict: '可用', reason: `可用额度 $${s.available.toFixed(2)}，具备开机权限` }
  }

  function unusable(status, threshold) {
    if (!status.ok) return status.credentialInvalid ? '凭证失效（401/403）' : ''
    if (status.available < threshold) return `可用额度 $${status.available.toFixed(2)} 低于阈值 $${threshold}`
    if (status.canProvision === false) return '缺少 provisioning（创建实例）权限'
    return ''
  }

  // ---------------- 账号组替换 ----------------

  async function replaceAccount(group, badKeyId, goodKeyId, reason) {
    const badLabel = (store.listKeys().find((k) => k.id === badKeyId) || {}).label || badKeyId
    const goodLabel = (store.listKeys().find((k) => k.id === goodKeyId) || {}).label || goodKeyId
    store.addEvent('account-group', 'warn', `账号「${badLabel}」${reason}，开始把其实例替换到「${goodLabel}」`)

    // 账号可能已 401，拉不到实例时回退到缓存快照
    let list = []
    try { list = await deps.listInstancesLive(badKeyId) } catch (e) {
      const c = store.getCache(badKeyId)
      list = c ? c.instances : []
      store.addEvent('account-group', 'info', `账号「${badLabel}」实时拉取失败（${e.message}），改用缓存快照（${list.length} 台）`)
    }

    if (!list.length) {
      store.addEvent('account-group', 'info', `账号「${badLabel}」下没有实例，仅标记隔离，不执行替换`)
      return
    }

    for (const inst of list) {
      const target = group.target || {}
      const payload = {
        region: target.region || inst.region,
        plan: target.plan || inst.plan,
        os_id: Number(target.os_id || inst.osId),
        label: target.label || inst.label || 'vultr-panel',
        ...(target.user_data ? { user_data: target.user_data } : (store.getScript(inst.id) ? { user_data: store.getScript(inst.id) } : {})),
        ...(inst.hostname ? { hostname: inst.hostname } : {}),
        activation_email: false,
      }
      try {
        const taskId = deps.createOnAccount(goodKeyId, payload, `账号替换 ${payload.label}`)
        const t = await deps.waitTask(taskId)
        if (t.state !== 'done') throw new Error(t.error || '新实例创建失败')
        const newId = t.instanceId
        store.addEvent('account-group', 'info', `实例「${payload.label}」已在「${goodLabel}」重建：${newId}（${t.ip}）`)

        // 配置跟随到新实例
        store.moveScript(inst.id, newId)
        store.moveSelfHeal(inst.id, newId)
        store.setPassword(inst.id, '')

        // 旧账号可能已失效，删除失败只记录不阻塞
        try {
          await clientFor(badKeyId).deleteInstance(inst.id)
          store.addEvent('account-group', 'info', `旧实例 ${inst.id} 已删除，停止计费`)
        } catch (e) {
          store.addEvent('account-group', 'warn', `旧实例 ${inst.id} 删除失败（${e.message}）。若该账号仍在计费，请手动到 Vultr 控制台删除`)
        }
        const c = store.getCache(badKeyId)
        if (c) store.setCache(badKeyId, c.instances.filter((x) => x.id !== inst.id))
      } catch (e) {
        store.addEvent('account-group', 'error', `实例「${payload.label}」替换失败：${e.message}`)
      }
    }
  }

  async function checkGroup(group, { force = false } = {}) {
    const now = Date.now()
    if (!force && now - (group.lastCheckAt || 0) < GROUP_INTERVAL) return null
    if (groupLocks.has(group.id)) return null

    const members = (group.keyIds || []).filter((kid) => store.listKeys().some((k) => k.id === kid))
    if (members.length < 2) {
      store.updateAccountGroup(group.id, {})
      const g = store.getAccountGroup(group.id)
      g.lastCheckAt = now; g.lastStatus = '组内账号不足 2 个，无法替换'
      store.save()
      return { status: 'insufficient' }
    }

    const statuses = []
    for (const kid of members) statuses.push(await accountStatus(kid))

    const healthy = []
    const broken = []
    for (const s of statuses) {
      if (group.quarantined && group.quarantined[s.keyId]) continue // 已隔离的账号不再参与
      const reason = unusable(s, group.balanceThreshold)
      if (reason) broken.push({ ...s, reason })
      else if (s.ok) healthy.push(s)
    }

    const g = store.getAccountGroup(group.id)
    g.lastCheckAt = now
    if (!broken.length) {
      g.lastStatus = `正常（${healthy.length} 个可用账号）`
      store.save()
      return { status: 'ok', healthy: healthy.length }
    }
    if (!healthy.length) {
      g.lastStatus = `${broken.length} 个账号不可用，但组内没有可用账号，等待人工补充`
      store.save()
      store.addEvent('account-group', 'warn', `账号组「${group.name}」：${broken.map((b) => b.reason).join('；')}，但无可用账号，未替换`)
      return { status: 'no-healthy' }
    }

    g.lastStatus = `替换中：${broken.length} 个账号不可用`
    store.save()
    groupLocks.add(group.id)
    try {
      for (const b of broken) {
        await replaceAccount(group, b.keyId, healthy[0].keyId, b.reason)
        const gg = store.getAccountGroup(group.id)
        gg.quarantined = gg.quarantined || {}
        gg.quarantined[b.keyId] = Date.now()
        store.save()
      }
      const g2 = store.getAccountGroup(group.id)
      g2.lastStatus = `已完成替换，${broken.length} 个账号被隔离`
      store.save()
      store.addEvent('account-group', 'info', `账号组「${group.name}」替换完成，已隔离 ${broken.length} 个账号。确认无误后可在页面重置隔离`)
      return { status: 'replaced', count: broken.length }
    } finally {
      groupLocks.delete(group.id)
    }
  }

  async function groupTick() {
    for (const g of store.listAccountGroups()) {
      if (!g.enabled) continue
      try { await checkGroup(g) } catch (e) {
        const cur = store.getAccountGroup(g.id)
        if (cur) { cur.lastCheckAt = Date.now(); cur.lastStatus = '检测出错：' + e.message; store.save() }
      }
    }
  }

  async function tick() {
    if (ticking) return
    ticking = true
    try { await selfHealTick(); await groupTick() }
    catch (e) { console.error('监测循环异常：', e.message) }
    finally { ticking = false }
  }

  function start(intervalMs) {
    const timer = setInterval(tick, intervalMs)
    timer.unref()
    // 启动后先跑一轮，不用等第一个周期
    setTimeout(tick, 5000).unref()
    return timer
  }

  return {
    start, tick,
    checkInstanceNow: (instanceId) => {
      const cfg = store.getSelfHeal(instanceId)
      if (!cfg) throw new Error('该实例未配置自愈')
      return checkOne(cfg, { force: true })
    },
    checkGroupNow: (groupId) => {
      const g = store.getAccountGroup(groupId)
      if (!g) throw new Error('账号组不存在')
      return checkGroup(g, { force: true })
    },
    accountStatus,
    availableCredit,
  }
}

module.exports = { createMonitor, availableCredit }
