// Package convert 在统一实例（provider.Instance）与持久化缓存实例
// （store.Instance）之间转换。面板核心只在这两个形状之间做映射，
// 不关心具体云厂商。
package convert

import (
	"fmt"

	"vultr-panel/internal/provider"
	"vultr-panel/internal/store"
)

// SSHCommand 生成 ssh 命令；端口非 22 时带上 -p。
func SSHCommand(inst provider.Instance, port int) string {
	if inst.MainIP == "" {
		return ""
	}
	p := port
	if p == 0 {
		p = 22
	}
	if p == 22 {
		return "ssh root@" + inst.MainIP
	}
	return fmt.Sprintf("ssh -p %d root@%s", p, inst.MainIP)
}

// StoreInstance 把统一实例转成缓存实例（缓存里绝不落明文密码）。
func StoreInstance(p provider.Instance, providerID, keyID, keyLabel string, sshPort int, hasPassword bool) store.Instance {
	return store.Instance{
		ID: p.ID, Label: p.Label, Hostname: p.Hostname,
		Status: p.Status, PowerStatus: p.PowerStatus, ServerStatus: p.ServerStatus,
		Region: p.Region, Plan: p.Plan, OS: p.OS, OsID: store.OSID(p.OSID),
		MainIP: p.MainIP, V4: p.V4, V6: p.V6,
		VcpuCount: p.VcpuCount, Ram: p.Ram, Disk: p.Disk,
		Tags: p.Tags, DateCreated: p.DateCreated, SpentBase: p.SpentBase,
		FirewallGroupID: p.FirewallGroupID, Features: p.Features,
		SSHCommand: SSHCommand(p, sshPort),
		KeyID:      keyID, KeyLabel: keyLabel, Provider: providerID,
		HasPassword: hasPassword,
	}
}

// ToProvider 把缓存实例转回统一实例（重建/迁移时读配置用）。
func ToProvider(x store.Instance) provider.Instance {
	return provider.Instance{
		ID: x.ID, Label: x.Label, Hostname: x.Hostname,
		Status: x.Status, PowerStatus: x.PowerStatus, ServerStatus: x.ServerStatus,
		Region: x.Region, Plan: x.Plan, OS: x.OS, OSID: string(x.OsID),
		MainIP: x.MainIP, V4: x.V4, V6: x.V6,
		VcpuCount: x.VcpuCount, Ram: x.Ram, Disk: x.Disk,
		Tags: x.Tags, DateCreated: x.DateCreated, SpentBase: x.SpentBase,
		FirewallGroupID: x.FirewallGroupID, Features: x.Features,
	}
}

// PublicInstance 构造 API 响应里的实例对象（绝不含明文密码）。
func PublicInstance(inst *store.Instance, keyID, keyLabel string, sshPort int) map[string]any {
	return map[string]any{
		"id":              inst.ID,
		"label":           inst.Label,
		"hostname":        inst.Hostname,
		"status":          inst.Status,
		"powerStatus":     inst.PowerStatus,
		"serverStatus":    inst.ServerStatus,
		"state":           provider.NormalizeState(inst.Status, inst.PowerStatus),
		"region":          inst.Region,
		"plan":            inst.Plan,
		"os":              inst.OS,
		"osId":            inst.OsID,
		"mainIp":          inst.MainIP,
		"v4":              inst.V4,
		"v6":              inst.V6,
		"vcpuCount":       inst.VcpuCount,
		"ram":             inst.Ram,
		"disk":            inst.Disk,
		"tags":            inst.Tags,
		"dateCreated":     inst.DateCreated,
		"firewallGroupId": inst.FirewallGroupID,
		"features":        inst.Features,
		"provider":        inst.Provider,
		"keyId":           keyID,
		"keyLabel":        keyLabel,
		"sshCommand":      inst.SSHCommand,
		"hasPassword":     inst.HasPassword,
	}
}
