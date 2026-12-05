// 与后端交互的数据形状（按 app.js 实际使用字段裁剪）。

export interface Me {
  id: string
  username: string
  groupName: string
  perms: string[]
}

export interface Key {
  id: string
  label: string
  tail: string
  invalidated?: boolean
  pendingReplace?: boolean
  hasReplacement?: boolean
  promoExpireAt?: string | null
  promoTotal?: number
  promoSpent?: number
}

export interface Health {
  keyId: string
  verdict: string
  available?: number
  ok?: boolean
  reason?: string
  balance?: string | number
  pendingCharges?: string | number
  canProvision?: boolean
}

export interface Instance {
  id: string
  label?: string
  status?: string
  powerStatus?: string
  region?: string
  city?: string
  country?: string
  plan?: string
  vcpuCount?: number
  ram?: number
  os?: string
  mainIp?: string
  v4?: string
  keyId?: string
  keyLabel?: string
  stale?: boolean
  sshCommand?: string
}

export interface OptionPlan { id: string; vcpu: number; ram: number; disk: number; price: number; locations: string[] }
export interface OptionRegion { id: string; city?: string; country?: string; continent?: string }
export interface OptionOs { id: number; name: string; family: string }
export interface Options {
  plans: OptionPlan[]
  regions: OptionRegion[]
  os: OptionOs[]
}

export interface TaskStep { label: string; status: string; detail?: string }
export interface Task {
  id: string
  label: string
  state: string
  createdAt: string
  steps?: TaskStep[]
  error?: string
  ip?: string
  sshCommand?: string
}

export interface EventItem { id?: string; message: string; at: string; type: string; level: string }

export interface Group { id: string; name: string }
export interface User {
  id: string
  username: string
  groupId: string
  groupName: string
  perms: string[]
}

export interface CfConfig {
  configured: boolean
  email?: string
  zoneId?: string
  zoneName?: string
}
export interface TgConfig {
  configured: boolean
  enabled: boolean
  chatId?: string
  lowCredit?: number
  expireWarnDays?: number
  promoRemainPercent?: number
  promoRunwayDays?: number
}

export interface SelfHealConfig {
  label?: string
  enabled: boolean
  port: number
  intervalSec: number
  failThreshold: number
  maxRebuildPerDay: number
  lastStatus?: string
  lastError?: string
  failCount?: number
  rebuildsToday?: number
  lastCheckAt?: string
}

export interface DdnsConfig {
  label?: string
  zoneId?: string
  zoneName?: string
  hostname?: string
  ttl?: number
  proxied?: boolean
  lastStatus?: string
  lastError?: string
  lastSyncAt?: string
}
