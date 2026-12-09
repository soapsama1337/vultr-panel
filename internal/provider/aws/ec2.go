package aws

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// EC2Instance 是 EC2 实例在面板内的统一形状（ID 不含服务前缀，前缀由 module 层拼装）。
type EC2Instance struct {
	ID           string
	ImageID      string
	InstanceType string
	StateName    string
	LaunchTime   string
	PublicIP     string
	PublicDNS    string
	PrivateIP    string
	KeyName      string
	VpcID        string
	Tags         map[string]string
}

// EC2RunOptions 是 RunInstances 的入参；UserData 必须为已 base64 编码的字符串。
type EC2RunOptions struct {
	ImageID         string
	InstanceType    string
	UserData        string
	KeyName         string
	SecurityGroupID string
	Name            string
	Tags            map[string]string
}

// ec2EffectiveRegion 返回有效区域：显式传入优先，否则取凭证区域（缺省 us-east-1）。
func (c *Client) ec2EffectiveRegion(region string) string {
	if region != "" {
		return region
	}
	return c.Cred.RegionOr()
}

func ec2FirstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// ---- EC2 Query 响应 XML 形状（元素名为官方小驼峰写法） ----

type ec2TagXML struct {
	Key   string `xml:"key"`
	Value string `xml:"value"`
}

type ec2AssociationXML struct {
	PublicIP  string `xml:"publicIp"`
	PublicDNS string `xml:"publicDnsName"`
}

type ec2PrivateIPXML struct {
	PrivateIP   string            `xml:"privateIpAddress"`
	Association ec2AssociationXML `xml:"association"`
}

type ec2NetworkInterfaceXML struct {
	PrivateIP   string            `xml:"privateIpAddress"`
	Association ec2AssociationXML `xml:"association"`
	PrivateIPs  []ec2PrivateIPXML `xml:"privateIpAddressesSet>item"`
}

type ec2InstanceXML struct {
	InstanceID        string                   `xml:"instanceId"`
	ImageID           string                   `xml:"imageId"`
	InstanceType      string                   `xml:"instanceType"`
	LaunchTime        string                   `xml:"launchTime"`
	KeyName           string                   `xml:"keyName"`
	VpcID             string                   `xml:"vpcId"`
	PrivateIP         string                   `xml:"privateIpAddress"`
	PublicIP          string                   `xml:"publicIpAddress"`
	DNSName           string                   `xml:"dnsName"`
	PublicDNSName     string                   `xml:"publicDnsName"`
	StateName         string                   `xml:"instanceState>name"`
	StateAlt          string                   `xml:"state>name"`
	NetworkInterfaces []ec2NetworkInterfaceXML `xml:"networkInterfaceSet>item"`
	TagSet            []ec2TagXML              `xml:"tagSet>item"`
	TagsItems         []ec2TagXML              `xml:"tags>item"`
	TagsTag           []ec2TagXML              `xml:"tags>tag"`
}

func (x ec2InstanceXML) toEC2Instance() EC2Instance {
	inst := EC2Instance{
		ID:           x.InstanceID,
		ImageID:      x.ImageID,
		InstanceType: x.InstanceType,
		LaunchTime:   x.LaunchTime,
		KeyName:      x.KeyName,
		VpcID:        x.VpcID,
		PrivateIP:    x.PrivateIP,
		Tags:         make(map[string]string),
	}
	inst.StateName = ec2FirstNonEmpty(x.StateName, x.StateAlt)
	inst.PublicDNS = ec2FirstNonEmpty(x.DNSName, x.PublicDNSName)
	// 公网 IP 只取网卡关联的真实 IP（其次实例级 publicIpAddress）；
	// DNS 仅填 PublicDNS 作兜底展示，绝不冒充 IP 填入 PublicIP。
	for _, ni := range x.NetworkInterfaces {
		if inst.PublicIP == "" {
			inst.PublicIP = ni.Association.PublicIP
		}
		if inst.PrivateIP == "" {
			inst.PrivateIP = ni.PrivateIP
		}
		if inst.PublicDNS == "" {
			inst.PublicDNS = ni.Association.PublicDNS
		}
		for _, p := range ni.PrivateIPs {
			if inst.PublicIP == "" {
				inst.PublicIP = p.Association.PublicIP
			}
			if inst.PrivateIP == "" {
				inst.PrivateIP = p.PrivateIP
			}
		}
	}
	if inst.PublicIP == "" {
		inst.PublicIP = x.PublicIP
	}
	for _, list := range [][]ec2TagXML{x.TagSet, x.TagsItems, x.TagsTag} {
		for _, t := range list {
			if t.Key != "" {
				inst.Tags[t.Key] = t.Value
			}
		}
	}
	return inst
}

// ec2InstancesResponse 同时覆盖 DescribeInstances（reservationSet 套 instancesSet）
// 与 RunInstances（顶层直接 instancesSet）两种形状；顶层 InstanceID 仅作兜底。
type ec2InstancesResponse struct {
	Reservations []struct {
		Instances []ec2InstanceXML `xml:"instancesSet>item"`
	} `xml:"reservationSet>item"`
	Instances  []ec2InstanceXML `xml:"instancesSet>item"`
	InstanceID string           `xml:"instanceId"`
}

func (r ec2InstancesResponse) instances() []EC2Instance {
	out := []EC2Instance{}
	for _, x := range r.Instances {
		out = append(out, x.toEC2Instance())
	}
	for _, res := range r.Reservations {
		for _, x := range res.Instances {
			out = append(out, x.toEC2Instance())
		}
	}
	return out
}

type ec2DescribeRegionsResponse struct {
	Regions []struct {
		Name string `xml:"regionName"`
	} `xml:"regionInfo>item"`
	RegionsAlt []struct {
		Name string `xml:"regionName"`
	} `xml:"regions>item"`
}

type ec2DescribeKeyPairsResponse struct {
	KeyPairs []struct {
		KeyName string `xml:"keyName"`
	} `xml:"keySet>item"`
}

type ec2DescribeVpcsResponse struct {
	Vpcs []struct {
		VpcID string `xml:"vpcId"`
	} `xml:"vpcSet>item"`
}

type ec2SecurityGroupPermissionXML struct {
	Protocol string `xml:"ipProtocol"`
	Ranges   []struct {
		CidrIP string `xml:"cidrIp"`
	} `xml:"ipRanges>item"`
}

type ec2SecurityGroupXML struct {
	GroupID     string                          `xml:"groupId"`
	GroupName   string                          `xml:"groupName"`
	VpcID       string                          `xml:"vpcId"`
	Permissions []ec2SecurityGroupPermissionXML `xml:"ipPermissions>item"`
}

type ec2DescribeSecurityGroupsResponse struct {
	Groups []ec2SecurityGroupXML `xml:"securityGroupInfo>item"`
}

type ec2CreateSecurityGroupResponse struct {
	GroupID string `xml:"groupId"`
	Return  struct {
		GroupID string `xml:"groupId"`
	} `xml:"return"`
}

type ec2ImageXML struct {
	ImageID      string `xml:"imageId"`
	Name         string `xml:"name"`
	Architecture string `xml:"architecture"`
	State        string `xml:"state"`
	CreationDate string `xml:"creationDate"`
}

type ec2DescribeImagesResponse struct {
	Images    []ec2ImageXML `xml:"imagesSet>item"`
	ImagesAlt []ec2ImageXML `xml:"images>item"`
}

// DescribeRegions 返回全部可用区域代码（走凭证区域的 EC2 端点）。
func (c *Client) DescribeRegions(ctx context.Context) ([]string, error) {
	body, err := c.EC2Query(ctx, c.Cred.RegionOr(), "DescribeRegions", map[string]string{})
	if err != nil {
		return nil, err
	}
	var resp ec2DescribeRegionsResponse
	if err := xml.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("aws ec2: 解析 DescribeRegions 响应: %w", err)
	}
	out := []string{}
	for _, r := range resp.Regions {
		if r.Name != "" {
			out = append(out, r.Name)
		}
	}
	for _, r := range resp.RegionsAlt {
		if r.Name != "" {
			out = append(out, r.Name)
		}
	}
	return out, nil
}

// DescribeInstances 查询实例：ids 为空列出该区域全部实例；无实例返回空切片（非 nil）。
// LaunchTime 保留服务端原样字符串，Tags 转为 map。
func (c *Client) DescribeInstances(ctx context.Context, region string, ids []string) ([]EC2Instance, error) {
	params := map[string]string{}
	n := 0
	for _, id := range ids {
		if id == "" {
			continue
		}
		n++
		params[fmt.Sprintf("InstanceId.%d", n)] = id
	}
	body, err := c.EC2Query(ctx, c.ec2EffectiveRegion(region), "DescribeInstances", params)
	if err != nil {
		return nil, err
	}
	var resp ec2InstancesResponse
	if err := xml.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("aws ec2: 解析 DescribeInstances 响应: %w", err)
	}
	return resp.instances(), nil
}

// RunInstance 以 MinCount=MaxCount=1 创建一台实例并返回响应中的第一个实例；
// 响应中没有实例条目时退化为仅含 ID（取顶层 instanceId 兜底，可能为空）的实例。
func (c *Client) RunInstance(ctx context.Context, region string, o EC2RunOptions) (EC2Instance, error) {
	params := map[string]string{
		"ImageId":      o.ImageID,
		"InstanceType": o.InstanceType,
		"MinCount":     "1",
		"MaxCount":     "1",
	}
	if o.UserData != "" {
		params["UserData"] = o.UserData
	}
	if o.KeyName != "" {
		params["KeyName"] = o.KeyName
	}
	if o.SecurityGroupID != "" {
		params["SecurityGroupId.1"] = o.SecurityGroupID
	}
	tags := make(map[string]string, len(o.Tags)+1)
	for k, v := range o.Tags {
		tags[k] = v
	}
	if o.Name != "" {
		if _, ok := tags["Name"]; !ok {
			tags["Name"] = o.Name
		}
	}
	if len(tags) > 0 {
		params["TagSpecification.1.ResourceType"] = "instance"
		keys := make([]string, 0, len(tags))
		for k := range tags {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for i, k := range keys {
			params[fmt.Sprintf("TagSpecification.1.Tag.%d.Key", i+1)] = k
			params[fmt.Sprintf("TagSpecification.1.Tag.%d.Value", i+1)] = tags[k]
		}
	}
	body, err := c.EC2Query(ctx, c.ec2EffectiveRegion(region), "RunInstances", params)
	if err != nil {
		return EC2Instance{}, err
	}
	var resp ec2InstancesResponse
	if err := xml.Unmarshal(body, &resp); err != nil {
		return EC2Instance{}, fmt.Errorf("aws ec2: 解析 RunInstances 响应: %w", err)
	}
	if insts := resp.instances(); len(insts) > 0 {
		return insts[0], nil
	}
	return EC2Instance{ID: resp.InstanceID, Tags: make(map[string]string)}, nil
}

// EC2Action 执行电源类操作（StartInstances/StopInstances/RebootInstances），其余动作直接报错。
func (c *Client) EC2Action(ctx context.Context, region, action, id string) error {
	switch action {
	case "StartInstances", "StopInstances", "RebootInstances":
	default:
		return fmt.Errorf("aws ec2: 不支持的操作 %q", action)
	}
	_, err := c.EC2Query(ctx, c.ec2EffectiveRegion(region), action, map[string]string{"InstanceId.1": id})
	return err
}

// TerminateInstance 销毁实例（EC2 仅销毁才停止计费）。
func (c *Client) TerminateInstance(ctx context.Context, region, id string) error {
	_, err := c.EC2Query(ctx, c.ec2EffectiveRegion(region), "TerminateInstances", map[string]string{"InstanceId.1": id})
	return err
}

// DescribeKeyPairs 返回该区域全部 SSH 密钥对名称。
func (c *Client) DescribeKeyPairs(ctx context.Context, region string) ([]string, error) {
	body, err := c.EC2Query(ctx, c.ec2EffectiveRegion(region), "DescribeKeyPairs", map[string]string{})
	if err != nil {
		return nil, err
	}
	var resp ec2DescribeKeyPairsResponse
	if err := xml.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("aws ec2: 解析 DescribeKeyPairs 响应: %w", err)
	}
	out := []string{}
	for _, kp := range resp.KeyPairs {
		if kp.KeyName != "" {
			out = append(out, kp.KeyName)
		}
	}
	return out, nil
}

// ec2SGHasAllowAllRule 判断安全组是否已有「全部协议 + 0.0.0.0/0」入站规则。
func ec2SGHasAllowAllRule(sg ec2SecurityGroupXML) bool {
	for _, p := range sg.Permissions {
		if p.Protocol != "-1" {
			continue
		}
		for _, r := range p.Ranges {
			if r.CidrIP == "0.0.0.0/0" {
				return true
			}
		}
	}
	return false
}

// ec2AWSErrorCode 从错误中提取 AWS 错误码（AWSError 指针/值两种形态），未识别时返回空串。
func ec2AWSErrorCode(err error) string {
	var ae *AWSError
	if errors.As(err, &ae) && ae != nil {
		return ae.Code
	}
	var av AWSError
	if errors.As(err, &av) {
		return av.Code
	}
	return ""
}

// EnsureAllowAllSecurityGroup 在默认 VPC 中确保存在名为 vultr-panel-allow-all 且放行全部流量的安全组，
// 返回其组 ID。本函数尽力而为：任一步失败返回错误，调用方应吞错继续（如绑定默认安全组）。
// 幂等：组已存在且规则已放行时不重复创建、不重复授权；并发下 Create/Authorize 的 Duplicate
// 错误经重查已有组收敛为成功返回，不直接报错。
func (c *Client) EnsureAllowAllSecurityGroup(ctx context.Context, region string) (string, error) {
	region = c.ec2EffectiveRegion(region)
	const groupName = "vultr-panel-allow-all"

	// 1) 默认 VPC。
	body, err := c.EC2Query(ctx, region, "DescribeVpcs", map[string]string{
		"Filter.1.Name":    "isDefault",
		"Filter.1.Value.1": "true",
	})
	if err != nil {
		return "", err
	}
	var vpcs ec2DescribeVpcsResponse
	if err := xml.Unmarshal(body, &vpcs); err != nil {
		return "", fmt.Errorf("aws ec2: 解析 DescribeVpcs 响应: %w", err)
	}
	vpcID := ""
	for _, v := range vpcs.Vpcs {
		if v.VpcID != "" {
			vpcID = v.VpcID
			break
		}
	}
	if vpcID == "" {
		return "", fmt.Errorf("aws ec2: 未找到默认 VPC")
	}

	describeSGs := func() ([]ec2SecurityGroupXML, error) {
		b, err := c.EC2Query(ctx, region, "DescribeSecurityGroups", map[string]string{
			"Filter.1.Name":    "group-name",
			"Filter.1.Value.1": groupName,
			"Filter.2.Name":    "vpc-id",
			"Filter.2.Value.1": vpcID,
		})
		if err != nil {
			return nil, err
		}
		var resp ec2DescribeSecurityGroupsResponse
		if err := xml.Unmarshal(b, &resp); err != nil {
			return nil, fmt.Errorf("aws ec2: 解析 DescribeSecurityGroups 响应: %w", err)
		}
		return resp.Groups, nil
	}
	findSG := func(groups []ec2SecurityGroupXML) (ec2SecurityGroupXML, bool) {
		for _, g := range groups {
			if g.GroupName == groupName && (g.VpcID == "" || g.VpcID == vpcID) {
				return g, true
			}
		}
		return ec2SecurityGroupXML{}, false
	}
	authorize := func(sgID string) error {
		_, err := c.EC2Query(ctx, region, "AuthorizeSecurityGroupIngress", map[string]string{
			"GroupId":           sgID,
			"IpProtocol":        "-1",
			"FromPort":          "-1",
			"ToPort":            "-1",
			"IpRanges.1.CidrIp": "0.0.0.0/0",
		})
		return err
	}

	// ensureRule 在组已存在时补齐放行规则并返回组 ID；并发中另一协程刚完成授权时
	// Authorize 返回 InvalidPermission.Duplicate，此时重查确认规则齐全后收敛返回。
	ensureRule := func(sg ec2SecurityGroupXML) (string, error) {
		if ec2SGHasAllowAllRule(sg) {
			return sg.GroupID, nil
		}
		if err := authorize(sg.GroupID); err != nil {
			if ec2AWSErrorCode(err) == "InvalidPermission.Duplicate" {
				if groups2, err2 := describeSGs(); err2 == nil {
					if sg2, ok := findSG(groups2); ok && ec2SGHasAllowAllRule(sg2) {
						return sg2.GroupID, nil
					}
				}
			}
			return "", err
		}
		return sg.GroupID, nil
	}

	// 2) 已存在则只补缺失的放行规则，直接返回组 ID。
	groups, err := describeSGs()
	if err != nil {
		return "", err
	}
	if sg, ok := findSG(groups); ok {
		return ensureRule(sg)
	}

	// 3) 不存在则创建并授权。
	body, err = c.EC2Query(ctx, region, "CreateSecurityGroup", map[string]string{
		"GroupName":   groupName,
		"Description": "Allow all traffic (managed by vultr-panel)",
		"VpcId":       vpcID,
	})
	// 并发下另一协程已创建同名组时 Create 返回 InvalidGroup.Duplicate：改走已有组补规则并返回。
	if err != nil && ec2AWSErrorCode(err) == "InvalidGroup.Duplicate" {
		if groups2, err2 := describeSGs(); err2 == nil {
			if sg, ok := findSG(groups2); ok {
				return ensureRule(sg)
			}
		}
	}
	if err != nil {
		return "", err
	}
	var created ec2CreateSecurityGroupResponse
	if err := xml.Unmarshal(body, &created); err != nil {
		return "", fmt.Errorf("aws ec2: 解析 CreateSecurityGroup 响应: %w", err)
	}
	sgID := ec2FirstNonEmpty(created.GroupID, created.Return.GroupID)
	if sgID == "" {
		// 响应未带组 ID 时按名称重查兜底。
		if groups2, err2 := describeSGs(); err2 == nil {
			if sg, ok := findSG(groups2); ok {
				sgID = sg.GroupID
			}
		}
	}
	if sgID == "" {
		return "", fmt.Errorf("aws ec2: 创建安全组后未取得 groupId")
	}
	// 新建组尚无规则，直接走 ensureRule 补齐授权（亦可收敛并发重复授权）。
	return ensureRule(ec2SecurityGroupXML{GroupID: sgID})
}

// ec2SSMAMIPaths 是逻辑镜像名到 SSM 公共参数路径的映射。
// 路径依据 AWS 官方发布的公共参数命名：Amazon Linux 为 /aws/service/ami-amazon-linux-latest/
// 下的 <发行版>-ami-kernel-default-x86_64，Ubuntu 为 Canonical 发布的 server 当前版本 ami-id，
// Debian 为官方 debian-<版本>-amd64-latest。路径随时可能调整，故 ResolveAMI 在 SSM 失败时
// 用 DescribeImages 按名称模式兜底检索。
var ec2SSMAMIPaths = map[string]string{
	"al2023":     "/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-x86_64",
	"ubuntu2404": "/aws/service/canonical/ubuntu/server/24.04/stable/current/amd64/hvm/ebs-gp3/ami-id",
	"debian12":   "/aws/service/debian/debian-12-amd64-latest",
}

// ec2AMIKey 把调用方的逻辑镜像名归一化为 ec2SSMAMIPaths 的键，容忍大小写与别名写法。
func ec2AMIKey(logical string) string {
	l := strings.ToLower(strings.TrimSpace(logical))
	switch {
	case strings.Contains(l, "al2023"), strings.Contains(l, "amazonlinux2023"), strings.Contains(l, "amazon linux 2023"):
		return "al2023"
	case strings.Contains(l, "ubuntu"):
		return "ubuntu2404"
	case strings.Contains(l, "debian"):
		return "debian12"
	}
	return l
}

// ResolveAMI 把逻辑镜像名解析为 ami- ID：已是 ami- 前缀直接返回；
// 否则先查 SSM 公共参数，失败（或为空）时用 DescribeImages 兜底。
func (c *Client) ResolveAMI(ctx context.Context, region, logical string) (string, error) {
	if strings.HasPrefix(logical, "ami-") {
		return logical, nil
	}
	key := ec2AMIKey(logical)
	path, ok := ec2SSMAMIPaths[key]
	if !ok {
		return "", fmt.Errorf("aws ec2: 未知逻辑镜像名 %q（支持 al2023/ubuntu2404/debian12 或 ami- 直填）", logical)
	}
	region = c.ec2EffectiveRegion(region)

	in := struct {
		Name string `json:"Name"`
	}{Name: path}
	var out struct {
		Parameter struct {
			Value string `json:"Value"`
		} `json:"Parameter"`
	}
	ssmErr := c.JSONDo(ctx, "ssm", region, "AmazonSSM.GetParameter", in, &out)
	if ssmErr == nil && out.Parameter.Value != "" {
		return out.Parameter.Value, nil
	}

	ami, fbErr := c.ec2DescribeAMIByName(ctx, region, key)
	if fbErr != nil {
		if ssmErr != nil {
			return "", fmt.Errorf("aws ec2: 解析逻辑镜像 %q: SSM 公共参数失败: %v; DescribeImages 兜底失败: %w", logical, ssmErr, fbErr)
		}
		return "", fmt.Errorf("aws ec2: 解析逻辑镜像 %q: SSM 公共参数为空; DescribeImages 兜底失败: %w", logical, fbErr)
	}
	return ami, nil
}

// ec2DescribeAMIByName 用 DescribeImages 兜底解析：按发行版名称模式向服务端过滤，
// 再在架构/状态合格的镜像中挑选 CreationDate 最新者（含对应发行版字样者优先）。
// 拥有者：al2023 由 Amazon 发布（owner=amazon），Ubuntu 由 Canonical 发布（owner=099720109477），
// Debian 12 由 Debian 官方发布（owner=136693071363）。
func (c *Client) ec2DescribeAMIByName(ctx context.Context, region, key string) (string, error) {
	specs := map[string]struct {
		Owner       string
		NamePattern string
		Keyword     string
	}{
		"al2023":     {"amazon", "al2023-ami-*-x86_64", "al2023"},
		"ubuntu2404": {"099720109477", "ubuntu/images/hvm-ssd-gp3/ubuntu-noble-24.04-amd64-server-*", "ubuntu"},
		"debian12":   {"136693071363", "debian-12-amd64-*", "debian-12"},
	}
	spec, ok := specs[key]
	if !ok {
		return "", fmt.Errorf("aws ec2: 无 DescribeImages 兜底规格的逻辑镜像 %q", key)
	}
	body, err := c.EC2Query(ctx, region, "DescribeImages", map[string]string{
		"Owner.1":          spec.Owner,
		"Filter.1.Name":    "name",
		"Filter.1.Value.1": spec.NamePattern,
		"Filter.2.Name":    "architecture",
		"Filter.2.Value.1": "x86_64",
		"Filter.3.Name":    "state",
		"Filter.3.Value.1": "available",
	})
	if err != nil {
		return "", err
	}
	var resp ec2DescribeImagesResponse
	if err := xml.Unmarshal(body, &resp); err != nil {
		return "", fmt.Errorf("aws ec2: 解析 DescribeImages 响应: %w", err)
	}
	images := append(resp.Images, resp.ImagesAlt...)
	eligible := func(im ec2ImageXML) bool {
		archOK := im.Architecture == "" || im.Architecture == "x86_64"
		stateOK := im.State == "" || im.State == "available"
		return im.ImageID != "" && archOK && stateOK
	}
	// 合格镜像中取 CreationDate 最新者；日期不可解析者排后，全部不可解析时保持返回顺序取第一个。
	pickLatest := func(cands []ec2ImageXML) string {
		parseDate := func(s string) (time.Time, bool) {
			for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05.000Z07:00", "2006-01-02"} {
				if t, err := time.Parse(layout, s); err == nil {
					return t, true
				}
			}
			return time.Time{}, false
		}
		best := ""
		var bestTime time.Time
		bestOK := false
		for _, im := range cands {
			t, ok := parseDate(im.CreationDate)
			if best == "" {
				best, bestTime, bestOK = im.ImageID, t, ok
				continue
			}
			if ok && (!bestOK || t.After(bestTime)) {
				best, bestTime, bestOK = im.ImageID, t, true
			}
		}
		return best
	}
	var matched []ec2ImageXML
	for _, im := range images {
		if eligible(im) && strings.Contains(strings.ToLower(im.Name), spec.Keyword) {
			matched = append(matched, im)
		}
	}
	if len(matched) > 0 {
		return pickLatest(matched), nil
	}
	// 服务端已按 name 模式过滤时，名称字段缺失的合格镜像亦可接受，同样取最新者。
	var anyEligible []ec2ImageXML
	for _, im := range images {
		if eligible(im) {
			anyEligible = append(anyEligible, im)
		}
	}
	if len(anyEligible) > 0 {
		return pickLatest(anyEligible), nil
	}
	return "", fmt.Errorf("aws ec2: DescribeImages 未找到逻辑镜像 %s 的可用 x86_64 镜像", key)
}
