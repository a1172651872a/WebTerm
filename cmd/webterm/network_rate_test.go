package main

import (
	"testing"
	"time"
)

// 速率必须由两次采样的差值算出，而不是直接显示累计值。
func TestWithRatesComputesDelta(t *testing.T) {
	app := &App{}
	first := map[string]any{"items": []map[string]any{
		{"port": 22, "pid": 4745, "name": "sshd", "upload": uint64(1000), "download": uint64(5000)},
	}}
	// 首次采样没有基准，速率应为 0，但累计值要保留。
	app.withRates("h1", first)
	item := first["items"].([]map[string]any)[0]
	if item["upload_rate"].(float64) != 0 || item["download_rate"].(float64) != 0 {
		t.Errorf("first sample should have zero rate, got up=%v down=%v", item["upload_rate"], item["download_rate"])
	}
	if item["total_upload"].(uint64) != 1000 {
		t.Errorf("total_upload = %v, want 1000", item["total_upload"])
	}

	// 模拟 2 秒后累计值增加 4000 / 10000 → 2000 B/s 与 5000 B/s
	app.mu.Lock()
	app.netCountersAt["h1"] = time.Now().Add(-2 * time.Second)
	app.mu.Unlock()

	second := map[string]any{"items": []map[string]any{
		{"port": 22, "pid": 4745, "name": "sshd", "upload": uint64(5000), "download": uint64(15000)},
	}}
	app.withRates("h1", second)
	item = second["items"].([]map[string]any)[0]
	up := item["upload_rate"].(float64)
	down := item["download_rate"].(float64)
	// 允许时钟抖动带来的少量误差
	if up < 1900 || up > 2100 {
		t.Errorf("upload_rate = %v, want ~2000", up)
	}
	if down < 4900 || down > 5100 {
		t.Errorf("download_rate = %v, want ~5000", down)
	}
}

// 计数器回退（连接重建）时速率必须归零，不能出现负数或巨大假峰值。
func TestWithRatesHandlesCounterReset(t *testing.T) {
	app := &App{}
	app.withRates("h2", map[string]any{"items": []map[string]any{
		{"port": 80, "pid": 1, "name": "nginx", "upload": uint64(900000), "download": uint64(900000)},
	}})
	app.mu.Lock()
	app.netCountersAt["h2"] = time.Now().Add(-2 * time.Second)
	app.mu.Unlock()

	result := map[string]any{"items": []map[string]any{
		{"port": 80, "pid": 1, "name": "nginx", "upload": uint64(10), "download": uint64(20)},
	}}
	app.withRates("h2", result)
	item := result["items"].([]map[string]any)[0]
	if item["upload_rate"].(float64) != 0 || item["download_rate"].(float64) != 0 {
		t.Errorf("reset counters should yield zero rate, got up=%v down=%v", item["upload_rate"], item["download_rate"])
	}
}
