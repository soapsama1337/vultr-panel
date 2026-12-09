package aws

import (
	"context"

	"vultr-panel/internal/provider"
)

// Options 返回创建实例表单的下拉选项：机房、套餐、系统、SSH 公钥。
// 除凭证解析失败外，任一云 API 调用失败都用精选兜底顶上（单项失败不整体失败），
// 保证表单始终可用；StartupScripts 无对应云端概念，恒为空。
func (m *Module) Options(ctx context.Context, token string) (provider.Options, error) {
	client, cred, err := m.clientFor(token)
	if err != nil {
		return provider.Options{}, err
	}
	region := cred.RegionOr()

	out := provider.Options{}

	// 机房：优先 DescribeRegions 实时列表，失败时用精选兜底。
	// 兜底仅保证表单可用，真实可用性以 API 为准。
	regionIDs, err := client.DescribeRegions(ctx)
	if err != nil || len(regionIDs) == 0 {
		regionIDs = awsFallbackRegions
	}
	for _, id := range regionIDs {
		out.Regions = append(out.Regions, provider.RegionOption{ID: id, City: id})
	}

	// 套餐：EC2 精选表固定下发；Lightsail 优先 GetBundles 真实套餐，失败或空时用精选兜底。
	out.Plans = append(out.Plans, awsEC2Plans...)
	if bundles, err := client.LSGetBundles(ctx, region); err == nil {
		for _, b := range bundles {
			if !b.IsActive {
				continue
			}
			out.Plans = append(out.Plans, provider.PlanOption{
				ID:    "lightsail:" + b.BundleID,
				Name:  "Lightsail " + b.BundleID,
				Type:  b.BundleID,
				Vcpu:  int(b.CPUCount),
				Ram:   int(b.RAMGB * 1024),
				Disk:  int(b.DiskGB),
				Price: float64(b.Price),
			})
		}
	}
	if len(out.Plans) == len(awsEC2Plans) {
		out.Plans = append(out.Plans, awsLightsailFallbackPlans...)
	}

	// 系统：EC2 固定三项逻辑镜像名；Lightsail 取 LINUX 蓝图，失败或空时精选兜底。
	out.OS = append(out.OS, awsEC2OS...)
	if blueprints, err := client.LSGetBlueprints(ctx, region); err == nil {
		for _, bp := range blueprints {
			if bp.Platform != "LINUX" || !bp.IsActive {
				continue
			}
			if len(out.OS) >= len(awsEC2OS)+awsLightsailOSLimit {
				break
			}
			name := bp.Name
			if name == "" {
				name = bp.BlueprintID
			}
			out.OS = append(out.OS, provider.OSOption{
				ID:     "lightsail:" + bp.BlueprintID,
				Name:   name + " (Lightsail)",
				Family: bp.Platform,
			})
		}
	}
	if len(out.OS) == len(awsEC2OS) {
		out.OS = append(out.OS, awsLightsailFallbackOS...)
	}

	// SSH 公钥：双服务分别尽力合并，名称即 KeyName，单方失败不影响另一方。
	if names, err := client.DescribeKeyPairs(ctx, region); err == nil {
		for _, name := range names {
			if name == "" {
				continue
			}
			out.SSHKeys = append(out.SSHKeys, provider.SSHKeyOption{ID: "ec2:" + name, Name: name})
		}
	}
	if names, err := client.LSGetKeyPairs(ctx, region); err == nil {
		for _, name := range names {
			if name == "" {
				continue
			}
			out.SSHKeys = append(out.SSHKeys, provider.SSHKeyOption{ID: "lightsail:" + name, Name: name})
		}
	}

	return out, nil
}

// awsFallbackRegions 是 DescribeRegions 失败时的精选机房兜底。
// 兜底仅保证表单可用，真实可用性以 API 为准。
var awsFallbackRegions = []string{
	"us-east-1", "us-west-2", "eu-west-1", "eu-central-1",
	"ap-southeast-1", "ap-southeast-2", "ap-northeast-1", "ap-northeast-2",
	"ap-south-1", "sa-east-1",
}

// awsEC2Plans 是 EC2 精选套餐（固定表，不拉取真实规格）。
// 价格为 us-east-1、Linux/Unix、按需、月付（730 小时）口径的近似价，仅供表单展示参考；
// 实际费用以 AWS 官方 Price List 为准。
var awsEC2Plans = []provider.PlanOption{
	{ID: "ec2:t3.micro", Name: "EC2 t3.micro", Type: "t3.micro", Vcpu: 2, Ram: 1024, Disk: 0, Price: 7.59},
	{ID: "ec2:t3.small", Name: "EC2 t3.small", Type: "t3.small", Vcpu: 2, Ram: 2048, Disk: 0, Price: 15.18},
	{ID: "ec2:t3.medium", Name: "EC2 t3.medium", Type: "t3.medium", Vcpu: 2, Ram: 4096, Disk: 0, Price: 30.37},
	{ID: "ec2:t2.micro", Name: "EC2 t2.micro", Type: "t2.micro", Vcpu: 1, Ram: 1024, Disk: 0, Price: 8.76},
	{ID: "ec2:t2.small", Name: "EC2 t2.small", Type: "t2.small", Vcpu: 1, Ram: 2048, Disk: 0, Price: 17.52},
	{ID: "ec2:t4g.micro", Name: "EC2 t4g.micro", Type: "t4g.micro", Vcpu: 2, Ram: 1024, Disk: 0, Price: 6.55},
	{ID: "ec2:t4g.small", Name: "EC2 t4g.small", Type: "t4g.small", Vcpu: 2, Ram: 2048, Disk: 0, Price: 13.10},
	{ID: "ec2:m7i-flex.large", Name: "EC2 m7i-flex.large", Type: "m7i-flex.large", Vcpu: 2, Ram: 8192, Disk: 0, Price: 85.41},
}

// awsLightsailFallbackPlans 是 LSGetBundles 失败或无激活套餐时的精选兜底（月付价）。
var awsLightsailFallbackPlans = []provider.PlanOption{
	{ID: "lightsail:nano_3_0", Name: "Lightsail nano_3_0", Type: "nano_3_0", Vcpu: 1, Ram: 512, Disk: 20, Price: 3.5},
	{ID: "lightsail:micro_3_0", Name: "Lightsail micro_3_0", Type: "micro_3_0", Vcpu: 1, Ram: 1024, Disk: 40, Price: 4.5},
	{ID: "lightsail:small_3_0", Name: "Lightsail small_3_0", Type: "small_3_0", Vcpu: 1, Ram: 2048, Disk: 60, Price: 7},
	{ID: "lightsail:medium_3_0", Name: "Lightsail medium_3_0", Type: "medium_3_0", Vcpu: 2, Ram: 4096, Disk: 80, Price: 14},
	{ID: "lightsail:large_3_0", Name: "Lightsail large_3_0", Type: "large_3_0", Vcpu: 2, Ram: 8192, Disk: 160, Price: 24},
}

// awsEC2OS 是 EC2 固定逻辑系统镜像（创建时在模块内解析为真实 AMI）。
var awsEC2OS = []provider.OSOption{
	{ID: "ec2:al2023", Name: "Amazon Linux 2023 (EC2)", Family: "Amazon Linux"},
	{ID: "ec2:ubuntu2404", Name: "Ubuntu 24.04 (EC2)", Family: "Ubuntu"},
	{ID: "ec2:debian12", Name: "Debian 12 (EC2)", Family: "Debian"},
}

// awsLightsailOSLimit 是 Lightsail 蓝图最多下发几项，避免系统下拉过长。
const awsLightsailOSLimit = 10

// awsLightsailFallbackOS 是 LSGetBlueprints 失败或为空时的精选兜底。
var awsLightsailFallbackOS = []provider.OSOption{
	{ID: "lightsail:ubuntu_24_04", Name: "Ubuntu 24.04 (Lightsail)", Family: "Linux"},
	{ID: "lightsail:amazon_linux_2023", Name: "Amazon Linux 2023 (Lightsail)", Family: "Linux"},
	{ID: "lightsail:debian_12", Name: "Debian 12 (Lightsail)", Family: "Linux"},
}
