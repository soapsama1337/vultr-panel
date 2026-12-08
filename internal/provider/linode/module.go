package linode

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"vultr-panel/internal/provider"
)

// Module 实现 provider.Module 的 Linode 面板模块。
type Module struct {
	BaseURL string
}

func NewModule(baseURL string) *Module {
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	return &Module{BaseURL: baseURL}
}

func (m *Module) ID() string   { return "linode" }
func (m *Module) Name() string { return "Linode" }

func (m *Module) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Power: true, Create: true, Rebuild: true, Script: true,
		Password: true, Firewall: true, SSHKeys: true,
	}
}

func (m *Module) client(token string) *Client {
	c := New(token)
	c.BaseURL = m.BaseURL
	return c
}

func (m *Module) IsAuthError(err error) bool {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.StatusCode == http.StatusUnauthorized || ae.StatusCode == http.StatusForbidden
	}
	return false
}

func (m *Module) Account(ctx context.Context, token string) (provider.Account, error) {
	acct, err := m.client(token).GetAccount(ctx)
	if err != nil {
		return provider.Account{}, err
	}
	credit := 0.0
	promos := make([]provider.Promotion, 0, len(acct.ActivePromotions))
	for _, p := range acct.ActivePromotions {
		credit += p.CreditRemaining
		promos = append(promos, provider.Promotion{
			Summary: p.Summary, CreditRemaining: p.CreditRemaining,
			ExpireDate: p.ExpireDate, ServiceType: p.ServiceType,
		})
	}
	return provider.Account{
		OK:             true,
		Balance:        acct.Balance,
		PendingCharges: acct.BalanceUninvoiced,
		Credit:         credit,
		// Linode：只有已开票的 balance（正数=欠费）拦创建；balance_uninvoiced
		// 是当月未开票用量，不算欠款，不计入可用额度（否则天天误报欠费）。
		Available:      credit - acct.Balance,
		AvailableKnown: true,
		Email:          acct.Email,
		Name:           acct.Company,
		CanProvision:   true,
		Promotions:     promos,
	}, nil
}

func (m *Module) BillingHistory(context.Context, string) ([]provider.BillingEntry, error) {
	return nil, provider.ErrNotSupported
}

func (m *Module) ListInstances(ctx context.Context, token string) ([]provider.Instance, error) {
	list, err := m.client(token).ListInstances(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]provider.Instance, 0, len(list))
	for _, in := range list {
		out = append(out, fromLinode(in))
	}
	return out, nil
}

func (m *Module) GetInstance(ctx context.Context, token, id string) (provider.Instance, error) {
	n, err := parseID(id)
	if err != nil {
		return provider.Instance{}, err
	}
	in, err := m.client(token).GetInstance(ctx, n)
	if err != nil {
		return provider.Instance{}, err
	}
	return fromLinode(in), nil
}

// Bandwidth 查询实例本月的网络流量（字节）与配额。
// 只有出站流量计入转移池（入站免费），所以 Used 映射为 Out；
// Quota 单位是 GB，按十进制 GB 换算成字节，与前端配额展示保持一致。
func (m *Module) Bandwidth(ctx context.Context, token, id string) (provider.Bandwidth, error) {
	n, err := parseID(id)
	if err != nil {
		return provider.Bandwidth{}, err
	}
	tr, err := m.client(token).GetInstanceTransfer(ctx, n)
	if err != nil {
		return provider.Bandwidth{}, err
	}
	out := tr.Used
	if out == 0 {
		out = tr.BytesOut
	}
	return provider.Bandwidth{
		In:    tr.BytesIn,
		Out:   out,
		Limit: tr.Quota * 1_000_000_000,
	}, nil
}

func (m *Module) Start(ctx context.Context, token, id string) error {
	n, err := parseID(id)
	if err != nil {
		return err
	}
	return m.client(token).Boot(ctx, n)
}

func (m *Module) Halt(ctx context.Context, token, id string) error {
	n, err := parseID(id)
	if err != nil {
		return err
	}
	return m.client(token).Shutdown(ctx, n)
}

func (m *Module) Reboot(ctx context.Context, token, id string) error {
	n, err := parseID(id)
	if err != nil {
		return err
	}
	return m.client(token).Reboot(ctx, n)
}

func (m *Module) Delete(ctx context.Context, token, id string) error {
	n, err := parseID(id)
	if err != nil {
		return err
	}
	return m.client(token).DeleteInstance(ctx, n)
}

func (m *Module) Options(ctx context.Context, token string) (provider.Options, error) {
	c := m.client(token)
	regions, err := c.ListRegions(ctx)
	if err != nil {
		return provider.Options{}, err
	}
	types, err := c.ListTypes(ctx)
	if err != nil {
		return provider.Options{}, err
	}
	images, err := c.ListImages(ctx)
	if err != nil {
		return provider.Options{}, err
	}
	out := provider.Options{}
	for _, r := range regions {
		out.Regions = append(out.Regions, provider.RegionOption{
			ID: r.ID, City: r.Label, Country: r.Country,
		})
	}
	for _, t := range types {
		out.Plans = append(out.Plans, provider.PlanOption{
			ID: t.ID, Name: t.Label, Type: t.Label, Vcpu: t.VCpus, Ram: t.Memory, Price: t.Price.Monthly,
		})
	}
	for _, im := range images {
		out.OS = append(out.OS, provider.OSOption{
			ID: im.ID, Name: im.Label, Family: imageFamily(im.ID, im.Description),
		})
	}
	if keys, err := c.ListSSHKeys(ctx); err == nil {
		for _, k := range keys {
			out.SSHKeys = append(out.SSHKeys, provider.SSHKeyOption{ID: strconv.Itoa(k.ID), Name: k.Label})
		}
	}
	return out, nil
}

// createInstance 是创建/重建/恢复共用的底层实现。
func (m *Module) createInstance(ctx context.Context, token string, req provider.CreateRequest) (provider.CreateResult, error) {
	c := m.client(token)
	password := req.Password
	if password == "" {
		password = randomPassword()
	}
	opts := CreateOptions{
		Region:         req.Region,
		Type:           req.Plan,
		Image:          req.OS,
		RootPass:       password,
		Label:          req.Label,
		Tags:           req.Tags,
		AuthorizedKeys: req.SSHKeys,
	}
	if req.Script != "" {
		opts.Metadata = &InstanceMetadata{UserData: WrapUserData(req.Script)}
	}
	inst, err := c.CreateInstance(ctx, opts)
	if err != nil {
		return provider.CreateResult{}, err
	}
	// 默认开放全部端口：尽力而为，失败不阻塞创建
	if inst.ID > 0 {
		_ = c.AttachAllowAllFirewall(ctx, req.Region, inst.ID)
	}
	out := fromLinode(inst)
	return provider.CreateResult{Instance: out, Password: password}, nil
}

func (m *Module) Create(ctx context.Context, token string, req provider.CreateRequest, progress provider.Progress) (provider.CreateResult, error) {
	if progress != nil {
		progress("提交创建请求", "running", "")
	}
	res, err := m.createInstance(ctx, token, req)
	if err != nil {
		if progress != nil {
			progress("提交创建请求", "fail", err.Error())
		}
		return provider.CreateResult{}, err
	}
	if progress != nil {
		progress("提交创建请求", "ok", res.Instance.ID)
	}
	return res, nil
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
	req := rebuildRequest(old, script, password, overrides)
	if progress != nil {
		progress("创建新实例", "running", "")
	}
	res, err := m.createWithImageFallback(ctx, token, req, progress)
	if err != nil {
		return provider.CreateResult{}, err
	}
	if progress != nil {
		progress("创建新实例", "ok", res.Instance.ID)
	}
	return res, nil
}

func (m *Module) Recreate(ctx context.Context, token string, old provider.Instance, script, password string, progress provider.Progress) (provider.CreateResult, error) {
	req := rebuildRequest(old, script, password, nil)
	if progress != nil {
		progress("以保存配置重建实例", "running", "")
	}
	res, err := m.createWithImageFallback(ctx, token, req, progress)
	if err != nil {
		return provider.CreateResult{}, err
	}
	if progress != nil {
		progress("以保存配置重建实例", "ok", res.Instance.ID)
	}
	return res, nil
}

func rebuildRequest(old provider.Instance, script, password string, overrides map[string]any) provider.CreateRequest {
	// OSID 是统一后的镜像标识（缓存往返不丢）；Image/OS 兼容旧数据。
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
		Script: script, Password: password,
	}
	for k, v := range overrides {
		switch k {
		case "region":
			req.Region, _ = v.(string)
		case "plan", "type":
			req.Plan, _ = v.(string)
		case "os", "image":
			req.OS, _ = v.(string)
		case "label":
			req.Label, _ = v.(string)
		}
	}
	return req
}

// createWithImageFallback 创建新实例；镜像失效时回退重试一次。
func (m *Module) createWithImageFallback(ctx context.Context, token string, req provider.CreateRequest, progress provider.Progress) (provider.CreateResult, error) {
	res, err := m.createInstance(ctx, token, req)
	if err == nil || !isInvalidImageErr(err) {
		return res, err
	}
	// 旧镜像已被 Linode 下架/删除（发行版退役、私有镜像过期）：
	// 回退到当前可用的默认发行版镜像，否则重建永久失败。
	img := m.defaultImage(ctx, token)
	if img == "" {
		return provider.CreateResult{}, err
	}
	if progress != nil {
		progress("原镜像 "+req.OS+" 已失效，改用默认镜像 "+img, "running", "")
	}
	req.OS = img
	return m.createInstance(ctx, token, req)
}

// isInvalidImageErr 识别 Linode 对失效镜像的 400（reason: image is not valid）。
func isInvalidImageErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "image is not valid")
}

// defaultImage 取一个当前可用的发行版镜像（linode/* 开头），取不到返回空。
func (m *Module) defaultImage(ctx context.Context, token string) string {
	imgs, err := m.client(token).ListImages(ctx)
	if err != nil {
		return ""
	}
	for _, im := range imgs {
		if strings.HasPrefix(im.ID, "linode/") {
			return im.ID
		}
	}
	return ""
}

func (m *Module) GetUserData(context.Context, string, string) (string, error) {
	return "", nil
}

func (m *Module) EnsureFirewall(ctx context.Context, token, region string) (string, error) {
	id, err := m.client(token).EnsureAllowAllFirewall(ctx, region)
	if err != nil {
		return "", err
	}
	return strconv.Itoa(id), nil
}

// fromLinode 把 Linode 实例转成统一实例。
func fromLinode(in Instance) provider.Instance {
	v4 := ""
	if len(in.IPv4) > 0 {
		v4 = in.IPv4[0]
	}
	return provider.Instance{
		ID: strconv.Itoa(in.ID), Label: in.Label,
		Status: in.Status, PowerStatus: in.Status, ServerStatus: in.Status,
		Region: in.Region, Plan: in.Type, OS: in.Image, OSID: in.Image, Image: in.Image,
		MainIP: v4, V4: v4, V6: in.IPv6,
		VcpuCount: in.Specs.VCpus, Ram: in.Specs.Memory, Disk: in.Specs.Disk,
		Tags: in.Tags, DateCreated: in.Created,
	}
}

// imageFamily 从镜像 ID（linode/debian12）提取分组名（debian），
// 取不到时回退描述文本。
func imageFamily(id, description string) string {
	name := description
	if i := strings.LastIndex(id, "/"); i >= 0 {
		name = id[i+1:]
	}
	for i, ch := range name {
		if ch >= '0' && ch <= '9' {
			return name[:i]
		}
	}
	return name
}

func parseID(id string) (int, error) {
	n, err := strconv.Atoi(id)
	if err != nil || n <= 0 {
		return 0, errors.New("无效的 Linode 实例 ID: " + id)
	}
	return n, nil
}

func randomPassword() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "LinodePanel-" + strconv.FormatInt(int64(len(b)), 10)
	}
	return hex.EncodeToString(b)
}

var _ provider.Module = (*Module)(nil)
var _ provider.BandwidthReader = (*Module)(nil)
