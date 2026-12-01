'use strict'
// 离线端到端自测：配合 tests/mock-vultr.js 使用
//   node tests/mock-vultr.js &
//   VULTR_API_BASE=http://127.0.0.1:8788/v2 PANEL_PORT=8789 PANEL_STATE=/tmp/vp-test-state.json node server.js &
//   PANEL_PORT=8789 node tests/e2e.js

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

async function waitTask(id, label) {
  for (let i = 0; i < 30; i++) {
    const t = await call('GET', `/api/tasks/${id}`)
    if (t.state !== 'running') return t
    await new Promise((r) => setTimeout(r, 1000))
  }
  throw new Error(`${label} 超时`)
}

;(async () => {
  console.log('=== Vultr 面板离线端到端测试 ===\n')
  const me = await call('POST', '/api/auth/login', { username: 'admin', password: process.env.ADMIN_PASS || '' })
  check('登录', !!me.id, me.username)

  const k = await call('POST', '/api/account/tokens', { label: 'mock', apiKey: 'MOCK-TOKEN-5678' })
  check('添加 API Key（只回显尾 4 位）', k.tail === '5678' && !JSON.stringify(k).includes('MOCK-TOKEN'), JSON.stringify(k))

  const opts = await call('GET', '/api/account/options')
  check('动态拉取地区/套餐/镜像', opts.regions.length > 0 && opts.plans.length > 0 && opts.os.length > 0,
    `${opts.regions.length} 地区 / ${opts.plans.length} 套餐 / ${opts.os.length} 镜像`)

  const r0 = await call('POST', '/api/instances/refresh', {})
  check('刷新实例列表', r0.results[0].ok === true, `count=${r0.results[0].count}`)

  const cr = await call('POST', '/api/account/instances', {
    keyId: k.id, region: 'nrt', plan: 'vc2-1c-2gb', os_id: 1743,
    label: 'e2e-instance', hostname: 'e2e',
    user_data: '#!/bin/bash\necho hello', saveScript: true,
    allowAllFirewall: true, enable_ipv6: false,
  })
  check('提交创建任务', !!cr.taskId, cr.taskId)

  const t1 = await waitTask(cr.taskId, '创建')
  check('创建任务完成', t1.state === 'done', `ip=${t1.ip} err=${t1.error || '无'}`)
  check('任务含 SSH 命令', t1.sshCommand.startsWith('ssh root@'), t1.sshCommand)

  const list1 = await call('GET', '/api/instances')
  check('实例出现在列表', list1.instances.length === 1, list1.instances[0] && list1.instances[0].label)
  const id1 = list1.instances[0].id
  check('初始密码已加密保存', list1.instances[0].hasPassword === true)
  check('缓存中不含明文密码', !JSON.stringify(list1).includes('MockPass-'))

  const pw = await call('GET', `/api/instances/${encodeURIComponent(id1)}/password`)
  check('解密读取初始密码', pw.password.startsWith('MockPass-'), pw.password)

  await call('PUT', `/api/instances/${encodeURIComponent(id1)}/script`, { script: '#!/bin/bash\necho updated' })
  const sc = await call('GET', `/api/instances/${encodeURIComponent(id1)}/script`)
  check('开机脚本读写', sc.script.includes('updated'))

  await call('POST', `/api/instances/${encodeURIComponent(id1)}/halt`)
  const st = await call('GET', `/api/instances/${encodeURIComponent(id1)}/status`)
  check('关机操作生效', st.powerStatus === 'stopped', st.powerStatus)

  await call('POST', `/api/instances/${encodeURIComponent(id1)}/start`)
  const st2 = await call('GET', `/api/instances/${encodeURIComponent(id1)}/status`)
  check('开机操作生效', st2.powerStatus === 'running', st2.powerStatus)

  const rb = await call('POST', `/api/instances/${encodeURIComponent(id1)}/rebuild`)
  const t2 = await waitTask(rb.taskId, '重建')
  check('重建任务完成', t2.state === 'done', `新实例 ${t2.instanceId} err=${t2.error || '无'}`)
  check('重建换了实例 ID', t2.instanceId !== id1)

  const list2 = await call('GET', '/api/instances')
  check('列表只剩新实例', list2.instances.length === 1 && list2.instances[0].id === t2.instanceId)
  const sc2 = await call('GET', `/api/instances/${encodeURIComponent(t2.instanceId)}/script`)
  check('开机脚本随重建继承', sc2.script.includes('updated'))

  await call('DELETE', `/api/instances/${encodeURIComponent(t2.instanceId)}`)
  const list3 = await call('GET', '/api/instances')
  check('删除后列表清空', list3.instances.length === 0)

  console.log(`\n=== 结果：${passed} 通过 / ${failed} 失败 ===`)
  process.exit(failed ? 1 : 0)
})().catch((e) => { console.error('测试异常：', e.message); process.exit(1) })
