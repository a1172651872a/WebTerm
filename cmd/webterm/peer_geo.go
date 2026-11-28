package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

const (
	peerGeoTTL        = 24 * time.Hour
	peerGeoRetry      = time.Minute
	peerGeoCacheLimit = 2048
)

type peerGeoResult struct {
	payload map[string]any
	err     error
	expires time.Time
}

type peerGeoPending struct {
	done   chan struct{}
	result peerGeoResult
}

type peerGeoService struct {
	mu       sync.Mutex
	cache    map[string]peerGeoResult
	pending  map[string]*peerGeoPending
	cooldown map[string]time.Time
	client   *http.Client
	slots    chan struct{}
}

func newPeerGeoService() *peerGeoService {
	return &peerGeoService{
		cache: make(map[string]peerGeoResult), pending: make(map[string]*peerGeoPending),
		cooldown: make(map[string]time.Time), slots: make(chan struct{}, 4),
		client: &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

func peerGeoIP(raw string) (string, bool) {
	ip, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil || ip.Zone() != "" {
		return "", false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return "", false
	}
	if ip.Is4() && (netip.MustParsePrefix("100.64.0.0/10").Contains(ip) || netip.MustParsePrefix("198.18.0.0/15").Contains(ip)) {
		return "", false
	}
	return ip.String(), true
}

func (s *peerGeoService) lookup(ctx context.Context, ip string) (map[string]any, error) {
	s.mu.Lock()
	if result, ok := s.cache[ip]; ok && time.Now().Before(result.expires) {
		s.mu.Unlock()
		return result.payload, result.err
	}
	pending := s.pending[ip]
	if pending == nil {
		pending = &peerGeoPending{done: make(chan struct{})}
		s.pending[ip] = pending
		go s.collect(ip, pending)
	}
	s.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-pending.done:
		return pending.result.payload, pending.result.err
	}
}

// Shared work survives a disconnected browser; no SSH or metrics lock is held during HTTP calls.
func (s *peerGeoService) collect(ip string, pending *peerGeoPending) {
	var payload map[string]any
	var err error
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	select {
	case s.slots <- struct{}{}:
		payload, err = s.fetch(ctx, ip)
		<-s.slots
	case <-ctx.Done():
		err = ctx.Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ttl := peerGeoTTL
	if err != nil {
		ttl = peerGeoRetry
		// Location changes slowly: retain previously resolved information on transient failure.
		if previous := s.cache[ip]; previous.payload != nil && previous.err == nil {
			payload, err = previous.payload, nil
		}
	}
	result := peerGeoResult{payload: payload, err: err, expires: time.Now().Add(ttl)}
	if len(s.cache) >= peerGeoCacheLimit {
		var oldestIP string
		var oldest time.Time
		for key, entry := range s.cache {
			if oldestIP == "" || entry.expires.Before(oldest) {
				oldestIP, oldest = key, entry.expires
			}
		}
		delete(s.cache, oldestIP)
	}
	s.cache[ip] = result
	pending.result = result
	delete(s.pending, ip)
	close(pending.done)
}

func (s *peerGeoService) request(ctx context.Context, endpoint string) (map[string]any, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	cooling := time.Now().Before(s.cooldown[u.Host])
	s.mu.Unlock()
	if cooling {
		return nil, fmt.Errorf("provider cooldown")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "WebTerm/1.0")
	response, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusTooManyRequests {
		delay := peerGeoRetry
		if seconds, parseErr := strconv.Atoi(response.Header.Get("Retry-After")); parseErr == nil && seconds > 60 && seconds <= 900 {
			delay = time.Duration(seconds) * time.Second
		}
		s.mu.Lock()
		s.cooldown[u.Host] = time.Now().Add(delay)
		s.mu.Unlock()
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("provider HTTP %d", response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 64<<10 {
		return nil, fmt.Errorf("provider response too large")
	}
	if !utf8.Valid(data) {
		data, err = simplifiedchinese.GBK.NewDecoder().Bytes(data)
		if err != nil {
			return nil, err
		}
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, err
	}
	return payload, nil
}

func (s *peerGeoService) fetch(ctx context.Context, ip string) (map[string]any, error) {
	payload, err := s.request(ctx, "https://ipwho.is/"+url.PathEscape(ip)+"?lang=en")
	if err == nil && payload["success"] == true && payload["ip"] == ip && payload["country"] != "" && payload["country"] != nil {
		payload["source"] = "ipwho.is"
		return payload, nil
	}
	payload, err = s.request(ctx, "https://whois.pconline.com.cn/ipJson.jsp?ip="+url.QueryEscape(ip)+"&json=true")
	if err == nil && payload["ip"] == ip && (payload["err"] == "" || payload["err"] == nil) {
		address, _ := payload["addr"].(string)
		if strings.TrimSpace(address) != "" {
			return map[string]any{"ip": ip, "success": true, "address": address, "source": "pconline"}, nil
		}
	}
	return nil, fmt.Errorf("IP 归属服务暂时不可用，稍后自动重试")
}

func (a *App) getPeerGeo(w http.ResponseWriter, r *http.Request, _ user) {
	ip, ok := peerGeoIP(r.URL.Query().Get("ip"))
	if !ok {
		apiError(w, http.StatusBadRequest, "IP_INVALID", "请输入有效的公网 IP 地址")
		return
	}
	a.peerGeoOnce.Do(func() { a.peerGeo = newPeerGeoService() })
	w.Header().Set("Cache-Control", "no-store")
	payload, err := a.peerGeo.lookup(r.Context(), ip)
	if err != nil {
		w.Header().Set("Retry-After", "60")
		apiError(w, http.StatusBadGateway, "GEO_UNAVAILABLE", "IP 归属服务暂时不可用，稍后自动重试")
		return
	}
	jsonOut(w, http.StatusOK, payload)
}
