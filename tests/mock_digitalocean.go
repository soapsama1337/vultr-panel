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

// doImages 是镜像表：slug → 可读名。真实 API 的 name 与 slug 不同，
// 面板创建/重建必须用 slug。
var doImages = map[string]string{
	"ubuntu-24-04-x64": "Ubuntu 24.04 (LTS) x64",
	"debian-12-x64":    "Debian 12 x64",
}

// MockDigitalOcean 是本地 DigitalOcean API v2 模拟器（离线测试用）。
// token 含 BAD → 401。
type MockDigitalOcean struct {
	mu       sync.Mutex
	spaces   map[string]map[int]map[string]any
	nextID   map[string]int
	getCount map[int]int
	baseURL  string
	srv      *http.Server
}

func NewMockDigitalOcean() *MockDigitalOcean {
	return &MockDigitalOcean{
		spaces:   map[string]map[int]map[string]any{},
		nextID:   map[string]int{},
		getCount: map[int]int{},
	}
}

func (m *MockDigitalOcean) Start() string {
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

func (m *MockDigitalOcean) Close() {
	if m.srv != nil {
		m.srv.Close()
	}
}

func (m *MockDigitalOcean) handle(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/v2")
	bodyBytes, _ := io.ReadAll(r.Body)

	token := ""
	if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "Bearer ") {
		token = strings.TrimPrefix(auth, "Bearer ")
	}
	if token == "" || strings.Contains(token, "BAD") {
		writeJSON2(w, 401, map[string]any{"id": "unauthorized", "message": "Unable to authenticate you"})
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.spaces[token] == nil {
		m.spaces[token] = map[int]map[string]any{}
	}
	droplets := m.spaces[token]

	switch {
	case path == "/account":
		writeJSON2(w, 200, map[string]any{"account": map[string]any{
			"email": "mock@example.com", "status": "active", "droplet_limit": 25, "name": "Mock DO",
		}})
	case path == "/regions":
		writeDOPage(w, "regions", []map[string]any{
			{"slug": "nyc3", "name": "New York 3", "country": "US"},
			{"slug": "sgp1", "name": "Singapore 1", "country": "SG"},
		})
	case path == "/sizes":
		writeDOPage(w, "sizes", []map[string]any{
			{"slug": "s-1vcpu-1gb", "vcpus": 1, "memory": 1024, "disk": 25, "price_monthly": 6.0, "regions": []string{"nyc3", "sgp1"}},
			{"slug": "s-2vcpu-4gb", "vcpus": 2, "memory": 4096, "disk": 80, "price_monthly": 24.0, "regions": []string{"nyc3"}},
		})
	case path == "/images":
		writeDOPage(w, "images", []map[string]any{
			{"slug": "ubuntu-24-04-x64", "name": doImages["ubuntu-24-04-x64"], "distribution": "Ubuntu"},
			{"slug": "debian-12-x64", "name": doImages["debian-12-x64"], "distribution": "Debian"},
		})
	case path == "/account/keys":
		writeDOPage(w, "ssh_keys", []map[string]any{{"id": 11, "name": "mock-key"}})
	case path == "/monitoring/metrics/droplet/bandwidth":
		// 单位 Mbps；60 秒一个采样点，两个区间 → 积分结果确定可断言
		direction := r.URL.Query().Get("direction")
		value := "0.008"
		if direction == "outbound" {
			value = "0.016"
		}
		writeJSON2(w, 200, map[string]any{"status": "success", "data": map[string]any{
			"resultType": "matrix",
			"result": []any{map[string]any{
				"metric": map[string]any{"direction": direction, "host_id": r.URL.Query().Get("host_id"), "interface": "public"},
				"values": []any{
					[]any{float64(1000), value},
					[]any{float64(1060), value},
					[]any{float64(1120), value},
				},
			}},
		}})
	case path == "/droplets":
		switch r.Method {
		case "GET":
			items := make([]map[string]any, 0, len(droplets))
			for _, d := range droplets {
				items = append(items, d)
			}
			writeDOPage(w, "droplets", items)
		case "POST":
			var b map[string]any
			if len(bodyBytes) > 0 {
				json.Unmarshal(bodyBytes, &b)
			}
			m.nextID[token]++
			id := m.nextID[token]
			name, _ := b["name"].(string)
			region, _ := b["region"].(string)
			size, _ := b["size"].(string)
			image, _ := b["image"].(string)
			imgName, ok := doImages[image]
			if !ok {
				// 与真实 API 一致：只接受镜像 slug，可读名或未知值一律 422
				writeJSON2(w, 422, map[string]any{"id": "unprocessable_entity", "message": "You specified an invalid image for Droplet creation."})
				return
			}
			d := map[string]any{
				"id": float64(id), "name": name, "status": "new",
				"region": map[string]any{"slug": region}, "size_slug": size,
				"image":    map[string]any{"slug": image, "name": imgName},
				"networks": map[string]any{"v4": []any{}, "v6": []any{}},
				"vcpus":    float64(1), "memory": float64(1024), "disk": float64(25),
				"tags": b["tags"], "created_at": time.Now().Format(time.RFC3339),
			}
			droplets[id] = d
			writeJSON2(w, 202, map[string]any{"droplet": d})
		}
	case strings.HasPrefix(path, "/droplets/"):
		rest := strings.TrimPrefix(path, "/droplets/")
		parts := strings.Split(rest, "/")
		id, _ := strconv.Atoi(parts[0])
		d, ok := droplets[id]
		if !ok {
			writeJSON2(w, 404, map[string]any{"id": "not_found", "message": "The resource you requested could not be found."})
			return
		}
		if len(parts) == 1 {
			switch r.Method {
			case "GET":
				m.getCount[id]++
				if m.getCount[id] >= 2 && d["status"] == "new" {
					d["status"] = "active"
					d["networks"] = map[string]any{
						"v4": []any{map[string]any{"ip_address": "192.0.2." + strconv.Itoa(10+id%200), "type": "public"}},
					}
				}
				writeJSON2(w, 200, map[string]any{"droplet": d})
			case "DELETE":
				delete(droplets, id)
				w.WriteHeader(204)
			}
			return
		}
		if parts[1] == "actions" {
			if len(parts) == 2 && r.Method == "POST" {
				writeJSON2(w, 201, map[string]any{"action": map[string]any{"id": 1, "status": "in-progress"}})
				return
			}
			// GET /droplets/{id}/actions/{aid}
			writeJSON2(w, 200, map[string]any{"action": map[string]any{"id": 1, "status": "completed"}})
			return
		}
		writeJSON2(w, 404, map[string]any{"id": "not_found", "message": "not found"})
	default:
		writeJSON2(w, 404, map[string]any{"id": "not_found", "message": "not found: " + path})
	}
}

func writeDOPage(w http.ResponseWriter, field string, items []map[string]any) {
	writeJSON2(w, 200, map[string]any{
		field:   items,
		"meta":  map[string]any{"total": len(items)},
		"links": map[string]any{},
	})
}
