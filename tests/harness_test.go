package tests

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"vultr-panel/internal/server"
	"vultr-panel/internal/store"
)

// harness 是测试脚手架：mock 云厂商 + 面板服务（真实 HTTP，全走本地回环）。
type harness struct {
	t            *testing.T
	base         string // 面板地址
	mockBase     string // mock Vultr 地址（含 /v2）
	linodeAPI    string // mock Linode 地址（含 /v4）
	doAPI        string // mock DigitalOcean 地址（含 /v2）
	awsAPI       string // mock AWS 地址
	cookie       string
	store        *store.Store
	httpSrv      *http.Server
	mock         *MockVultr
	linode       *MockLinode
	digitalOcean *MockDigitalOcean
	mockAWS      *MockAWS
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	mock := NewMockVultr()
	mockBase := mock.Start()
	t.Cleanup(mock.Close)
	linodeMock := NewMockLinode()
	linodeBase := linodeMock.Start()
	t.Cleanup(linodeMock.Close)
	doMock := NewMockDigitalOcean()
	doBase := doMock.Start()
	t.Cleanup(doMock.Close)
	awsMock := NewMockAWS()
	awsBase := awsMock.Start()
	t.Cleanup(awsMock.Close)

	statePath := filepath.Join(t.TempDir(), "state.json")
	secretPath := filepath.Join(t.TempDir(), "state.key")
	st, err := store.Open(statePath, secretPath, "")
	if err != nil {
		t.Fatalf("打开状态失败: %v", err)
	}

	srv, err := server.New(server.Config{
		Bind: "127.0.0.1", Port: 0, StatePath: statePath, SecretPath: secretPath,
		SSHPort: 22, MonitorTickMs: 1500,
		ProviderAPIBase: map[string]string{"vultr": mockBase, "linode": linodeBase, "digitalocean": doBase, "aws": awsBase},
		// 全局探测接口指向 mock 的 /probe（与 PANEL_SELF_HEAL_PROBE 等价）：
		// 203.0.113.x 一律判定被墙，让自愈测试不依赖沙箱里的 TCP 直连结果
		SelfHealProbe: mockBase + "/probe?ip={ip}&port={port}",
	}, st)
	if err != nil {
		t.Fatalf("初始化服务失败: %v", err)
	}
	// 启动后台监测（tick 1.5s）：账号替换（赠金耗尽/过期）等自动路径可测
	srv.StartMonitor(1500, 1500) // guard 1.5s：实例守护（外部删除自动重建）可测

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpSrv := &http.Server{Handler: srv.Router()}
	go httpSrv.Serve(ln)
	h := &harness{
		t: t, mockBase: mockBase, linodeAPI: linodeBase, doAPI: doBase, awsAPI: awsBase,
		store: st, httpSrv: httpSrv, mock: mock, linode: linodeMock, digitalOcean: doMock, mockAWS: awsMock,
		base: "http://" + ln.Addr().String(),
	}
	t.Cleanup(func() { httpSrv.Close() })
	return h
}

// doStatus 发起请求并返回 HTTP 状态码（不要求 2xx，用于负向用例）。
func (h *harness) doStatus(method, path string, body any) int {
	h.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			h.t.Fatalf("序列化请求体失败: %v", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, h.base+path, reader)
	if err != nil {
		h.t.Fatalf("构造请求失败: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if h.cookie != "" {
		req.Header.Set("Cookie", h.cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// callMap 发起请求并要求响应为 JSON 对象。
func (h *harness) call(method, path string, body any) map[string]any {
	h.t.Helper()
	out := h.callAny(method, path, body)
	if m, ok := out.(map[string]any); ok {
		return m
	}
	h.t.Fatalf("%s %s 响应不是 JSON 对象: %T", method, path, out)
	return nil
}

// callArray 发起请求并要求响应为 JSON 数组。
func (h *harness) callArray(method, path string, body any) []any {
	h.t.Helper()
	out := h.callAny(method, path, body)
	if a, ok := out.([]any); ok {
		return a
	}
	h.t.Fatalf("%s %s 响应不是 JSON 数组: %T", method, path, out)
	return nil
}

// callAny 发起 HTTP 请求并自动带会话 cookie；非 2xx 视为测试失败。
func (h *harness) callAny(method, path string, body any) any {
	h.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			h.t.Fatalf("序列化请求体失败: %v", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, h.base+path, reader)
	if err != nil {
		h.t.Fatalf("构造请求失败: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if h.cookie != "" {
		req.Header.Set("Cookie", h.cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()
	if sc := resp.Header.Get("Set-Cookie"); sc != "" {
		if parts := splitCookie(sc); len(parts) > 0 {
			h.cookie = parts[0]
		}
	}
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		h.t.Fatalf("%s %s → HTTP %d: %s", method, path, resp.StatusCode, string(data))
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]any{}
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		h.t.Fatalf("%s %s 响应不是 JSON: %v", method, path, err)
	}
	return out
}

func splitCookie(sc string) []string {
	var out []string
	start := 0
	for i := 0; i < len(sc); i++ {
		if sc[i] == ';' {
			out = append(out, sc[start:i])
			start = i + 1
		}
	}
	out = append(out, sc[start:])
	return out
}

// login 以首次启动生成的随机管理员密码登录。
func (h *harness) login() map[string]any {
	adminPass := h.store.InitialAdminPassword()
	if adminPass == "" {
		h.t.Fatal("未取到初始管理员密码")
	}
	return h.call("POST", "/api/auth/login", map[string]string{
		"username": "admin", "password": adminPass,
	})
}

// waitTask 轮询任务直到完成（最多 60 秒）。
func (h *harness) waitTask(taskID, label string) map[string]any {
	h.t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		t := h.call("GET", "/api/tasks/"+url.PathEscape(taskID), nil)
		if t["state"] != "running" {
			if msg, _ := t["error"].(string); msg != "" {
				h.t.Fatalf("%s 任务失败: %s", label, msg)
			}
			return t
		}
		time.Sleep(500 * time.Millisecond)
	}
	h.t.Fatalf("%s 任务超时", label)
	return nil
}

// waitEvent 轮询等事件日志出现满足条件的记录。
func (h *harness) waitEvent(pred func(ev map[string]any) bool, maxWait time.Duration) bool {
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		for _, e := range h.callArray("GET", "/api/events?limit=300", nil) {
			if ev, ok := e.(map[string]any); ok && pred(ev) {
				return true
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func int64num(v any) int64 {
	if f, ok := v.(float64); ok {
		return int64(f)
	}
	return 0
}
