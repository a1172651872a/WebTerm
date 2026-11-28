package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

type App struct {
	db             *sql.DB
	key            []byte
	dataDir        string
	webDir         string
	secure         bool
	role           string
	mu             sync.Mutex
	tickets        map[string]ticket
	desktopTickets map[string]desktopTicket
	terms          map[string]*terminalSession
	termCreateMu   sync.Mutex
	previous       map[string]cpuSample
	sysInfo        map[string]map[string]string
	metrics        map[string]metricSnapshot
	procs          map[string]processSnapshot
	procCache      map[string]map[string]any
	netCache       map[string]map[string]any
	netAt          map[string]time.Time
	netPending     map[string]*networkCollection
	netPlatform    map[string]string
	netEpoch       map[string]uint64
	peerGeoOnce    sync.Once
	peerGeo        *peerGeoService
	// 上一次的逐端口累计字节数与采样时刻，用于换算实时速率
	netCounters     map[string]map[string]portCounters
	netCountersAt   map[string]time.Time
	netDevice       map[string]portCounters
	sshMu           sync.Mutex
	sshIdle         map[string][]*idleSSH
	sshEpoch        map[string]uint64
	sftpMu          sync.Mutex
	sftpIdle        map[string][]*idleSFTP
	sftpEpoch       map[string]uint64
	opsMu           sync.Mutex
	metricWrites    map[string]int64
	metricPending   map[string]*metricCollection
	recorders       map[string]*sessionRecorder
	tunnels         map[string]*managedTunnel
	batchTasks      map[string]*batchTask
	sshChallenges   map[string]sshChallenge
	eventOnce       sync.Once
	eventID         string
	adaptersOnce    sync.Once
	connectors      map[string]Connector
	metricProviders map[string]MetricProvider
}

func main() {
	listen := flag.String("listen", env("WEBTERM_LISTEN", "127.0.0.1:8080"), "HTTP listen address")
	role := flag.String("role", env("WEBTERM_ROLE", "standalone"), "standalone, sessions, or web")
	upstreamText := flag.String("upstream", "", "loopback HTTP upstream for sessions or web role")
	dataDir := flag.String("data", env("WEBTERM_DATA_DIR", "./data"), "data directory")
	webDir := flag.String("web", env("WEBTERM_WEB_DIR", "./web/dist"), "built frontend directory")
	flag.Parse()
	if *role != "standalone" && *role != "sessions" && *role != "web" {
		log.Fatal("invalid role")
	}
	var upstream *url.URL
	if *role != "standalone" {
		workerListen := env("WEBTERM_WORKER_LISTEN", workerServiceListen(*listen))
		if *upstreamText == "" {
			if *role == "sessions" {
				*upstreamText = env("WEBTERM_WORKER_UPSTREAM", "http://"+workerListen)
			} else {
				*upstreamText = env("WEBTERM_SESSION_UPSTREAM", sessionServiceURL(*listen))
			}
		}
		var err error
		upstream, err = localUpstream(*upstreamText)
		if err != nil {
			log.Fatal(err)
		}
		if *role == "web" {
			if err := waitSessionService(upstream); err != nil {
				log.Fatal(err)
			}
			// Internal workers never bind publicly, even when the shared
			// environment contains the external listener's address.
			*listen = workerListen
			address, _, err := net.SplitHostPort(*listen)
			ip := net.ParseIP(address)
			if err != nil || ip == nil || !ip.IsLoopback() {
				log.Fatal("worker listen address must be loopback")
			}
		}
		_, listenPort, _ := net.SplitHostPort(*listen)
		upstreamPort := upstream.Port()
		if upstreamPort == "" {
			upstreamPort = "80"
		}
		if listenPort == upstreamPort {
			log.Fatal("listener and upstream must use different ports")
		}
	}
	keyText := os.Getenv("WEBTERM_MASTER_KEY")
	key, err := base64.StdEncoding.DecodeString(keyText)
	if err != nil || len(key) != 32 {
		log.Fatal("WEBTERM_MASTER_KEY must be a base64-encoded 32-byte key")
	}
	if err := os.MkdirAll(*dataDir, 0700); err != nil {
		log.Fatal(err)
	}
	db, err := openDatabase(*dataDir)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	a := &App{db: db, key: key, dataDir: *dataDir, webDir: *webDir, role: *role, secure: os.Getenv("WEBTERM_SECURE_COOKIE") == "1", tickets: map[string]ticket{}, terms: map[string]*terminalSession{}, previous: map[string]cpuSample{}, sysInfo: map[string]map[string]string{}, metrics: map[string]metricSnapshot{}}
	if err := a.migrate(); err != nil {
		log.Fatal(err)
	}
	if err := a.initAdmin(*dataDir); err != nil {
		log.Fatal(err)
	}
	if err := a.recoverBatchTasks(); err != nil {
		log.Fatal(err)
	}
	if *role != "web" {
		if err := a.restoreTerminals(); err != nil {
			log.Fatal(err)
		}
	}
	runCtx, stopBackground := context.WithCancel(context.Background())
	go a.clusterLoop(runCtx)
	defer stopBackground()
	if *role != "sessions" {
		go a.historyCollector(runCtx)
		go a.alertLoop(runCtx)
	}
	server := &http.Server{Addr: *listen, Handler: a.sessionRouting(*role, upstream), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	go a.janitor(runCtx)
	go func() {
		log.Printf("WebTerm %s listening on %s", *role, *listen)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	<-stop
	stopBackground()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
	a.shutdownTerminals()
	a.closeIdleSFTP()
	a.closeIdleSSH()
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func jsonOut(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func apiError(w http.ResponseWriter, status int, code, message string) {
	jsonOut(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		apiError(w, 400, "BAD_REQUEST", "请求内容无效: "+err.Error())
		return false
	}
	return true
}

func positiveInt(value string) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("invalid positive integer")
	}
	return n, nil
}

func (a *App) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; worker-src 'self' blob:; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self' ws: wss:; font-src 'self' data:; object-src 'none'; frame-ancestors 'none'")
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !strings.HasPrefix(r.URL.Path, "/ws/") && !strings.HasPrefix(r.URL.Path, "/api/v1/agent/") && strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get("X-WebTerm-Request") != "1" {
			apiError(w, 403, "CSRF_REQUIRED", "缺少请求验证标记")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) routes(mux *http.ServeMux) {
	a.operationsRoutes(mux)
	mux.HandleFunc("GET /api/v1/serial/devices", a.requireAdmin(a.listSerialDevices))
	mux.HandleFunc("GET /api/v1/events", a.withAuth(a.streamClusterEvents))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-WebTerm-Role", a.role)
		jsonOut(w, 200, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /api/v1/auth/login", a.login)
	mux.HandleFunc("POST /api/v1/auth/register", a.register)
	mux.HandleFunc("POST /api/v1/auth/logout", a.withAuth(a.logout))
	mux.HandleFunc("GET /api/v1/auth/me", a.withAuth(a.me))
	mux.HandleFunc("PUT /api/v1/auth/password", a.withAuth(a.changePassword))
	mux.HandleFunc("POST /api/v1/auth/ws-ticket", a.withAuth(a.createTicket))
	mux.HandleFunc("GET /api/v1/hosts", a.withAuth(a.listHosts))
	mux.HandleFunc("POST /api/v1/hosts", a.withAuth(a.createHost))
	mux.HandleFunc("PUT /api/v1/hosts/{id}", a.withAuth(a.updateHost))
	mux.HandleFunc("DELETE /api/v1/hosts/{id}", a.withAuth(a.deleteHost))
	mux.HandleFunc("POST /api/v1/hosts/{id}/probe", a.withAuth(a.probeHost))
	mux.HandleFunc("POST /api/v1/hosts/{id}/trust", a.withAuth(a.trustHost))
	mux.HandleFunc("POST /api/v1/hosts/{id}/terminal", a.withAuth(a.createTerminal))
	mux.HandleFunc("POST /api/v1/hosts/{id}/warm", a.withAuth(a.warmHost))
	mux.HandleFunc("POST /api/v1/hosts/{id}/commands", a.withAuth(a.executeCommand))
	mux.HandleFunc("DELETE /api/v1/terminals/{id}", a.withAuth(a.deleteTerminal))
	mux.HandleFunc("GET /api/v1/terminals", a.withAuth(a.listTerminals))
	mux.HandleFunc("GET /api/v1/hosts/{id}/metrics", a.withAuth(a.getMetrics))
	mux.HandleFunc("GET /api/v1/hosts/{id}/metrics/stream", a.withAuth(a.streamMetrics))
	mux.HandleFunc("GET /api/v1/hosts/{id}/processes", a.withAuth(a.getProcesses))
	mux.HandleFunc("GET /api/v1/hosts/{id}/processes/stream", a.withAuth(a.streamProcesses))
	mux.HandleFunc("GET /api/v1/hosts/{id}/processes/{pid}", a.withAuth(a.getProcessDetail))
	mux.HandleFunc("POST /api/v1/hosts/{id}/processes/{pid}/signal", a.withAuth(a.signalProcess))
	mux.HandleFunc("GET /api/v1/hosts/{id}/network", a.withAuth(a.getNetwork))
	mux.HandleFunc("GET /api/v1/hosts/{id}/network/stream", a.withAuth(a.streamNetwork))
	mux.HandleFunc("GET /api/v1/network/geo", a.withAuth(a.getPeerGeo))
	mux.HandleFunc("GET /api/v1/hosts/{id}/files", a.withAuth(a.listFiles))
	mux.HandleFunc("GET /api/v1/hosts/{id}/files/download", a.withAuth(a.downloadFile))
	mux.HandleFunc("POST /api/v1/hosts/{id}/files/upload", a.withAuth(a.uploadFile))
	mux.HandleFunc("POST /api/v1/hosts/{id}/files/mkdir", a.withAuth(a.mkdir))
	mux.HandleFunc("POST /api/v1/hosts/{id}/files/create", a.withAuth(a.createFile))
	mux.HandleFunc("PUT /api/v1/hosts/{id}/files/rename", a.withAuth(a.renameFile))
	mux.HandleFunc("POST /api/v1/hosts/{id}/files/copy", a.withAuth(a.copyFiles))
	mux.HandleFunc("POST /api/v1/hosts/{id}/files/move", a.withAuth(a.moveFiles))
	mux.HandleFunc("POST /api/v1/hosts/{id}/files/chmod", a.withAuth(a.chmodFiles))
	mux.HandleFunc("POST /api/v1/hosts/{id}/files/chown", a.withAuth(a.chownFile))
	mux.HandleFunc("POST /api/v1/hosts/{id}/files/compress", a.withAuth(a.compressFiles))
	mux.HandleFunc("POST /api/v1/hosts/{id}/files/extract", a.withAuth(a.extractFile))
	mux.HandleFunc("GET /api/v1/hosts/{id}/files/search", a.withAuth(a.searchFiles))
	mux.HandleFunc("GET /api/v1/hosts/{id}/files/size", a.withAuth(a.sizeFile))
	mux.HandleFunc("GET /api/v1/hosts/{id}/files/text", a.withAuth(a.readTextFile))
	mux.HandleFunc("PUT /api/v1/hosts/{id}/files/text", a.withAuth(a.writeTextFile))
	mux.HandleFunc("DELETE /api/v1/hosts/{id}/files", a.withAuth(a.removeFile))
	mux.HandleFunc("POST /api/v1/hosts/{id}/files/batch-delete", a.withAuth(a.batchDeleteFiles))
	mux.HandleFunc("GET /api/v1/audit", a.withAuth(a.listAudit))
	mux.HandleFunc("GET /api/v1/snippets", a.withAuth(a.listSnippets))
	mux.HandleFunc("POST /api/v1/snippets", a.withAuth(a.createSnippet))
	mux.HandleFunc("PUT /api/v1/snippets/{id}", a.withAuth(a.updateSnippet))
	mux.HandleFunc("DELETE /api/v1/snippets/{id}", a.withAuth(a.deleteSnippet))
	mux.HandleFunc("GET /api/v1/ai/config", a.withAuth(a.getAIConfig))
	mux.HandleFunc("PUT /api/v1/ai/config", a.withAuth(a.saveAIConfig))
	mux.HandleFunc("DELETE /api/v1/ai/config/{id}", a.withAuth(a.deletePersonalAIConfig))
	mux.HandleFunc("GET /api/v1/ai/global", a.requireAdmin(a.getGlobalAIConfig))
	mux.HandleFunc("PUT /api/v1/ai/global", a.requireAdmin(a.saveGlobalAIConfig))
	mux.HandleFunc("DELETE /api/v1/ai/global/{id}", a.requireAdmin(a.deleteGlobalAIConfig))
	mux.HandleFunc("POST /api/v1/ai/models", a.withAuth(a.listAIModels))
	mux.HandleFunc("POST /api/v1/ai/chat", a.withAuth(a.chatAI))
	mux.HandleFunc("POST /api/v1/hosts/{id}/ai/task", a.withAuth(a.runAITask))
	mux.HandleFunc("DELETE /api/v1/hosts/{id}/ai/task", a.withAuth(a.cancelAITask))
	mux.HandleFunc("GET /api/v1/admin/ai/redemption-codes", a.requireAdmin(a.listAIRedemptionCodes))
	mux.HandleFunc("POST /api/v1/admin/ai/redemption-codes", a.requireAdmin(a.createAIRedemptionCodes))
	mux.HandleFunc("DELETE /api/v1/admin/ai/redemption-codes/{id}", a.requireAdmin(a.revokeAIRedemptionCode))
	mux.HandleFunc("POST /api/v1/ai/redeem", a.withAuth(a.redeemAIUpgrade))
	mux.HandleFunc("GET /api/v1/admin/ai/usage-codes", a.requireAdmin(a.listAIUsageRedemptionCodes))
	mux.HandleFunc("POST /api/v1/admin/ai/usage-codes", a.requireAdmin(a.createAIUsageRedemptionCodes))
	mux.HandleFunc("DELETE /api/v1/admin/ai/usage-codes/{id}", a.requireAdmin(a.revokeAIUsageRedemptionCode))
	mux.HandleFunc("POST /api/v1/ai/redeem-usage", a.withAuth(a.redeemAIUsage))
	mux.HandleFunc("GET /api/v1/ai/usage-grants", a.withAuth(a.listAIUsageGrants))
	mux.HandleFunc("GET /api/v1/admin/ai/plans", a.requireAdmin(a.listAIPlans))
	mux.HandleFunc("POST /api/v1/admin/ai/plans", a.requireAdmin(a.createAIPlan))
	mux.HandleFunc("PUT /api/v1/admin/ai/plans/{id}", a.requireAdmin(a.updateAIPlan))
	mux.HandleFunc("DELETE /api/v1/admin/ai/plans/{id}", a.requireAdmin(a.deleteAIPlan))
	mux.HandleFunc("GET /api/v1/admin/ai/policy", a.requireAdmin(a.getGlobalAIQuotaPolicy))
	mux.HandleFunc("PUT /api/v1/admin/ai/policy", a.requireAdmin(a.saveGlobalAIQuotaPolicyHandler))
	mux.HandleFunc("GET /api/v1/admin/users", a.requireAdmin(a.listUsers))
	mux.HandleFunc("PUT /api/v1/admin/users/{id}/status", a.requireAdmin(a.setUserStatus))
	mux.HandleFunc("GET /api/v1/admin/announcement", a.requireAdmin(a.adminAnnouncement))
	mux.HandleFunc("PUT /api/v1/admin/announcement", a.requireAdmin(a.adminAnnouncement))
	mux.HandleFunc("GET /api/v1/announcement", a.withAuth(a.getAnnouncement))
	mux.HandleFunc("POST /api/v1/announcement/dismiss-today", a.withAuth(a.dismissAnnouncementToday))
	mux.HandleFunc("PUT /api/v1/admin/users/{id}/plan", a.requireAdmin(a.setUserPlan))
	mux.HandleFunc("PUT /api/v1/admin/users/{id}/ai-quota", a.requireAdmin(a.setUserAIQuota))
	mux.HandleFunc("GET /ws/terminal/{id}", a.terminalWS)
	mux.HandleFunc("GET /", a.static)
}

func (a *App) static(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/ws/") {
		http.NotFound(w, r)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = "index.html"
	}
	if !filepath.IsLocal(name) || strings.ContainsAny(name, "\\:\x00") {
		http.NotFound(w, r)
		return
	}
	for _, segment := range strings.Split(name, "/") {
		if segment == ".." || segment == "." {
			http.NotFound(w, r)
			return
		}
	}
	// Root.Open also prevents symlinks from escaping the frontend directory.
	root, err := os.OpenRoot(a.webDir)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()
	file, err := root.Open(filepath.FromSlash(name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	var info os.FileInfo
	if err == nil {
		info, err = file.Stat()
	}
	if err != nil || info.IsDir() {
		if file != nil {
			file.Close()
		}
		if strings.HasPrefix(name, "assets/") || filepath.Ext(name) != "" || name == "LICENSE" || name == "NOTICE" {
			http.NotFound(w, r)
			return
		}
		file, err = root.Open("index.html")
		if err == nil {
			info, err = file.Stat()
		}
		if err != nil {
			if file != nil {
				file.Close()
			}
			http.NotFound(w, r)
			return
		}
	}
	defer file.Close()
	if name == "LICENSE" || name == "NOTICE" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
}
