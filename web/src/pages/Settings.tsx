import React, { useEffect } from 'react'
import { useApp } from '../store'
import { Button, Loading, Notice } from '../components/ui'

export function Settings() {
  const { cf, tg, openModal, loadSettings, settingsLoading } = useApp()
  useEffect(() => { loadSettings() }, [loadSettings])

  return (
    <>
      <div className="page-head"><h1>设置</h1></div>

      {settingsLoading
        ? <Loading />
        : (<>
      <section className="group">
        <div className="group-head"><h2>Cloudflare</h2></div>
        <Notice>
          凭证在设置页统一保存，实例 DDNS 设置里只管 Zone / 主机名。
          {cf && !cf.configured && ' 尚未配置，同步会失败。'}
        </Notice>
        <Button onClick={() => openModal('cf')}>{cf?.configured ? '编辑 Cloudflare 凭证' : '配置 Cloudflare 凭证'}</Button>
      </section>

      <section className="group">
        <div className="group-head"><h2>Telegram 通知</h2></div>
        <Notice>
          {tg?.configured
            ? '已配置。'
            : 'Bot Token 和 Chat ID 请到 @BotFather 与 @userinfobot 获取。'}
        </Notice>
        <Button onClick={() => openModal('tg')}>{tg?.configured ? '编辑 Telegram 通知' : '配置 Telegram 通知'}</Button>
      </section>
        </>)}
    </>
  )
}
