// Package aws 提供 AWS 云厂商模块的凭证解析与校验。
package aws

import (
	"encoding/json"
	"fmt"
	"strings"
)

// credentialFormatExample 是凭证 JSON 的正确格式示例，错误信息中引用它（绝不回显真实密钥）。
const credentialFormatExample = `{"ak":"<AccessKeyId>","sk":"<SecretAccessKey>","region":"us-east-1","svc":"ec2"}`

// Credential 是解析后的 AWS 凭证（原始 JSON 存于既有 apiKey 字段，secret 加密存储）。
// Region/Service 保留调用方原值（可为空），需要默认值时用 RegionOr/ServiceOr。
type Credential struct {
	AK      string `json:"ak"`
	SK      string `json:"sk"`
	Region  string `json:"region"`
	Service string `json:"svc"`
	Promo   string `json:"promo"`
}

// credentialAux 是解析用的中间结构：svc 与别名键 service 合并到同一字段。
type credentialAux struct {
	AK           string `json:"ak"`
	SK           string `json:"sk"`
	Region       string `json:"region"`
	Service      string `json:"svc"`
	ServiceAlias string `json:"service"`
	Promo        string `json:"promo"`
}

// RegionOr 返回区域，为空时默认 us-east-1。
func (c Credential) RegionOr() string {
	if region := strings.TrimSpace(c.Region); region != "" {
		return region
	}
	return "us-east-1"
}

// ServiceOr 返回服务名并归一为小写，为空时默认 ec2。
func (c Credential) ServiceOr() string {
	if service := strings.ToLower(strings.TrimSpace(c.Service)); service != "" {
		return service
	}
	return "ec2"
}

// Validate 校验凭证：ak/sk 必填，svc 仅允许 ec2/lightsail（空按 ec2）；错误绝不回显 sk。
func (c Credential) Validate() error {
	if strings.TrimSpace(c.AK) == "" {
		return fmt.Errorf("缺少 ak，请使用如下格式：%s", credentialFormatExample)
	}
	if strings.TrimSpace(c.SK) == "" {
		return fmt.Errorf("缺少 sk，请使用如下格式：%s", credentialFormatExample)
	}
	switch c.ServiceOr() {
	case "ec2", "lightsail":
	default:
		return fmt.Errorf("不支持的 svc %q，仅支持 ec2/lightsail，请使用如下格式：%s", strings.TrimSpace(c.Service), credentialFormatExample)
	}
	return nil
}

// ParseCredential 解析 JSON 凭证字符串。
// region 空默认 us-east-1、svc 空默认 ec2（结构体保留原值，见 RegionOr/ServiceOr）；
// svc 同时接受别名键 service；ak/sk 空或 JSON 非法时返回含格式示例的中文错误，且不回显 sk。
func ParseCredential(token string) (Credential, error) {
	var aux credentialAux
	if err := json.Unmarshal([]byte(strings.TrimSpace(token)), &aux); err != nil {
		return Credential{}, fmt.Errorf("凭证 JSON 非法，请使用如下格式：%s：%w", credentialFormatExample, err)
	}
	service := strings.TrimSpace(aux.Service)
	if service == "" {
		service = strings.TrimSpace(aux.ServiceAlias)
	}
	credential := Credential{
		AK:      strings.TrimSpace(aux.AK),
		SK:      strings.TrimSpace(aux.SK),
		Region:  strings.TrimSpace(aux.Region),
		Service: service,
		Promo:   strings.TrimSpace(aux.Promo),
	}
	if err := credential.Validate(); err != nil {
		return Credential{}, err
	}
	return credential, nil
}
