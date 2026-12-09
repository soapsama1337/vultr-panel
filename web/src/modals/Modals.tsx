import { useEffect, useMemo, useRef, useState } from 'react'
import { useApp } from '../store'
import { api } from '../lib/api'
import { Button, Field, Input, ModalShell, ModalFoot, Notice, Select, Textarea } from '../components/ui'
import { CONTINENT_ZH, osGroups, regionLabel } from '../lib/format'
import { TaskDetail } from '../pages/Tasks'
import { UserForm } from '../pages/Users'
import type { CfConfig } from '../lib/types'
import { PROVIDERS, providerOf } from '../providers'

// ---------- 新建实例 ----------

interface RegionOption { id: string; city?: string; country?: string; continent?: string }

function RegionDropdown({ value, onChange, disabled, providerId }: { value: string; onChange: (id: string) => void; disabled?: boolean; providerId: string }) {
  const { options } = useApp()
  const [open, setOpen] = useState(false)
  const [q, setQ] = useState('')
  const ref = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const onDoc = (e: MouseEvent) => { if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false) }
    document.addEventListener('mousedown', onDoc)
    return () => document.removeEventListener('mousedown', onDoc)
  }, [])

  const regions = (options[providerId]?.regions || []) as RegionOption[]
  const groups = useMemo(() => {
    const m = new Map<string, RegionOption[]>()
    for (const r of regions) {
      const c = r.continent || 'Other'
      if (!m.has(c)) m.set(c, [])
      m.get(c)!.push(r)
    }
    return [...m.entries()]
  }, [regions])

  const filtered = useMemo(() => {
    const t = q.trim().toLowerCase()
    if (!t) return regions
    return regions.filter((r) => regionLabel(r.id, r.city, r.country).toLowerCase().includes(t) || r.id.includes(t))
  }, [regions, q])

  const selected = regions.find((r) => r.id === value)

  return (
    <div className="dd" ref={ref}>
      <button type="button" className="dd-trigger" disabled={disabled} onClick={() => setOpen((o) => !o)}>
        {selected ? regionLabel(selected.id, selected.city, selected.country) : '选择机房…'}
      </button>
      {open && (
        <div className="dd-panel open">
          <div className="dd-search"><Input autoFocus value={q} onChange={(e) => setQ(e.target.value)} placeholder="搜索机房" disabled={disabled} /></div>
          <div className="dd-list">
            {filtered.length === 0 && <div className="dd-empty">没有匹配的机房</div>}
            {groups.map(([cont, items]) => {
              const visible = items.filter((r) => filtered.includes(r))
              if (visible.length === 0) return null
              return (
                <div key={cont}>
                  <div className="dd-group">{CONTINENT_ZH[cont] || cont}</div>
                  {visible.map((r) => (
                    <button key={r.id} type="button" className="dd-item" onClick={() => { onChange(r.id); setOpen(false) }}>
                      {regionLabel(r.id, r.city, r.country)} <span className="mono" style={{ color: 'var(--muted)' }}>{r.id}</span>
                    </button>
                  ))}
                </div>
              )
            })}
          </div>
        </div>
      )}
    </div>
  )
}

function CreateInstanceModal() {
  const { options, keys, closeModal, openModal, pushToast, loadOptions } = useApp()
  const [keyId, setKeyId] = useState(keys[0]?.id || '')
  const [region, setRegion] = useState('')
  const [plan, setPlan] = useState('')
  const [os, setOs] = useState('')
  const [label, setLabel] = useState('')
  const [hostname, setHostname] = useState('')
  const [userData, setUserData] = useState('')
  const [customPw, setCustomPw] = useState(false)
  const [password, setPassword] = useState('')
  const [savescript, setSavescript] = useState(true)
  const [ipv6, setIpv6] = useState(true)
  const [busy, setBusy] = useState(false)

  const key = keys.find((k) => k.id === keyId)
  const provider = providerOf(key?.provider)
  const providerOptions = options[key?.provider || 'vultr']
  const plans = providerOptions?.plans || []
  // 套餐/系统镜像等选项数据未就绪（或提交中）时锁定全部输入，避免对着空下拉误操作
  const locked = busy || !providerOptions
  const osGroupsList = osGroups((providerOptions?.os || []) as { id: string; name: string; family: string }[])
  useEffect(() => { if (key?.provider) loadOptions(key.provider) }, [key?.provider, loadOptions])

  const submit = async () => {
    if (busy) return
    if (!key) { pushToast('请选择 API Key', true); return }
    if (!region) { pushToast('请选择机房', true); return }
    if (!plan) { pushToast('请选择套餐', true); return }
    if (!os) { pushToast('请选择系统镜像', true); return }
    if (!label.trim()) { pushToast('请填写实例标签', true); return }
    setBusy(true)
    try {
      const d = await api<{ taskId: string }>('POST', '/api/account/instances', {
        keyId, region, plan, os: String(os), label: label.trim(), hostname: hostname.trim(),
        user_data: userData.trim() || undefined, password: customPw ? (password.trim() || undefined) : undefined, saveScript: savescript, enable_ipv6: ipv6,
      })
      closeModal(); openModal('task', { taskId: d.taskId })
    } catch (e) { pushToast((e as Error).message, true) }
    finally { setBusy(false) }
  }

  return (
    <ModalShell onClose={closeModal}>
      <h2>新建实例</h2>
      <Field label="API Key"><Select value={keyId} onChange={(e) => setKeyId(e.target.value)} disabled={locked}>{keys.map((k) => <option key={k.id} value={k.id}>{k.label}</option>)}</Select></Field>
      <Field label="机房"><RegionDropdown value={region} onChange={setRegion} disabled={locked} providerId={key?.provider || 'vultr'} /></Field>
      <div className="grid-2">
        <Field label="套餐"><Select value={plan} onChange={(e) => setPlan(e.target.value)} disabled={locked}><option value="">选择套餐</option>{plans.map((p) => <option key={p.id} value={p.id}>{p.id} · {p.vcpu} vCPU · {p.ram} MB · ${p.price}/月</option>)}</Select></Field>
        <Field label={provider.osLabel}><Select value={os} onChange={(e) => setOs(e.target.value)} disabled={locked}><option value="">选择系统</option>{osGroupsList.flatMap((g) => g.items.map((o) => <option key={o.id} value={o.id}>{o.name}</option>))}</Select></Field>
      </div>
      <Field label="实例标签"><Input value={label} onChange={(e) => setLabel(e.target.value)} disabled={locked} /></Field>
      <Field label="主机名（可选）"><Input value={hostname} onChange={(e) => setHostname(e.target.value)} disabled={locked} /></Field>
      <label className="check"><input type="checkbox" checked={customPw} onChange={(e) => setCustomPw(e.target.checked)} /><span>自定义 SSH 密码（{provider.passwordHint}）</span></label>
      {customPw && <Field label="SSH 密码"><Input type="password" value={password} onChange={(e) => setPassword(e.target.value)} placeholder={provider.passwordHint} disabled={locked} /></Field>}
      <Field label="开机脚本（user_data，可选）" hint={provider.scriptHint}><Textarea value={userData} onChange={(e) => setUserData(e.target.value)} placeholder="#!/bin/bash&#10;..." disabled={locked} /></Field>
      <label className="check"><input type="checkbox" checked={savescript} onChange={(e) => setSavescript(e.target.checked)} /><span>把开机脚本保存到实例元数据（重建时自动继承）</span></label>
      <label className="check"><input type="checkbox" checked={ipv6} onChange={(e) => setIpv6(e.target.checked)} /><span>启用 IPv6</span></label>
      <ModalFoot>
        <Button onClick={closeModal}>取消</Button>
        <Button variant="primary" disabled={busy} onClick={submit}>{busy ? '创建中…' : '创建实例'}</Button>
      </ModalFoot>
    </ModalShell>
  )
}

// ---------- 实例管理入口 ----------

function ManageModal({ id }: { id: string }) {
  const { closeModal, openModal, confirm, pushToast } = useApp()
  const script = async () => { closeModal(); openModal('script', { id }) }
  const password = async () => { closeModal(); openModal('password', { id }) }
  const selfheal = async () => { closeModal(); openModal('selfheal', { id }) }
  const ddns = async () => { closeModal(); openModal('ddns', { id }) }
  const changeOs = async () => { closeModal(); openModal('os', { id }) }
  const rebuild = () => confirm({
    title: '重建实例',
    danger: true,
    confirmText: '重建',
    message: '将销毁当前实例并按当前配置重建（新 IP）。自愈配置与开机脚本会保留。',
    onConfirm: async () => {
      try { const d = await api<{ message?: string }>('POST', `/api/instances/${encodeURIComponent(id)}/rebuild`); pushToast(d.message || '已开始重建') }
      catch (e) { pushToast((e as Error).message, true) }
    },
  })
  const del = () => confirm({
    title: '删除实例',
    danger: true,
    confirmText: '确认删除',
    message: '将永久删除实例及其磁盘数据。只有删除才会停止计费。',
    onConfirm: async () => {
      try { const d = await api<{ message?: string }>('DELETE', `/api/instances/${encodeURIComponent(id)}`); pushToast(d.message || '已删除'); closeModal() }
      catch (e) { pushToast((e as Error).message, true) }
    },
  })
  return (
    <ModalShell onClose={closeModal}>
      <h2>管理实例</h2>
      <div className="grid-3">
        <Button onClick={script}>开机脚本</Button>
        <Button onClick={password}>root 密码</Button>
        <Button onClick={selfheal}>自愈</Button>
        <Button onClick={ddns}>DDNS</Button>
        <Button onClick={changeOs}>更换镜像</Button>
        <Button onClick={rebuild}>重建</Button>
        <Button variant="danger" onClick={del}>删除</Button>
      </div>
    </ModalShell>
  )
}

// ---------- 更换镜像 ----------

function OsModal({ id }: { id: string }) {
  const { closeModal, pushToast, instances, options, loadOptions } = useApp()
  const provider = providerOf(instances.find((i) => i.id === id)?.provider)
  const [os, setOs] = useState('')
  const [busy, setBusy] = useState(false)
  useEffect(() => { if (provider) loadOptions(provider.id) }, [provider, loadOptions])
  const save = async () => {
    if (!os) { pushToast('请选择镜像', true); return }
    setBusy(true)
    try {
      await api('PUT', `/api/instances/${encodeURIComponent(id)}/os`, { os })
      pushToast('镜像已更新，下次重建生效')
      closeModal()
    } catch (e) { pushToast((e as Error).message, true) }
    finally { setBusy(false) }
  }
  const osList = (options[provider?.id || 'vultr']?.os || []) as { id: string; name: string; family: string }[]
  return (
    <ModalShell onClose={closeModal}>
      <h2>更换镜像</h2>
      <Field label="系统镜像" hint="修改后下次重建实例将使用新镜像；当前实例不受影响，需重建才生效">
        <Select value={os} onChange={(e) => setOs(e.target.value)} disabled={busy || !options[provider?.id || 'vultr']}>
          <option value="">选择系统</option>
          {osGroups(osList).flatMap((g) => g.items.map((o) => <option key={o.id} value={o.id}>{o.name}</option>))}
        </Select>
      </Field>
      <ModalFoot><Button onClick={closeModal}>取消</Button><Button variant="primary" disabled={busy} onClick={save}>保存</Button></ModalFoot>
    </ModalShell>
  )
}

// ---------- 脚本 / 密码 ----------

function ScriptModal({ id }: { id: string }) {
  const { closeModal, pushToast, instances } = useApp()
  const provider = providerOf(instances.find((i) => i.id === id)?.provider)
  const [script, setScript] = useState('')
  const [loading, setLoading] = useState(true)
  useEffect(() => {
    let alive = true
    api<{ script?: string }>('GET', `/api/instances/${encodeURIComponent(id)}/script`)
      .then((d) => { if (alive) setScript(d.script || '') })
      .catch(() => {})
      .finally(() => { if (alive) setLoading(false) })
    return () => { alive = false }
  }, [id])
  const save = async () => {
    try { await api('PUT', `/api/instances/${encodeURIComponent(id)}/script`, { script }); pushToast('脚本已保存'); closeModal() }
    catch (e) { pushToast((e as Error).message, true) }
  }
  return (
    <ModalShell onClose={closeModal}>
      <h2>开机脚本</h2>
      <Field label="脚本"><Textarea value={script} onChange={(e) => setScript(e.target.value)} disabled={loading} /></Field>
      <ModalFoot><Button onClick={closeModal}>取消</Button><Button variant="primary" onClick={save}>保存</Button></ModalFoot>
    </ModalShell>
  )
}

function PasswordModal({ id }: { id: string }) {
  const { closeModal, pushToast } = useApp()
  const [pass, setPass] = useState('')
  const [note, setNote] = useState('')
  const [loading, setLoading] = useState(true)
  useEffect(() => {
    let alive = true
    api<{ password?: string; note?: string }>('GET', `/api/instances/${encodeURIComponent(id)}/password`)
      .then((d) => { if (!alive) return; setPass(d.password || ''); setNote(d.note || '') })
      .catch((e) => { if (alive) setNote((e as Error).message) })
      .finally(() => { if (alive) setLoading(false) })
    return () => { alive = false }
  }, [id])
  const copy = async () => {
    try { await navigator.clipboard.writeText(pass); pushToast('已复制') }
    catch { pushToast('复制失败，请手动选择', true) }
  }
  return (
    <ModalShell onClose={closeModal}>
      <h2>初始 root 密码</h2>
      {loading ? <div className="loading">读取中…</div> : pass ? (
        <>
          <Notice><span className="mono" style={{ fontSize: 16 }}>{pass}</span></Notice>
          <ModalFoot>
            <Button onClick={copy}>复制密码</Button>
            <Button variant="primary" onClick={closeModal}>关闭</Button>
          </ModalFoot>
        </>
      ) : (
        <>
          <Notice danger>{note || '未保存初始密码'}</Notice>
          <ModalFoot><Button variant="primary" onClick={closeModal}>关闭</Button></ModalFoot>
        </>
      )}
    </ModalShell>
  )
}

// ---------- 自愈 ----------

function SelfHealModal({ id }: { id: string }) {
  const { closeModal, pushToast } = useApp()
  const [cfg, setCfg] = useState<{ enabled: boolean; port: number; intervalSec: number; failThreshold: number; maxRebuildPerDay: number }>({ enabled: false, port: 0, intervalSec: 60, failThreshold: 3, maxRebuildPerDay: 3 })
  const [loading, setLoading] = useState(true)
  useEffect(() => {
    let alive = true
    api<{ enabled: boolean; port: number; intervalSec: number; failThreshold: number; maxRebuildPerDay: number }>('GET', `/api/instances/${encodeURIComponent(id)}/self-heal`)
      .then((d) => { if (alive) setCfg(d) })
      .catch(() => {})
      .finally(() => { if (alive) setLoading(false) })
    return () => { alive = false }
  }, [id])
  const save = async (check = false) => {
    try { await api('PUT', `/api/instances/${encodeURIComponent(id)}/self-heal`, { ...cfg, check }); pushToast(check ? '已检测' : '已保存'); if (!check) closeModal() }
    catch (e) { pushToast((e as Error).message, true) }
  }
  const del = async () => { try { await api('DELETE', `/api/instances/${encodeURIComponent(id)}/self-heal`); pushToast('已删除'); closeModal() } catch (e) { pushToast((e as Error).message, true) } }
  return (
    <ModalShell onClose={closeModal}>
      <h2>自愈配置</h2>
      <label className="check"><input type="checkbox" checked={cfg.enabled} onChange={(e) => setCfg({ ...cfg, enabled: e.target.checked })} /><span>启用自愈（端口不通时自动重建）</span></label>
      <div className="grid-2">
        <Field label="检测端口"><Input type="number" value={cfg.port} onChange={(e) => setCfg({ ...cfg, port: Number(e.target.value) })} disabled={loading} /></Field>
        <Field label="检测间隔（秒）"><Input type="number" value={cfg.intervalSec} onChange={(e) => setCfg({ ...cfg, intervalSec: Number(e.target.value) })} disabled={loading} /></Field>
        <Field label="失败阈值"><Input type="number" value={cfg.failThreshold} onChange={(e) => setCfg({ ...cfg, failThreshold: Number(e.target.value) })} disabled={loading} /></Field>
        <Field label="每日重建上限"><Input type="number" value={cfg.maxRebuildPerDay} onChange={(e) => setCfg({ ...cfg, maxRebuildPerDay: Number(e.target.value) })} disabled={loading} /></Field>
      </div>
      <ModalFoot start>
        <Button variant="danger" onClick={del}>删除配置</Button>
        <Button onClick={() => save(true)}>立即检测</Button>
        <Button variant="primary" onClick={() => save(false)}>保存</Button>
      </ModalFoot>
    </ModalShell>
  )
}

// ---------- DDNS ----------

function DdnsModal({ id }: { id: string }) {
  const { cf, closeModal, pushToast, instances, confirm } = useApp()
  const inst = instances.find((i) => i.id === id)
  const [zoneId, setZoneId] = useState('')
  const [hostname, setHostname] = useState('')
  const [ttl, setTtl] = useState(300)
  const [proxied, setProxied] = useState(false)
  const [zones, setZones] = useState<{ id: string; name: string }[]>([])
  const [loading, setLoading] = useState(true)

  useEffect(() => {
    let alive = true
    api<{ zoneId?: string; hostname?: string; ttl?: number; proxied?: boolean }>('GET', `/api/instances/${encodeURIComponent(id)}/ddns`).then((d) => {
      if (!alive) return
      setZoneId(d.zoneId || ''); setHostname(d.hostname || ''); setTtl(d.ttl || 300); setProxied(!!d.proxied)
    }).catch(() => {}).finally(() => { if (alive) setLoading(false) })
    return () => { alive = false }
  }, [id])

  const loadZones = async () => {
    try { const z = await api<{ id: string; name: string }[]>('GET', '/api/cf/zones'); setZones(z); pushToast(`已载入 ${z.length} 个 Zone`) }
    catch (e) { pushToast((e as Error).message, true) }
  }

  const save = async () => {
    if (!hostname.trim()) { pushToast('主机名必填（Zone 留空则用全局默认 Zone）', true); return }
    try { await api('PUT', `/api/instances/${encodeURIComponent(id)}/ddns`, { enabled: true, zoneId, hostname: hostname.trim(), ttl, proxied }); pushToast('DDNS 配置已保存'); closeModal() }
    catch (e) { pushToast((e as Error).message, true) }
  }
  const sync = async () => { try { const c = await api<{ lastStatus: string }>('POST', `/api/instances/${encodeURIComponent(id)}/ddns/sync`); pushToast(`同步完成：${c.lastStatus}`); closeModal() } catch (e) { pushToast((e as Error).message, true) } }
  const del = () => confirm({ title: '删除 DDNS 配置', danger: true, confirmText: '删除', message: '云厂商后台的 DNS 记录本身保留。', onConfirm: async () => { try { await api('DELETE', `/api/instances/${encodeURIComponent(id)}/ddns`); pushToast('已删除'); closeModal() } catch (e) { pushToast((e as Error).message, true) } } })

  return (
    <ModalShell onClose={closeModal}>
      <h2>DDNS · {id}</h2>
      {cf && !cf.configured && <Notice danger>尚未配置 Cloudflare 凭证——请先到「设置」页配置，否则同步会失败。</Notice>}
      <Field label="Zone（域名，留空用全局默认）"><Input list="dl-zone" value={zoneId} onChange={(e) => setZoneId(e.target.value)} placeholder={cf?.zoneId ? `留空使用全局默认：${cf.zoneName || cf.zoneId}` : 'Cloudflare 后台域名页复制 Zone ID，或在下方选择'} disabled={loading} /><datalist id="dl-zone">{zones.map((z) => <option key={z.id} value={z.id}>{z.name}</option>)}</datalist></Field>
      <div className="grid-2">
        <Field label="主机名（如 node1）"><Input value={hostname} onChange={(e) => setHostname(e.target.value)} placeholder="最终记录 node1.你的域名" disabled={loading} /></Field>
        <Field label="TTL（秒，1=Auto）"><Input type="number" value={ttl} onChange={(e) => setTtl(Number(e.target.value))} disabled={loading} /></Field>
      </div>
      <label className="check"><input type="checkbox" checked={proxied} onChange={(e) => setProxied(e.target.checked)} /><span>橙云代理（Proxied）：流量经 Cloudflare，隐藏源站 IP</span></label>
      <Notice>实例当前 IP：<span className="mono">{inst?.mainIp || '未知'}</span></Notice>
      <ModalFoot start>
        <Button variant="danger" onClick={del}>删除配置</Button>
        <Button onClick={loadZones}>载入 Zone</Button>
        <Button onClick={sync}>立即同步</Button>
        <Button variant="primary" onClick={save}>保存</Button>
      </ModalFoot>
    </ModalShell>
  )
}

// ---------- 替代 Token / 添加 Key ----------

function ReplacementModal({ keyId }: { keyId: string }) {
  const { keys, closeModal, pushToast, loadAccounts } = useApp()
  const k = keys.find((x) => x.id === keyId)
  const [token, setToken] = useState('')
  const save = async () => {
    try { await api('PUT', `/api/account/tokens/${encodeURIComponent(keyId)}/replacement`, { replacementToken: token }); pushToast(token ? '替代 Token 已保存' : '已清除替代 Token'); closeModal(); loadAccounts() }
    catch (e) { pushToast((e as Error).message, true) }
  }
  return (
    <ModalShell onClose={closeModal}>
      <h2>替代 Token · {k?.label}</h2>
      <Field label="替代 Token（迁移目标账号的 API Key）"><Input type="password" value={token} onChange={(e) => setToken(e.target.value)} placeholder={k?.hasReplacement ? '已配置（******），留空不修改；填新值则覆盖' : '粘贴替代账号的 API Key'} /></Field>
      <ModalFoot><Button onClick={closeModal}>取消</Button><Button variant="primary" onClick={save}>保存</Button></ModalFoot>
    </ModalShell>
  )
}

function AddKeyModal() {
  const { closeModal, pushToast, loadAccounts } = useApp()
  const [providerId, setProviderId] = useState('vultr')
  const [label, setLabel] = useState('')
  const [token, setToken] = useState('')
  const [ak, setAk] = useState('')
  const [sk, setSk] = useState('')
  const [region, setRegion] = useState('')
  const [svc, setSvc] = useState('ec2')
  const [promo, setPromo] = useState('')
  const provider = providerOf(providerId)
  const add = async () => {
    if (!label.trim()) { pushToast('标签与 API Key 都必填', true); return }
    let apiKey: string
    if (providerId === 'aws') {
      if (!ak.trim() || !sk.trim()) { pushToast('Access Key ID 与 Secret Access Key 都必填', true); return }
      apiKey = JSON.stringify({ ak: ak.trim(), sk: sk.trim(), ...(region.trim() ? { region: region.trim() } : {}), svc, ...(promo.trim() ? { promo: promo.trim() } : {}) })
    } else {
      if (!token.trim()) { pushToast('标签与 API Key 都必填', true); return }
      apiKey = token.trim()
    }
    try { await api('POST', '/api/account/tokens', { provider: providerId, label: label.trim(), apiKey }); pushToast('API Key 已添加'); closeModal(); loadAccounts() }
    catch (e) { pushToast((e as Error).message, true) }
  }
  return (
    <ModalShell onClose={closeModal}>
      <h2>添加云账号</h2>
      <Field label="云厂商"><Select value={providerId} onChange={(e) => setProviderId(e.target.value)}>{PROVIDERS.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}</Select></Field>
      <Field label="标签"><Input value={label} onChange={(e) => setLabel(e.target.value)} placeholder={`例如：${provider.name} 主账号`} /></Field>
      {providerId === 'aws' ? (
        <>
          <Field label="Access Key ID"><Input value={ak} onChange={(e) => setAk(e.target.value)} /></Field>
          <Field label="Secret Access Key"><Input type="password" value={sk} onChange={(e) => setSk(e.target.value)} /></Field>
          <Field label="Region（可选）"><Input value={region} onChange={(e) => setRegion(e.target.value)} placeholder="us-east-1" /></Field>
          <Field label="默认服务"><Select value={svc} onChange={(e) => setSvc(e.target.value)}><option value="ec2">EC2</option><option value="lightsail">Lightsail</option></Select></Field>
          <Field label="赠金兑换码 promo（可选）"><Input value={promo} onChange={(e) => setPromo(e.target.value)} /></Field>
        </>
      ) : (
        <Field label="API Key" hint={provider.apiKeyHint}><Input type="password" value={token} onChange={(e) => setToken(e.target.value)} placeholder={provider.apiKeyPlaceholder} /></Field>
      )}
      <ModalFoot><Button onClick={closeModal}>取消</Button><Button variant="primary" onClick={add}>添加</Button></ModalFoot>
    </ModalShell>
  )
}

// ---------- Cloudflare / Telegram ----------

function CfModal() {
  const { closeModal, pushToast, loadSettings } = useApp()
  const [cf, setCf] = useState<CfConfig | null>(null)
  const [loading, setLoading] = useState(true)
  const [email, setEmail] = useState('')
  const [key, setKey] = useState('')
  const [zoneId, setZoneId] = useState('')
  useEffect(() => {
    let alive = true
    api<CfConfig>('GET', '/api/cf')
      .then((d) => { if (alive) { setCf(d); setEmail(d.email || ''); setZoneId(d.zoneId || '') } })
      .catch(() => {})
      .finally(() => { if (alive) setLoading(false) })
    return () => { alive = false }
  }, [])
  const save = async () => {
    if (!email.trim() && !key.trim()) { pushToast('邮箱与 API Key 至少填一项（仅用 Token 时邮箱留空）', true); return }
    try { await api('PUT', '/api/cf', { email: email.trim(), apiKey: key.trim(), zoneId: zoneId.trim() }); pushToast('Cloudflare 凭证已保存'); closeModal(); loadSettings() }
    catch (e) { pushToast((e as Error).message, true) }
  }
  return (
    <ModalShell onClose={closeModal}>
      <h2>Cloudflare 凭证</h2>
      <Field label="邮箱（Token 模式留空）"><Input value={email || cf?.email || ''} onChange={(e) => setEmail(e.target.value)} disabled={loading} /></Field>
      <Field label="API Key / Token" hint={cf?.configured ? '已配置（******），留空不修改；填 Token 则无需邮箱' : 'Global API Key 需配邮箱；Scoped Token（cfut_ 开头）直接粘贴即可'}>
        <Input type="password" value={key} onChange={(e) => setKey(e.target.value)} placeholder={cf?.configured ? '已配置（******），留空不修改' : ''} disabled={loading} />
      </Field>
      <Field label="全局默认 Zone ID（可选）" hint={cf?.zoneId ? `实例 DDNS 未单独设置 Zone 时使用：${cf.zoneName || cf.zoneId}` : '实例 DDNS 未单独设置 Zone ID 时回退到此全局默认'}>
        <Input value={zoneId} onChange={(e) => setZoneId(e.target.value)} placeholder="Cloudflare 后台域名页复制 Zone ID" disabled={loading} />
      </Field>
      <ModalFoot><Button onClick={closeModal}>取消</Button><Button variant="primary" onClick={save}>保存</Button></ModalFoot>
    </ModalShell>
  )
}

function TgModal() {
  const { tg, closeModal, pushToast, loadSettings } = useApp()
  const [botToken, setBotToken] = useState('')
  const [chatId, setChatId] = useState('')
  const [enabled, setEnabled] = useState(true)
  const [lowCredit, setLowCredit] = useState(10)
  const [expireWarnDays, setExpireWarnDays] = useState(7)
  const [promoRemainPercent, setPromoRemainPercent] = useState(20)
  const [promoRunwayDays, setPromoRunwayDays] = useState(7)
  const [loading, setLoading] = useState(true)
  useEffect(() => {
    let alive = true
    api<{ enabled: boolean; chatId?: string; lowCredit?: number; expireWarnDays?: number; promoRemainPercent?: number; promoRunwayDays?: number }>('GET', '/api/tg').then((d) => {
      if (!alive) return
      setEnabled(d.enabled); setChatId(d.chatId || ''); setLowCredit(d.lowCredit ?? 10); setExpireWarnDays(d.expireWarnDays ?? 7); setPromoRemainPercent(d.promoRemainPercent ?? 20); setPromoRunwayDays(d.promoRunwayDays ?? 7)
    }).catch(() => {}).finally(() => { if (alive) setLoading(false) })
    return () => { alive = false }
  }, [])
  const save = async () => {
    try { await api('PUT', '/api/tg', { botToken: botToken.trim() || undefined, chatId: chatId.trim() || undefined, enabled, lowCredit, expireWarnDays, promoRemainPercent, promoRunwayDays }); pushToast('Telegram 通知已保存'); closeModal(); loadSettings() }
    catch (e) { pushToast((e as Error).message, true) }
  }
  return (
    <ModalShell onClose={closeModal}>
      <h2>Telegram 通知</h2>
      <Field label="Bot Token"><Input value={botToken} onChange={(e) => setBotToken(e.target.value)} placeholder={tg?.configured ? '已配置，留空不修改' : '@BotFather 获取'} disabled={loading} /></Field>
      <Field label="Chat ID"><Input value={chatId} onChange={(e) => setChatId(e.target.value)} placeholder="@userinfobot 获取" disabled={loading} /></Field>
      <label className="check"><input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} /><span>启用通知</span></label>
      <div className="grid-3">
        <Field label="额度预警阈值（%）"><Input type="number" value={lowCredit} onChange={(e) => setLowCredit(Number(e.target.value))} disabled={loading} /></Field>
        <Field label="赠金到期预警（天）"><Input type="number" value={expireWarnDays} onChange={(e) => setExpireWarnDays(Number(e.target.value))} disabled={loading} /></Field>
        <Field label="赠金剩余预警（%）"><Input type="number" value={promoRemainPercent} onChange={(e) => setPromoRemainPercent(Number(e.target.value))} disabled={loading} /></Field>
      </div>
      <ModalFoot><Button onClick={closeModal}>取消</Button><Button variant="primary" onClick={save}>保存</Button></ModalFoot>
    </ModalShell>
  )
}

// ---------- 修改密码 / 确认 ----------

function ChangePassModal() {
  const { changePassword } = useApp()
  const [oldP, setOldP] = useState('')
  const [newP, setNewP] = useState('')
  const submit = async () => { try { await changePassword(oldP, newP) } catch (e) { useApp().pushToast((e as Error).message, true) } }
  return (
    <ModalShell onClose={() => useApp().closeModal()}>
      <h2>修改密码</h2>
      <Field label="原密码"><Input type="password" value={oldP} onChange={(e) => setOldP(e.target.value)} /></Field>
      <Field label="新密码"><Input type="password" value={newP} onChange={(e) => setNewP(e.target.value)} /></Field>
      <ModalFoot><Button onClick={() => useApp().closeModal()}>取消</Button><Button variant="primary" onClick={submit}>保存</Button></ModalFoot>
    </ModalShell>
  )
}

function ConfirmModal() {
  const { modal, closeModal } = useApp()
  const p = modal?.payload as { title?: string; message?: string; confirmText?: string; danger?: boolean; onConfirm: () => void | Promise<void> } | undefined
  if (!p?.onConfirm) return null
  const run = async () => { closeModal(); await p.onConfirm() }
  return (
    <ModalShell onClose={closeModal}>
      <h2>{p.title}</h2>
      <div className={`notice${p.danger ? ' danger' : ''}`} style={{ whiteSpace: 'pre-line' }}>{p.message}</div>
      <ModalFoot>
        <Button onClick={closeModal}>取消</Button>
        <Button variant={p.danger ? 'danger' : 'primary'} onClick={run}>{p.confirmText || '确认'}</Button>
      </ModalFoot>
    </ModalShell>
  )
}

// ---------- 派发 ----------

export function ModalHost() {
  const { modal, closeModal } = useApp()
  if (!modal) return null
  const id = (modal.payload?.id as string) || ''
  const keyId = (modal.payload?.keyId as string) || ''
  const taskId = (modal.payload?.taskId as string) || ''

  switch (modal.kind) {
    case 'create': return <CreateInstanceModal />
    case 'manage': return <ManageModal id={id} />
    case 'script': return <ScriptModal id={id} />
    case 'password': return <PasswordModal id={id} />
    case 'selfheal': return <SelfHealModal id={id} />
    case 'ddns': return <DdnsModal id={id} />
    case 'os': return <OsModal id={id} />
    case 'replacement': return <ReplacementModal keyId={keyId} />
    case 'addkey': return <AddKeyModal />
    case 'cf': return <CfModal />
    case 'tg': return <TgModal />
    case 'user': return <UserFormLazy />
    case 'useredit': return <UserFormLazy editId={id} />
    case 'changepass': return <ChangePassModal />
    case 'confirm': return <ConfirmModal />
    case 'task': return <ModalShell onClose={closeModal}><TaskDetail taskId={taskId} /></ModalShell>
    default: return null
  }
}

function UserFormLazy(props: { editId?: string }) { return <UserForm {...props} /> }
