// Package linode is the Linode provider module: a minimal Linode API v4 client.
//
// Contract for the rest of the panel (frozen; see main.go / internal/api):
//
//	type Client struct{ Token, BaseURL string; HTTP *http.Client; UserAgent string }
//	func New(token string) *Client
//	func (c *Client) ListInstances(ctx context.Context) ([]Instance, error)
//	func (c *Client) GetInstance(ctx context.Context, id int) (Instance, error)
//	func (c *Client) Boot(ctx context.Context, id int) error
//	func (c *Client) Shutdown(ctx context.Context, id int) error
//	func (c *Client) Reboot(ctx context.Context, id int) error
//	func (c *Client) GetInstanceIPs(ctx context.Context, id int) (InstanceIPs, error)
//	func (c *Client) CreateInstance(ctx context.Context, opts CreateOptions) (Instance, error)
//	func (c *Client) DeleteInstance(ctx context.Context, id int) error
//	func (c *Client) AttachAllowAllFirewall(ctx context.Context, region string, linodeID int) error
package linode

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Instance is a Linode instance; subset returned by
// GET /v4/linode/instances and GET /v4/linode/instances/{id}.
type Instance struct {
	ID      int           `json:"id"`
	Label   string        `json:"label"`
	Status  string        `json:"status"`
	Region  string        `json:"region"`
	Type    string        `json:"type"`
	Image   string        `json:"image"`
	IPv4    []string      `json:"ipv4"`
	IPv6    string        `json:"ipv6"`
	Tags    []string      `json:"tags"`
	Created string        `json:"created"`
	Updated string        `json:"updated"`
	Specs   InstanceSpecs `json:"specs"`
}

// InstanceSpecs is the instance's resource allocation (the "specs" field).
// Memory and disk are in MB, transfer in GB.
type InstanceSpecs struct {
	Disk     int `json:"disk"`
	GPUs     int `json:"gpus"`
	Memory   int `json:"memory"`
	Transfer int `json:"transfer"`
	VCpus    int `json:"vcpus"`
}

// Transfer mirrors GET /v4/linode/instances/{id}/transfer: this month's
// network transfer stats. The current API returns Used (bytes), Quota (GB
// added to the transfer pool) and Billable (GB past the quota).
// BytesIn/BytesOut/BytesTotal are legacy fields kept for compatibility.
type Transfer struct {
	Used       int64   `json:"used"`
	Quota      int64   `json:"quota"`
	Billable   float64 `json:"billable"`
	BytesIn    int64   `json:"bytes_in"`
	BytesOut   int64   `json:"bytes_out"`
	BytesTotal int64   `json:"bytes_total"`
}

// Disk is one entry of GET /v4/linode/instances/{id}/disks.
type Disk struct {
	ID     int    `json:"id"`
	Label  string `json:"label"`
	Size   int    `json:"size"`   // MB
	Status string `json:"status"` // ready / not created / etc.
}

// CreateOptions is the subset of POST /v4/linode/instances used by the panel.
// Requires at least one of RootPass / AuthorizedKeys for authentication.
type CreateOptions struct {
	Region         string            `json:"region"`
	Type           string            `json:"type"`
	Image          string            `json:"image"` // e.g. "linode/debian12"; deploys from this image
	RootPass       string            `json:"root_pass,omitempty"`
	AuthorizedKeys []string          `json:"authorized_keys,omitempty"`
	Label          string            `json:"label,omitempty"`
	Booted         *bool             `json:"booted,omitempty"` // nil → API default (true)
	Tags           []string          `json:"tags,omitempty"`
	Metadata       *InstanceMetadata `json:"metadata,omitempty"`
}

// InstanceMetadata carries cloud-init user_data. When non-nil, the instance
// runs the script during first boot via cloud-init.
type InstanceMetadata struct {
	UserData string `json:"user_data,omitempty"` // base64-encoded cloud-config or script
}

// WrapUserData wraps a raw bash script as a base64-encoded cloud-init
// user_data payload. If the script already has a shebang line it is
// base64-encoded as-is; otherwise a `#!/bin/bash` line is prepended so
// cloud-init detects it as a script to execute.
func WrapUserData(script string) string {
	if !strings.HasPrefix(script, "#!") {
		script = "#!/bin/bash\n" + script
	}
	return base64.StdEncoding.EncodeToString([]byte(script))
}

// IPAddress is one entry of the ipv4 / ipv6 collections of InstanceIPs.
type IPAddress struct {
	Address string `json:"address"`
	RDNS    string `json:"rdns"`
	Prefix  int    `json:"prefix"`
	Public  bool   `json:"public"`
}

// InstanceIPs mirrors GET /v4/linode/instances/{id}/ips.
// Note: collections hold objects, not plain strings.
type InstanceIPs struct {
	IPv4 struct {
		Public   []IPAddress `json:"public"`
		Private  []IPAddress `json:"private"`
		Reserved []IPAddress `json:"reserved"`
		Shared   []IPAddress `json:"shared"`
	} `json:"ipv4"`
	IPv6 struct {
		SLAAC     IPAddress `json:"slaac"`
		LinkLocal IPAddress `json:"link_local"`
	} `json:"ipv6"`
}

// PublicIPv4 returns the first public IPv4 address, or "".
func (i InstanceIPs) PublicIPv4() string {
	if len(i.IPv4.Public) > 0 {
		return i.IPv4.Public[0].Address
	}
	return ""
}

// SLAACv6 returns the SLAAC IPv6 address, or "".
func (i InstanceIPs) SLAACv6() string { return i.IPv6.SLAAC.Address }

// Account mirrors the subset of GET /v4/account used by the panel.
// Balance is the current amount owed (positive = amount due).
type Account struct {
	Balance           float64     `json:"balance"`            // 已开票欠款(正数=欠费)；未出账的当月用量在 balance_uninvoiced，不拦创建
	BalanceUninvoiced float64     `json:"balance_uninvoiced"` // 当月已产生未开票用量（非欠款，不计入可用额度）
	Company           string      `json:"company"`
	Email             string      `json:"email"`
	ActivePromotions  []Promotion `json:"active_promotions"` // 赠金（促销抵扣）列表
}

// Promotion 是一条 Linode 促销赠金（active_promotions 中的一项）。
// CreditRemaining 是该促销剩余赠金总额（美元），判定余额不足时用来抵扣欠款。
type Promotion struct {
	Summary                  string  // 促销摘要
	Description              string  // 促销说明
	CreditRemaining          float64 // 剩余赠金总额
	ThisMonthCreditRemaining float64 // 本月剩余赠金
	CreditMonthlyCap         float64 // 每月可抵扣上限
	ExpireDate               string  // 赠金过期时间
	ServiceType              string  // 适用服务（all=全部）
}

// UnmarshalJSON 解析 active_promotions 项：Linode API 把金额字段返回为
// 字符串（如 "50.00"），这里统一转成 float64。
func (p *Promotion) UnmarshalJSON(data []byte) error {
	var raw struct {
		Summary                  string `json:"summary"`
		Description              string `json:"description"`
		CreditRemaining          string `json:"credit_remaining"`
		ThisMonthCreditRemaining string `json:"this_month_credit_remaining"`
		CreditMonthlyCap         string `json:"credit_monthly_cap"`
		ExpireDate               string `json:"expire_dt"`
		ServiceType              string `json:"service_type"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	p.Summary = raw.Summary
	p.Description = raw.Description
	p.CreditRemaining = parsePromotionAmount(raw.CreditRemaining)
	p.ThisMonthCreditRemaining = parsePromotionAmount(raw.ThisMonthCreditRemaining)
	p.CreditMonthlyCap = parsePromotionAmount(raw.CreditMonthlyCap)
	p.ExpireDate = raw.ExpireDate
	p.ServiceType = raw.ServiceType
	return nil
}

// parsePromotionAmount 把 API 返回的金额字符串转成 float64；空串/非法值按 0。
func parsePromotionAmount(s string) float64 {
	if s == "" {
		return 0
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return v
}

// APIError is a non-2xx Linode API response.
// Reason comes from the first element of the "errors" array when present.
type APIError struct {
	StatusCode int
	Reason     string
}

func (e *APIError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("linode api: status %d", e.StatusCode)
	}
	return fmt.Sprintf("linode api: status %d: %s", e.StatusCode, e.Reason)
}
