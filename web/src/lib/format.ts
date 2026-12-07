// 展示层翻译与分组逻辑（从原 app.js 平移，保持行为一致）。

export const REGION_ZH: Record<string, string> = {
  ams: '阿姆斯特丹（荷兰）', atl: '亚特兰大（美国）', blr: '班加罗尔（印度）',
  bom: '孟买（印度）', cdg: '巴黎（法国）', del: '德里（印度）',
  dfw: '达拉斯（美国）', ewr: '新泽西（美国）', fra: '法兰克福（德国）',
  hnl: '檀香山（美国）', icn: '首尔（韩国）', itm: '大阪（日本）',
  jnb: '约翰内斯堡（南非）', lax: '洛杉矶（美国）', lhr: '伦敦（英国）',
  mad: '马德里（西班牙）', man: '曼彻斯特（英国）', mel: '墨尔本（澳大利亚）',
  mex: '墨西哥城（墨西哥）', mia: '迈阿密（美国）', mxp: '米兰（意大利）', nrt: '东京（日本）',
  ord: '芝加哥（美国）', sao: '圣保罗（巴西）', scl: '圣地亚哥（智利）',
  sea: '西雅图（美国）', sgp: '新加坡', sjc: '硅谷（美国）',
  sto: '斯德哥尔摩（瑞典）', syd: '悉尼（澳大利亚）', tlv: '特拉维夫（以色列）',
  waw: '华沙（波兰）', yto: '多伦多（加拿大）', zrh: '苏黎世（瑞士）',
}

// countryLabel 统一国家展示：Linode/DigitalOcean 返回 ISO 两位码（us/US），
// Vultr 返回英文全名。两位码用 Intl 本地化成中文，全名原样保留。
const regionNames = typeof Intl !== 'undefined' && 'DisplayNames' in Intl
  ? new Intl.DisplayNames(['zh-CN'], { type: 'region' })
  : null

function countryLabel(c?: string): string {
  if (!c) return ''
  if (c.length === 2 && regionNames) return regionNames.of(c.toUpperCase()) || c
  return c
}

export function regionLabel(id?: string, city?: string, country?: string): string {
  if (id && REGION_ZH[id]) return REGION_ZH[id]
  const c = countryLabel(country)
  // 与 REGION_ZH 的中文格式保持一致：城市（国家）
  if (city && c) return `${city}（${c}）`
  return city || c || id || ''
}

// osLabel 优先用选项里的系统名；镜像已下线（选项里没有）时把镜像 ID
// （linode/debian11）兜底美化成「Debian 11」。
export function osLabel(id?: string, name?: string): string {
  if (name) return name
  if (!id) return ''
  const base = id.slice(id.lastIndexOf('/') + 1)
  const i = base.search(/\d/)
  if (i <= 0) return id
  const family = base.slice(0, i).replace(/[-_.]+$/, '')
  const version = base.slice(i).replace(/^[-_.]+/, '')
  return family.charAt(0).toUpperCase() + family.slice(1) + ' ' + version
}

const OS_FAMILY_ZH: Record<string, string> = {
  ubuntu: 'Ubuntu', debian: 'Debian', centos: 'CentOS', rocky: 'Rocky Linux', rockylinux: 'Rocky Linux',
  almalinux: 'AlmaLinux', fedora: 'Fedora', 'fedora-coreos': 'Fedora CoreOS',
  windows: 'Windows', freebsd: 'FreeBSD', openbsd: 'OpenBSD', netbsd: 'NetBSD',
  arch: 'Arch Linux', archlinux: 'Arch Linux', alpine: 'Alpine Linux', alpinelinux: 'Alpine Linux',
  opensuse: 'openSUSE', flatcar: 'Flatcar Container Linux', openshift: 'OpenShift',
  application: '应用镜像', marketplace_app: 'Marketplace 应用',
  backup: '备份', snapshot: '快照', iso: 'ISO', other: '其他',
}

const NON_OS_FAMILIES = new Set(['backup', 'snapshot', 'iso', 'application', 'marketplace_app'])

function familyLabel(f: string): string {
  return OS_FAMILY_ZH[f] || (f.charAt(0).toUpperCase() + f.slice(1))
}

export interface OsOption { id: string; name: string; family: string }
export interface OsGroup { family: string; items: OsOption[] }

export function osGroups(list: OsOption[] = [], includeNonOS = false): OsGroup[] {
  const map = new Map<string, OsOption[]>()
  for (const o of list || []) {
    const fam = (o.family || 'other').toLowerCase()
    if (!includeNonOS && NON_OS_FAMILIES.has(fam)) continue
    if (!map.has(fam)) map.set(fam, [])
    map.get(fam)!.push(o)
  }
  return [...map.keys()].sort((a, b) => familyLabel(a).localeCompare(familyLabel(b)))
    .map((f) => ({ family: f, items: map.get(f)!.slice().sort((a, b) => String(a.name).localeCompare(String(b.name))) }))
}

export function osOptions(list: OsOption[] = []): OsOption[] {
  return osGroups(list).flatMap((g) => g.items)
}

export const CONTINENT_ZH: Record<string, string> = {
  Asia: '亚洲', Europe: '欧洲', 'North America': '北美洲',
  'South America': '南美洲', Africa: '非洲',
  Australia: '大洋洲', Oceania: '大洋洲',
}

export function promoDaysLeft(expireAt?: number | null): number | null {
  if (!expireAt) return null
  const days = Math.ceil((new Date(expireAt).getTime() - Date.now()) / 86400000)
  return days < 0 ? 0 : days
}

// formatBytes 把字节数格式化成可读单位（1024 进制）。
export function formatBytes(n?: number): string {
  if (n == null || !isFinite(n) || n <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB']
  let v = n
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  const digits = v >= 100 ? 0 : v >= 10 ? 1 : 2
  return `${v.toFixed(digits)} ${units[i]}`
}

// formatGB 固定用 G 显示（十进制 GB，与云厂商计费口径一致），便于「已用/配额」对比。
export function formatGB(n?: number): string {
  if (n == null || !isFinite(n) || n <= 0) return '0G'
  const g = n / 1e9
  const digits = g >= 100 ? 0 : g >= 10 ? 1 : g >= 1 ? 2 : 3
  return `${g.toFixed(digits)}G`
}
