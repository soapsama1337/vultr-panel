// 命令 probe-agent 是国内探测机：从大陆视角对目标 IP:port 做 TCP 握手。
//
// 部署在一台中国大陆的机器上运行，面板通过 PANEL_SELF_HEAL_PROBE 调用它：
//
//	GET http://<国内机>:<端口>/probe?ip=<Vultr实例IP>&port=22&token=<TOKEN>
//	200 + {"ok":true}   = TCP 握手成功，大陆可访问
//	503 + {"ok":false}  = 握手失败，判定疑似被墙
//
// 用法：
//
//	go run ./cmd/probe-agent --port 8788 --token YOUR_SECRET
//	必须设 token，否则拒绝启动。建议 systemd 常驻 + 防火墙只放行面板服务器 IP。
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"vultr-panel/internal/probe"
)

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func main() {
	var (
		port    = flag.Int("port", envInt("PROBE_PORT", 8788), "监听端口")
		token   = flag.String("token", envOr("PROBE_TOKEN", ""), "访问密钥（必须设置）")
		timeout = flag.Int("timeout", envInt("PROBE_TIMEOUT", 5000), "TCP 握手超时（毫秒）")
		bind    = flag.String("bind", envOr("PROBE_BIND", "0.0.0.0"), "监听地址")
	)
	flag.Parse()

	if *token == "" {
		log.Fatal("必须设置 token：--token YOUR_SECRET 或环境变量 PROBE_TOKEN")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /probe", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")

		ip := strings.TrimSpace(r.URL.Query().Get("ip"))
		portStr := r.URL.Query().Get("port")
		if r.URL.Query().Get("token") != *token {
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid token"})
			return
		}
		portNum, err := strconv.Atoi(portStr)
		if err != nil || portNum < 1 || portNum > 65535 || ip == "" {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid ip or port"})
			return
		}

		ok, _ := probe.ProbeTcp(ip, portNum, time.Duration(*timeout)*time.Millisecond)
		// HTTP 2xx = 连通，其余 = 不通；面板 ProbeHttp 只认 2xx/3xx
		if ok {
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": ok, "ip": ip, "port": portNum, "at": time.Now().UnixMilli()})
	})

	addr := fmt.Sprintf("%s:%d", *bind, *port)
	log.Printf("probe-agent 已启动: http://%s/probe  timeout=%dms", addr, *timeout)
	log.Printf("面板 PANEL_SELF_HEAL_PROBE 示例: http://<国内机IP>:%d/probe?token=%s&ip={ip}&port={port}", *port, *token)
	log.Fatal(http.ListenAndServe(addr, mux))
}
