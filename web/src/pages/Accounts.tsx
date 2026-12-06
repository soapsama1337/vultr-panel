import React, { useEffect, useState } from 'react'
import { useApp } from '../store'
import { api } from '../lib/api'
import { Button, Pill } from '../components/ui'
import { promoDaysLeft } from '../lib/format'
import { providerOf } from '../providers'
import type { Health, Key } from '../lib/types'

function healthPill(h?: Health) {
  if (!h) return <Pill>{'—'}</Pill>
  if (h.verdict === '可用') return <Pill ok>可用</Pill>
  if (h.verdict === '欠费') return <Pill warn>欠费</Pill>
  return <Pill bad>{h.verdict}</Pill>
}

function KeyRow({ k }: { k: Key }) {
  const { health, openModal, confirm, pushToast, loadAccounts } = useApp()
  const h = health.find((x) => x.keyId === k.id)
  const [busy, setBusy] = useState(false)

  const check = async () => {
    setBusy(true)
    try {
      const s = await api<{ verdict: string; reason: string; label: string }>('POST', `/api/account/tokens/${encodeURIComponent(k.id)}/check`)
      pushToast(`${s.label}：${s.verdict} — ${s.reason}`, s.verdict !== '可用')
      loadAccounts()
    } catch (e) { pushToast((e as Error).message, true) }
    finally { setBusy(false) }
  }

  const remove = () => confirm({
    title: '移除账号',
    danger: true,
    confirmText: '移除',
    message: `仅从面板移除该 API Key，不会影响 ${providerOf(k.provider).name} 上的任何实例。`,
    onConfirm: async () => {
      try {
        await api('DELETE', `/api/account/tokens/${encodeURIComponent(k.id)}`)
        pushToast('已移除'); loadAccounts()
      } catch (e) { pushToast((e as Error).message, true) }
    },
  })

  const replaceNow = () => confirm({
    title: '立即迁移',
    danger: true,
    confirmText: '迁移',
    message: '确认原账号已不可用？将立即把其实例全部迁移到替代 Token 账号，完成后原 Token 自动作废。',
    onConfirm: async () => {
      try {
        const r = await api<{ reason?: string }>('POST', `/api/account/tokens/${encodeURIComponent(k.id)}/replace`)
        pushToast(r.reason || '已开始迁移'); loadAccounts()
      } catch (e) { pushToast((e as Error).message, true) }
    },
  })

  const promo = k.promoExpireAt ? `赠金到期：${new Date(k.promoExpireAt).toLocaleDateString()}${promoDaysLeft(k.promoExpireAt) !== null ? `（剩 ${promoDaysLeft(k.promoExpireAt)} 天）` : ''}` : ''
  const promoAmt = k.promoTotal! > 0 ? `预估赠金剩余 $${((k.promoTotal || 0) - (k.promoSpent || 0)).toFixed(2)} / $${(k.promoTotal || 0).toFixed(2)}（按实例月费自估）` : ''

  return (
    <div className="row-item">
      <div className="grow">
        <div className="title">{k.label} <span className="pill" style={{ borderColor: providerOf(k.provider).color, color: providerOf(k.provider).color }}>{providerOf(k.provider).short}</span> {k.invalidated && <Pill bad>已作废</Pill>}</div>
        <div className="meta mono">****{k.tail} · {k.id}</div>
        {k.pendingReplace && <div className="meta" style={{ color: 'var(--warn)' }}>账号不可用，实例配置已保存本地——配置替代 Token 后自动迁移</div>}
        {h && <div className="meta">{h.reason || ''}{h.ok ? ` · balance ${h.balance} · 未出账 ${h.pendingCharges}` : ''}</div>}
        {h && h.canProvision === false && <div className="meta" style={{ color: 'var(--danger)' }}>该账号不能创建实例</div>}
        {k.hasReplacement && <div className="meta">替代 Token：已配置（赠金耗尽 / 过期 / API 失效时实例自动迁移过去）</div>}
        {(promo || promoAmt) && <div className="meta">{promo}{promo ? ' · ' : ''}{promoAmt}</div>}
      </div>
      {healthPill(h)}
      <div className="row-actions">
        <Button variant="sm" disabled={busy} onClick={check}>检测</Button>
        {k.hasReplacement
          ? <Button variant="sm" onClick={replaceNow}>立即迁移</Button>
          : <Button variant="sm" onClick={() => openModal('replacement', { keyId: k.id })}>替代 Token</Button>}
        <Button variant="sm" onClick={remove}>移除</Button>
      </div>
    </div>
  )
}

export function Accounts() {
  const { keys, openModal, loadAccounts, accountsLoading } = useApp()
  useEffect(() => { loadAccounts() }, [loadAccounts])
  return (
    <>
      <div className="page-head">
        <h1>账号</h1>
        <div className="page-actions">
          <Button onClick={() => loadAccounts()}>刷新</Button>
          <Button variant="primary" onClick={() => openModal('addkey')}>添加 API Key</Button>
        </div>
      </div>

      {accountsLoading
        ? (
          <div className="rows">
            {[0, 1, 2].map((i) => (
              <div className="sk-row" key={i}>
                <div className="grow">
                  <div className="sk sk-title" />
                  <div className="sk sk-sub" />
                </div>
                <div className="sk sk-pill" />
                <div className="sk sk-float" />
              </div>
            ))}
          </div>
        )
        : (
          <div className="rows">
            {keys.map((k) => <KeyRow key={k.id} k={k} />)}
            {keys.length === 0 && <div className="empty">还没有绑定 API Key</div>}
          </div>
        )}

    </>
  )
}
