package digitalocean

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"vultr-panel/internal/provider"
)

// Module 实现 provider.Module 的 DigitalOcean 面板模块。
type Module struct {
	BaseURL string
}

func NewModule(baseURL string) *Module {
	if baseURL == "" {
		baseURL = DefaultBase
	}
	return &Module{BaseURL: baseURL}
}

func (m *Module) ID() string   { return "digitalocean" }
func (m *Module) Name() string { return "DigitalOcean" }

func (m *Module) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Power: true, Create: true, Rebuild: true, Script: true, SSHKeys: true,
	}
}

func (m *Module) client(token string) *Client { return New(token, m.BaseURL) }

func (m *Module) IsAuthError(err error) bool {
	var de *DOError
	if errors.As(err, &de) {
		return de.Status == http.StatusUnauthorized || de.Status == http.StatusForbidden
	}
	return false
}

func (m *Module) Account(_ context.Context, token string) (provider.Account, error) {
	acc, err := m.client(token).GetAccount()
	if err != nil {
		return provider.Account{}, err
	}
	status := str(acc["status"])
	return provider.Account{
		OK:           true,
		Email:        str(acc["email"]),
		Name:         str(acc["name"]),
		CanProvision: status == "" || status == "active",
		// DigitalOcean 的 /account 不返回余额（余额在 /customers/my/balance），
		// 这里明确标记「未知」，不要用 0 冒充 $0 触发低额度误报。
		Balance:        0,
		Available:      0,
		AvailableKnown: false,
	}, nil
}

func (m *Module) BillingHistory(context.Context, string) ([]provider.BillingEntry, error) {
	return nil, provider.ErrNotSupported
}

func (m *Module) ListInstances(_ context.Context, token string) ([]provider.Instance, error) {
	raw, err := m.client(token).ListDroplets()
	if err != nil {
		return nil, err
	}
	out := make([]provider.Instance, 0, len(raw))
	for _, r := range raw {
		out = append(out, fromDO(NormalizeInstance(r)))
	}
	return out, nil
}

func (m *Module) GetInstance(_ context.Context, token, id string) (provider.Instance, error) {
	raw, err := m.client(token).GetDroplet(id)
	if err != nil {
		return provider.Instance{}, err
	}
	return fromDO(NormalizeInstance(raw)), nil
}

// Bandwidth 汇总实例本计费月的公网入/出流量（字节）。
// DigitalOcean 没有实例流量汇总端点，用 Monitoring 指标（Mbps）积分；
// API Token 需要 monitoring:read 权限，未开启监控时返回错误。
func (m *Module) Bandwidth(_ context.Context, token, id string) (provider.Bandwidth, error) {
	now := time.Now().UTC()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	c := m.client(token)
	in, err := c.DropletBandwidth(id, "public", "inbound", start.Unix(), now.Unix())
	if err != nil {
		return provider.Bandwidth{}, err
	}
	out, err := c.DropletBandwidth(id, "public", "outbound", start.Unix(), now.Unix())
	if err != nil {
		return provider.Bandwidth{}, err
	}
	return provider.Bandwidth{In: in, Out: out}, nil
}

func (m *Module) Start(_ context.Context, token, id string) error {
	return m.client(token).PowerOn(id)
}

func (m *Module) Halt(_ context.Context, token, id string) error {
	return m.client(token).PowerOff(id)
}

func (m *Module) Reboot(_ context.Context, token, id string) error {
	return m.client(token).Reboot(id)
}

func (m *Module) Delete(_ context.Context, token, id string) error {
	return m.client(token).DeleteDroplet(id)
}

func (m *Module) Options(_ context.Context, token string) (provider.Options, error) {
	c := m.client(token)
	regions, err := c.ListRegions()
	if err != nil {
		return provider.Options{}, err
	}
	sizes, err := c.ListSizes()
	if err != nil {
		return provider.Options{}, err
	}
	images, err := c.ListImages()
	if err != nil {
		return provider.Options{}, err
	}
	keys, _ := c.ListSSHKeys()

	out := provider.Options{}
	for _, r := range regions {
		out.Regions = append(out.Regions, provider.RegionOption{
			ID: str(r["slug"]), City: str(r["name"]), Country: str(r["country"]),
		})
	}
	for _, s := range sizes {
		regions := []string{}
		if rs, ok := s["regions"].([]any); ok {
			for _, item := range rs {
				if v, ok := item.(string); ok {
					regions = append(regions, v)
				}
			}
		}
		out.Plans = append(out.Plans, provider.PlanOption{
			ID: str(s["slug"]), Type: str(s["slug"]), Vcpu: num(s["vcpus"]),
			Ram: num(s["memory"]), Disk: num(s["disk"]), Price: numFloat(s["price_monthly"]),
			Locations: regions,
		})
	}
	for _, im := range images {
		out.OS = append(out.OS, provider.OSOption{
			ID: str(im["slug"]), Name: str(im["name"]), Family: str(im["distribution"]),
		})
	}
	for _, k := range keys {
		out.SSHKeys = append(out.SSHKeys, provider.SSHKeyOption{ID: strconv.Itoa(num(k["id"])), Name: str(k["name"])})
	}
	return out, nil
}

func (m *Module) buildPayload(req provider.CreateRequest) map[string]any {
	name := req.Label
	if name == "" {
		name = "do-panel"
	}
	if req.Hostname != "" {
		name = req.Hostname
	}
	payload := map[string]any{
		"name":    name,
		"region":  req.Region,
		"size":    req.Plan,
		"image":   req.OS,
		"ipv6":    true, // DO 默认启用 IPv6
		"backups": req.Backups == "enabled",
	}
	if len(req.Tags) > 0 {
		payload["tags"] = req.Tags
	}
	if req.Script != "" {
		payload["user_data"] = req.Script
	}
	if len(req.SSHKeys) > 0 {
		payload["ssh_keys"] = req.SSHKeys
	}
	for k, v := range req.Extras {
		payload[k] = v
	}
	return payload
}

func (m *Module) Create(_ context.Context, token string, req provider.CreateRequest, progress provider.Progress) (provider.CreateResult, error) {
	if progress != nil {
		progress("提交创建请求", "running", "")
	}
	raw, err := m.client(token).CreateDroplet(m.buildPayload(req))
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
	return provider.CreateResult{Instance: fromDO(inst)}, nil
}

func (m *Module) Rebuild(ctx context.Context, token string, old provider.Instance, script, password string, overrides map[string]any, progress provider.Progress) (provider.CreateResult, error) {
	if progress != nil {
		progress("删除旧实例", "running", "")
	}
	if err := m.Delete(ctx, token, old.ID); err != nil {
		return provider.CreateResult{}, err
	}
	if progress != nil {
		progress("删除旧实例", "ok", "旧实例磁盘数据已销毁")
	}
	req := rebuildRequest(old, script, overrides)
	if progress != nil {
		progress("以相同配置创建新实例", "running", "")
	}
	res, err := m.Create(ctx, token, req, progress)
	if err != nil {
		return provider.CreateResult{}, err
	}
	if progress != nil {
		progress("以相同配置创建新实例", "ok", res.Instance.ID)
	}
	return res, nil
}

func (m *Module) Recreate(ctx context.Context, token string, old provider.Instance, script, password string, progress provider.Progress) (provider.CreateResult, error) {
	req := rebuildRequest(old, script, nil)
	if progress != nil {
		progress("以保存配置重建实例", "running", "")
	}
	res, err := m.Create(ctx, token, req, progress)
	if err != nil {
		return provider.CreateResult{}, err
	}
	if progress != nil {
		progress("以保存配置重建实例", "ok", res.Instance.ID)
	}
	return res, nil
}

func rebuildRequest(old provider.Instance, script string, overrides map[string]any) provider.CreateRequest {
	// OSID 是镜像 slug（缓存往返不丢）；DO 的 OS 是可读镜像名，不能用于创建。
	image := old.OSID
	if image == "" {
		image = old.Image
	}
	if image == "" {
		image = old.OS
	}
	req := provider.CreateRequest{
		Region: old.Region, Plan: old.Plan, OS: image,
		Label: old.Label, Hostname: old.Hostname, Tags: old.Tags,
		Script: script,
	}
	// 旧 Droplet 开了备份就继续开（备份是付费项，重建时静默关掉等于改配置）
	for _, f := range old.Features {
		if f == "backups" {
			req.Backups = "enabled"
			break
		}
	}
	for k, v := range overrides {
		switch k {
		case "region":
			req.Region, _ = v.(string)
		case "plan", "size":
			req.Plan, _ = v.(string)
		case "os", "image":
			req.OS, _ = v.(string)
		case "label":
			req.Label, _ = v.(string)
		}
	}
	return req
}

func (m *Module) RunScript(context.Context, string, provider.Instance, string, string) error {
	// DigitalOcean 无串口控制台：脚本只能创建时经 user_data 注入。
	return provider.ErrNotSupported
}

func (m *Module) GetUserData(context.Context, string, string) (string, error) {
	return "", nil
}

func (m *Module) EnsureFirewall(context.Context, string, string) (string, error) {
	return "", nil
}

// fromDO 把 DigitalOcean 专有实例转成统一实例。
func fromDO(x Instance) provider.Instance {
	return provider.Instance{
		ID: x.ID, Label: x.Name,
		Status: x.Status, PowerStatus: x.PowerStatus, ServerStatus: x.Status,
		Region: x.Region, Plan: x.Plan, OS: x.OsName, OSID: x.ImageSlug, Image: x.ImageSlug,
		MainIP: x.MainIP, V4: x.V4, V6: x.V6,
		VcpuCount: x.VcpuCount, Ram: x.Ram, Disk: x.Disk,
		Tags: x.Tags, DateCreated: x.DateCreated, Features: x.Features,
	}
}

func numFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case string:
		f, _ := strconv.ParseFloat(n, 64)
		return f
	}
	return 0
}

var _ provider.Module = (*Module)(nil)
var _ provider.BandwidthReader = (*Module)(nil)
