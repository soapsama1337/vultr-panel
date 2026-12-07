// Package vultr 是 Vultr API v2 客户端：cursor 分页、错误归一化、实例归一化。
//
// Vultr 的坑（改代码前必须知道）：
//   - 实例 ID 是 UUID 字符串，不是整数
//   - os_id 是数字且会变，必须从 GET /v2/os 动态拉取，不要硬编码
//   - 分页是 cursor（meta.links.next），不是 page/pages
//   - balance 为负数是信用额度不是欠费；可用额度 = -balance - pending_charges
//   - halt 不停计费，只有 DELETE /v2/instances/{id} 才停
//   - Vultr 无串口控制台，开机脚本只能在创建时经 user_data 注入，重建自动继承
package vultr

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"vultr-panel/internal/store"
)

const DefaultBase = "https://api.vultr.com/v2"

// VultrError 是上游 API 的错误。Status=0 表示网络层失败。
type VultrError struct {
	Status int
	Msg    string
}

func (e *VultrError) Error() string { return e.Msg }

func friendlyError(status int, raw []byte) *VultrError {
	msg := ""
	var p struct {
		Error   string `json:"error"`
		Message string `json:"message"`
		Errors  []struct {
			Reason  string `json:"reason"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &p); err == nil {
		msg = p.Error
		if msg == "" {
			msg = p.Message
		}
		if msg == "" && len(p.Errors) > 0 {
			msg = p.Errors[0].Reason
			if msg == "" {
				msg = p.Errors[0].Message
			}
		}
	}
	if msg == "" {
		msg = string(bytes.TrimSpace(raw))
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", status)
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		msg += "（检查 API Key 是否正确，以及面板服务器出口 IP 是否在 Vultr 后台 Account → API → Access Control 白名单内）"
	}
	return &VultrError{Status: status, Msg: fmt.Sprintf("Vultr API HTTP %d: %s", status, msg)}
}

// Client 是单个 Vultr API Key 的客户端。
type Client struct {
	Token   string
	BaseURL string
	Timeout time.Duration
	HTTP    *http.Client
}

// sharedHTTPClient 全局复用：http.Client 内部自带连接池（keep-alive），
// 每次 API 调用新建 client 会导致连接无法复用、每次都重新 TCP+TLS 握手。
// 超时由每次请求的 context 控制（http.Client.Timeout 不设）。
var sharedHTTPClient = &http.Client{}

func New(token, baseURL string) *Client {
	if baseURL == "" {
		baseURL = DefaultBase
	}
	return &Client{
		Token:   token,
		BaseURL: baseURL,
		Timeout: 30 * time.Second,
		HTTP:    sharedHTTPClient,
	}
}

func (c *Client) url(endpoint string) string {
	if len(endpoint) > 4 && endpoint[:4] == "http" {
		return endpoint
	}
	return c.BaseURL + endpoint
}

func (c *Client) request(method, endpoint string, body []byte) (map[string]any, error) {
	url := c.url(endpoint)
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	// 每次请求带超时 context（Node 版 AbortController 30s），
	// 上游挂起不能永久阻塞任务 goroutine 和监测循环
	ctx, cancel := context.WithTimeout(context.Background(), c.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return nil, &VultrError{Status: 0, Msg: "构造请求失败: " + err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "vultr-panel/0.1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, &VultrError{Status: 0, Msg: fmt.Sprintf("无法连接 Vultr API：%s", err.Error())}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, &VultrError{Status: 0, Msg: "读取 Vultr API 响应失败: " + err.Error()}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, friendlyError(resp.StatusCode, raw)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{}, nil // 非 JSON 视为空，容忍上游异常
	}
	return out, nil
}

// paginate 处理 Vultr 的 cursor 分页：?per_page=100&cursor=xxx，meta.links.next 为下一页。
func (c *Client) paginate(endpoint, field string) ([]map[string]any, error) {
	var all []map[string]any
	cursor := ""
	for guard := 0; guard < 50; guard++ {
		q := url.Values{}
		q.Set("per_page", "100")
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		dsep := "?"
		if len(endpoint) > 0 && endpoint[len(endpoint)-1:] == "/" {
			dsep = ""
		}
		u := endpoint
		if dsep != "" && !containsQuery(endpoint) {
			u = endpoint + dsep
		}
		data, err := c.request("GET", u+"?"+q.Encode(), nil)
		if err != nil {
			return nil, err
		}
		page, _ := data[field].([]any)
		for _, item := range page {
			if m, ok := item.(map[string]any); ok {
				all = append(all, m)
			}
		}
		next := ""
		if meta, ok := data["meta"].(map[string]any); ok {
			if links, ok := meta["links"].(map[string]any); ok {
				if n, ok := links["next"].(string); ok {
					next = n
				}
			}
		}
		if u, err := url.Parse(next); err == nil && u != nil && u.Query().Get("cursor") != "" {
			cursor = u.Query().Get("cursor")
		} else if next != "" {
			cursor = next
		} else {
			cursor = ""
		}
		if cursor == "" || len(page) == 0 {
			break
		}
	}
	return all, nil
}

func containsQuery(endpoint string) bool {
	for i := 0; i+1 < len(endpoint); i++ {
		if endpoint[i] == '?' {
			return true
		}
	}
	return false
}

// ---------- 实例 ----------

func (c *Client) ListInstances() ([]map[string]any, error) {
	return c.paginate("/instances", "instances")
}

func (c *Client) GetInstance(id string) (map[string]any, error) {
	data, err := c.request("GET", "/instances/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	if inst, ok := data["instance"].(map[string]any); ok {
		return inst, nil
	}
	return data, nil
}

// InstanceBandwidth 读取实例当前计费周期的按日流量并汇总（字节）。
// Vultr API: GET /v2/instances/{id}/bandwidth
// → {"bandwidth":{"2020-07-25":{"incoming_bytes":1,"outgoing_bytes":2},...}}
func (c *Client) InstanceBandwidth(id string) (in, out int64, err error) {
	data, err := c.request("GET", "/instances/"+url.PathEscape(id)+"/bandwidth", nil)
	if err != nil {
		return 0, 0, err
	}
	bw, _ := data["bandwidth"].(map[string]any)
	for _, v := range bw {
		day, ok := v.(map[string]any)
		if !ok {
			continue
		}
		in += int64(numFloat(day["incoming_bytes"]))
		out += int64(numFloat(day["outgoing_bytes"]))
	}
	return in, out, nil
}

// GetUserData 读取实例已部署的 user_data（base64 编码），返回解码后的明文。
// Vultr API: GET /v2/instances/{id}/user-data → {"user_data":{"data":"<base64>"}}
func (c *Client) GetUserData(id string) (string, error) {
	data, err := c.request("GET", "/instances/"+url.PathEscape(id)+"/user-data", nil)
	if err != nil {
		return "", err
	}
	ud, ok := data["user_data"].(map[string]any)
	if !ok {
		return "", fmt.Errorf("user_data 响应格式异常")
	}
	encoded, _ := ud["data"].(string)
	if encoded == "" {
		return "", nil
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("base64 解码 user_data 失败: %w", err)
	}
	return string(decoded), nil
}

func (c *Client) CreateInstance(payload map[string]any) (map[string]any, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	data, err := c.request("POST", "/instances", body)
	if err != nil {
		return nil, err
	}
	if inst, ok := data["instance"].(map[string]any); ok {
		return inst, nil
	}
	return data, nil
}

func (c *Client) Start(id string) error {
	_, err := c.request("POST", "/instances/"+url.PathEscape(id)+"/start", nil)
	return err
}
func (c *Client) Halt(id string) error {
	_, err := c.request("POST", "/instances/"+url.PathEscape(id)+"/halt", nil)
	return err
}
func (c *Client) Reboot(id string) error {
	_, err := c.request("POST", "/instances/"+url.PathEscape(id)+"/reboot", nil)
	return err
}
func (c *Client) DeleteInstance(id string) error {
	_, err := c.request("DELETE", "/instances/"+url.PathEscape(id), nil)
	return err
}
func (c *Client) PatchInstance(id string, payload map[string]any) error {
	body, _ := json.Marshal(payload)
	_, err := c.request("PATCH", "/instances/"+url.PathEscape(id), body)
	return err
}

// ---------- 下拉选项 ----------

func (c *Client) ListRegions() ([]map[string]any, error) { return c.paginate("/regions", "regions") }
func (c *Client) ListPlans() ([]map[string]any, error)   { return c.paginate("/plans", "plans") }
func (c *Client) ListOS() ([]map[string]any, error)      { return c.paginate("/os", "os") }
func (c *Client) ListSSHKeys() ([]map[string]any, error) {
	return c.paginate("/ssh-keys", "ssh_keys")
}
func (c *Client) ListStartupScripts() ([]map[string]any, error) {
	return c.paginate("/startup-scripts", "startup_scripts")
}
func (c *Client) GetAccount() (map[string]any, error) {
	data, err := c.request("GET", "/account", nil)
	if err != nil {
		return nil, err
	}
	if acc, ok := data["account"].(map[string]any); ok {
		return acc, nil
	}
	return data, nil
}

// ListBillingHistory 账单历史（type=credit 的条目日期 ≈ 赠金发放日）。
// Vultr API 不返回赠金到期时间，用最早 credit 条目 + 30 天推算。
func (c *Client) ListBillingHistory() ([]map[string]any, error) {
	return c.paginate("/billing/history", "billing_history")
}

// ---------- 防火墙（尽力而为，失败不阻塞创建）----------

func (c *Client) ListFirewalls() ([]map[string]any, error) {
	return c.paginate("/firewalls", "firewalls")
}

func (c *Client) CreateFirewallGroup(description string) (map[string]any, error) {
	body, _ := json.Marshal(map[string]any{"description": description})
	data, err := c.request("POST", "/firewalls", body)
	if err != nil {
		return nil, err
	}
	if fg, ok := data["firewall_group"].(map[string]any); ok {
		return fg, nil
	}
	return data, nil
}

func (c *Client) CreateFirewallRule(groupID string, rule map[string]any) error {
	body, _ := json.Marshal(rule)
	_, err := c.request("POST", "/firewalls/"+url.PathEscape(groupID)+"/rules", body)
	return err
}

// EnsureAllowAllFirewall 找到或创建「允许全部」防火墙组，返回组 ID。
func (c *Client) EnsureAllowAllFirewall() (string, error) {
	list, err := c.ListFirewalls()
	if err != nil {
		return "", err
	}
	for _, f := range list {
		if desc, _ := f["description"].(string); desc == "vultr-panel-allow-all" {
			if id, ok := f["id"].(string); ok {
				return id, nil
			}
		}
	}
	group, err := c.CreateFirewallGroup("vultr-panel-allow-all")
	if err != nil {
		return "", err
	}
	gid, _ := group["id"].(string)
	if gid == "" {
		if v, ok := group["firewall_group_id"].(string); ok {
			gid = v
		}
	}
	rules := []map[string]any{
		{"ip_type": "v4", "protocol": "tcp", "subnet": "0.0.0.0", "subnet_size": 0, "port": "1:65535"},
		{"ip_type": "v4", "protocol": "udp", "subnet": "0.0.0.0", "subnet_size": 0, "port": "1:65535"},
		{"ip_type": "v4", "protocol": "icmp", "subnet": "0.0.0.0", "subnet_size": 0},
		{"ip_type": "v6", "protocol": "tcp", "subnet": "::", "subnet_size": 0, "port": "1:65535"},
		{"ip_type": "v6", "protocol": "udp", "subnet": "::", "subnet_size": 0, "port": "1:65535"},
		{"ip_type": "v6", "protocol": "icmp", "subnet": "::", "subnet_size": 0},
	}
	for _, r := range rules {
		if err := c.CreateFirewallRule(gid, r); err != nil {
			// 尽力而为：单条规则失败不阻塞
		}
	}
	return gid, nil
}

// ---------- 归一化 ----------

// Instance 是归一化后的实例（缓存里绝不落明文密码）。
type Instance struct {
	ID              string   `json:"id"`
	Label           string   `json:"label"`
	Hostname        string   `json:"hostname"`
	Status          string   `json:"status"`
	PowerStatus     string   `json:"powerStatus"`
	ServerStatus    string   `json:"serverStatus"`
	Region          string   `json:"region"`
	Plan            string   `json:"plan"`
	OS              string   `json:"os"`
	OsID            int      `json:"osId"`
	MainIP          string   `json:"mainIp"`
	V4              string   `json:"v4"`
	V6              string   `json:"v6"`
	DefaultPassword string   `json:"defaultPassword"`
	VcpuCount       int      `json:"vcpuCount"`
	Ram             int      `json:"ram"`
	Disk            int      `json:"disk"`
	Tags            []string `json:"tags"`
	DateCreated     string   `json:"dateCreated"`
	FirewallGroupID string   `json:"firewallGroupId"`
	Features        []string `json:"features"`
}

func num(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case string:
		i, _ := strconv.Atoi(n)
		return i
	}
	return 0
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func strSlice(v any) []string {
	if s, ok := v.([]any); ok {
		out := make([]string, 0, len(s))
		for _, item := range s {
			if ks, ok := item.(string); ok {
				out = append(out, ks)
			}
		}
		return out
	}
	return nil
}

// NormalizeInstance 归一化上游实例字段。main_ip 为 0.0.0.0 时回退 IPv6。
func NormalizeInstance(inst map[string]any) Instance {
	v6 := ""
	if s := str(inst["v6_main_ip"]); s != "" {
		v6 = s
	}
	mainIP := str(inst["main_ip"])
	v4 := ""
	if mainIP != "" && mainIP != "0.0.0.0" {
		v4 = mainIP
	}
	if mainIP == "0.0.0.0" || mainIP == "" {
		mainIP = v6
	}
	return Instance{
		ID:              str(inst["id"]),
		Label:           str(inst["label"]),
		Hostname:        str(inst["hostname"]),
		Status:          str(inst["status"]),
		PowerStatus:     str(inst["power_status"]),
		ServerStatus:    str(inst["server_status"]),
		Region:          str(inst["region"]),
		Plan:            str(inst["plan"]),
		OS:              str(inst["os"]),
		OsID:            num(inst["os_id"]),
		MainIP:          mainIP,
		V4:              v4,
		V6:              v6,
		DefaultPassword: str(inst["default_password"]),
		VcpuCount:       num(inst["vcpu_count"]),
		Ram:             num(inst["ram"]),
		Disk:            num(inst["disk"]),
		Tags:            strSlice(inst["tags"]),
		DateCreated:     str(inst["date_created"]),
		FirewallGroupID: str(inst["firewall_group_id"]),
		Features:        strSlice(inst["features"]),
	}
}

// SSHCommand 生成 ssh 命令；端口非 22 时带上 -p。
func SSHCommand(inst Instance, port int) string {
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

// NormalizeMap 是 NormalizeInstance 的 map 入参版本。
func NormalizeMap(m map[string]any) Instance { return NormalizeInstance(m) }

// PublicInstance 把归一化实例转成缓存/API 用的公开结构：
// 绝不含明文密码（密码单独加密存 store.passwords），附带 ssh 命令。
func PublicInstance(inst Instance, keyID, keyLabel string, sshPort int, hasPassword bool) store.Instance {
	return store.Instance{
		ID:              inst.ID,
		Label:           inst.Label,
		Hostname:        inst.Hostname,
		Status:          inst.Status,
		PowerStatus:     inst.PowerStatus,
		ServerStatus:    inst.ServerStatus,
		Region:          inst.Region,
		Plan:            inst.Plan,
		OS:              inst.OS,
		OsID:            store.OSID(strconv.Itoa(inst.OsID)),
		MainIP:          inst.MainIP,
		V4:              inst.V4,
		V6:              inst.V6,
		VcpuCount:       inst.VcpuCount,
		Ram:             inst.Ram,
		Disk:            inst.Disk,
		Tags:            inst.Tags,
		DateCreated:     inst.DateCreated,
		FirewallGroupID: inst.FirewallGroupID,
		Features:        inst.Features,
		SSHCommand:      SSHCommand(inst, sshPort),
		KeyID:           keyID,
		KeyLabel:        keyLabel,
		HasPassword:     hasPassword,
	}
}
