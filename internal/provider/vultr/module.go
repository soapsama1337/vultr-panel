// Package vultr 是 Vultr 面板模块：封装 Vultr API v2 客户端，
// 并实现 provider.Module 契约。面板核心不直接接触任何 Vultr 字段。
package vultr

import (
	"context"
	"encoding/base64"
	"fmt"
	"strconv"

	"vultr-panel/internal/provider"
)

// Module 实现 provider.Module。BaseURL 是 API 地址（测试时可指向 mock）。
type Module struct {
	BaseURL string
}

func NewModule(baseURL string) *Module {
	if baseURL == "" {
		baseURL = DefaultBase
	}
	return &Module{BaseURL: baseURL}
}

func (m *Module) ID() string   { return "vultr" }
func (m *Module) Name() string { return "Vultr" }

func (m *Module) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Power: true, Create: true, Rebuild: true, Script: true, Password: true,
		Firewall: true, GetUserData: true, SSHKeys: true, StartupScripts: true,
		BillingHistory: true,
	}
}

func (m *Module) client(token string) *Client { return New(token, m.BaseURL) }

func (m *Module) IsAuthError(err error) bool {
	ve, ok := err.(*VultrError)
	return ok && (ve.Status == 401 || ve.Status == 403)
}

func (m *Module) Account(_ context.Context, token string) (provider.Account, error) {
	acc, err := m.client(token).GetAccount()
	if err != nil {
		return provider.Account{}, err
	}
	acls := strSlice(acc["acls"])
	canProvision := true
	if len(acls) > 0 {
		canProvision = false
		for _, a := range acls {
			if a == "root" || a == "provisioning" {
				canProvision = true
				break
			}
		}
	}
	balance := numFloat(acc["balance"])
	pending := numFloat(acc["pending_charges"])
	return provider.Account{
		OK:             true,
		Balance:        balance,
		PendingCharges: pending,
		// Vultr：balance 为负数表示信用额度（赠金/预存款）。
		Available:      -balance - pending,
		AvailableKnown: true,
		Email:          str(acc["email"]),
		Name:           str(acc["name"]),
		ACLs:           acls,
		CanProvision:   canProvision,
	}, nil
}

func (m *Module) BillingHistory(_ context.Context, token string) ([]provider.BillingEntry, error) {
	raw, err := m.client(token).ListBillingHistory()
	if err != nil {
		return nil, err
	}
	out := make([]provider.BillingEntry, 0, len(raw))
	for _, e := range raw {
		out = append(out, provider.BillingEntry{
			Type:       str(e["type"]),
			Date:       str(e["date"]),
			ExpireDate: str(e["expire_date"]),
			Amount:     numFloat(e["amount"]),
		})
	}
	return out, nil
}

func (m *Module) ListInstances(_ context.Context, token string) ([]provider.Instance, error) {
	raw, err := m.client(token).ListInstances()
	if err != nil {
		return nil, err
	}
	out := make([]provider.Instance, 0, len(raw))
	for _, r := range raw {
		out = append(out, fromVultr(NormalizeInstance(r)))
	}
	return out, nil
}

func (m *Module) GetInstance(_ context.Context, token, id string) (provider.Instance, error) {
	raw, err := m.client(token).GetInstance(id)
	if err != nil {
		return provider.Instance{}, err
	}
	return fromVultr(NormalizeInstance(raw)), nil
}

// Bandwidth 查询实例当前计费周期的网络流量（字节）与配额。
// 只有出站流量计费；配额来自实例的 allowed_bandwidth（GB）。超额计费由
// Vultr 处理，面板不计算费用。配额读取失败时只返回用量，不影响流量展示。
func (m *Module) Bandwidth(_ context.Context, token, id string) (provider.Bandwidth, error) {
	c := m.client(token)
	in, out, err := c.InstanceBandwidth(id)
	if err != nil {
		return provider.Bandwidth{}, err
	}
	limit := int64(0)
	if inst, err := c.GetInstance(id); err == nil {
		if gb := numFloat(inst["allowed_bandwidth"]); gb > 0 {
			// 厂商按十进制 GB 计费，这里保持一致。
			limit = int64(gb * 1e9)
		}
	}
	return provider.Bandwidth{In: in, Out: out, Limit: limit}, nil
}

func (m *Module) Start(_ context.Context, token, id string) error {
	return m.client(token).Start(id)
}

func (m *Module) Halt(_ context.Context, token, id string) error {
	return m.client(token).Halt(id)
}

func (m *Module) Reboot(_ context.Context, token, id string) error {
	return m.client(token).Reboot(id)
}

func (m *Module) Delete(_ context.Context, token, id string) error {
	return m.client(token).DeleteInstance(id)
}

func (m *Module) Options(_ context.Context, token string) (provider.Options, error) {
	c := m.client(token)
	regions, err := c.ListRegions()
	if err != nil {
		return provider.Options{}, err
	}
	plans, err := c.ListPlans()
	if err != nil {
		return provider.Options{}, err
	}
	osList, err := c.ListOS()
	if err != nil {
		return provider.Options{}, err
	}
	sshKeys, _ := c.ListSSHKeys()
	startupScripts, _ := c.ListStartupScripts()

	out := provider.Options{}
	for _, r := range regions {
		out.Regions = append(out.Regions, provider.RegionOption{
			ID: str(r["id"]), City: str(r["city"]), Country: str(r["country"]), Continent: str(r["continent"]),
		})
	}
	for _, p := range plans {
		locs := []string{}
		if l, ok := p["locations"].([]any); ok {
			for _, item := range l {
				if ls, ok := item.(string); ok {
					locs = append(locs, ls)
				}
			}
		}
		price := numFloat(p["monthly_cost"])
		if price == 0 {
			price = numFloat(p["price"])
		}
		out.Plans = append(out.Plans, provider.PlanOption{
			ID: str(p["id"]), Type: str(p["type"]), Vcpu: int(numFloat(p["vcpu_count"])),
			Ram: int(numFloat(p["ram"])), Disk: int(numFloat(p["disk"])), Bandwidth: int(numFloat(p["bandwidth"])),
			Price: price, Locations: locs,
		})
	}
	for _, o := range osList {
		out.OS = append(out.OS, provider.OSOption{
			ID: fmt.Sprintf("%d", int(numFloat(o["id"]))), Name: str(o["name"]), Family: str(o["family"]), Arch: str(o["arch"]),
		})
	}
	for _, k := range sshKeys {
		out.SSHKeys = append(out.SSHKeys, provider.SSHKeyOption{ID: str(k["id"]), Name: str(k["name"])})
	}
	for _, st := range startupScripts {
		out.StartupScripts = append(out.StartupScripts, provider.StartupScriptOption{ID: str(st["id"]), Name: str(st["name"])})
	}
	return out, nil
}

// buildPayload 把厂商无关的创建参数翻译成 Vultr API 请求体。
func (m *Module) buildPayload(req provider.CreateRequest) map[string]any {
	label := req.Label
	if label == "" {
		label = "vultr-panel"
	}
	payload := map[string]any{
		"region":           req.Region,
		"plan":             req.Plan,
		"os_id":            osIDInt(req.OS),
		"label":            label,
		"activation_email": false,
	}
	if req.Hostname != "" {
		payload["hostname"] = req.Hostname
	}
	if req.Password != "" {
		payload["default_password"] = req.Password
	}
	if req.Script != "" {
		payload["user_data"] = base64.StdEncoding.EncodeToString([]byte(req.Script))
	}
	if len(req.Tags) > 0 {
		payload["tags"] = req.Tags
	}
	// IPv6 默认启用：只有显式传 enable_ipv6=false 才关闭
	enableIPv6 := true
	if req.EnableIPv6 != nil && !*req.EnableIPv6 {
		enableIPv6 = false
	}
	if enableIPv6 {
		payload["enable_ipv6"] = true
	}
	if req.Backups == "enabled" {
		payload["backups"] = "enabled"
	}
	if req.DDoSProtection {
		payload["ddos_protection"] = true
	}
	if req.FirewallGroupID != "" {
		payload["firewall_group_id"] = req.FirewallGroupID
	}
	if req.StartupScriptID != "" {
		payload["script_id"] = req.StartupScriptID
	}
	if len(req.SSHKeys) > 0 {
		payload["sshkey_id"] = req.SSHKeys
	}
	for k, v := range req.Extras {
		payload[k] = v
	}
	return payload
}

func osIDInt(os string) int {
	n, _ := strconv.Atoi(os)
	return n
}

func (m *Module) Create(_ context.Context, token string, req provider.CreateRequest, progress provider.Progress) (provider.CreateResult, error) {
	c := m.client(token)
	if req.FirewallGroupID == "" {
		// 默认开放全部端口：尽力而为，失败不阻塞创建
		if gid, err := c.EnsureAllowAllFirewall(); err == nil {
			req.FirewallGroupID = gid
		}
	}
	payload := m.buildPayload(req)
	if progress != nil {
		progress("提交创建请求", "running", "")
	}
	raw, err := c.CreateInstance(payload)
	if err != nil {
		if progress != nil {
			progress("提交创建请求", "fail", err.Error())
		}
		return provider.CreateResult{}, err
	}
	inst := NormalizeInstance(raw)
	if progress != nil {
		progress("提交创建请求", "ok", inst.ID)
	}
	password, _ := payload["default_password"].(string)
	if password == "" {
		password = inst.DefaultPassword
	}
	return provider.CreateResult{Instance: fromVultr(inst), Password: password}, nil
}

func (m *Module) rebuildPayload(old provider.Instance, script, password string, overrides map[string]any) map[string]any {
	payload := map[string]any{
		"region":           old.Region,
		"plan":             old.Plan,
		"os_id":            osIDInt(old.OSID),
		"label":            old.Label,
		"hostname":         old.Hostname,
		"tags":             old.Tags,
		"activation_email": false,
	}
	if script != "" {
		payload["user_data"] = base64.StdEncoding.EncodeToString([]byte(script))
	}
	if password != "" {
		payload["default_password"] = password
	}
	if contains(old.Features, "ipv6") {
		payload["enable_ipv6"] = true
	}
	if old.FirewallGroupID != "" {
		// 继承旧实例的防火墙组（Vultr 防火墙组是账户级的，删实例不会删组）
		payload["firewall_group_id"] = old.FirewallGroupID
	}
	for k, v := range overrides {
		payload[k] = v
	}
	return payload
}

// fillMissingFromLive 用云端实时数据补齐缓存缺失的重建参数。
// 缓存可能来自旧版本（缺 os_id / 防火墙组），直接拿去重建会「删了旧机却建不出新机」。
func (m *Module) fillMissingFromLive(ctx context.Context, token string, old *provider.Instance) {
	if osIDInt(old.OSID) != 0 && old.FirewallGroupID != "" {
		return
	}
	live, err := m.GetInstance(ctx, token, old.ID)
	if err != nil {
		return
	}
	if osIDInt(old.OSID) == 0 {
		old.OSID = live.OSID
		if old.OS == "" {
			old.OS = live.OS
		}
	}
	if old.FirewallGroupID == "" {
		old.FirewallGroupID = live.FirewallGroupID
	}
	if len(old.Features) == 0 {
		old.Features = live.Features
	}
}

// ensureFirewall 给重建请求补上防火墙组：优先继承旧实例的，否则沿用创建时的
// 「允许全部」默认策略（尽力而为，失败不阻塞重建）。
func (m *Module) ensureFirewall(c *Client, payload map[string]any) {
	if _, ok := payload["firewall_group_id"]; ok {
		return
	}
	if gid, err := c.EnsureAllowAllFirewall(); err == nil {
		payload["firewall_group_id"] = gid
	}
}

func (m *Module) Rebuild(ctx context.Context, token string, old provider.Instance, script, password string, overrides map[string]any, progress provider.Progress) (provider.CreateResult, error) {
	c := m.client(token)
	m.fillMissingFromLive(ctx, token, &old)
	if osIDInt(old.OSID) == 0 {
		// 没有系统镜像 ID 时创建必然失败：宁可重建失败，也不能先删掉旧实例
		return provider.CreateResult{}, fmt.Errorf("缺少系统镜像 ID（os_id），已取消重建以保护旧实例")
	}
	if progress != nil {
		progress("删除旧实例", "running", "")
	}
	if err := c.DeleteInstance(old.ID); err != nil {
		return provider.CreateResult{}, err
	}
	if progress != nil {
		progress("删除旧实例", "ok", "旧实例磁盘数据已销毁")
	}
	payload := m.rebuildPayload(old, script, password, overrides)
	m.ensureFirewall(c, payload)
	if progress != nil {
		progress("以相同配置创建新实例", "running", "")
	}
	raw, err := c.CreateInstance(payload)
	if err != nil {
		return provider.CreateResult{}, err
	}
	inst := NormalizeInstance(raw)
	if progress != nil {
		progress("以相同配置创建新实例", "ok", inst.ID)
	}
	pw := inst.DefaultPassword
	if pw == "" {
		pw = password
	}
	return provider.CreateResult{Instance: fromVultr(inst), Password: pw}, nil
}

func (m *Module) Recreate(_ context.Context, token string, old provider.Instance, script, password string, progress provider.Progress) (provider.CreateResult, error) {
	c := m.client(token)
	payload := m.rebuildPayload(old, script, password, nil)
	m.ensureFirewall(c, payload)
	if progress != nil {
		progress("以保存配置重建实例", "running", "")
	}
	raw, err := c.CreateInstance(payload)
	if err != nil {
		return provider.CreateResult{}, err
	}
	inst := NormalizeInstance(raw)
	if progress != nil {
		progress("以保存配置重建实例", "ok", inst.ID)
	}
	pw := inst.DefaultPassword
	if pw == "" {
		pw = password
	}
	return provider.CreateResult{Instance: fromVultr(inst), Password: pw}, nil
}

func (m *Module) GetUserData(_ context.Context, token, id string) (string, error) {
	return m.client(token).GetUserData(id)
}

func (m *Module) EnsureFirewall(_ context.Context, token, _ string) (string, error) {
	return m.client(token).EnsureAllowAllFirewall()
}

// AfterRefresh 实现 provider.RefreshHook：列表刷新时自动给没有防火墙组的
// 实例挂上「允许全部」防火墙（尽力而为，失败不阻塞刷新）。
func (m *Module) AfterRefresh(_ context.Context, token string, instances []provider.Instance) []provider.Instance {
	c := m.client(token)
	gid, err := c.EnsureAllowAllFirewall()
	if err != nil || gid == "" {
		return instances
	}
	for i := range instances {
		if instances[i].FirewallGroupID == "" {
			if err := c.PatchInstance(instances[i].ID, map[string]any{"firewall_group_id": gid}); err == nil {
				instances[i].FirewallGroupID = gid
			}
		}
	}
	return instances
}

// fromVultr 把 Vultr 专有实例转成统一实例。
func fromVultr(x Instance) provider.Instance {
	return provider.Instance{
		ID: x.ID, Label: x.Label, Hostname: x.Hostname,
		Status: x.Status, PowerStatus: x.PowerStatus, ServerStatus: x.ServerStatus,
		Region: x.Region, Plan: x.Plan, OS: x.OS, OSID: strconv.Itoa(x.OsID),
		MainIP: x.MainIP, V4: x.V4, V6: x.V6,
		VcpuCount: x.VcpuCount, Ram: x.Ram, Disk: x.Disk,
		Tags: x.Tags, DateCreated: x.DateCreated,
		FirewallGroupID: x.FirewallGroupID, Features: x.Features,
	}
}

// ToVultr 把统一实例转回 Vultr 形状（重建时读配置用）。
func ToVultr(x provider.Instance) Instance {
	osID, _ := strconv.Atoi(x.OSID)
	return Instance{
		ID: x.ID, Label: x.Label, Hostname: x.Hostname, Status: x.Status,
		PowerStatus: x.PowerStatus, ServerStatus: x.ServerStatus, Region: x.Region,
		Plan: x.Plan, OS: x.OS, OsID: osID, MainIP: x.MainIP, V4: x.V4, V6: x.V6,
		VcpuCount: x.VcpuCount, Ram: x.Ram, Disk: x.Disk, Tags: x.Tags,
		DateCreated: x.DateCreated, Features: x.Features,
	}
}

func numFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case string:
		var f float64
		fmt.Sscanf(n, "%f", &f)
		return f
	}
	return 0
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

var _ provider.Module = (*Module)(nil)
var _ provider.RefreshHook = (*Module)(nil)
var _ provider.BandwidthReader = (*Module)(nil)
