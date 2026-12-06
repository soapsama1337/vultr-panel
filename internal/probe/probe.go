// Package probe 提供被墙自愈所需的两种探测：
//   - TCP 直连握手（面板本机视角）
//   - HTTP 探测接口（第三方检测 API，大陆视角）
//
// 判定语义：返回 true = 连通，false = 被墙/不可达。
package probe

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"time"
)

// DefaultBlockCheckAPI 是从国内探测 IP 可达性的默认接口（被墙判定用）。
// 参考 linode-panel internal/api/selfheal.go 的 DefaultBlockCheckAPI。
// {ip} {port} {ts} 为占位符，由 ExpandURL 替换；_t 用于防缓存。
const DefaultBlockCheckAPI = "https://api.24kplus.com/ipcheck?host={ip}&port={port}&_t={ts}"

// ProbeTcp 对 host:port 做 TCP 三次握手，超时或错误即失败。
// 返回 (连通, error)：TCP 超时/失败按「不通」计（与 Node 版一致，不产生 error）。
// 注意：在某些带出口代理的沙箱/云环境里，任意外部 TCP 连接都会被代理接受，
// 探测必须部署在真实国内机上才有判定意义。
func ProbeTcp(host string, port int, timeout time.Duration) (bool, error) {
	if host == "" {
		return false, nil
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return false, nil
	}
	conn.Close()
	return true, nil
}

// ProbeHttp 探测已替换好 {ip}/{port} 占位符的 URL，返回 (连通, error)。
// error 仅表示「探测接口自身不可达」（网络层失败），不计入被墙失败次数；
// 探测端点明确返回不通（4xx/5xx 或 body 判定）返回 (false, nil)，按被墙计。
// 支持两种响应格式：
//  1. {"ok":true/false} JSON 格式：2xx/3xx 状态码 + body 直接给布尔判定
//  2. 外部检测 API（如 api.24kplus.com/ipcheck）：始终 200 + {"code":1,"data":{"tcp":bool}}
//     参考 linode-panel internal/api/selfheal.go 的 parseBlockCheck
//
// probeSharedTransport 全局复用（http.Transport 内部是连接池；
// 每次新建 client 会丢掉 keep-alive 连接，探测又高频）。
// 超时由每次请求的 context 控制（ProbeHttp 的 timeout 参数）。
var probeSharedTransport = &http.Transport{
	MaxIdleConns:        16,
	MaxIdleConnsPerHost: 8,
	IdleConnTimeout:     90 * time.Second,
}

// probeSharedClient 复用上面的 Transport。
var probeSharedClient = &http.Client{Transport: probeSharedTransport}

func ProbeHttp(rawURL string, timeout time.Duration) (bool, error) {
	if rawURL == "" {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if err != nil {
		return false, err
	}
	// 最小 header 集合（实测）：检测接口只放行
	// Origin=https://www.idcoffer.com 且 Accept-Language 含 zh-CN 的请求，
	// Accept / Referer 均可省略；缺任一关键 header 返回 403。
	req.Header.Set("Origin", "https://www.idcoffer.com")
	req.Header.Set("Accept-Language", "zh-CN")
	// Go 默认的 User-Agent（Go-http-client/1.1）会被接口的 EdgeOne WAF 拦截
	// （HTTP 567），置空即不发送 UA（实测可用）。
	req.Header["User-Agent"] = []string{""}

	resp, err := probeSharedClient.Do(req)
	if err != nil {
		return false, err // 网络层失败 = 检测出错，不计入失败次数
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 400 {
		return false, nil // 探测端点明确判定不通 = 被墙
	}
	// 2xx/3xx：尝试解析 JSON body 判断真实连通性
	var body struct {
		Code int             `json:"code"`
		OK   *bool           `json:"ok"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err == nil {
		// {"ok":true/false} 格式
		if body.OK != nil {
			return *body.OK, nil
		}
		// 外部 API 风格：{"code":1,"data":{"ping":bool,"tcp":bool}}
		if body.Code != 0 {
			if body.Code != 1 {
				return false, fmt.Errorf("检测接口异常: code=%d", body.Code)
			}
			var data struct {
				TCP *bool `json:"tcp"`
			}
			if err := json.Unmarshal(body.Data, &data); err == nil && data.TCP != nil {
				return *data.TCP, nil
			}
			return false, fmt.Errorf("检测接口响应缺少 data.tcp 字段")
		}
	}
	// 非 JSON 响应或未知格式，回退到状态码判定
	return true, nil
}

// ExpandURL 把 {ip}/{port}/{ts} 占位符替换成实例 IP、端口和时间戳（防缓存）。
func ExpandURL(template, ip string, port int) string {
	out := ""
	for i := 0; i < len(template); i++ {
		if i+3 < len(template) && template[i:i+4] == "{ip}" {
			out += ip
			i += 3
		} else if i+5 < len(template) && template[i:i+6] == "{port}" {
			out += fmt.Sprintf("%d", port)
			i += 5
		} else if i+3 < len(template) && template[i:i+4] == "{ts}" {
			out += fmt.Sprintf("%d", time.Now().UnixNano())
			i += 3
		} else {
			out += string(template[i])
		}
	}
	return out
}
