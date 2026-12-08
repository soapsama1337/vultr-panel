package tests

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MockLinode 是本地 Linode API v4 模拟器（离线测试用，不开真机、不花钱）。
// 按 token 隔离账号空间：
//
//	含 BAD  → 所有请求返回 401（模拟凭证失效）
//	含 POOR → /account 返回欠费余额
type MockLinode struct {
	mu       sync.Mutex
	spaces   map[string]map[int]map[string]any
	disks    map[string]map[int]map[string]any // diskID → disk（含 _instance 归属）
	nextID   map[string]int
	getCount map[int]int
	seq      int
	baseURL  string
	srv      *http.Server
}

func NewMockLinode() *MockLinode {
	return &MockLinode{
		spaces:   map[string]map[int]map[string]any{},
		disks:    map[string]map[int]map[string]any{},
		nextID:   map[string]int{},
		getCount: map[int]int{},
	}
}

func (m *MockLinode) Start() string {
	mux := http.NewServeMux()
	mux.HandleFunc("/", m.handle)
	m.srv = &http.Server{Handler: mux}
	ln, err := netListen("127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	m.baseURL = "http://" + ln.Addr().String()
	go m.srv.Serve(ln)
	return m.baseURL + "/v4"
}

func (m *MockLinode) Close() {
	if m.srv != nil {
		m.srv.Close()
	}
}

func (m *MockLinode) handle(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v4")
	bodyBytes, _ := io.ReadAll(r.Body)

	token := ""
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		token = strings.TrimPrefix(auth, "Bearer ")
	}
	if token == "" {
		writeJSON2(w, 401, map[string]any{"errors": []map[string]any{{"reason": "Invalid Token"}}})
		return
	}
	if strings.Contains(token, "BAD") {
		writeJSON2(w, 401, map[string]any{"errors": []map[string]any{{"reason": "Invalid Token"}}})
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.spaces[token] == nil {
		m.spaces[token] = map[int]map[string]any{}
	}
	if m.disks[token] == nil {
		m.disks[token] = map[int]map[string]any{}
	}
	instances := m.spaces[token]

	switch {
	case path == "/account":
		balance, uninvoiced := 0.0, 0.0
		switch {
		case strings.Contains(token, "POOR"):
			balance = 500
		case strings.Contains(token, "DEBT"):
			balance = 1.42
		case strings.Contains(token, "UNINV"):
			uninvoiced = 1.42
		}
		activePromos := []map[string]any{{
			"summary": "Promo Credit", "credit_remaining": "50.00",
			"expire_dt":    time.Now().AddDate(0, 1, 0).Format("2006-01-02"),
			"service_type": "all",
		}}
		if strings.Contains(token, "NOPROMO") {
			activePromos = nil
		}
		writeJSON2(w, 200, map[string]any{
			"balance": balance, "balance_uninvoiced": uninvoiced,
			"company": "Mock Linode", "email": "mock@example.com",
			"active_promotions": activePromos,
		})
	case path == "/regions":
		writeLinodePage(w, []map[string]any{
			{"id": "us-east", "label": "Newark, NJ", "country": "us", "status": "ok"},
			{"id": "jp-osa", "label": "Osaka, JP", "country": "jp", "status": "ok"},
		})
	case path == "/linode/types":
		writeLinodePage(w, []map[string]any{
			{"id": "g6-nanode-1", "label": "Nanode 1GB", "memory": 1024, "vcpus": 1, "price": map[string]any{"hourly": 0.018, "monthly": 12.0}},
			{"id": "g6-standard-2", "label": "Linode 4GB", "memory": 4096, "vcpus": 2, "price": map[string]any{"hourly": 0.036, "monthly": 24.0}},
		})
	case path == "/images":
		writeLinodePage(w, []map[string]any{
			{"id": "linode/debian12", "label": "Debian 12", "description": "Debian 12"},
			{"id": "linode/ubuntu24.04", "label": "Ubuntu 24.04 LTS", "description": "Ubuntu 24.04"},
		})
	case path == "/networking/firewalls":
		if r.Method == "GET" {
			writeLinodePage(w, []map[string]any{})
		} else {
			writeJSON2(w, 200, map[string]any{"id": 77, "label": "linode-panel-fw-us-east", "status": "enabled", "tags": []string{"linode-panel-allow-all"}})
		}
	case strings.HasPrefix(path, "/networking/firewalls/"):
		// /networking/firewalls/{id}/devices
		if r.Method == "GET" {
			writeLinodePage(w, []map[string]any{})
		} else {
			writeJSON2(w, 200, map[string]any{"id": 1, "entity": map[string]any{"id": 1, "type": "linode"}})
		}
	case path == "/linode/instances":
		switch r.Method {
		case "GET":
			items := make([]map[string]any, 0, len(instances))
			for _, inst := range instances {
				items = append(items, inst)
			}
			writeLinodePage(w, items)
		case "POST":
			var b map[string]any
			if len(bodyBytes) > 0 {
				json.Unmarshal(bodyBytes, &b)
			}
			m.nextID[token]++
			id := m.nextID[token]
			region, _ := b["region"].(string)
			if region == "" {
				region = "us-east"
			}
			typ, _ := b["type"].(string)
			if typ == "" {
				typ = "g6-nanode-1"
			}
			image, _ := b["image"].(string)
			if image == "linode/ghost" {
				// 模拟镜像已被 Linode 下架/删除（发行版退役、私有镜像过期）
				writeJSON2(w, 400, map[string]any{"errors": []map[string]any{{"reason": "image is not valid"}}})
				return
			}
			label, _ := b["label"].(string)
			if label == "" {
				label = "linode-panel"
			}
			inst := map[string]any{
				"id": float64(id), "label": label, "status": "provisioning",
				"region": region, "type": typ, "image": image,
				"ipv4": []string{}, "ipv6": "", "tags": b["tags"],
				"created": time.Now().Format(time.RFC3339), "updated": time.Now().Format(time.RFC3339),
				"specs": map[string]any{"vcpus": 1, "memory": 1024, "disk": 25600, "transfer": 2000, "gpus": 0},
			}
			instances[id] = inst
			m.disks[token][id+100000] = map[string]any{
				"id": float64(id + 100000), "label": "Arch Disk (" + label + ")",
				"size": float64(25600), "status": "ready", "_instance": float64(id),
			}
			writeJSON2(w, 200, inst)
		}
	case strings.HasSuffix(path, "/disks") && strings.HasPrefix(path, "/linode/instances/"):
		instID, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(path, "/linode/instances/"), "/disks"))
		items := []map[string]any{}
		for _, d := range m.disks[token] {
			if int(d["_instance"].(float64)) == instID {
				items = append(items, d)
			}
		}
		if strings.Contains(token, "GHOSTDISK") {
			// 模拟「列表里有、删的时候已不存在」的幽灵磁盘（并发删除/已清理）
			items = append(items, map[string]any{"id": float64(999999), "label": "Ghost Disk", "size": float64(1024), "status": "ready"})
		}
		writeLinodePage(w, items)
	case strings.HasPrefix(path, "/linode/disks/"):
		if r.Method != http.MethodDelete {
			writeJSON2(w, 405, map[string]any{"errors": []map[string]any{{"reason": "method not allowed"}}})
			return
		}
		did, _ := strconv.Atoi(strings.TrimPrefix(path, "/linode/disks/"))
		if _, ok := m.disks[token][did]; !ok {
			writeJSON2(w, 404, map[string]any{"errors": []map[string]any{{"reason": "Not found"}}})
			return
		}
		delete(m.disks[token], did)
		writeJSON2(w, 200, map[string]any{})
	case strings.HasPrefix(path, "/linode/instances/"):
		rest := strings.TrimPrefix(path, "/linode/instances/")
		parts := strings.Split(rest, "/")
		id, _ := strconv.Atoi(parts[0])
		inst, ok := instances[id]
		if !ok {
			writeJSON2(w, 404, map[string]any{"errors": []map[string]any{{"reason": "Not found"}}})
			return
		}
		if len(parts) == 1 {
			switch r.Method {
			case "GET":
				m.getCount[id]++
				if m.getCount[id] >= 2 && inst["status"] == "provisioning" {
					inst["status"] = "running"
					inst["ipv4"] = []string{"198.51.100." + strconv.Itoa(10+m.seq%200)}
				}
				writeJSON2(w, 200, inst)
			case "DELETE":
				delete(instances, id)
				writeJSON2(w, 200, map[string]any{})
			}
			return
		}
		action := parts[1]
		switch action {
		case "boot", "shutdown", "reboot":
			if action == "shutdown" {
				inst["status"] = "offline"
			} else {
				inst["status"] = "running"
				if ips, _ := inst["ipv4"].([]string); len(ips) == 0 {
					m.seq++
					inst["ipv4"] = []string{"198.51.100." + strconv.Itoa(10+m.seq%200)}
				}
			}
			writeJSON2(w, 200, map[string]any{})
		case "lish":
			writeJSON2(w, 200, map[string]any{
				"weblish_url":  "wss://lish.example.com/websocket/lish/token",
				"ws_protocols": []string{"binary"},
			})
		case "transfer":
			writeJSON2(w, 200, map[string]any{
				"used": float64(234567), "quota": float64(2000), "billable": float64(0),
			})
		default:
			writeJSON2(w, 404, map[string]any{"errors": []map[string]any{{"reason": "Not found"}}})
		}
	default:
		writeJSON2(w, 404, map[string]any{"errors": []map[string]any{{"reason": "Not found: " + path}}})
	}
}

func writeLinodePage(w http.ResponseWriter, items []map[string]any) {
	writeJSON2(w, 200, map[string]any{"data": items, "page": 1, "pages": 1, "results": len(items)})
}
