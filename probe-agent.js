#!/usr/bin/env node
'use strict'
// 国内探测机：轻量 TCP 探测器，给 vultr-panel 的被墙自愈提供「大陆视角」
//
// 部署在一台中国大陆的机器上运行，面板通过 probeUrl 调用它：
//   GET http://<国内机>:<端口>/probe?ip=<Vultr实例IP>&port=22&token=<TOKEN>
//   返回 200 + {"ok":true}   = TCP 握手成功，大陆可访问
//   返回 503 + {"ok":false}  = 握手失败，判定疑似被墙
//
// 用法：
//   node probe-agent.js --port 8788 --token YOUR_SECRET
//   PROBE_TOKEN=YOUR_SECRET PROBE_PORT=8788 node probe-agent.js
//
// 零依赖，Node 18+ 即可。建议用 systemd / supervisor 常驻，并对公网端口做防火墙限制。

const http = require('node:http')
const net = require('node:net')

const args = process.argv.slice(2)
function arg(name, envName, fallback) {
  const i = args.indexOf('--' + name)
  if (i !== -1 && args[i + 1]) return args[i + 1]
  return process.env[envName] || fallback
}

const PORT = Number(arg('port', 'PROBE_PORT', '8788'))
const TOKEN = arg('token', 'PROBE_TOKEN', '')
const TIMEOUT = Number(arg('timeout', 'PROBE_TIMEOUT', '5000'))
const BIND = arg('bind', 'PROBE_BIND', '0.0.0.0')

if (!TOKEN) {
  console.error('必须设置 token：--token YOUR_SECRET 或环境变量 PROBE_TOKEN')
  process.exit(1)
}

// 与面板 server.js 的 probePort 完全一致的判定逻辑：TCP 三次握手，超时/错误即失败
// 注意：在某些带出口代理的沙箱/云环境里，任意外部 TCP 连接都会被代理接受，
// 连 RFC5737 保留地址都会「连通」。本探测器必须部署在真实国内机上才有判定意义。
function probePort(host, port, timeout = TIMEOUT) {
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

const server = http.createServer(async (req, res) => {
  const u = new URL(req.url, 'http://localhost')
  res.setHeader('Content-Type', 'application/json; charset=utf-8')

  if (u.pathname !== '/probe') {
    res.writeHead(404)
    res.end(JSON.stringify({ ok: false, error: 'not found' }))
    return
  }
  if (u.searchParams.get('token') !== TOKEN) {
    res.writeHead(401)
    res.end(JSON.stringify({ ok: false, error: 'invalid token' }))
    return
  }

  const ip = (u.searchParams.get('ip') || '').trim()
  const port = Number(u.searchParams.get('port') || 22)
  if (!ip || !port || port < 1 || port > 65535) {
    res.writeHead(400)
    res.end(JSON.stringify({ ok: false, error: 'invalid ip or port' }))
    return
  }

  const ok = await probePort(ip, port)
  // HTTP 2xx = 连通，其余 = 不通；面板 probeHttp 只认 2xx/3xx
  res.writeHead(ok ? 200 : 503)
  res.end(JSON.stringify({ ok, ip, port, at: Date.now() }))
})

server.listen(PORT, BIND, () => {
  console.log(`probe-agent 已启动: http://${BIND}:${PORT}/probe  timeout=${TIMEOUT}ms`)
  console.log('面板 probeUrl 示例: http://<国内机IP>:' + PORT + '/probe?token=' + TOKEN + '&ip={ip}&port={port}')
})
