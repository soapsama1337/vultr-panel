// Package digitalocean 是 DigitalOcean 面板模块：DigitalOcean API v2 客户端，
// page 分页、错误归一化、实例归一化。
//
// DigitalOcean 的坑（改代码前必须知道）：
//   - Droplet ID 是整数（不是 UUID 字符串），但面板统一用字符串处理
//   - Image 用 slug（如 "ubuntu-24-04-x64"），不是数字 ID
//   - 分页是 page/per_page，不是 cursor
//   - 电源操作是异步 action（POST /v2/droplets/{id}/actions），需等 action 完成
//   - shutdown 不停计费，只有 DELETE /v2/droplets/{id} 才停
//   - DigitalOcean 无串口控制台，开机脚本只能在创建时经 user_data 注入
package digitalocean

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const DefaultBase = "https://api.digitalocean.com/v2"

// DOError 是上游 API 的错误。Status=0 表示网络层失败。
type DOError struct {
	Status int
	Msg    string
}

func (e *DOError) Error() string { return e.Msg }

func friendlyError(status int, raw []byte) *DOError {
	msg := ""
	var p struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &p); err == nil && p.Message != "" {
		msg = p.Message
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
		msg += "（检查 API Token 是否正确，以及面板服务器出口 IP 是否在 DigitalOcean 后台白名单内）"
	}
	return &DOError{Status: status, Msg: fmt.Sprintf("DigitalOcean API HTTP %d: %s", status, msg)}
}

// Client 是单个 DigitalOcean API Token 的客户端。
type Client struct {
	Token   string
	BaseURL string
	Timeout time.Duration
	HTTP    *http.Client
}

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
	u := c.url(endpoint)
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), c.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return nil, &DOError{Status: 0, Msg: "构造请求失败: " + err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, &DOError{Status: 0, Msg: fmt.Sprintf("无法连接 DigitalOcean API：%s", err.Error())}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, &DOError{Status: 0, Msg: "读取 DigitalOcean API 响应失败: " + err.Error()}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, friendlyError(resp.StatusCode, raw)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{}, nil
	}
	return out, nil
}

// paginate 处理 DigitalOcean 的 page 分页：?page=N&per_page=M，meta.total 为总数。
func (c *Client) paginate(endpoint string, field string) ([]map[string]any, error) {
	var all []map[string]any
	page := 1
	for {
		q := url.Values{}
		q.Set("page", strconv.Itoa(page))
		q.Set("per_page", "200")
		u := c.url(endpoint) + "?" + q.Encode()
		data, err := c.request("GET", u, nil)
		if err != nil {
			return nil, err
		}
		arr, _ := data[field].([]any)
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				all = append(all, m)
			}
		}
		meta, _ := data["meta"].(map[string]any)
		total, _ := meta["total"].(float64)
		if int(total) <= len(all) || len(arr) == 0 {
			break
		}
		page++
	}
	return all, nil
}

// ---------- Droplets ----------

func (c *Client) ListDroplets() ([]map[string]any, error) {
	return c.paginate("/droplets", "droplets")
}

func (c *Client) GetDroplet(id string) (map[string]any, error) {
	data, err := c.request("GET", "/droplets/"+url.PathEscape(id), nil)
	if err != nil {
		return nil, err
	}
	if d, ok := data["droplet"].(map[string]any); ok {
		return d, nil
	}
	return data, nil
}

func (c *Client) CreateDroplet(payload map[string]any) (map[string]any, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	data, err := c.request("POST", "/droplets", body)
	if err != nil {
		return nil, err
	}
	if d, ok := data["droplet"].(map[string]any); ok {
		return d, nil
	}
	return data, nil
}

func (c *Client) DeleteDroplet(id string) error {
	_, err := c.request("DELETE", "/droplets/"+url.PathEscape(id), nil)
	return err
}

// DropletBandwidth 汇总某方向在时间窗内的公网/私网流量（字节）。
// DigitalOcean 监控指标的单位是 Mbps（兆比特每秒），按相邻采样点的时间差积分。
// iface 取 public/private，direction 取 inbound/outbound。
func (c *Client) DropletBandwidth(id, iface, direction string, start, end int64) (int64, error) {
	q := url.Values{}
	q.Set("host_id", id)
	q.Set("interface", iface)
	q.Set("direction", direction)
	q.Set("start", strconv.FormatInt(start, 10))
	q.Set("end", strconv.FormatInt(end, 10))
	data, err := c.request("GET", "/monitoring/metrics/droplet/bandwidth?"+q.Encode(), nil)
	if err != nil {
		return 0, err
	}
	d, _ := data["data"].(map[string]any)
	results, _ := d["result"].([]any)
	var mbit float64
	for _, item := range results {
		r, _ := item.(map[string]any)
		values, _ := r["values"].([]any)
		for i, v := range values {
			pair, _ := v.([]any)
			if len(pair) < 2 || i+1 >= len(values) {
				continue
			}
			ts, ok := pair[0].(float64)
			if !ok {
				continue
			}
			next, _ := values[i+1].([]any)
			if len(next) < 2 {
				continue
			}
			nts, ok := next[0].(float64)
			if !ok || nts <= ts {
				continue
			}
			mbit += metricFloat(pair[1]) * (nts - ts)
		}
	}
	// Mbps × 秒 = 兆比特；÷8 得到字节（1 Mbps = 1e6 bit/s）。
	return int64(mbit * 1_000_000 / 8), nil
}

func metricFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case string:
		f, _ := strconv.ParseFloat(n, 64)
		return f
	}
	return 0
}

// DoAction 执行一个 action（power_on, power_off, reboot 等）。
// 返回 action 对象；调用方需轮询 action 状态。
func (c *Client) DoAction(id string, actionType string) (map[string]any, error) {
	body, _ := json.Marshal(map[string]any{"type": actionType})
	data, err := c.request("POST", "/droplets/"+url.PathEscape(id)+"/actions", body)
	if err != nil {
		return nil, err
	}
	if a, ok := data["action"].(map[string]any); ok {
		return a, nil
	}
	return data, nil
}

// WaitAction 等待 action 完成。
func (c *Client) WaitAction(id string, actionID int, maxWait time.Duration) error {
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		data, err := c.request("GET", "/droplets/"+url.PathEscape(id)+"/actions/"+strconv.Itoa(actionID), nil)
		if err != nil {
			return err
		}
		a, _ := data["action"].(map[string]any)
		if a != nil {
			status, _ := a["status"].(string)
			if status == "completed" {
				return nil
			}
			if status == "errored" {
				return fmt.Errorf("action %d 执行失败", actionID)
			}
		}
		time.Sleep(2 * time.Second)
	}
	return fmt.Errorf("等待 action %d 超时", actionID)
}

// PowerOn 开机（异步 action，等完成）。
func (c *Client) PowerOn(id string) error {
	a, err := c.DoAction(id, "power_on")
	if err != nil {
		return err
	}
	aid, _ := a["id"].(float64)
	return c.WaitAction(id, int(aid), 60*time.Second)
}

// PowerOff 关机（异步 action，等完成）。
func (c *Client) PowerOff(id string) error {
	a, err := c.DoAction(id, "power_off")
	if err != nil {
		return err
	}
	aid, _ := a["id"].(float64)
	return c.WaitAction(id, int(aid), 60*time.Second)
}

// Reboot 重启（异步 action，等完成）。
func (c *Client) Reboot(id string) error {
	a, err := c.DoAction(id, "reboot")
	if err != nil {
		return err
	}
	aid, _ := a["id"].(float64)
	return c.WaitAction(id, int(aid), 60*time.Second)
}

// ---------- 下拉选项 ----------

func (c *Client) ListRegions() ([]map[string]any, error) { return c.paginate("/regions", "regions") }
func (c *Client) ListSizes() ([]map[string]any, error)   { return c.paginate("/sizes", "sizes") }
func (c *Client) ListImages() ([]map[string]any, error) {
	return c.paginate("/images?type=distribution", "images")
}
func (c *Client) ListSSHKeys() ([]map[string]any, error) {
	return c.paginate("/account/keys", "ssh_keys")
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

// ---------- 归一化 ----------

// Instance 是归一化后的实例（缓存里绝不落明文密码）。
type Instance struct {
	ID          string
	Name        string
	Status      string
	PowerStatus string
	Region      string
	Plan        string
	Image       string
	ImageSlug   string
	OsName      string
	MainIP      string
	V4          string
	V6          string
	VcpuCount   int
	Ram         int
	Disk        int
	Tags        []string
	DateCreated string
	Features    []string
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

// NormalizeInstance 归一化上游 Droplet 字段。
func NormalizeInstance(d map[string]any) Instance {
	// 提取 IPv4（优先 public）
	v4 := ""
	if nets, ok := d["networks"].(map[string]any); ok {
		if v4s, ok := nets["v4"].([]any); ok {
			for _, item := range v4s {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				ip, _ := m["ip_address"].(string)
				if ip == "" {
					continue
				}
				if v4 == "" || m["type"] == "public" {
					v4 = ip
				}
				if m["type"] == "public" {
					break
				}
			}
		}
	}
	// 提取 IPv6
	v6 := ""
	if nets, ok := d["networks"].(map[string]any); ok {
		if v6s, ok := nets["v6"].([]any); ok && len(v6s) > 0 {
			if m, ok := v6s[0].(map[string]any); ok {
				if ip, ok := m["ip_address"].(string); ok {
					v6 = ip
				}
			}
		}
	}
	mainIP := v4
	if mainIP == "" {
		mainIP = v6
	}
	// image
	imageSlug := ""
	imageName := ""
	if img, ok := d["image"].(map[string]any); ok {
		imageSlug, _ = img["slug"].(string)
		imageName, _ = img["name"].(string)
	}
	// status
	status, _ := d["status"].(string)
	powerStatus := status
	switch status {
	case "new":
		powerStatus = "starting"
	case "active":
		powerStatus = "running"
	case "off":
		powerStatus = "stopped"
	}
	idStr := strconv.Itoa(num(d["id"]))
	region := str(d["region"])
	if m, ok := d["region"].(map[string]any); ok {
		region = str(m["slug"])
	}
	return Instance{
		ID:          idStr,
		Name:        str(d["name"]),
		Status:      status,
		PowerStatus: powerStatus,
		Region:      region,
		Plan:        str(d["size_slug"]),
		Image:       imageSlug,
		ImageSlug:   imageSlug,
		OsName:      imageName,
		MainIP:      mainIP,
		V4:          v4,
		V6:          v6,
		VcpuCount:   num(d["vcpus"]),
		Ram:         num(d["memory"]),
		Disk:        num(d["disk"]),
		Tags:        strSlice(d["tags"]),
		DateCreated: str(d["created_at"]),
		Features:    featuresOf(d),
	}
}

// featuresOf 读取 Droplet 的 features（ipv6、backups 等）；旧响应没有该字段时
// 退回 ipv6，保持与面板默认行为一致。
func featuresOf(d map[string]any) []string {
	if f := strSlice(d["features"]); len(f) > 0 {
		return f
	}
	return []string{"ipv6"}
}

// NormalizeMap 是 NormalizeInstance 的 map 入参版本。
func NormalizeMap(m map[string]any) Instance { return NormalizeInstance(m) }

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
