// Package provider 定义「开机面板」的云厂商模块契约。
//
// 每个云厂商（Vultr、Linode，以及以后新增的）都是一个独立模块，
// 实现在 internal/provider/<name> 下，只依赖本包的类型与接口：
//   - 面板核心（server / task / monitor / store）只面向 Module 编程，
//     不出现任何厂商专有字段或 API 细节；
//   - 厂商专有逻辑（创建参数、防火墙、串口控制台、余额语义……）
//     全部收敛在模块内部；
//   - 前端通过 GET /api/providers 拿到模块元数据，再按模块渲染表单。
//
// 新增一个面板 = 新建 internal/provider/<name> 包实现 Module，
// 在 server.New 里注册，再在 web/src/providers 里加一份 UI 描述。
package provider

import (
	"context"
	"errors"
	"strings"
)

// ErrNotSupported 表示该厂商模块不支持某项操作（能力位为 false）。
var ErrNotSupported = errors.New("该云厂商不支持此操作")

// Capabilities 描述模块支持的能力，前端据此隐藏/展示按钮。
type Capabilities struct {
	Power          bool `json:"power"`          // 开机/关机/重启
	Create         bool `json:"create"`         // 创建实例
	Rebuild        bool `json:"rebuild"`        // 删机重建
	Script         bool `json:"script"`         // 保存/读取开机脚本
	Password       bool `json:"password"`       // 初始密码
	Firewall       bool `json:"firewall"`       // 自动放行全部端口
	GetUserData    bool `json:"getUserData"`    // 可从云端读回已部署的 user_data
	SSHKeys        bool `json:"sshKeys"`        // 创建时可选 SSH 公钥
	StartupScripts bool `json:"startupScripts"` // 创建时可选启动脚本
	BillingHistory bool `json:"billingHistory"` // 账单历史（赠金到期推算）
}

// 统一电源状态：各厂商的状态词不同（active/running/off/offline/new…），
// 由 NormalizeState 在边界处换算，面板核心与前端只认这几个值。
const (
	StateRunning = "running" // 已开机
	StateStopped = "stopped" // 已关机
	StatePending = "pending" // 创建/开机/重启等过渡中
	StateUnknown = "unknown"
)

// NormalizeState 把厂商的实例状态与电源状态换算成统一状态。
// powerStatus 优先（它描述电源维度），其次 status；两者都认不出时为 unknown。
func NormalizeState(status, powerStatus string) string {
	for _, s := range []string{powerStatus, status} {
		switch strings.ToLower(s) {
		case "running", "active", "online":
			return StateRunning
		case "stopped", "off", "offline", "halted":
			return StateStopped
		case "pending", "provisioning", "booting", "starting", "new", "installing",
			"rebooting", "reboot", "migrating", "resizing", "restoring", "cloning",
			"shutting_down", "shutdown", "stopping":
			return StatePending
		}
	}
	return StateUnknown
}

// Instance 是归一化后的实例，所有厂商统一成这一种形状。
// ID 是厂商侧实例标识（Vultr 是 UUID 字符串，Linode 是数字字符串）。
type Instance struct {
	ID              string   `json:"id"`
	Label           string   `json:"label"`
	Hostname        string   `json:"hostname"`
	Status          string   `json:"status"`
	PowerStatus     string   `json:"powerStatus"`
	ServerStatus    string   `json:"serverStatus"`
	Region          string   `json:"region"`
	Plan            string   `json:"plan"`
	OS              string   `json:"os"`
	OSID            string   `json:"osId"`  // 厂商侧镜像/系统 ID（Vultr os_id、Linode image id）
	Image           string   `json:"image"` // 镜像 ID（Linode 重建时需要）
	MainIP          string   `json:"mainIp"`
	V4              string   `json:"v4"`
	V6              string   `json:"v6"`
	VcpuCount       int      `json:"vcpuCount"`
	Ram             int      `json:"ram"`
	Disk            int      `json:"disk"`
	Tags            []string `json:"tags"`
	DateCreated     string   `json:"dateCreated"`
	SpentBase       float64  `json:"spentBase"` // 重建累计的已花费基数（估算口径）
	FirewallGroupID string   `json:"firewallGroupId"`
	Features        []string `json:"features"`
	MonthlyCost     float64  `json:"monthlyCost"`
}

// Bandwidth 是实例在一个计费周期内的网络流量用量（字节）。
// In/Out 分别对应入站/出站，Limit 是厂商返回的周期配额（0 = 未提供）。
// 计费与超额费用由云厂商处理，面板只做展示。
type Bandwidth struct {
	In    int64 `json:"in"`
	Out   int64 `json:"out"`
	Limit int64 `json:"limit"`
}

// State 是统一后的电源状态（running/stopped/pending/unknown）。
func (i Instance) State() string {
	return NormalizeState(i.Status, i.PowerStatus)
}

// Running 表示实例已就绪并运行。
func (i Instance) Running() bool {
	return i.State() == StateRunning && i.MainIP != ""
}

// Promotion 是一条账户赠金/促销（各厂商字段不同，取公共语义）。
type Promotion struct {
	Summary         string  `json:"summary"`
	CreditRemaining float64 `json:"creditRemaining"`
	ExpireDate      string  `json:"expireDate"`
	ServiceType     string  `json:"serviceType"`
}

// Account 是归一化后的账户信息。
// Available 是「还能用来开机的额度」：不同厂商的余额语义在模块内换算好，
// 面板核心只认 Available（负数 = 欠费/额度不足）。
type Account struct {
	OK             bool        `json:"ok"`
	Balance        float64     `json:"balance"`        // 厂商原始余额（正负语义由模块解释）
	PendingCharges float64     `json:"pendingCharges"` // 未出账金额
	Credit         float64     `json:"credit"`         // 赠金/信用额度
	Available      float64     `json:"available"`      // 归一化可用额度
	AvailableKnown bool        `json:"availableKnown"` // 厂商能否给出可用额度；false 时 Available 无意义（如 DigitalOcean）
	Email          string      `json:"email"`
	Name           string      `json:"name"`
	ACLs           []string    `json:"acls"`
	CanProvision   bool        `json:"canProvision"`
	Promotions     []Promotion `json:"promotions,omitempty"`
}

// BillingEntry 是账单历史的一条（赠金到期/总额推算用）。
type BillingEntry struct {
	Type       string  `json:"type"`
	Date       string  `json:"date"`
	ExpireDate string  `json:"expireDate"`
	Amount     float64 `json:"amount"`
}

// Options 是创建实例表单的下拉选项。
type Options struct {
	Regions        []RegionOption        `json:"regions"`
	Plans          []PlanOption          `json:"plans"`
	OS             []OSOption            `json:"os"`
	SSHKeys        []SSHKeyOption        `json:"sshKeys"`
	StartupScripts []StartupScriptOption `json:"startupScripts"`
	FetchedAt      int64                 `json:"fetchedAt"`
}

type RegionOption struct {
	ID        string `json:"id"`
	City      string `json:"city"`
	Country   string `json:"country"`
	Continent string `json:"continent"`
}

type PlanOption struct {
	ID string `json:"id"`
	// Name 是人类可读的套餐名（如 Linode 的 "Nanode 1GB"）；厂商没有时为空。
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Vcpu      int      `json:"vcpu"`
	Ram       int      `json:"ram"`
	Disk      int      `json:"disk"`
	Bandwidth int      `json:"bandwidth"`
	Price     float64  `json:"price"`
	Locations []string `json:"locations"`
}

type OSOption struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Family string `json:"family"`
	Arch   string `json:"arch"`
}

type SSHKeyOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type StartupScriptOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// CreateRequest 是面板核心传给模块的创建参数（厂商无关的公共子集）。
// 模块自行决定哪些字段生效、哪些转成自己的 API 参数。
type CreateRequest struct {
	Region          string         `json:"region"`
	Plan            string         `json:"plan"`
	OS              string         `json:"os"` // 厂商镜像 ID（字符串形式）
	Label           string         `json:"label"`
	Hostname        string         `json:"hostname"`
	Password        string         `json:"password"`
	Script          string         `json:"script"`
	Tags            []string       `json:"tags"`
	EnableIPv6      *bool          `json:"enableIpv6,omitempty"`
	Backups         string         `json:"backups,omitempty"`
	DDoSProtection  bool           `json:"ddosProtection,omitempty"`
	FirewallGroupID string         `json:"firewallGroupId,omitempty"`
	SSHKeys         []string       `json:"sshKeys,omitempty"`
	StartupScriptID string         `json:"startupScriptId,omitempty"`
	Extras          map[string]any `json:"extras,omitempty"`
}

// CreateResult 是创建/重建完成后的结果。
type CreateResult struct {
	Instance Instance `json:"instance"`
	Password string   `json:"password"` // 初始 root 密码（模块能拿到时）
}

// Progress 让模块向任务步骤里写进度：status = pending/running/ok/fail。
type Progress func(label, status, detail string)

// Module 是一个云厂商面板模块。所有方法都应是并发安全的（无状态或有内部锁）。
type Module interface {
	// ID 是稳定标识（存库、路由、前端都用它），如 "vultr"。
	ID() string
	// Name 是展示名，如 "Vultr"。
	Name() string
	Capabilities() Capabilities

	// Account 读取账户信息（凭证校验 + 余额 + 权限）。
	Account(ctx context.Context, token string) (Account, error)
	// BillingHistory 返回账单历史；不支持时返回 ErrNotSupported。
	BillingHistory(ctx context.Context, token string) ([]BillingEntry, error)
	// IsAuthError 判断错误是否属于凭证失效（401/403）。
	IsAuthError(err error) bool

	ListInstances(ctx context.Context, token string) ([]Instance, error)
	GetInstance(ctx context.Context, token, id string) (Instance, error)
	Start(ctx context.Context, token, id string) error
	Halt(ctx context.Context, token, id string) error
	Reboot(ctx context.Context, token, id string) error
	Delete(ctx context.Context, token, id string) error

	Options(ctx context.Context, token string) (Options, error)

	Create(ctx context.Context, token string, req CreateRequest, progress Progress) (CreateResult, error)
	// Rebuild 删除旧实例并以相同配置重建（配置从 old + 本地脚本/密码恢复）。
	Rebuild(ctx context.Context, token string, old Instance, script, password string, overrides map[string]any, progress Progress) (CreateResult, error)
	// Recreate 用于实例被外部删除后按本地保存的配置原样重建（不删旧实例）。
	Recreate(ctx context.Context, token string, old Instance, script, password string, progress Progress) (CreateResult, error)

	// GetUserData 读回创建时注入的 user_data（不支持的厂商返回空）。
	GetUserData(ctx context.Context, token, id string) (string, error)
	// EnsureFirewall 准备「放行全部端口」的防火墙组，返回组 ID（不支持的厂商返回空）。
	EnsureFirewall(ctx context.Context, token, region string) (string, error)
}

// RefreshHook 是可选接口：模块可以在实例列表刷新后做厂商专有的收尾
// （例如给新实例挂上默认防火墙）。核心只做类型断言，模块不实现也没关系。
type RefreshHook interface {
	AfterRefresh(ctx context.Context, token string, instances []Instance) []Instance
}

// BandwidthReader 是可选接口：模块能查询单个实例的流量用量时实现。
// 核心只做类型断言；不实现（或返回 ErrNotSupported）时前端显示为不可用。
type BandwidthReader interface {
	Bandwidth(ctx context.Context, token, id string) (Bandwidth, error)
}

// CreditsClaimer 是可选接口：模块可在账号状态检查/监测时尽力自动领取（兑换）赠金并返回当前赠金列表。
// 不支持的厂商不实现该接口即可，核心只做类型断言。
type CreditsClaimer interface {
	ClaimCredits(ctx context.Context, token string) ([]Promotion, error)
}

// Registry 是按注册顺序保存模块的注册表。
type Registry struct {
	modules map[string]Module
	order   []string
}

func NewRegistry(mods ...Module) *Registry {
	r := &Registry{modules: map[string]Module{}}
	for _, m := range mods {
		r.Register(m)
	}
	return r
}

func (r *Registry) Register(m Module) {
	if r.modules == nil {
		r.modules = map[string]Module{}
	}
	if _, ok := r.modules[m.ID()]; !ok {
		r.order = append(r.order, m.ID())
	}
	r.modules[m.ID()] = m
}

func (r *Registry) Get(id string) (Module, bool) {
	m, ok := r.modules[id]
	return m, ok
}

// MustGet 返回模块；未知模块返回 nil（调用方负责报错）。
func (r *Registry) MustGet(id string) Module {
	m, _ := r.Get(id)
	return m
}

// List 按注册顺序返回全部模块。
func (r *Registry) List() []Module {
	out := make([]Module, 0, len(r.order))
	for _, id := range r.order {
		if m, ok := r.modules[id]; ok {
			out = append(out, m)
		}
	}
	return out
}

// DefaultID 是默认厂商（旧数据/未指定 provider 时使用）。
const DefaultID = "vultr"
