package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/text/encoding/simplifiedchinese"
)

type peerGeoTransport func(*http.Request) (*http.Response, error)

func (f peerGeoTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func geoTestResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func TestPeerGeoFallbackCacheAndDeduplication(t *testing.T) {
	service := newPeerGeoService()
	var primary, backup atomic.Int32
	service.client.Transport = peerGeoTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "ipwho.is" {
			primary.Add(1)
			return geoTestResponse(429, `{"success":false,"message":"Rate limit exceeded"}`), nil
		}
		backup.Add(1)
		utf8Body := fmt.Sprintf(`{"ip":%q,"addr":"福建省泉州市 联通","err":""}`, r.URL.Query().Get("ip"))
		gbk, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(utf8Body))
		if err != nil {
			return nil, err
		}
		return geoTestResponse(200, string(gbk)), nil
	})
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := service.lookup(context.Background(), "220.200.25.232")
			if err != nil || result["address"] != "福建省泉州市 联通" {
				t.Errorf("lookup: %+v %v", result, err)
			}
		}()
	}
	wg.Wait()
	if primary.Load() != 1 || backup.Load() != 1 {
		t.Fatalf("requests: primary=%d backup=%d", primary.Load(), backup.Load())
	}
	_, _ = service.lookup(context.Background(), "8.8.8.8")
	if primary.Load() != 1 || backup.Load() != 2 {
		t.Fatal("limited provider was called during cooldown")
	}
}

func TestPeerGeoFailuresRetryAndRetainResolvedLocation(t *testing.T) {
	service := newPeerGeoService()
	var failed atomic.Bool
	var calls atomic.Int32
	failed.Store(true)
	service.client.Transport = peerGeoTransport(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if failed.Load() {
			return geoTestResponse(503, "unavailable"), nil
		}
		return geoTestResponse(200, `{"ip":"8.8.8.8","success":true,"country":"United States","country_code":"US","city":"Mountain View"}`), nil
	})
	_, err := service.lookup(context.Background(), "8.8.8.8")
	if err == nil {
		t.Fatal("provider failure accepted")
	}
	_, _ = service.lookup(context.Background(), "8.8.8.8")
	if calls.Load() != 2 {
		t.Fatal("failure was not cached")
	}
	expire := func() {
		service.mu.Lock()
		entry := service.cache["8.8.8.8"]
		entry.expires = time.Time{}
		service.cache["8.8.8.8"] = entry
		service.mu.Unlock()
	}
	expire()
	failed.Store(false)
	result, err := service.lookup(context.Background(), "8.8.8.8")
	if err != nil || result["country_code"] != "US" {
		t.Fatalf("retry: %+v %v", result, err)
	}
	expire()
	failed.Store(true)
	result, err = service.lookup(context.Background(), "8.8.8.8")
	if err != nil || result["country_code"] != "US" {
		t.Fatal("transient failure discarded resolved location")
	}
}

func TestPeerGeoInputValidationAndAuthentication(t *testing.T) {
	for _, ip := range []string{"localhost", "127.0.0.1", "10.0.0.1", "::ffff:192.168.1.2", "fe80::1", "fc00::1", "224.0.0.1", "100.64.1.1", "8.8.8.8/path"} {
		if _, ok := peerGeoIP(ip); ok {
			t.Errorf("accepted invalid/private IP %q", ip)
		}
	}
	if ip, ok := peerGeoIP("::ffff:8.8.8.8"); !ok || ip != "8.8.8.8" {
		t.Fatal("mapped public IPv4 not normalized")
	}
	a, _ := testApp(t)
	server := testServer(t, a)
	response := requestJSON(t, server.Client(), "GET", server.URL+"/api/v1/network/geo?ip=8.8.8.8", nil, nil)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatal("geo endpoint allows anonymous queries")
	}
	_ = decodeResponse(t, response)
}
