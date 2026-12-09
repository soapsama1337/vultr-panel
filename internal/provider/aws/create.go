package aws

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"vultr-panel/internal/provider"
)

// Create 按套餐前缀决定服务（EC2 或 Lightsail）创建实例并回报进度。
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

// resolveService 决定创建服务并校验套餐/系统：顺序为套餐前缀 → Extras["service"] → 凭证默认服务；
// 系统带服务前缀时必须与套餐服务一致，无前缀按当前服务的裸 ID 处理（兼容旧数据）。
// 返回服务名、去前缀后的套餐与系统 ID；套餐/系统为空视为确定性错误。
func resolveService(req provider.CreateRequest, cred Credential) (service, plan, osID string, err error) {
	service, plan = "", req.Plan
	if kind, bare := splitKind(req.Plan); kind != "" {
		service, plan = kind, bare
	}
	if service == "" {
		if s, ok := req.Extras["service"].(string); ok {
			service = strings.ToLower(strings.TrimSpace(s))
		}
	}
	if service == "" {
		service = cred.ServiceOr()
	}
	switch service {
	case "ec2", "lightsail":
	default:
		return "", "", "", fmt.Errorf("不支持的服务 %q，仅支持 ec2/lightsail", service)
	}
	if plan == "" {
		return "", "", "", fmt.Errorf("套餐为空，请先选择套餐")
	}
	osID = req.OS
	if kind, bare := splitKind(req.OS); kind != "" {
		if kind != service {
			return "", "", "", fmt.Errorf("所选系统与套餐服务不一致（系统为 %s，套餐为 %s）", kind, service)
		}
		osID = bare
	}
	if osID == "" {
		return "", "", "", fmt.Errorf("系统为空，请先选择系统")
	}
	return service, plan, osID, nil
}

// createInstance 是创建的底层实现：定服务、校验系统前缀、构造 user_data 后分发到 EC2/Lightsail。
func (m *Module) createInstance(ctx context.Context, token string, req provider.CreateRequest) (provider.CreateResult, error) {
	c, cred, err := m.clientFor(token)
	if err != nil {
		return provider.CreateResult{}, err
	}

	service, plan, osID, err := resolveService(req, cred)
	if err != nil {
		return provider.CreateResult{}, err
	}

	region := req.Region
	if region == "" {
		region = cred.RegionOr()
	}

	userData := buildUserData(service, req.Script, req.Password)

	// 纯密码模式（无 Script、已由 cloud-config 设置密码）时回填密码，由任务层落库，
	// 保证后续重建能读到旧密码；脚本模式下密码未生效，不回填以免存一个无效密码。
	createdPassword := ""
	if req.Script == "" && req.Password != "" {
		createdPassword = req.Password
	}

	name := req.Label
	if name == "" {
		name = req.Hostname
	}
	if name == "" {
		name = "aws-panel"
	}

	if service == "ec2" {
		imageID, err := c.ResolveAMI(ctx, region, osID)
		if err != nil {
			return provider.CreateResult{}, err
		}
		// 安全组尽力而为：准备失败时以空安全组创建（走默认安全组），不阻塞开机。
		sgID, _ := c.EnsureAllowAllSecurityGroup(ctx, region)
		inst, err := c.RunInstance(ctx, region, EC2RunOptions{
			ImageID:         imageID,
			InstanceType:    plan,
			UserData:        userData,
			KeyName:         ec2KeyName(req.SSHKeys),
			SecurityGroupID: sgID,
			Name:            name,
			Tags:            map[string]string{"Name": name},
		})
		if err != nil {
			return provider.CreateResult{}, err
		}
		return provider.CreateResult{Instance: fromEC2(inst, region), Password: createdPassword}, nil
	}

	// Lightsail：实例名只允许字母、数字与连字符；可用区取区域首字母区。
	lsName := sanitizeLSName(name)
	inst, err := c.LSCreate(ctx, region, LSCreateOptions{
		Name:             lsName,
		AvailabilityZone: region + "a",
		BlueprintID:      osID,
		BundleID:         plan,
		UserData:         userData,
		KeyPairName:      lightsailKeyName(req.SSHKeys),
	})
	if err != nil {
		return provider.CreateResult{}, err
	}
	// 放行全部端口尽力而为，失败不阻塞创建。
	_ = c.LSOpenAllPorts(ctx, region, lsName)
	return provider.CreateResult{Instance: fromLightsail(inst, region), Password: createdPassword}, nil
}

// buildUserData 构造 user_data：优先 Script——EC2 用脚本原文（无 shebang 时补 #!/bin/bash）并 base64、
// Lightsail 用明文脚本；无 Script 但有 Password 时生成 cloud-config 给 root/ubuntu/ec2-user 设置同名密码；
// 两者皆空返回空串（不带 user_data）。
func buildUserData(service, script, password string) string {
	plain := script
	if plain != "" {
		if service == "ec2" && !strings.HasPrefix(plain, "#!") {
			plain = "#!/bin/bash\n" + plain
		}
	} else if password != "" {
		plain = fmt.Sprintf("#cloud-config\nssh_pwauth: true\nchpasswd:\n  expire: false\n  list:\n  - root:%s\n  - ubuntu:%s\n  - ec2-user:%s\n", password, password, password)
	}
	if plain == "" {
		return ""
	}
	if service == "ec2" {
		return base64.StdEncoding.EncodeToString([]byte(plain))
	}
	return plain
}

// ec2KeyName 取 EC2 密钥对名：优先首个带 ec2: 前缀的项（去前缀），
// 无前缀项在 EC2 服务下也采纳首个作为 KeyName 以兼容（带 lightsail: 前缀的项跳过）。
func ec2KeyName(keys []string) string {
	bare := ""
	for _, k := range keys {
		if rest, ok := strings.CutPrefix(k, "ec2:"); ok {
			return rest
		}
		if bare == "" && !strings.HasPrefix(k, "lightsail:") {
			bare = k
		}
	}
	return bare
}

// lightsailKeyName 取首个带 lightsail: 前缀项的裸名，无则返回空串。
func lightsailKeyName(keys []string) string {
	for _, k := range keys {
		if rest, ok := strings.CutPrefix(k, "lightsail:"); ok {
			return rest
		}
	}
	return ""
}

// sanitizeLSName 清洗 Lightsail 实例名：只保留字母、数字与连字符，清洗后为空时用默认名。
func sanitizeLSName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "aws-panel"
	}
	return b.String()
}

// waitLSDeleted 有界轮询等待 Lightsail 实例删除完成：DeleteInstance 为异步操作，
// 完成前实例名仍被占用，以相同名称立即创建会冲突。每 2 秒以 LSGet 确认一次、
// 最多等约 60 秒；LSGet 报错（实例不可见）或上下文结束即返回，超时亦返回由创建尽力处理。
func waitLSDeleted(ctx context.Context, c *Client, region, name string) {
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := c.LSGet(ctx, region, name); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

// Rebuild 删除旧实例并以相同配置创建新实例。
func (m *Module) Rebuild(ctx context.Context, token string, old provider.Instance, script, password string, overrides map[string]any, progress provider.Progress) (provider.CreateResult, error) {
	req := rebuildReq(old, script, password, overrides)
	// 删机前先校验：套餐/系统为空、系统与套餐服务不一致、EC2 镜像解析失败都是
	// 确定性错误，必须在删除旧机之前判定，避免旧机被删后不可恢复。
	c, cred, err := m.clientFor(token)
	if err != nil {
		return provider.CreateResult{}, err
	}
	service, _, osID, err := resolveService(req, cred)
	if err != nil {
		return provider.CreateResult{}, err
	}
	region := req.Region
	if region == "" {
		region = cred.RegionOr()
	}
	if service == "ec2" {
		if _, err := c.ResolveAMI(ctx, region, osID); err != nil {
			return provider.CreateResult{}, err
		}
	}
	if progress != nil {
		progress("删除旧实例", "running", "")
	}
	if err := m.Delete(ctx, token, old.ID); err != nil {
		return provider.CreateResult{}, err
	}
	if progress != nil {
		progress("删除旧实例", "ok", "旧实例磁盘数据已销毁")
	}
	// Lightsail 删除异步：以相同实例名创建前先等旧实例不可见，避免同名冲突。
	if kind, raw := splitKind(old.ID); kind == "lightsail" {
		pollRegion := old.Region
		if pollRegion == "" {
			pollRegion = region
		}
		waitLSDeleted(ctx, c, pollRegion, raw)
	}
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

// Recreate 不删旧机，按保存的配置原样新建一台实例（旧机被外部删除后恢复用）。
func (m *Module) Recreate(ctx context.Context, token string, old provider.Instance, script, password string, progress provider.Progress) (provider.CreateResult, error) {
	req := rebuildReq(old, script, password, nil)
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

// rebuildReq 由旧实例拼出创建请求：镜像取 OSID（空则 Image、再空则 OS），
// script/password 沿用面板保存值，overrides 可覆盖 region/plan/os/label。
func rebuildReq(old provider.Instance, script, password string, overrides map[string]any) provider.CreateRequest {
	osID := old.OSID
	if osID == "" {
		osID = old.Image
	}
	if osID == "" {
		osID = old.OS
	}
	req := provider.CreateRequest{
		Region:   old.Region,
		Plan:     old.Plan,
		OS:       osID,
		Label:    old.Label,
		Hostname: old.Hostname,
		Tags:     old.Tags,
		Script:   script,
		Password: password,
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
