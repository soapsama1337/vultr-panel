import React, { useCallback, useEffect, useMemo, useState } from 'react'
import { useApp } from '../store'
import { api } from '../lib/api'
import { Button, Input, Menu, Pill, Select, Stat } from '../components/ui'
import { formatBytes, formatGB, osLabel, regionLabel } from '../lib/format'
import { providerOf } from '../providers'
import type { Instance, InstanceBandwidth, Options } from '../lib/types'

function isRunning(i: Instance) {
  if (i.state) return i.state === 'running'
  const s = (i.status || '').toLowerCase()
  const p = (i.powerStatus || '').toLowerCase()
  return p === 'running' || s === 'running' || (s === 'active' && p === 'running')
}

function isStopped(i: Instance) {
  if (i.state) return i.state === 'stopped'
  const s = (i.status || '').toLowerCase()
  const p = (i.powerStatus || '').toLowerCase()
  return p === 'stopped' || s === 'offline' || s === 'stopped'
}

function isPending(i: Instance) {
  if (i.state) return i.state === 'pending'
  const s = (i.status || '').toLowerCase()
  const p = (i.powerStatus || '').toLowerCase()
  return s === 'pending' || s === 'provisioning' || s === 'booting' || p === 'starting'
}

// 实例缓存只存厂商 ID（region/plan/os），可读名称在下拉选项里：
// 用选项翻译展示，选项缺失（未拉取/镜像已下线）时回退原始 ID。
function instanceMeta(i: Instance, options: Record<string, Options>) {
  const o = options[i.provider || 'vultr']
  const region = o?.regions?.find((r) => r.id === i.region)
  const plan = o?.plans?.find((p) => p.id === i.plan)
  // 系统优先用统一后的镜像 ID 查（三家都有），旧缓存没有 osId 时退回 os。
  const os = o?.os?.find((x) => x.id === i.osId) || o?.os?.find((x) => x.id === i.os)
  return {
    region: regionLabel(i.region, i.city || region?.city, i.country || region?.country),
    plan: plan?.name || i.plan,
    os: osLabel(i.os, os?.name),
    vcpu: i.vcpuCount || plan?.vcpu || 0,
    ram: i.ram || plan?.ram || 0,
  }
}

function ProviderBadge({ id }: { id?: string }) {
  const p = providerOf(id)
  return <span className="pill" style={{ borderColor: p.color, color: p.color }}>{p.short}</span>
}

function statusPill(i: Instance) {
  const s = (i.status || '').toLowerCase()
  const p = (i.powerStatus || '').toLowerCase()
  if (isRunning(i)) return <Pill ok>运行中</Pill>
  if (isPending(i)) return <Pill warn>创建中</Pill>
  if (isStopped(i)) return <Pill>已关机</Pill>
  if (s === 'resizing' || s === 'restoring') return <Pill accent>{s}</Pill>
  return <Pill>{i.powerStatus || i.status || '未知'}</Pill>
}

// 首次加载时的表格骨架
function SkeletonTable() {
  return (
    <table>
      <thead>
        <tr>
          <th style={{ width: '14%' }}>实例</th><th>状态</th><th>地区</th><th>套餐</th><th>已花费</th><th>系统</th><th>公网 IP</th><th>本月流量</th><th>重建</th>
          <th style={{ textAlign: 'right' }}>操作</th>
        </tr>
      </thead>
      <tbody>
        {[0, 1, 2, 3, 4].map((r) => (
          <tr key={r}>
            <td><div className="sk sk-title" /><div className="sk sk-sub" /></td>
            <td><div className="sk sk-pill" /></td>
            <td><div className="sk" style={{ width: 110 }} /></td>
            <td><div className="sk" style={{ width: 90 }} /></td>
            <td><div className="sk" style={{ width: 60 }} /></td>
            <td><div className="sk" style={{ width: 120 }} /></td>
            <td><div className="sk" style={{ width: 130 }} /></td>
            <td><div className="sk" style={{ width: 90 }} /></td>
            <td><div className="sk" style={{ width: 60 }} /></td>
            <td style={{ textAlign: 'right' }}><div className="sk" style={{ width: 56, marginLeft: 'auto' }} /></td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

// 流量查询是行级懒加载：独立接口、10 分钟缓存、最多 3 个并发请求。
// 不放进实例列表缓存，避免后台每分钟轮询白白消耗厂商 API 配额。
interface BwState { loading?: boolean; data?: InstanceBandwidth; error?: string }
const BW_TTL = 10 * 60 * 1000
const bwCache = new Map<string, { at: number; data?: InstanceBandwidth; error?: string }>()
let bwActive = 0
const bwWaiting: (() => void)[] = []

async function fetchBandwidth(id: string, force = false): Promise<InstanceBandwidth> {
  if (force) bwCache.delete(id)
  const hit = bwCache.get(id)
  if (hit && Date.now() - hit.at < BW_TTL) {
    if (hit.data) return hit.data
    throw new Error(hit.error || '查询失败')
  }
  if (bwActive >= 3) await new Promise<void>((resolve) => bwWaiting.push(resolve))
  bwActive++
  try {
    const data = await api<InstanceBandwidth>('GET', `/api/instances/${encodeURIComponent(id)}/bandwidth`)
    bwCache.set(id, { at: Date.now(), data })
    return data
  } catch (e) {
    bwCache.set(id, { at: Date.now(), error: (e as Error).message })
    throw e
  } finally {
    bwActive--
    bwWaiting.shift()?.()
  }
}

function BandwidthCell({ id }: { id: string }) {
  const [state, setState] = useState<BwState>(() => {
    const hit = bwCache.get(id)
    if (hit && Date.now() - hit.at < BW_TTL) {
      return hit.data ? { data: hit.data } : { error: hit.error || '查询失败' }
    }
    return { loading: true }
  })
  const load = useCallback(async (force = false) => {
    setState({ loading: true })
    try {
      setState({ data: await fetchBandwidth(id, force) })
    } catch (e) {
      setState({ error: (e as Error).message })
    }
  }, [id])
  useEffect(() => {
    const hit = bwCache.get(id)
    if (hit && Date.now() - hit.at < BW_TTL) return
    void load()
  }, [id, load])

  if (state.loading) return <span className="cell-sub">查询中…</span>
  if (state.error || !state.data) {
    return (
      <span className="cell-sub" style={{ cursor: 'pointer' }} title={state.error} onClick={() => load(true)}>
        不可用 ↻
      </span>
    )
  }
  const d = state.data
  // 只有出站流量计费：进度按 out 算，入站只作展示。
  const pct = d.limit && d.limit > 0 ? Math.min(100, (d.out / d.limit) * 100) : 0
  const barColor = pct >= 90 ? 'var(--danger)' : pct >= 75 ? 'var(--warn)' : 'var(--accent)'
  // 部分厂商（如 Linode）只提供出站用量：入站为 0 时不再显示假的「0 B」。
  const inText = d.in > 0 ? `入 ${formatBytes(d.in)}（免费）` : '入站免费'
  const title = d.limit
    ? `出站（计费） ${formatBytes(d.out)} · ${inText} · 配额 ${formatGB(d.limit)}`
    : `出站（计费） ${formatBytes(d.out)} · ${inText}`
  return (
    <div title={title} style={{ whiteSpace: 'nowrap' }}>
      {d.limit ? (
        <>
          <div className="mono">{formatGB(d.out)} / {formatGB(d.limit)}</div>
          <div style={{ height: 4, width: 90, background: 'var(--line)', borderRadius: 2, margin: '4px 0' }}>
            <div style={{ height: '100%', width: `${pct}%`, background: barColor, borderRadius: 2 }} />
          </div>
          <div className="cell-sub">{inText}</div>
        </>
      ) : (
        <>
          <div className="mono">出 {formatBytes(d.out)}</div>
          <div className="cell-sub">{inText}</div>
        </>
      )}
    </div>
  )
}

// 重建次数是行级懒加载：本地统计接口，10 分钟缓存，失败可点重试。
const RS_TTL = 10 * 60 * 1000
const rsCache = new Map<string, { at: number; data?: { today: number; week: number; month: number }; error?: string }>()

async function fetchRebuildStats(id: string, force = false): Promise<{ today: number; week: number; month: number }> {
  if (force) rsCache.delete(id)
  const hit = rsCache.get(id)
  if (hit && Date.now() - hit.at < RS_TTL) {
    if (hit.data) return hit.data
    throw new Error(hit.error || '查询失败')
  }
  const data = await api<{ today: number; week: number; month: number }>('GET', `/api/instances/${encodeURIComponent(id)}/rebuild-stats`)
  rsCache.set(id, { at: Date.now(), data })
  return data
}

function RebuildStatsCell({ id }: { id: string }) {
  const [state, setState] = useState<{ loading?: boolean; data?: { today: number; week: number; month: number }; error?: string }>(() => {
    const hit = rsCache.get(id)
    if (hit && Date.now() - hit.at < RS_TTL) {
      return hit.data ? { data: hit.data } : { error: hit.error || '查询失败' }
    }
    return { loading: true }
  })
  const load = useCallback(async (force = false) => {
    setState({ loading: true })
    try {
      setState({ data: await fetchRebuildStats(id, force) })
    } catch (e) {
      setState({ error: (e as Error).message })
    }
  }, [id])
  useEffect(() => {
    const hit = rsCache.get(id)
    if (hit && Date.now() - hit.at < RS_TTL) return
    void load()
  }, [id, load])

  if (state.loading) return <span className="cell-sub">查询中…</span>
  if (state.error || !state.data) {
    return (
      <span className="cell-sub" style={{ cursor: 'pointer' }} title={state.error} onClick={() => load(true)}>
        不可用 ↻
      </span>
    )
  }
  return (
    <div title="今日 / 近 7 天 / 近 30 天重建次数">
      <div className="mono">今日 {state.data.today}</div>
      <div className="cell-sub">7天 {state.data.week} · 30天 {state.data.month}</div>
    </div>
  )
}

function InstanceTable({ rows }: { rows: Instance[] }) {
  const { powerAction, openModal, confirm, pushToast, loadInstances, options } = useApp()
  return (
    <table>
      <thead>
        <tr>
          <th style={{ width: '14%' }}>实例</th><th>状态</th><th>地区</th><th>套餐</th><th>已花费</th><th>系统</th><th>公网 IP</th><th>本月流量</th><th>重建</th>
          <th style={{ textAlign: 'right' }}>操作</th>
        </tr>
      </thead>
      <tbody>
        {rows.map((i) => {
          const m = instanceMeta(i, options)
          return (
          <tr key={i.id}>
            <td>
              <div className="cell-main" title={`ID: ${i.id}`} style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>{i.label || i.id}</div>
            </td>
            <td>
              {statusPill(i)}
              {i.stale && <div className="cell-sub">缓存数据</div>}
            </td>
            <td style={{ whiteSpace: 'nowrap' }}>
              <div>{m.region}</div>
              <div className="cell-sub mono">{i.region}</div>
            </td>
            <td style={{ whiteSpace: 'nowrap' }}>
              <div>{m.plan}</div>
              <div className="cell-sub">{m.vcpu || m.ram ? `${m.vcpu} vCPU · ${m.ram} MB` : '配置未知'}</div>
            </td>
            <td style={{ whiteSpace: 'nowrap' }}>
              {i.spentCost != null
                ? <>
                   <div className="mono" title="按套餐价格和实例存在时长估算，实际账单以云厂商为准">
                      ${i.spentCost.toFixed(2)}
                    </div>
                    <div className="cell-sub">本月 ${(i.spentThisMonth ?? 0).toFixed(2)}</div>
                  </>
                : <span className="cell-sub">未知</span>}
            </td>
            <td>{m.os}</td>
            <td className="mono" style={{ whiteSpace: 'nowrap' }}>
              <div>{i.mainIp || i.v4 || '—'}</div>
              {i.v6 && i.v6 !== i.mainIp && <div className="cell-sub">{i.v6}</div>}
            </td>
            <td><BandwidthCell id={i.id} /></td>
            <td><RebuildStatsCell id={i.id} /></td>
            <td>
              <Menu items={[
                { label: '开机', onSelect: () => powerAction('start', i.id) },
                { label: '关机', onSelect: () => powerAction('halt', i.id) },
                { label: '重启', onSelect: () => powerAction('reboot', i.id) },
                { label: '管理', onSelect: () => openModal('manage', { id: i.id }) },
                { label: '删除', danger: true, onSelect: () => askDelete(i) },
              ]} />
            </td>
          </tr>
          )
        })}
      </tbody>
    </table>
  )

  function askDelete(i: Instance) {
    confirm({
      title: '删除实例',
      danger: true,
      confirmText: '确认删除',
      message: `将永久删除 ${i.label || i.id} 及其磁盘数据。<br /><br /><strong>只有删除才会停止计费</strong>，关机仍然扣费。删除后请点击「刷新」更新列表。`,
      onConfirm: async () => {
        try {
          const d = await api<{ message?: string }>('DELETE', `/api/instances/${encodeURIComponent(i.id)}`)
          pushToast(d.message || '已删除')
          loadInstances(true)
        } catch (e) { pushToast((e as Error).message, true) }
      },
    })
  }
}

export function Instances() {
  const { keys, instances, options, filter, refresh, openModal, instancesLoading } = useApp()
  const [text, setText] = useState(filter.text)
  const [status, setStatus] = useState(filter.status)

  const filtered = useMemo(() => {
    const t = text.trim().toLowerCase()
    return instances.filter((i) => {
      if (status === 'running' && !isRunning(i)) return false
      if (status === 'stopped' && !isStopped(i)) return false
      if (status === 'pending' && !isPending(i)) return false
      if (!t) return true
      const m = instanceMeta(i, options)
      return [i.label, i.id, i.mainIp, i.v4, i.v6, i.region, m.region, i.plan, m.plan, i.os, m.os, i.keyLabel, providerOf(i.provider).name]
        .join(' ').toLowerCase().includes(t)
    })
  }, [instances, options, text, status])

  const spentThisMonth = useMemo(() => instances.reduce((n, i) => n + (i.spentThisMonth || 0), 0), [instances])

  const running = instances.filter(isRunning).length

  const groups = useMemo(() => {
    const m = new Map<string, { label: string; provider?: string; rows: Instance[] }>()
    for (const k of keys) m.set(k.id, { label: k.label, provider: k.provider, rows: [] })
    for (const i of filtered) {
      const kid = i.keyId || ''
      if (!m.has(kid)) m.set(kid, { label: i.keyLabel || '未知账号', provider: i.provider, rows: [] })
      m.get(kid)!.rows.push(i)
    }
    return [...m.entries()].filter(([, g]) => g.rows.length)
  }, [keys, filtered])

  const onSearch = (v: string) => setText(v)
  const onStatus = (v: string) => setStatus(v)

  if (!keys.length) {
    return (
      <>
        <div className="page-head"><h1>实例</h1></div>
        <div className="empty">
          没有绑定任何云账号。<br /><br />
          <a href="#/accounts" className="btn btn-primary">去添加账号</a>
        </div>
      </>
    )
  }

  return (
    <>
      <div className="page-head">
        <h1>实例</h1>
        <div className="page-actions">
          <Button onClick={() => refresh()} disabled={instancesLoading}>刷新</Button>
          <Button variant="primary" onClick={() => openModal('create')}>新建实例</Button>
        </div>
      </div>

      {instances.length > 0 && (
        <div className="stats">
          <Stat num={keys.length} label="账号" />
          <Stat num={instances.length} label="实例" />
          <Stat num={running} label="运行中" />
          <Stat num={`$${spentThisMonth.toFixed(2)}`} label="本月已花费（估算）" />
        </div>
      )}

      <div className="toolbar">
        <Input placeholder="搜索标签 / IP / 地区 / 套餐 / 系统" value={text} onChange={(e) => onSearch(e.target.value)} disabled={instancesLoading} />
        <Select value={status} onChange={(e) => onStatus(e.target.value)} disabled={instancesLoading}>
          <option value="">全部状态</option>
          <option value="running">运行中</option>
          <option value="stopped">已关机</option>
          <option value="pending">创建中</option>
        </Select>
      </div>

      {instancesLoading
        ? <SkeletonTable />
        : groups.length === 0
          ? <div className="empty">没有匹配的实例</div>
          : (
            groups.map(([kid, g]) => (
              <section className="group" key={kid}>
                <div className="group-head">
                  <h2>{g.label}</h2>
                  <ProviderBadge id={g.provider} />
                  <span className="group-count">{g.rows.length} 台</span>
                  <Button variant="sm" onClick={() => refresh(kid)}>刷新此账号</Button>
                </div>
                <InstanceTable rows={g.rows} />
              </section>
            ))
          )}

      {!instancesLoading && instances.length === 0 && (
        <div className="empty">列表为空，点击「刷新」从云厂商拉取实例</div>
      )}
    </>
  )
}
