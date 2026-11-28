package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Session lifecycle and page bootstrap stay available while the application
// worker restarts. Logout and revocation always run in the session owner.
func sessionServiceRequest(r *http.Request) bool {
	path := r.URL.Path
	if path == "/api/v1/events" {
		return true
	}
	if strings.HasPrefix(path, "/ws/terminal/") || strings.HasPrefix(path, "/ws/desktop/") {
		return true
	}
	if strings.HasPrefix(path, "/api/v1/auth/") {
		return true
	}
	if path == "/api/v1/hosts" && r.Method == http.MethodGet {
		return true
	}
	if path == "/api/v1/terminals" || strings.HasPrefix(path, "/api/v1/terminals/") {
		return true
	}
	if strings.HasPrefix(path, "/api/v1/recordings") || strings.HasPrefix(path, "/api/v1/tunnels") || strings.HasPrefix(path, "/api/v1/shares") {
		return true
	}
	if strings.HasPrefix(path, "/api/v1/hosts/") {
		parts := strings.Split(strings.TrimPrefix(path, "/api/v1/hosts/"), "/")
		return len(parts) == 1 && r.Method == http.MethodDelete || len(parts) == 2 && (parts[1] == "terminal" || parts[1] == "desktop")
	}
	return false
}

func localUpstream(value string) (*url.URL, error) {
	upstream, err := url.Parse(value)
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(upstream.Hostname())
	if upstream.Scheme != "http" || ip == nil || !ip.IsLoopback() || upstream.User != nil || upstream.Path != "" || upstream.RawQuery != "" || upstream.Fragment != "" {
		return nil, fmt.Errorf("upstream must be an HTTP URL with a loopback IP and no path")
	}
	return upstream, nil
}

func (a *App) sessionRouting(role string, upstream *url.URL) http.Handler {
	mux := http.NewServeMux()
	a.routes(mux)
	if role == "standalone" {
		return a.securityHeaders(mux)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	proxy.FlushInterval = -1
	proxy.Transport = &http.Transport{
		Proxy:        nil,
		DialContext:  (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns: 32, MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second,
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, _ error) {
		w.Header().Set("Retry-After", "1")
		apiError(w, 503, "SERVICE_RESTARTING", "应用服务暂不可用，请稍后重试")
	}
	return a.securityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		local := sessionServiceRequest(r)
		if role == "sessions" {
			// Terminal WebSockets terminate here, never in the application
			// worker. Static assets remain available during worker restarts.
			if local || !strings.HasPrefix(r.URL.Path, "/api/") {
				mux.ServeHTTP(w, r)
				return
			}
		} else if !local {
			mux.ServeHTTP(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
}

func waitSessionService(upstream *url.URL) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 2 * time.Second}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream.String()+"/healthz", nil)
		if err != nil {
			return err
		}
		response, err := client.Do(req)
		if err == nil {
			response.Body.Close()
			if response.StatusCode == 200 && response.Header.Get("X-WebTerm-Role") == "sessions" {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("session service is not ready: %w", ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func sessionServiceURL(listen string) string {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "http://127.0.0.1:8080"
	}
	return "http://127.0.0.1:" + port
}

func workerServiceListen(listen string) string {
	_, text, err := net.SplitHostPort(listen)
	port, parseErr := strconv.Atoi(text)
	if err != nil || parseErr != nil || port < 1 || port > 65535 {
		return "127.0.0.1:8081"
	}
	if port == 65535 {
		port--
	} else {
		port++
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}
