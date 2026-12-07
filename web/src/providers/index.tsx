// 云厂商前端模块注册表：每个面板一个描述对象。
// 新增面板时：后端 internal/provider/<name> 实现 Module 并在 server.New 注册，
// 这里再加一份 UI 描述（徽标、表单文案、字段行为），页面自动适配。

export interface ProviderCapabilities {
  power?: boolean
  create?: boolean
  rebuild?: boolean
  script?: boolean
  password?: boolean
  firewall?: boolean
  getUserData?: boolean
  sshKeys?: boolean
  startupScripts?: boolean
  console?: boolean
  billingHistory?: boolean
}

export interface ProviderModule {
  id: string
  name: string
  /** 列表徽标短名 */
  short: string
  /** 徽标主色 */
  color: string
  /** 添加账号时的 Key 输入提示 */
  apiKeyHint: string
  apiKeyPlaceholder: string
  /** 创建实例时的密码说明 */
  passwordHint: string
  /** 创建实例时的脚本说明 */
  scriptHint: string
  /** 系统镜像字段名 */
  osLabel: string
}

export const PROVIDERS: ProviderModule[] = [
  {
    id: 'vultr',
    name: 'Vultr',
    short: 'VULTR',
    color: '#007bfc',
    apiKeyHint: 'Vultr 后台 Account → API Key 创建；需把面板出口 IP 加入 Access Control 白名单',
    apiKeyPlaceholder: 'Vultr API Key',
    passwordHint: '不勾选则由 Vultr 自动生成',
    scriptHint: 'cloud-init user_data，创建时注入',
    osLabel: '系统镜像',
  },
  {
    id: 'digitalocean',
    name: 'DigitalOcean',
    short: 'DO',
    color: '#0080ff',
    apiKeyHint: 'DigitalOcean 后台 API → Tokens 创建 Personal Access Token（Droplet 读写 + Monitoring 读权限，流量查询需要）',
    apiKeyPlaceholder: 'DigitalOcean Personal Access Token',
    passwordHint: 'DigitalOcean 不回显 root 密码，请用 SSH Key 或 user_data 注入',
    scriptHint: 'cloud-init user_data，创建时注入',
    osLabel: '系统镜像',
  },
  {
    id: 'linode',
    name: 'Linode',
    short: 'LINODE',
    color: '#02b159',
    apiKeyHint: 'Linode 后台 Profile → API Tokens 创建 PAT（linodes:read_write、account:read_only、firewall:read_write）',
    apiKeyPlaceholder: 'Linode Personal Access Token',
    passwordHint: '留空则由面板生成随机 root 密码并加密保存',
    scriptHint: 'cloud-init user_data，创建时注入',
    osLabel: '系统镜像',
  },
]

export function providerOf(id?: string): ProviderModule {
  return PROVIDERS.find((p) => p.id === id) || PROVIDERS[0]
}
