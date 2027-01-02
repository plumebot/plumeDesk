package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/acme/autocert"
	"plumedesk/internal/server"
	"plumedesk/web"
)

// Version is injected at build time via -ldflags "-X main.Version=...".
var Version = "dev"

func resolveDefaultConfigPath() string {
	if envCfg := strings.TrimSpace(os.Getenv("PLUME_CONFIG")); envCfg != "" {
		return envCfg
	}
	if fi, err := os.Stat("/data"); err == nil && fi.IsDir() {
		return "/data/config.json"
	}
	return "./data/config.json"
}

func printCLIUsage() {
	fmt.Printf(`PlumeDesk Server (%s)

用法:
  plumedesk update [参数]      一键更新服务端（默认开启国内 GitHub 加速）
  plumedesk version            查看当前服务端版本与平台
  plumedesk help               显示此帮助信息
  plume-server [服务参数]      启动信令与 TURN 服务端

常用更新示例:
  sudo plumedesk update                 # 默认从稳定版一键更新（自动国内加速 + 重启 systemd 服务）
  sudo plumedesk update -channel main   # 更新到 main 分支最新构建
  plumedesk update -check               # 仅检查是否有新版本，不执行替换
  sudo plumedesk update -no-cn          # 关闭国内加速，直连 GitHub
  sudo plumedesk update -mirror URL     # 使用自定义 HTTPS 加速前缀
  sudo plumedesk update -force          # 强制重新下载并覆盖当前版本
  sudo plumedesk update -service NAME   # 指定要重启的 systemd 服务名（默认 plume-server）
`, Version)
}

func runUpdateCommand(args []string) {
	fs := flag.NewFlagSet("update", flag.ExitOnError)
	channel := fs.String("channel", "stable", "更新通道: stable | main")
	checkOnly := fs.Bool("check", false, "仅检查新版本，不执行下载替换")
	force := fs.Bool("force", false, "强制重新下载并覆盖当前版本")
	noCN := fs.Bool("no-cn", false, "关闭国内 GitHub 加速，直连下载")
	mirror := fs.String("mirror", "", "自定义 HTTPS 国内加速前缀（如 https://gh-proxy.com/）")
	defaultRepo := strings.TrimSpace(os.Getenv("PLUME_UPDATE_REPO"))
	if defaultRepo == "" {
		defaultRepo = server.DefaultUpdateRepo
	}
	repo := fs.String("repo", defaultRepo, "GitHub 仓库（owner/repo）")
	serviceName := fs.String("service", "plume-server", "需要自动重启的 systemd 服务名")
	noRestart := fs.Bool("no-restart", false, "仅更新二进制文件，不自动重启服务")
	target := fs.String("target", "", "目标二进制路径（留空自动解析当前运行文件）")
	_ = fs.Parse(args)

	if _, err := server.RunSelfUpdate(server.UpdateOptions{
		Repo:           *repo,
		Channel:        *channel,
		CNAccel:        !*noCN,
		CustomMirror:   *mirror,
		CurrentVersion: Version,
		TargetPath:     *target,
		CheckOnly:      *checkOnly,
		Force:          *force,
		ServiceName:    *serviceName,
		NoRestart:      *noRestart,
		Out:            os.Stdout,
	}); err != nil {
		fmt.Fprintf(os.Stderr, "[update] 更新失败: %v\n", err)
		os.Exit(1)
	}
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "update":
			runUpdateCommand(os.Args[2:])
			return
		case "version", "-version", "--version":
			exe, _ := os.Executable()
			fmt.Printf("PlumeDesk Server %s (%s/%s)\n", Version, runtime.GOOS, runtime.GOARCH)
			if exe != "" {
				fmt.Printf("Executable: %s\n", exe)
			}
			return
		case "help":
			printCLIUsage()
			return
		}
	}

	configPath := flag.String("config", "", "Path to JSON config file (auto-initializes zero-config file when omitted)")
	listen := flag.String("listen", ":8443", "HTTP/HTTPS listen address")
	serverName := flag.String("server-name", "", "Display name for this server (or PLUME_SERVER_NAME env)")
	password := flag.String("password", "", "Access password (or PLUME_PASSWORD env)")
	passwordHash := flag.String("password-hash", "", "Bcrypt password hash (overrides plaintext password)")
	hostToken := flag.String("host-token", "", "Optional separate token for host agents (or PLUME_HOST_TOKEN env)")
	hostTokenHash := flag.String("host-token-hash", "", "Optional bcrypt hash for host agent token (overrides host-token)")
	totpSecret := flag.String("totp-secret", "", "Optional RFC 6238 Base32 TOTP secret for client 2FA")
	auditLog := flag.String("audit-log", "", "Optional path to append structured JSON audit logs")
	tlsMode := flag.String("tls-mode", "off", "TLS mode: off | selfsigned | autocert")
	domain := flag.String("domain", "", "Domain for autocert mode")
	certDir := flag.String("cert-dir", "./certs", "Cache directory for autocert certificates")
	enableWeb := flag.Bool("enable-web", false, "Serve embedded Web/PWA frontend on / (default false: API/WS only)")
	turnPort := flag.Int("turn-port", 3478, "Embedded STUN/TURN UDP+TCP port")
	turnMinPort := flag.Int("turn-min-port", server.DefaultTURNMinPort, "Embedded TURN UDP relay min port")
	turnMaxPort := flag.Int("turn-max-port", server.DefaultTURNMaxPort, "Embedded TURN UDP relay max port")
	turnPublicIP := flag.String("turn-public-ip", "", "Public IP to enable embedded TURN relay server")
	turnSecret := flag.String("turn-secret", "", "HMAC secret for TURN credentials (auto-generated if empty)")
	trustedProxyIP := flag.String("trusted-proxy-ip", "", "Comma-separated trusted reverse proxy IPs or CIDRs (e.g. 127.0.0.1,10.0.0.0/8)")
	hashPwTool := flag.String("hash-password", "", "Print bcrypt hash for the given password and exit")
	genTOTP := flag.Bool("gen-totp", false, "Generate a random TOTP secret and otpauth URI and exit")
	flag.Parse()

	if *hashPwTool != "" {
		h, err := server.HashPassword(*hashPwTool)
		if err != nil {
			log.Fatalf("[server] hash password failed: %v", err)
		}
		fmt.Println(h)
		return
	}
	if *genTOTP {
		sec, err := server.GenerateTOTPSecret()
		if err != nil {
			log.Fatalf("[server] gen totp failed: %v", err)
		}
		fmt.Printf("totp_secret: %s\n", sec)
		fmt.Printf("otpauth_uri: %s\n", server.BuildTOTPAuthURI("PlumeDesk", "admin", sec))
		return
	}

	explicit := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })

	// Zero-config mode: automatically pick a config file when no password was explicitly supplied.
	envPW := os.Getenv("PLUME_PASSWORD")
	if *configPath == "" {
		if envCfg := strings.TrimSpace(os.Getenv("PLUME_CONFIG")); envCfg != "" {
			*configPath = envCfg
		} else if !explicit["password"] && !explicit["password-hash"] && envPW == "" {
			*configPath = resolveDefaultConfigPath()
		}
	}

	var fileCfg server.FileConfig
	if *configPath != "" {
		var created bool
		var err error
		fileCfg, created, err = server.EnsureZeroConfig(*configPath)
		if err != nil {
			log.Fatalf("[server] init/load config failed: %v", err)
		}
		if created {
			log.Printf("[server] 已自动初始化零配置文件: %s", *configPath)
			log.Printf("[server] 初始默认密码为: %s （请通过客户端连接登录后立即修改密码，并可选择开启二次验证 2FA）", server.DefaultInitialPassword)
		}
		if !explicit["listen"] && fileCfg.Listen != "" {
			*listen = fileCfg.Listen
		}
		if !explicit["server-name"] && fileCfg.ServerName != "" {
			*serverName = fileCfg.ServerName
		}
		if !explicit["password"] && fileCfg.Password != "" {
			*password = fileCfg.Password
		}
		if !explicit["password-hash"] && fileCfg.PasswordHash != "" {
			*passwordHash = fileCfg.PasswordHash
		}
		if !explicit["host-token"] && fileCfg.HostToken != "" {
			*hostToken = fileCfg.HostToken
		}
		if !explicit["host-token-hash"] && fileCfg.HostTokenHash != "" {
			*hostTokenHash = fileCfg.HostTokenHash
		}
		if !explicit["totp-secret"] && fileCfg.TOTPSecret != "" {
			*totpSecret = fileCfg.TOTPSecret
		}
		if !explicit["audit-log"] && fileCfg.AuditLog != "" {
			*auditLog = fileCfg.AuditLog
		}
		if !explicit["tls-mode"] && fileCfg.TLSMode != "" {
			*tlsMode = fileCfg.TLSMode
		}
		if !explicit["domain"] && fileCfg.Domain != "" {
			*domain = fileCfg.Domain
		}
		if !explicit["cert-dir"] && fileCfg.CertDir != "" {
			*certDir = fileCfg.CertDir
		}
		if !explicit["enable-web"] && fileCfg.EnableWeb {
			*enableWeb = true
		}
		if !explicit["turn-port"] && fileCfg.TURNPort > 0 {
			*turnPort = fileCfg.TURNPort
		}
		if !explicit["turn-min-port"] && fileCfg.TURNMinPort != 0 {
			*turnMinPort = fileCfg.TURNMinPort
		}
		if !explicit["turn-max-port"] && fileCfg.TURNMaxPort != 0 {
			*turnMaxPort = fileCfg.TURNMaxPort
		}
		if !explicit["turn-public-ip"] && fileCfg.TURNPublicIP != "" {
			*turnPublicIP = fileCfg.TURNPublicIP
		}
		if !explicit["turn-secret"] && fileCfg.TURNSecret != "" {
			*turnSecret = fileCfg.TURNSecret
		}
	}

	// Environment variable overrides (convenient for Docker Compose).
	if !explicit["listen"] {
		if v := strings.TrimSpace(os.Getenv("PLUME_LISTEN")); v != "" {
			*listen = v
		}
	}
	if !explicit["server-name"] {
		if v := strings.TrimSpace(os.Getenv("PLUME_SERVER_NAME")); v != "" {
			*serverName = v
		}
	}
	if !explicit["tls-mode"] {
		if v := strings.TrimSpace(os.Getenv("PLUME_TLS_MODE")); v != "" {
			*tlsMode = v
		}
	}
	if !explicit["domain"] {
		if v := strings.TrimSpace(os.Getenv("PLUME_DOMAIN")); v != "" {
			*domain = v
		}
	}
	if !explicit["enable-web"] {
		switch strings.ToLower(strings.TrimSpace(os.Getenv("PLUME_ENABLE_WEB"))) {
		case "1", "true", "yes":
			*enableWeb = true
		case "0", "false", "no":
			*enableWeb = false
		}
	}
	if !explicit["turn-public-ip"] {
		if v := strings.TrimSpace(os.Getenv("PLUME_TURN_PUBLIC_IP")); v != "" {
			*turnPublicIP = v
		}
	}
	if !explicit["turn-port"] {
		if v := strings.TrimSpace(os.Getenv("PLUME_TURN_PORT")); v != "" {
			if p, err := strconv.Atoi(v); err == nil && p > 0 {
				*turnPort = p
			}
		}
	}

	var trustedProxyIPs []string
	if explicit["trusted-proxy-ip"] {
		for _, part := range strings.Split(*trustedProxyIP, ",") {
			if s := strings.TrimSpace(part); s != "" {
				trustedProxyIPs = append(trustedProxyIPs, s)
			}
		}
	} else if len(fileCfg.TrustedProxyIPs) > 0 {
		trustedProxyIPs = append(trustedProxyIPs, fileCfg.TrustedProxyIPs...)
	} else if *trustedProxyIP != "" {
		for _, part := range strings.Split(*trustedProxyIP, ",") {
			if s := strings.TrimSpace(part); s != "" {
				trustedProxyIPs = append(trustedProxyIPs, s)
			}
		}
	}
	if _, err := server.ParseTrustedProxies(trustedProxyIPs); err != nil {
		log.Fatalf("[server] invalid trusted proxy ip config: %v", err)
	}
	if err := server.ValidateTURNPortRange(*turnMinPort, *turnMaxPort); err != nil {
		log.Fatalf("[server] %v", err)
	}

	pw := *password
	switch {
	case explicit["password-hash"]:
		pw = ""
		fileCfg.MustChangePassword = false
	case explicit["password"]:
		*passwordHash = ""
		fileCfg.MustChangePassword = false
	case envPW != "":
		pw = envPW
		*passwordHash = ""
		fileCfg.MustChangePassword = false
	}
	if pw == "" && *passwordHash == "" {
		var herr error
		*passwordHash, herr = server.HashPassword(server.DefaultInitialPassword)
		if herr != nil {
			log.Fatalf("[server] hash default password failed: %v", herr)
		}
		fileCfg.MustChangePassword = true
		log.Printf("[server] WARNING: 未配置访问密码，使用默认初始密码 %s（首次登录强制修改）", server.DefaultInitialPassword)
	}

	envHT := os.Getenv("PLUME_HOST_TOKEN")
	ht := *hostToken
	switch {
	case explicit["host-token-hash"]:
		ht = ""
	case explicit["host-token"]:
		*hostTokenHash = ""
	case envHT != "":
		ht = envHT
		*hostTokenHash = ""
	}

	audit, err := server.NewAuditLogger(*auditLog)
	if err != nil {
		log.Fatalf("[server] open audit log failed: %v", err)
	}
	defer func() { _ = audit.Close() }()

	rl := server.NewLoginRateLimiter(
		fileCfg.RateLimit.MaxFailures,
		time.Duration(fileCfg.RateLimit.BanSeconds)*time.Second,
	)

	secret := *turnSecret
	if secret == "" {
		var b [16]byte
		_, _ = rand.Read(b[:])
		secret = hex.EncodeToString(b[:])
	}

	var turnMu sync.Mutex
	var turnSrv *server.TURNServer
	var activeTurnIP string
	var hub *server.Hub
	reloadTURN := func(publicIP string) error {
		turnMu.Lock()
		defer turnMu.Unlock()
		newIP := strings.TrimSpace(publicIP)
		prevIP := activeTurnIP
		if turnSrv != nil {
			_ = turnSrv.Close()
			turnSrv = nil
		}
		if newIP == "" {
			activeTurnIP = ""
			log.Printf("[server] embedded TURN disabled")
			return nil
		}
		srv, terr := server.StartTURN(newIP, *turnPort, *turnMinPort, *turnMaxPort, "plumedesk", secret)
		if terr != nil {
			if prevIP != "" && prevIP != newIP {
				if rbSrv, rbErr := server.StartTURN(prevIP, *turnPort, *turnMinPort, *turnMaxPort, "plumedesk", secret); rbErr == nil {
					turnSrv = rbSrv
					activeTurnIP = prevIP
					log.Printf("[server] TURN reload to %s failed (%v); rolled back to %s", newIP, terr, prevIP)
					return terr
				} else {
					activeTurnIP = ""
					if hub != nil {
						hub.ClearTURNIP()
					}
					log.Printf("[server] TURN reload to %s failed (%v) and rollback to %s failed (%v)", newIP, terr, prevIP, rbErr)
					return fmt.Errorf("%w: new=%v rollback=%v", server.ErrTURNReloadRollbackFailed, terr, rbErr)
				}
			}
			activeTurnIP = ""
			if hub != nil {
				hub.ClearTURNIP()
			}
			return terr
		}
		turnSrv = srv
		activeTurnIP = newIP
		return nil
	}
	if *turnPublicIP != "" {
		if terr := reloadTURN(*turnPublicIP); terr != nil {
			log.Fatalf("[server] failed to start embedded TURN: %v", terr)
		}
	} else {
		log.Printf("[server] embedded TURN disabled (pass -turn-public-ip <IP> or configure in client settings)")
	}
	defer func() {
		turnMu.Lock()
		if turnSrv != nil {
			_ = turnSrv.Close()
		}
		turnMu.Unlock()
	}()

	var cfgSaveMu sync.Mutex
	var onDevicesChange func([]server.KnownDevice)
	var onConfigChangeErr func(func(*server.FileConfig)) error
	if *configPath != "" {
		cfgPath := *configPath
		onConfigChangeErr = func(mutator func(*server.FileConfig)) error {
			cfgSaveMu.Lock()
			defer cfgSaveMu.Unlock()
			next := fileCfg
			mutator(&next)
			if err := server.SaveFileConfig(cfgPath, next); err != nil {
				log.Printf("[server] save config failed: %v", err)
				return err
			}
			fileCfg = next
			return nil
		}
		onDevicesChange = func(devs []server.KnownDevice) {
			_ = onConfigChangeErr(func(fc *server.FileConfig) {
				fc.Devices = devs
			})
		}
	}

	hub = server.NewHub(server.Config{
		ServerName:         *serverName,
		AccountName:        fileCfg.AccountName,
		Version:            Version,
		TLSMode:            *tlsMode,
		Password:           pw,
		PasswordHash:       *passwordHash,
		MustChangePassword: fileCfg.MustChangePassword,
		SessionSecret:      fileCfg.SessionSecret,
		TokenGen:           fileCfg.TokenGen,
		HostToken:          ht,
		HostTokenHash:      *hostTokenHash,
		AllowedOrigins:     fileCfg.AllowedOrigins,
		TrustedProxyIPs:    trustedProxyIPs,
		TOTPSecret:         *totpSecret,
		TOTPRecoveryHashes: fileCfg.TOTPRecoveryHashes,
		TURNIP:             *turnPublicIP,
		TURNPort:           *turnPort,
		TURNSecret:         secret,
		RateLimiter:        rl,
		Audit:              audit,
		KnownDevices:       fileCfg.Devices,
		OnDevicesChange:    onDevicesChange,
		OnConfigChangeErr:  onConfigChangeErr,
	})

	mux := http.NewServeMux()
	mux.HandleFunc("/ws", hub.ServeWS)
	hub.RegisterAPI(mux, server.APIOptions{
		OnTURNUpdate: reloadTURN,
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	if *enableWeb {
		subFS, err := web.StaticFS()
		if err != nil {
			log.Fatalf("[server] embedded web fs error: %v", err)
		}
		fileServer := http.FileServer(http.FS(subFS))
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			clean := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
			if clean == "" || clean == "." {
				fileServer.ServeHTTP(w, r)
				return
			}
			if fi, statErr := fs.Stat(subFS, clean); statErr == nil && !fi.IsDir() {
				fileServer.ServeHTTP(w, r)
				return
			}
			// SPA fallback for client routes.
			if !strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/ws" {
				r.URL.Path = "/"
				fileServer.ServeHTTP(w, r)
				return
			}
			http.NotFound(w, r)
		})
		log.Printf("[server] Web UI enabled on /")
	} else {
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"web_ui_disabled","message":"Web UI is disabled; connect with PlumeDesk Android or PC client."}`))
		})
		log.Printf("[server] Web UI disabled (API/WS only; pass -enable-web or PLUME_ENABLE_WEB=true to enable)")
	}

	srv := &http.Server{
		Addr:              *listen,
		Handler:           server.SecurityHeadersMiddleware(mux),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	shutdownDone := make(chan struct{})
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		signal.Stop(sigCh)
		log.Printf("[server] shutting down...")
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if serr := srv.Shutdown(ctx); serr != nil {
			log.Printf("[server] graceful shutdown error: %v", serr)
			_ = srv.Close()
		}
		close(shutdownDone)
	}()

	switch *tlsMode {
	case "off":
		log.Printf("[server] PlumeDesk %s listening on http://%s (TLS off)", Version, *listen)
		err = srv.ListenAndServe()
	case "selfsigned":
		cert, cerr := server.GenerateSelfSignedTLS()
		if cerr != nil {
			log.Fatalf("[server] selfsigned cert error: %v", cerr)
		}
		srv.TLSConfig = &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		}
		log.Printf("[server] PlumeDesk %s listening on https://%s (self-signed TLS)", Version, *listen)
		err = srv.ListenAndServeTLS("", "")
	case "autocert":
		if *domain == "" {
			log.Fatalf("[server] -domain is required for -tls-mode autocert")
		}
		if err := os.MkdirAll(*certDir, 0700); err != nil {
			log.Fatalf("[server] create cert dir failed: %v", err)
		}
		m := &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			HostPolicy: autocert.HostWhitelist(*domain),
			Cache:      autocert.DirCache(*certDir),
		}
		srv.TLSConfig = m.TLSConfig()
		log.Printf("[server] PlumeDesk %s listening on https://%s (autocert domain=%s)", Version, *listen, *domain)
		err = srv.ListenAndServeTLS("", "")
	default:
		log.Fatalf("[server] unknown -tls-mode %q (use off|selfsigned|autocert)", *tlsMode)
	}

	if err != nil && err != http.ErrServerClosed {
		log.Fatalf("[server] fatal: %v", err)
	}
	if err == http.ErrServerClosed {
		<-shutdownDone
	}
	hub.Wait()
}
