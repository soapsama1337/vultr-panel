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
  provider?: string
  invalidated?: boolean
  pendingReplace?: boolean
  hasReplacement?: boolean
  // 后端 PromoExpireAt 是 UnixMilli 毫秒时间戳（0/缺省 = 未设置）
  promoExpireAt?: number | null
  promoTotal?: number
  promoSpent?: number
}

export interface Health {
  keyId: string
  provider?: string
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
  provider?: string
  status?: string
  powerStatus?: string
  region?: string
  city?: string
  country?: string
  plan?: string
  monthlyCost?: number
  spentCost?: number
  spentThisMonth?: number
  vcpuCount?: number
  ram?: number
  os?: string
  mainIp?: string
  v4?: string
  v6?: string
  keyId?: string
  keyLabel?: string
  stale?: boolean
  sshCommand?: string
}

// 实例本月已用流量（字节）。in/out 为入站/出站，total 是两者之和；
// limit 是厂商返回的周期配额（0/缺省 = 未知）。计费由云厂商处理。
export interface InstanceBandwidth {
  provider?: string
  in: number
  out: number
  total: number
  limit?: number
}

export interface OptionPlan { id: string; name?: string; type?: string; vcpu: number; ram: number; disk: number; price: number; locations: string[] }
export interface OptionRegion { id: string; city?: string; country?: string; continent?: string }
// 后端 OSOption.id 是字符串化的数字（"2625"）
export interface OptionOs { id: string; name: string; family: string }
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
  // 后端 createdAt 是 UnixMilli 毫秒时间戳
  createdAt: number
  steps?: TaskStep[]
  error?: string
  ip?: string
  sshCommand?: string
}

export interface EventItem { id?: string; message: string; at: number; type: string; level: string }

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
  lastCheckAt?: number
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
  lastSyncAt?: number
}
