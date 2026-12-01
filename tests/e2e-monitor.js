'use strict'
// 被墙自愈 + 账号组替换 的离线验证
//   node tests/mock-vultr.js &
//   VULTR_API_BASE=http://127.0.0.1:8788/v2 PANEL_PORT=8789 PANEL_STATE=/tmp/vp-test-state.json node server.js &
//   ADMIN_PASS='<密码>' PANEL_PORT=8789 node tests/e2e-monitor.js

const BASE = `http://127.0.0.1:${process.env.PANEL_PORT || 8789}`
let cookie = ''
let passed = 0, failed = 0

async function call(method, path, body) {
  const res = await fetch(BASE + path, {
    method,
    headers: {
      ...(body !== undefined ? { 'Content-Type': 'application/json' } : {}),
      ...(cookie ? { Cookie: cookie } : {}),
    },
    body: body !== undefined ? JSON.stringify(body) : undefined,
  })
  const sc = res.headers.get('set-cookie')
  if (sc) cookie = sc.split(';')[0]
  let data = {}
  try { data = await res.json() } catch { /* 204 */ }
  if (!res.ok) throw new Error(`${method} ${path} → HTTP ${res.status}: ${data.error}`)
  return data
}

function check(name, cond, extra = '') {
  if (cond) { passed++; console.log(`  PASS  ${name}${extra ? ' · ' + extra : ''}`) }
  else { failed++; console.log(`  FAIL  ${name}${extra ? ' · ' + extra : ''}`) }
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

async function waitSelfHealMoved(oldId, maxSec = 40) {
  for (let i = 0; i < maxSec; i++) {
    const list = await call('GET', '/api/self-heal')
    if (list.length && list[0].instanceId !== oldId) return list[0]
    await sleep(1000)
  }
  throw new Error('自愈配置未随重建迁移')
}

;(async () => {
  console.log('=== 被墙自愈 / 账号组替换 离线测试 ===\n')
  await call('POST', '/api/auth/login', { username: 'admin', password: process.env.ADMIN_PASS || '' })

  const A = await call('POST', '/api/account/tokens', { label: '账号A', apiKey: 'MOCK-A-TOKEN' })
  const B = await call('POST', '/api/account/tokens', { label: '账号B', apiKey: 'POOR-B-TOKEN' })

  const health = await call('GET', '/api/account/health')
  const ha = health.find((h) => h.keyId === A.id)
  const hb = health.find((h) => h.keyId === B.id)
  check('账号A 可用额度 = 300（balance 为负是信用额度）', ha && ha.available === 300, `balance=${ha.balance} available=${ha.available}`)
  check('账号B 可用额度 = -100（欠费）', hb && hb.available === -100, `balance=${hb.balance} available=${hb.available}`)

  // ---- 在欠费账号 B 上开一台机 ----
  const cr = await call('POST', '/api/account/instances', {
    keyId: B.id, region: 'nrt', plan: 'vc2-1c-2gb', os_id: 1743,
    label: 'poor-instance', user_data: '#!/bin/bash\necho heal', saveScript: true,
  })
  let instId = ''
  for (let i = 0; i < 40; i++) {
    const t = await call('GET', `/api/tasks/${cr.taskId}`)
    if (t.state === 'done') { instId = t.instanceId; break }
    if (t.state === 'failed') throw new Error('创建失败：' + t.error)
    await sleep(1000)
  }
  check('欠费账号上创建实例', !!instId, instId)

  // ---- 被墙自愈：mock 的 203.0.113.x 不可达，阈值设为 1 立即触发 ----
  await call('PUT', `/api/instances/${encodeURIComponent(instId)}/self-heal`, {
    enabled: true, port: 22, intervalSec: 30, failThreshold: 1, maxRebuildPerDay: 2,
    // 用 mock 的可控探测端点：203.0.113.x 一律判定被墙（沙箱里 TCP 直连结果不可靠）
    probeUrl: 'http://127.0.0.1:8788/v2/probe?ip={ip}&port={port}',
  })
  const heal = await call('POST', `/api/instances/${encodeURIComponent(instId)}/self-heal/check`)
  check('探测失败触发自动重建换 IP', heal.result && heal.result.status === 'rebuilding', JSON.stringify(heal.result))
  check('自愈状态记录为「重建换 IP 中」', heal.config.lastStatus === '重建换 IP 中', heal.config.lastStatus)

  const moved = await waitSelfHealMoved(instId)
  check('自愈配置随重建迁移到新实例', moved.instanceId !== instId, `${instId} → ${moved.instanceId}`)
  check('重建次数已计数', moved.rebuildsToday === 1, `今日 ${moved.rebuildsToday}/${moved.maxRebuildPerDay}`)

  // ---- 账号组替换：B 欠费 → 在 A 上重建 ----
  const grp = await call('POST', '/api/account-groups', {
    name: '生产组', keyIds: [A.id, B.id], balanceThreshold: 5, enabled: true,
    target: { region: 'nrt', plan: 'vc2-1c-2gb', os_id: 1743, label: 'replaced-instance' },
  })
  check('创建账号组', !!grp.id, grp.id)

  const gc = await call('POST', `/api/account-groups/${grp.id}/check`)
  check('欠费账号触发自动替换', gc.result && gc.result.status === 'replaced', JSON.stringify(gc.result))
  check('欠费账号被隔离（不重复触发）', !!(gc.group.quarantined && gc.group.quarantined[B.id]), JSON.stringify(gc.group.quarantined))

  await call('POST', '/api/instances/refresh', {})
  const list = await call('GET', '/api/instances')
  const onA = list.instances.filter((x) => x.keyId === A.id)
  const onB = list.instances.filter((x) => x.keyId === B.id)
  check('新实例落在健康账号 A 上', onA.length === 1 && onA[0].label === 'replaced-instance', onA.map((x) => x.label).join(','))
  check('欠费账号 B 上已无实例', onB.length === 0, `B 剩 ${onB.length} 台`)

  // 隔离后再次检测不应重复替换
  const again = await call('POST', `/api/account-groups/${grp.id}/check`)
  check('隔离后不重复替换', again.result && again.result.status === 'ok', JSON.stringify(again.result))

  const events = await call('GET', '/api/events?limit=50')
  check('事件日志已记录自愈与替换', events.length >= 3 && events.some((e) => e.type === 'account-group') && events.some((e) => e.type === 'self-heal'), `${events.length} 条`)

  console.log(`\n=== 结果：${passed} 通过 / ${failed} 失败 ===`)
  process.exit(failed ? 1 : 0)
})().catch((e) => { console.error('测试异常：', e.message); process.exit(1) })
