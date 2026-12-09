// 命令 panel 是多云开机面板入口：单进程 Web 服务，前端内嵌进二进制。
//
// 运行：go run ./cmd/panel（或编译后 ./panel）
// 环境变量见 Config 与 README。
package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"vultr-panel/internal/server"
	"vultr-panel/internal/store"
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
		bind      = flag.String("bind", envOr("PANEL_BIND", "127.0.0.1"), "监听地址（对外暴露必须挂反向代理 + TLS）")
		port      = flag.Int("port", envInt("PANEL_PORT", 8787), "监听端口")
		state     = flag.String("state", envOr("PANEL_STATE", "data/state.json"), "状态文件路径（0600）")
		sshPort   = flag.Int("ssh-port", envInt("PANEL_SSH_PORT", 22), "生成 SSH 命令与端口探测的端口")
		vultrAPI  = flag.String("vultr-api", envOr("VULTR_API_BASE", "https://api.vultr.com/v2"), "Vultr API 地址")
		linodeAPI = flag.String("linode-api", envOr("LINODE_API_BASE", "https://api.linode.com/v4"), "Linode API 地址")
		doAPI     = flag.String("digitalocean-api", envOr("DIGITALOCEAN_API_BASE", "https://api.digitalocean.com/v2"), "DigitalOcean API 地址")
		awsAPI    = flag.String("aws-api", envOr("AWS_API_BASE", ""), "AWS API 地址覆盖（空=官方按服务/region 域名，测试可指向 mock）")
		secret    = flag.String("secret", envOr("PANEL_SECRET_KEY", os.Getenv("VULTR_PANEL_SECRET_KEY")), "加密主密钥（默认自动生成 <state>.key）")
	)
	flag.Parse()

	statePath := *state
	secretPath := strings.TrimSuffix(statePath, ".json") + ".key"

	st, err := store.Open(statePath, secretPath, *secret)
	if err != nil {
		log.Fatalf("初始化状态失败: %v", err)
	}

	srv, err := server.New(server.Config{
		Bind:       *bind,
		Port:       *port,
		StatePath:  statePath,
		SecretPath: secretPath,
		Secret:     *secret,
		SSHPort:    *sshPort,
		ProviderAPIBase: map[string]string{
			"vultr":        *vultrAPI,
			"linode":       *linodeAPI,
			"digitalocean": *doAPI,
			"aws":          *awsAPI,
		},
		MonitorTickMs: envInt("PANEL_MONITOR_TICK", 60000),
		SelfHealProbe: os.Getenv("PANEL_SELF_HEAL_PROBE"),
	}, st)
	if err != nil {
		log.Fatalf("初始化服务失败: %v", err)
	}

	httpSrv := &http.Server{
		Addr:    fmt.Sprintf("%s:%d", *bind, *port),
		Handler: srv.Router(),
		// 超时保护：无超时时慢客户端可无限占用连接（slowloris），
		// 拖垮单进程面板。故意不设 WriteTimeout：账号组 check 接口会同步
		// 等替换任务完成（最长约 12 分钟），写超时会把它掐断。
		// 慢速发送请求头由 ReadHeaderTimeout 兜住。
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// 后台监测：被墙自愈 + 账号组替换。设 PANEL_MONITOR=0 可关闭（调试用）
	if os.Getenv("PANEL_MONITOR") != "0" {
		tickMs := envInt("PANEL_MONITOR_TICK", 60000)
		guardMs := envInt("PANEL_INSTANCE_TICK", 60000)
		srv.StartMonitor(tickMs, guardMs)
		log.Printf("后台监测已启动（被墙自愈 / 账号替换，tick=%dms）", tickMs)
		if os.Getenv("PANEL_SELF_HEAL_PROBE") == "" {
			log.Print("自愈探测方式：国内 ipcheck API（api.24kplus.com/ipcheck）。要改用其它探测接口，设置 PANEL_SELF_HEAL_PROBE（支持 {ip} {port} {ts} 占位）")
		}
	}

	go func() {
		log.Printf("panel 已启动: http://%s:%d", *bind, *port)
		log.Printf("云厂商 API: Vultr=%s Linode=%s DigitalOcean=%s AWS=%s", *vultrAPI, *linodeAPI, *doAPI, *awsAPI)
		log.Printf("状态文件: %s", statePath)
		if st.InitialAdminPassword() != "" {
			log.Printf("初始管理员账号：admin / 密码：%s（请尽快登录修改）", st.InitialAdminPassword())
		}
		log.Print("提示：Vultr 后台 Account → API → Access Control 需放行本面板服务器出口 IP")
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP 服务退出: %v", err)
		}
	}()

	// 优雅关闭
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	log.Print("正在关闭…")
	_ = httpSrv.Close()
}
