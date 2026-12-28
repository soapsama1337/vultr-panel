// Package tests 是离线端到端测试：自带 Vultr API 模拟器（mock）+ 面板服务。
// 不开真机、不产生费用。用法：go test ./tests/
package tests

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

func netListen(addr string) (net.Listener, error) { return net.Listen("tcp", addr) }

// MockVultr 是本地 Vultr API v2 模拟器（移植自 mock-vultr.js）。
// 按 token 隔离账号空间；token 里含特定字符串可模拟账号状态：
//
//	含 POOR → /account 返回 balance=100（可用额度 -100，触发余额不足替换）
//	含 BAD  → 所有请求返回 401（模拟凭证失效）
type MockVultr struct {
	mu       sync.Mutex
	spaces   map[string]map[string]map[string]any
	getCount map[string]int
	seq      int
	baseURL  string
	srv      *http.Server
}

func NewMockVultr() *MockVultr {
	return &MockVultr{
		spaces:   map[string]map[string]map[string]any{},
		getCount: map[string]int{},
	}
}

func (m *MockVultr) Start() string {
	mux := http.NewServeMux()
	mux.HandleFunc("/", m.handle)
	m.srv = &http.Server{Handler: mux}
	ln, err := netListen("127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	m.baseURL = "http://" + ln.Addr().String()
	go m.srv.Serve(ln)
	return m.baseURL + "/v2"
}

func (m *MockVultr) Close() {
	if m.srv != nil {
		m.srv.Close()
	}
}

func (m *MockVultr) spaceForLocked(token string) map[string]map[string]any {
	if m.spaces[token] == nil {
		m.spaces[token] = map[string]map[string]any{}
	}
	return m.spaces[token]
}

func (m *MockVultr) handle(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v2")
	bodyBytes, _ := io.ReadAll(r.Body)

	// 公开的连通性探测端点：模拟「从国内探测」。TEST-NET-3 地址一律判定为被墙
	if path == "/probe" {
		ip := r.URL.Query().Get("ip")
		blocked := strings.HasPrefix(ip, "203.0.113.")
		code := 200
		if blocked {
			code = 500
		}
		writeJSON2(w, code, map[string]any{"ok": !blocked, "ip": ip})
		return
	}

	token := ""
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		token = strings.TrimPrefix(auth, "Bearer ")
	}
	if token == "" {
		writeJSON2(w, 401, map[string]string{"error": "Invalid API token."})
		return
	}
	if strings.Contains(token, "BAD") {
		writeJSON2(w, 401, map[string]string{"error": "Invalid API token."})
		return
	}
	// 整个请求处理持锁：mock 是测试替身，并发请求（并行健康检测等）会并发读写账号空间
	m.mu.Lock()
	defer m.mu.Unlock()
	instances := m.spaceForLocked(token)

	// ---- 选项（公开数据，各账号共享）----
	switch path {
	case "/regions":
		writeJSON2(w, 200, paged([]map[string]any{
			{"id": "nrt", "city": "Tokyo", "country": "JP", "continent": "Asia"},
			{"id": "sgp", "city": "Singapore", "country": "SG", "continent": "Asia"},
		}, "regions"))
	case "/plans":
		writeJSON2(w, 200, paged([]map[string]any{
			{"id": "vc2-1c-2gb", "type": "vc2", "vcpu_count": 1, "ram": 2048, "disk": 55, "bandwidth": 2048, "monthly_cost": 12, "locations": []string{"nrt", "sgp"}},
			{"id": "vhf-1c-2gb", "type": "vhf", "vcpu_count": 1, "ram": 2048, "disk": 64, "bandwidth": 2048, "monthly_cost": 12, "locations": []string{"nrt"}},
		}, "plans"))
	case "/os":
		writeJSON2(w, 200, paged([]map[string]any{
			{"id": 1743, "name": "Ubuntu 24.04 x64", "family": "ubuntu", "arch": "x64"},
			{"id": 387, "name": "Ubuntu 22.04 x64", "family": "ubuntu", "arch": "x64"},
		}, "os"))
	case "/ssh-keys":
		writeJSON2(w, 200, paged([]map[string]any{{"id": "ssh-1", "name": "my-key"}}, "ssh_keys"))
	case "/startup-scripts":
		writeJSON2(w, 200, paged([]map[string]any{{"id": "sc-1", "name": "init"}}, "startup_scripts"))
	case "/account":
		poor := strings.Contains(token, "POOR")
		name := "Mock"
		if poor {
			name = "Poor Account"
		}
		balance := -300.0
		if poor {
			balance = 100
		}
		writeJSON2(w, 200, map[string]any{"account": map[string]any{
			"balance": balance, "pending_charges": 0,
			"email": "mock@example.com", "name": name,
		}})
	case "/billing/history":
		// 赠金推算测试：按 token 控制最早 credit/payment 条目
		// POOR → expire_date 30 天前（已过期）；MOCK-A-TOKEN → expire_date 10 天后
		expireOffset := 10 * 24 * time.Hour
		if strings.Contains(token, "POOR") {
			expireOffset = -30 * 24 * time.Hour
		}
		writeJSON2(w, 200, map[string]any{"billing_history": []map[string]any{
			// 真实格式：type=payment、amount 为负、带 expire_date（官方文档未列，实测有）
			{"id": 1, "date": time.Now().AddDate(0, 0, -40).Format(time.RFC3339), "type": "payment", "description": "Account Credit", "amount": -300, "balance": -300, "status": "completed", "expire_date": time.Now().Add(expireOffset).Format("2006-01-02")},
			{"id": 2, "date": time.Now().AddDate(0, 0, -10).Format(time.RFC3339), "type": "invoice", "description": "Invoice #123", "amount": 12, "balance": -312},
		}})
	case "/firewalls":
		if r.Method == "GET" {
			writeJSON2(w, 200, paged([]map[string]any{{"id": "fw-1", "description": "vultr-panel-allow-all"}}, "firewalls"))
		} else {
			writeJSON2(w, 202, map[string]any{"firewall_group": map[string]any{"id": "fw-new"}})
		}
	case "/instances":
		if r.Method == "GET" {
			items := make([]map[string]any, 0, len(instances))
			for _, inst := range instances {
				items = append(items, inst)
			}
			writeJSON2(w, 200, paged(items, "instances"))
		} else if r.Method == "POST" {
			if strings.Contains(token, "NOCREATE") {
				writeJSON2(w, 422, map[string]string{"error": "Unable to create instance"})
				return
			}
			var b map[string]any
			if len(bodyBytes) > 0 {
				json.Unmarshal(bodyBytes, &b)
			}
			inst := m.makeInstance(b, true)
			instances[inst["id"].(string)] = inst
			writeJSON2(w, 202, map[string]any{"instance": inst})
		}
	default:
		// /instances/{id}/bandwidth → 按日流量（字节）
		if strings.HasSuffix(path, "/bandwidth") && r.Method == "GET" {
			id := strings.TrimSuffix(path, "/bandwidth")
			id = strings.TrimPrefix(id, "/instances/")
			if _, exists := instances[id]; !exists {
				writeJSON2(w, 404, map[string]string{"error": "Instance not found"})
				return
			}
			writeJSON2(w, 200, map[string]any{"bandwidth": map[string]any{
				"2026-12-01": map[string]any{"incoming_bytes": 1_000_000, "outgoing_bytes": 2_000_000},
				"2026-12-02": map[string]any{"incoming_bytes": 500_000, "outgoing_bytes": 500_000},
			}})
			return
		}
		// /instances/{id}/user-data → 返回 base64 编码的 user_data
		if strings.HasSuffix(path, "/user-data") && r.Method == "GET" {
			id := strings.TrimSuffix(path, "/user-data")
			id = strings.TrimPrefix(id, "/instances/")
			inst, exists := instances[id]
			if !exists {
				writeJSON2(w, 404, map[string]string{"error": "Instance not found"})
				return
			}
			ud, _ := inst["user_data"].(string)
			writeJSON2(w, 200, map[string]any{"user_data": map[string]any{"data": base64.StdEncoding.EncodeToString([]byte(ud))}})
			return
		}
		// /instances/{id}/(start|halt|reboot) 或 /instances/{id}
		if id, action, ok := matchInstancePath(path); ok {
			inst, exists := instances[id]
			if !exists {
				writeJSON2(w, 404, map[string]string{"error": "Instance not found"})
				return
			}
			switch r.Method {
			case "GET":
				// FLAKY token：每个实例的首次 GET 返回 500，模拟瞬时 API 错误（限流/5xx）
				if strings.Contains(token, "FLAKY") && m.getCount[id] == 0 {
					m.getCount[id]++
					writeJSON2(w, 500, map[string]string{"error": "transient"})
					return
				}
				// 第一次 GET 仍 pending，第二次起转 active：模拟创建后的状态收敛
				m.getCount[id]++
				n := m.getCount[id]
				if n >= 2 && inst["status"] == "pending" {
					inst["status"] = "active"
					inst["power_status"] = "running"
					inst["server_status"] = "ok"
					inst["main_ip"] = "203.0.113." + itoa(10+(m.seq%200))
				}
				cp := mapsClone(inst)
				writeJSON2(w, 200, map[string]any{"instance": cp})
			case "DELETE":
				delete(instances, id)
				w.WriteHeader(204)
			case "POST":
				if action != "" {
					if action == "halt" {
						inst["power_status"] = "stopped"
					} else {
						inst["power_status"] = "running"
					}
				}
				w.WriteHeader(204)
			case "PATCH":
				var b map[string]any
				if len(bodyBytes) > 0 {
					json.Unmarshal(bodyBytes, &b)
				}
				if fid, ok := b["firewall_group_id"].(string); ok {
					inst["firewall_group_id"] = fid
				}
				w.WriteHeader(204)
			}
			return
		}
		writeJSON2(w, 404, map[string]string{"error": "Not found: " + path})
	}
}

func (m *MockVultr) makeInstance(payload map[string]any, pending bool) map[string]any {
	// 调用方（handle）已持 m.mu
	m.seq++
	seq := m.seq

	osID := float64(1743)
	if v, ok := payload["os_id"]; ok {
		if f, ok := v.(float64); ok {
			osID = f
		}
	}
	region, _ := payload["region"].(string)
	if region == "" {
		region = "nrt"
	}
	plan, _ := payload["plan"].(string)
	if plan == "" {
		plan = "vc2-1c-2gb"
	}
	label, _ := payload["label"].(string)
	if label == "" {
		label = "vultr-panel"
	}
	// 自定义密码优先：请求带了 default_password 就用它，否则自动生成
	pw, _ := payload["default_password"].(string)
	if pw == "" {
		pw = "MockPass-" + itoa(seq)
	}
	hostname, _ := payload["hostname"].(string)
	tags, _ := payload["tags"].([]string)
	firewallGroupID, _ := payload["firewall_group_id"].(string)
	enableIPv6, _ := payload["enable_ipv6"].(bool)
	userData, _ := payload["user_data"].(string)
	if userData != "" {
		if decoded, err := base64.StdEncoding.DecodeString(userData); err == nil {
			userData = string(decoded)
		}
	}

	mainIP := "0.0.0.0"
	status := "pending"
	powerStatus := "starting"
	serverStatus := "installing"
	if !pending {
		mainIP = "203.0.113." + itoa(10+seq)
		status = "active"
		powerStatus = "running"
		serverStatus = "ok"
	}
	v6MainIP := ""
	features := []string{}
	if enableIPv6 {
		v6MainIP = "2001:db8::" + itoa(seq)
		features = append(features, "ipv6")
	}
	return map[string]any{
		"id":                "mock-" + itoa(int(time.Now().UnixNano()%1000000)) + "-" + itoa(seq),
		"os":                "Ubuntu 24.04 x64",
		"os_id":             osID,
		"ram":               2048,
		"disk":              55,
		"vcpu_count":        1,
		"allowed_bandwidth": 2048,
		"region":            region,
		"plan":              plan,
		"label":             label,
		"hostname":          hostname,
		"main_ip":           mainIP,
		"v6_main_ip":        v6MainIP,
		"default_password":  pw,
		"date_created":      time.Now().Format(time.RFC3339),
		"status":            status,
		"power_status":      powerStatus,
		"server_status":     serverStatus,
		"tags":              tags,
		"firewall_group_id": firewallGroupID,
		"features":          features,
		"user_data":         userData,
	}
}

func matchInstancePath(path string) (id, action string, ok bool) {
	rest := path
	if rest == "/instances" {
		return "", "", false
	}
	if !strings.HasPrefix(rest, "/instances/") {
		return "", "", false
	}
	rest = strings.TrimPrefix(rest, "/instances/")
	parts := strings.Split(rest, "/")
	if len(parts) == 1 {
		return parts[0], "", true
	}
	if len(parts) == 2 {
		switch parts[1] {
		case "start", "halt", "reboot":
			return parts[0], parts[1], true
		}
	}
	return "", "", false
}

func paged(items []map[string]any, field string) map[string]any {
	return map[string]any{
		field:  items,
		"meta": map[string]any{"total": len(items), "links": map[string]any{"next": "", "prev": ""}},
	}
}

func writeJSON2(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func mapsClone(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
