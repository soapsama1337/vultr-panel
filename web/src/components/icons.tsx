// Reicon Outline 图标（24×24 画布 / 18px 视觉重量 / 1.5px 描边 / currentColor）。
// 按需命名导入，避免把整库打进包。
import { Server, Key, Activity, Bell, User, Edit, Logout, Sun, Moon } from 'reicon-react'
import type { ComponentType } from 'react'

const map = { Server, Key, Activity, Bell, User, Edit, Logout, Sun, Moon }

export const Icons = map as unknown as Record<string, ComponentType<Record<string, unknown>>>
