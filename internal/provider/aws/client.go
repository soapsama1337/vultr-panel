// Package aws 提供 AWS 客户端：EC2 Query 协议（EC2）与 AWS JSON 1.1 协议（Lightsail 等）。
// 请求签名见 sign.go，凭证见 credentials.go。
package aws

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// ec2APIVersion 是 EC2 Query 协议版本。
const ec2APIVersion = "2016-11-15"

// defaultTimeout 是单次请求的默认超时。
const defaultTimeout = 30 * time.Second

// sharedHTTPClient 全局复用：连接池在 client 内部，
// 每次新建 http.Client 会导致连接无法复用、每次重新 TCP+TLS 握手。
var sharedHTTPClient = &http.Client{}

// Client 是单个 AWS 凭证的客户端。
// BaseOverride 非空时作为 endpointFor 的覆盖基址（测试 mock / 本地网关用）。
type Client struct {
	Cred         Credential
	BaseOverride string
	HTTP         *http.Client
	Timeout      time.Duration
}

// NewClient 构造客户端：HTTP 默认共享客户端，Timeout 默认 30s。
func NewClient(cred Credential, baseOverride string) *Client {
	return &Client{
		Cred:         cred,
		BaseOverride: baseOverride,
		HTTP:         sharedHTTPClient,
		Timeout:      defaultTimeout,
	}
}

// httpClient 返回实际使用的 HTTP 客户端（零值构造时回退到共享客户端）。
func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return sharedHTTPClient
}

// resolveRegion 区域为空时用凭证默认区域。
func (c *Client) resolveRegion(region string) string {
	if region != "" {
		return region
	}
	return c.Cred.RegionOr()
}

// withTimeout 给 ctx 加上客户端超时（Timeout<=0 时不加）。
func (c *Client) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if c.Timeout > 0 {
		return context.WithTimeout(ctx, c.Timeout)
	}
	return ctx, func() {}
}

// networkError 把网络错误归一化为 AWSError（StatusCode 0 表示未收到响应）。
func networkError(service string, err error) error {
	return &AWSError{StatusCode: 0, Code: "NetworkError", Message: err.Error(), Service: service}
}

// EC2Query 以 Query 协议调用 EC2 API：POST 表单（Action/Version + params），
// 成功返回原始 XML 字节供 ec2.go 解析；非 2xx 返回 parseAWSError 的错误。
// region 为空时用凭证默认区域。
func (c *Client) EC2Query(ctx context.Context, region, action string, params map[string]string) ([]byte, error) {
	region = c.resolveRegion(region)

	form := url.Values{}
	for k, v := range params {
		form.Set(k, v)
	}
	// Action/Version 最后写入：保证不被 params 中同名键覆盖。
	form.Set("Action", action)
	form.Set("Version", ec2APIVersion)
	body := []byte(form.Encode())

	ctx, cancel := c.withTimeout(ctx)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointFor(c.BaseOverride, "ec2", region), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("aws ec2: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	signV4(req, c.Cred, "ec2", region, body)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, networkError("ec2", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, networkError("ec2", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseAWSError("ec2", resp.StatusCode, raw)
	}
	return raw, nil
}

// JSONDo 以 AWS JSON 1.1 协议调用 API：body 为 in 的 JSON（in 为 nil 时发空对象 {}），
// 成功且 out 非空时解码响应（空体容忍）；非 2xx 返回 AWSError，
// 网络错误归一化为 AWSError{StatusCode: 0}。
func (c *Client) JSONDo(ctx context.Context, service, region, target string, in, out any) error {
	region = c.resolveRegion(region)

	body := []byte("{}")
	if in != nil {
		var err error
		body, err = json.Marshal(in)
		if err != nil {
			return fmt.Errorf("aws %s: %w", service, err)
		}
	}

	ctx, cancel := c.withTimeout(ctx)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointFor(c.BaseOverride, service, region), bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("aws %s: %w", service, err)
	}
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("X-Amz-Target", target)
	signV4(req, c.Cred, service, region, body)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return networkError(service, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return networkError(service, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return parseAWSError(service, resp.StatusCode, raw)
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("aws %s: %w", service, err)
		}
	}
	return nil
}
