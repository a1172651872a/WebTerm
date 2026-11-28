package main

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func TestAdapterDispatchAndCancellation(t *testing.T) {
	a := &App{}
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() { defer wg.Done(); a.initializeAdapters() }()
	}
	wg.Wait()
	for _, protocol := range []string{"ssh", "telnet", "local", "serial"} {
		if connector := a.connectors[protocol]; connector == nil || connector.Protocol() != protocol {
			t.Fatalf("connector %q is unavailable", protocol)
		}
	}
	var opened atomic.Int64
	backend := &terminalBackend{}
	a.connectors["test"] = protocolConnector{"test", func(_ context.Context, term *terminalSession, h host, initial bool) (*terminalBackend, error) {
		if !initial || term.ID != "original" || h.ID != "target" {
			t.Fatal("connector lost the persistence/target context")
		}
		opened.Add(1)
		return backend, nil
	}}
	term := &terminalSession{ID: "original", app: a}
	h := host{ID: "target", Protocol: "test"}
	if got, err := term.dial(context.Background(), h, true); err != nil || got != backend {
		t.Fatalf("terminal did not use the selected connector: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := term.dial(ctx, h, true); !errors.Is(err, context.Canceled) || opened.Load() != 1 {
		t.Fatalf("canceled dial opened a transport: %v", err)
	}
	if _, err := term.dial(context.Background(), host{Protocol: "unknown"}, true); err == nil {
		t.Fatal("unknown protocol silently fell back to SSH")
	}

	var collected atomic.Int64
	a.metricProviders["agent"] = metricProviderFunc(func(_ context.Context, h host, previous cpuSample, exists bool) (map[string]any, cpuSample, error) {
		if h.ID != "target" || !exists || previous.Total != 12 {
			return nil, cpuSample{}, errors.New("metric dispatch lost the previous sample")
		}
		collected.Add(1)
		return map[string]any{"cpu": 42.0}, cpuSample{Total: 24}, nil
	})
	h.CollectMode = "agent"
	result, sample, err := a.collectMetricsContext(context.Background(), h, cpuSample{Total: 12}, true)
	if err != nil || result["cpu"] != 42.0 || sample.Total != 24 {
		t.Fatalf("production collector did not use the selected provider: %v", err)
	}
	if _, _, err := a.collectRawMetricsContext(ctx, h, cpuSample{}, false); !errors.Is(err, context.Canceled) || collected.Load() != 1 {
		t.Fatalf("canceled collection invoked a provider: %v", err)
	}
	if _, _, err := a.collectRawMetricsContext(context.Background(), host{CollectMode: "unknown"}, cpuSample{}, false); err == nil {
		t.Fatal("unknown metric source silently fell back to SSH")
	}
}

func TestConnectorSessionRejectsUnsupportedAndCanceledResize(t *testing.T) {
	b := &terminalBackend{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.Resize(ctx, 24, 80); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled resize: %v", err)
	}
	if err := b.Resize(context.Background(), 0, 80); err == nil {
		t.Fatal("invalid window dimensions accepted")
	}
	if err := b.Resize(context.Background(), 24, 80); err == nil {
		t.Fatal("unsupported window resize reported success")
	}
}
