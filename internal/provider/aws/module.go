// Package aws 实现 provider.Module 的 AWS 面板模块（EC2 + Lightsail 双服务）。
//
// 同一 AWS 账户下可同时有 EC2 实例与 Lightsail 实例，面板内 ID 以
// "ec2:<实例ID>" / "lightsail:<实例名>" 前缀区分来源服务；创建参数见
// create.go、选项拉取见 options.go。
package aws

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"vultr-panel/internal/provider"
)

// Module 实现 provider.Module 的 AWS 面板模块。
type Module struct {
	BaseOverride string
	redeemed     sync.Map // 已尝试兑换过的赠金码（key: accountID|promoCode），仅进程内去重
}

func NewModule(baseOverride string) *Module {
	return &Module{BaseOverride: baseOverride}
}

func (m *Module) ID() string   { return "aws" }
func (m *Module) Name() string { return "AWS" }

func (m *Module) Capabilities() provider.Capabilities {
	return provider.Capabilities{
		Power: true, Create: true, Rebuild: true, Script: true, Password: true, Firewall: true, SSHKeys: true,
	}
}

// clientFor 解析凭证字符串并构造 AWS 客户端。
func (m *Module) clientFor(token string) (*Client, Credential, error) {
	cred, err := ParseCredential(token)
	if err != nil {
		return nil, Credential{}, err
	}
	return NewClient(cred, m.BaseOverride), cred, nil
}

func (m *Module) IsAuthError(err error) bool {
	var ae *AWSError
	if errors.As(err, &ae) {
		return ae.StatusCode == 401 || ae.StatusCode == 403
	}
	var av AWSError
	if errors.As(err, &av) {
		return av.StatusCode == 401 || av.StatusCode == 403
	}
	return false
}

// claimCredits 对预置赠金码做进程内去重兑换（首次才兑换），
// 已领取类错误视为已处理，随后拉取当前赠金列表。
func (m *Module) claimCredits(ctx context.Context, c *Client, accountID string, cred Credential) ([]provider.Promotion, error) {
	if cred.Promo != "" {
		if _, loaded := m.redeemed.LoadOrStore(accountID+"|"+cred.Promo, struct{}{}); !loaded {
			if err := c.RedeemCredits(ctx, cred.Promo); err != nil && !isAlreadyClaimed(err) {
				return nil, err
			}
		}
	}
	return c.GetCredits(ctx, accountID)
}

// isAlreadyClaimed 判断兑换错误是否为「赠金码已领取/已兑换」类（继续拉取列表即可）。
func isAlreadyClaimed(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "already")
}

// ClaimCredits 实现 provider.CreditsClaimer：尽力兑换预置赠金码并返回赠金列表。
func (m *Module) ClaimCredits(ctx context.Context, token string) ([]provider.Promotion, error) {
	c, cred, err := m.clientFor(token)
	if err != nil {
		return nil, err
	}
	accountID, _, err := c.CallerIdentity(ctx)
	if err != nil {
		return nil, err
	}
	return m.claimCredits(ctx, c, accountID, cred)
}

func (m *Module) Account(ctx context.Context, token string) (provider.Account, error) {
	c, cred, err := m.clientFor(token)
	if err != nil {
		return provider.Account{}, err
	}
	accountID, _, err := c.CallerIdentity(ctx)
	if err != nil {
		return provider.Account{}, err
	}
	promos, err := m.claimCredits(ctx, c, accountID, cred)
	if err != nil {
		// 赠金拉取失败时降级：账户仍视为可用，但额度标记未知，绝不以 0 冒充 $0。
		return provider.Account{
			OK: true, Name: accountID, CanProvision: true, AvailableKnown: false,
		}, nil
	}
	credit := 0.0
	for _, p := range promos {
		credit += p.CreditRemaining
	}
	return provider.Account{
		OK: true, Name: accountID, CanProvision: true,
		Credit: credit, Available: credit, AvailableKnown: true,
		Promotions: promos, Balance: 0, PendingCharges: 0,
	}, nil
}

func (m *Module) BillingHistory(context.Context, string) ([]provider.BillingEntry, error) {
	return nil, provider.ErrNotSupported
}

func (m *Module) ListInstances(ctx context.Context, token string) ([]provider.Instance, error) {
	c, cred, err := m.clientFor(token)
	if err != nil {
		return nil, err
	}
	region := cred.RegionOr()
	var out []provider.Instance
	// EC2 与 Lightsail 各自尽力拉取：一个失败不影响另一个，两者皆失败才报错。
	ec2s, ec2Err := c.DescribeInstances(ctx, region, nil)
	if ec2Err == nil {
		for _, x := range ec2s {
			out = append(out, fromEC2(x, region))
		}
	}
	lights, lsErr := c.LSList(ctx, region)
	if lsErr == nil {
		for _, x := range lights {
			out = append(out, fromLightsail(x, region))
		}
	}
	if ec2Err != nil && lsErr != nil {
		return nil, errors.Join(ec2Err, lsErr)
	}
	return out, nil
}

func (m *Module) GetInstance(ctx context.Context, token, id string) (provider.Instance, error) {
	c, cred, err := m.clientFor(token)
	if err != nil {
		return provider.Instance{}, err
	}
	region := cred.RegionOr()
	kind, raw := splitKind(id)
	if kind == "" {
		kind = cred.ServiceOr()
	}
	if kind == "lightsail" {
		x, err := c.LSGet(ctx, region, raw)
		if err != nil {
			return provider.Instance{}, err
		}
		return fromLightsail(x, region), nil
	}
	list, err := c.DescribeInstances(ctx, region, []string{raw})
	if err != nil {
		return provider.Instance{}, err
	}
	if len(list) == 0 {
		return provider.Instance{}, fmt.Errorf("实例不存在: %s", id)
	}
	return fromEC2(list[0], region), nil
}

// action 按实例 ID 前缀分发电源操作：ec2 前缀走 EC2 动作，lightsail 走 Lightsail 动作。
func (m *Module) action(ctx context.Context, token, id, ec2Action, lsAction string) error {
	c, cred, err := m.clientFor(token)
	if err != nil {
		return err
	}
	region := cred.RegionOr()
	kind, raw := splitKind(id)
	if kind == "" {
		kind = cred.ServiceOr()
	}
	if kind == "lightsail" {
		return c.LSAction(ctx, region, lsAction, raw)
	}
	return c.EC2Action(ctx, region, ec2Action, raw)
}

func (m *Module) Start(ctx context.Context, token, id string) error {
	return m.action(ctx, token, id, "StartInstances", "StartInstance")
}

func (m *Module) Halt(ctx context.Context, token, id string) error {
	return m.action(ctx, token, id, "StopInstances", "StopInstance")
}

func (m *Module) Reboot(ctx context.Context, token, id string) error {
	return m.action(ctx, token, id, "RebootInstances", "RebootInstance")
}

func (m *Module) Delete(ctx context.Context, token, id string) error {
	c, cred, err := m.clientFor(token)
	if err != nil {
		return err
	}
	region := cred.RegionOr()
	kind, raw := splitKind(id)
	if kind == "" {
		kind = cred.ServiceOr()
	}
	if kind == "lightsail" {
		return c.LSDelete(ctx, region, raw)
	}
	return c.TerminateInstance(ctx, region, raw)
}

func (m *Module) GetUserData(context.Context, string, string) (string, error) {
	// 无法从云端读回已注入的 user_data，返回空（脚本由面板侧保存）。
	return "", nil
}

func (m *Module) EnsureFirewall(context.Context, string, string) (string, error) {
	// EC2 安全组在创建实例时内部处理（放行全部），此处无事可做。
	return "", nil
}

// splitKind 解析实例 ID 的服务前缀，无前缀时 kind 为空（由凭证默认服务兜底）。
func splitKind(id string) (kind, raw string) {
	if rest, ok := strings.CutPrefix(id, "ec2:"); ok {
		return "ec2", rest
	}
	if rest, ok := strings.CutPrefix(id, "lightsail:"); ok {
		return "lightsail", rest
	}
	return "", id
}

// ec2State 把 EC2 实例状态归一化到面板统一枚举：
// running→running、stopped→stopped、terminated→stopped，
// pending/shutting-down/stopping 等过渡态→pending。
func ec2State(s string) string {
	switch strings.ToLower(s) {
	case "running":
		return provider.StateRunning
	case "stopped", "terminated":
		return provider.StateStopped
	default:
		return provider.StatePending
	}
}

// fromEC2 把 EC2 实例转换成统一实例。
func fromEC2(x EC2Instance, region string) provider.Instance {
	label := x.Tags["Name"]
	if label == "" {
		label = x.ID
	}
	var tags []string
	for _, v := range x.Tags {
		tags = append(tags, v)
	}
	sort.Strings(tags)
	state := ec2State(x.StateName)
	return provider.Instance{
		ID: "ec2:" + x.ID, Label: label,
		Status: state, PowerStatus: state, ServerStatus: state,
		Region: region,
		Plan:   "ec2:" + x.InstanceType,
		OS:     x.ImageID, OSID: x.ImageID, Image: x.ImageID,
		MainIP: x.PublicIP, V4: x.PublicIP,
		DateCreated: x.LaunchTime,
		Tags:        tags,
		// EC2 Describe 不含规格明细，VcpuCount/Ram/Disk 保持 0（由选项数据展示）。
	}
}

// fromLightsail 把 Lightsail 实例转换成统一实例。
func fromLightsail(x LSInstance, region string) provider.Instance {
	if region == "" {
		// Lightsail 可用区带尾字母（如 us-east-1a），去掉尾字母即所属区域。
		region = strings.TrimRight(x.AvailabilityZone, "abcdefghijklmnopqrstuvwxyz")
	}
	created := ""
	if x.CreatedAt != 0 {
		created = time.Unix(x.CreatedAt, 0).UTC().Format(time.RFC3339)
	}
	return provider.Instance{
		ID: "lightsail:" + x.Name, Label: x.Name,
		Status: x.State, PowerStatus: x.State, ServerStatus: x.State,
		Region: region,
		Plan:   "lightsail:" + x.BundleID,
		OS:     x.BlueprintID, OSID: "lightsail:" + x.BlueprintID, Image: "lightsail:" + x.BlueprintID,
		MainIP: x.PublicIP, V4: x.PublicIP,
		DateCreated: created,
		VcpuCount:   x.CPUCount, Ram: int(x.RAMGB * 1024), Disk: x.DiskGB,
	}
}

var _ provider.Module = (*Module)(nil)
var _ provider.CreditsClaimer = (*Module)(nil)
