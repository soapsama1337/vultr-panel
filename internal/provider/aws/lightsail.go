package aws

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// LSInstance 是 Lightsail 实例的归一化形状，字段来自 GetInstances/GetInstance 的 instance 对象。
type LSInstance struct {
	Name, State, BlueprintID, BundleID, PublicIP, PrivateIP, AvailabilityZone string
	CreatedAt                                                                 int64
	CPUCount                                                                  int
	RAMGB                                                                     float64
	DiskGB                                                                    int
}

// LSBundle 是 Lightsail 实例规格（套餐），来自 GetBundles。
type LSBundle struct {
	BundleID string
	Price    float64
	CPUCount int
	RAMGB    float64
	DiskGB   int
	IsActive bool
}

// LSBlueprint 是 Lightsail 系统镜像（蓝图），来自 GetBlueprints。
type LSBlueprint struct {
	BlueprintID, Name, Platform string
	IsActive                    bool
}

// LSCreateOptions 是创建 Lightsail 实例的参数。
type LSCreateOptions struct {
	Name, AvailabilityZone, BlueprintID, BundleID, UserData, KeyPairName string
}

// lsUnixTime 兼容数字与字符串两种 createdAt：数字 Unix 秒、数字字符串、RFC3339 字符串。
type lsUnixTime int64

func (t *lsUnixTime) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		*t = 0
		return nil
	}
	if len(s) >= 2 && s[0] == '"' {
		var str string
		if err := json.Unmarshal(data, &str); err != nil {
			return err
		}
		s = strings.TrimSpace(str)
		if s == "" {
			*t = 0
			return nil
		}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		*t = lsUnixTime(n)
		return nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		*t = lsUnixTime(int64(f))
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if tm, err := time.Parse(layout, s); err == nil {
			*t = lsUnixTime(tm.Unix())
			return nil
		}
	}
	*t = 0
	return nil
}

// lsInstanceJSON 是 Lightsail 实例对象的原始 JSON 形状。
type lsInstanceJSON struct {
	Name  string `json:"name"`
	State struct {
		Name string `json:"name"`
	} `json:"state"`
	BlueprintID string `json:"blueprintId"`
	BundleID    string `json:"bundleId"`
	PublicIP    string `json:"publicIpAddress"`
	PrivateIP   string `json:"privateIpAddress"`
	Location    struct {
		AvailabilityZone string `json:"availabilityZone"`
		RegionName       string `json:"regionName"`
	} `json:"location"`
	CreatedAt lsUnixTime `json:"createdAt"`
	Hardware  struct {
		CPUCount int     `json:"cpuCount"`
		RAMGB    float64 `json:"ramSizeInGb"`
		Disks    []struct {
			SizeGB int `json:"sizeInGb"`
		} `json:"disks"`
	} `json:"hardware"`
}

func lsConvertInstance(r lsInstanceJSON) LSInstance {
	inst := LSInstance{
		Name:             r.Name,
		State:            r.State.Name,
		BlueprintID:      r.BlueprintID,
		BundleID:         r.BundleID,
		PublicIP:         r.PublicIP,
		PrivateIP:        r.PrivateIP,
		AvailabilityZone: r.Location.AvailabilityZone,
		CreatedAt:        int64(r.CreatedAt),
		CPUCount:         r.Hardware.CPUCount,
		RAMGB:            r.Hardware.RAMGB,
	}
	if len(r.Hardware.Disks) > 0 {
		inst.DiskGB = r.Hardware.Disks[0].SizeGB
	}
	return inst
}

// lsInstanceNameInput 是按实例名操作（Get/Action）的入参。
type lsInstanceNameInput struct {
	InstanceName string `json:"instanceName"`
}

// LSList 列出区域内全部 Lightsail 实例（Lightsail_20161128.GetInstances）。
func (c *Client) LSList(ctx context.Context, region string) ([]LSInstance, error) {
	var out struct {
		Instances []lsInstanceJSON `json:"instances"`
	}
	if err := c.JSONDo(ctx, "lightsail", region, "Lightsail_20161128.GetInstances", struct{}{}, &out); err != nil {
		return nil, err
	}
	insts := make([]LSInstance, 0, len(out.Instances))
	for _, r := range out.Instances {
		insts = append(insts, lsConvertInstance(r))
	}
	return insts, nil
}

// LSGet 取单个 Lightsail 实例详情（Lightsail_20161128.GetInstance）。
func (c *Client) LSGet(ctx context.Context, region, name string) (LSInstance, error) {
	var out struct {
		Instance lsInstanceJSON `json:"instance"`
	}
	if err := c.JSONDo(ctx, "lightsail", region, "Lightsail_20161128.GetInstance", lsInstanceNameInput{InstanceName: name}, &out); err != nil {
		return LSInstance{}, err
	}
	return lsConvertInstance(out.Instance), nil
}

// LSCreate 创建一个 Lightsail 实例（Lightsail_20161128.CreateInstances）。
// KeyPairName 非空时才带 keyPairName；创建响应只给 operations，取首个 resourceName 再 LSGet 拿详情，取不到则构造仅 Name 的实例返回。
func (c *Client) LSCreate(ctx context.Context, region string, o LSCreateOptions) (LSInstance, error) {
	in := struct {
		InstanceNames    []string `json:"instanceNames"`
		AvailabilityZone string   `json:"availabilityZone"`
		BlueprintID      string   `json:"blueprintId"`
		BundleID         string   `json:"bundleId"`
		UserData         string   `json:"userData"`
		KeyPairName      string   `json:"keyPairName,omitempty"`
	}{
		InstanceNames:    []string{o.Name},
		AvailabilityZone: o.AvailabilityZone,
		BlueprintID:      o.BlueprintID,
		BundleID:         o.BundleID,
		UserData:         o.UserData,
		KeyPairName:      o.KeyPairName,
	}
	var out struct {
		Operations []struct {
			ResourceName string `json:"resourceName"`
		} `json:"operations"`
	}
	if err := c.JSONDo(ctx, "lightsail", region, "Lightsail_20161128.CreateInstances", in, &out); err != nil {
		return LSInstance{}, err
	}
	if len(out.Operations) > 0 && out.Operations[0].ResourceName != "" {
		if inst, err := c.LSGet(ctx, region, out.Operations[0].ResourceName); err == nil {
			return inst, nil
		}
	}
	return LSInstance{Name: o.Name}, nil
}

// LSAction 对实例执行电源动作（StartInstance/StopInstance/RebootInstance），action 为完整动作名。
func (c *Client) LSAction(ctx context.Context, region, action, name string) error {
	var out struct{}
	return c.JSONDo(ctx, "lightsail", region, "Lightsail_20161128."+action, lsInstanceNameInput{InstanceName: name}, &out)
}

// LSDelete 删除实例并强制删除（Lightsail_20161128.DeleteInstance）。
func (c *Client) LSDelete(ctx context.Context, region, name string) error {
	in := struct {
		InstanceName  string `json:"instanceName"`
		ForceDeletion bool   `json:"forceDeletion"`
	}{InstanceName: name, ForceDeletion: true}
	var out struct{}
	return c.JSONDo(ctx, "lightsail", region, "Lightsail_20161128.DeleteInstance", in, &out)
}

// LSOpenAllPorts 放行全部端口（Lightsail_20161128.OpenPortsInstance）；由调用方尽力而为、吞错误。
func (c *Client) LSOpenAllPorts(ctx context.Context, region, name string) error {
	in := struct {
		InstanceName string `json:"instanceName"`
		PortInfo     struct {
			FromPort int      `json:"fromPort"`
			ToPort   int      `json:"toPort"`
			Protocol string   `json:"protocol"`
			Cidrs    []string `json:"cidrs"`
		} `json:"portInfo"`
	}{InstanceName: name}
	in.PortInfo.FromPort = 0
	in.PortInfo.ToPort = 65535
	in.PortInfo.Protocol = "all"
	in.PortInfo.Cidrs = []string{"0.0.0.0/0"}
	var out struct{}
	return c.JSONDo(ctx, "lightsail", region, "Lightsail_20161128.OpenPortsInstance", in, &out)
}

// LSGetBundles 列出实例规格（Lightsail_20161128.GetBundles）。
func (c *Client) LSGetBundles(ctx context.Context, region string) ([]LSBundle, error) {
	var out struct {
		Bundles []struct {
			BundleID string  `json:"bundleId"`
			Price    float64 `json:"price"`
			CPUCount int     `json:"cpuCount"`
			RAMGB    float64 `json:"ramSizeInGb"`
			DiskGB   int     `json:"diskSizeInGb"`
			IsActive bool    `json:"isActive"`
		} `json:"bundles"`
	}
	if err := c.JSONDo(ctx, "lightsail", region, "Lightsail_20161128.GetBundles", struct{}{}, &out); err != nil {
		return nil, err
	}
	bundles := make([]LSBundle, 0, len(out.Bundles))
	for _, b := range out.Bundles {
		bundles = append(bundles, LSBundle{BundleID: b.BundleID, Price: b.Price, CPUCount: b.CPUCount, RAMGB: b.RAMGB, DiskGB: b.DiskGB, IsActive: b.IsActive})
	}
	return bundles, nil
}

// LSGetBlueprints 列出系统镜像（Lightsail_20161128.GetBlueprints）。
func (c *Client) LSGetBlueprints(ctx context.Context, region string) ([]LSBlueprint, error) {
	var out struct {
		Blueprints []struct {
			BlueprintID string `json:"blueprintId"`
			Name        string `json:"name"`
			Platform    string `json:"platform"`
			IsActive    bool   `json:"isActive"`
		} `json:"blueprints"`
	}
	if err := c.JSONDo(ctx, "lightsail", region, "Lightsail_20161128.GetBlueprints", struct{}{}, &out); err != nil {
		return nil, err
	}
	blueprints := make([]LSBlueprint, 0, len(out.Blueprints))
	for _, b := range out.Blueprints {
		blueprints = append(blueprints, LSBlueprint{BlueprintID: b.BlueprintID, Name: b.Name, Platform: b.Platform, IsActive: b.IsActive})
	}
	return blueprints, nil
}

// LSGetKeyPairs 列出密钥对名称（Lightsail_20161128.GetKeyPairs）。
func (c *Client) LSGetKeyPairs(ctx context.Context, region string) ([]string, error) {
	var out struct {
		KeyPairs []struct {
			Name string `json:"name"`
		} `json:"keyPairs"`
	}
	if err := c.JSONDo(ctx, "lightsail", region, "Lightsail_20161128.GetKeyPairs", struct{}{}, &out); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(out.KeyPairs))
	for _, k := range out.KeyPairs {
		names = append(names, k.Name)
	}
	return names, nil
}
