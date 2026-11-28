package main

import (
	"context"
	"fmt"
	"io"
)

// ConnectorSession is the common transport contract of terminal backends.
type ConnectorSession interface {
	io.ReadWriteCloser
	Resize(ctx context.Context, rows, cols int) error
}

// Persistence belongs to the terminal session; connectors open its transport.
// The initial flag distinguishes creation from reattachment.
type Connector interface {
	Protocol() string
	Open(context.Context, *terminalSession, host, bool) (*terminalBackend, error)
}

// MetricProvider receives the previous sample to calculate rates.
type MetricProvider interface {
	Collect(ctx context.Context, target host, previous cpuSample, hasPrevious bool) (map[string]any, cpuSample, error)
}

type protocolConnector struct {
	protocol string
	open     func(context.Context, *terminalSession, host, bool) (*terminalBackend, error)
}

func (c protocolConnector) Protocol() string { return c.protocol }
func (c protocolConnector) Open(ctx context.Context, term *terminalSession, target host, initial bool) (*terminalBackend, error) {
	return c.open(ctx, term, target, initial)
}

type metricProviderFunc func(context.Context, host, cpuSample, bool) (map[string]any, cpuSample, error)

func (p metricProviderFunc) Collect(ctx context.Context, target host, previous cpuSample, exists bool) (map[string]any, cpuSample, error) {
	return p(ctx, target, previous, exists)
}

// Immutable after initialization, so streams and background jobs share the
// same protocol/source dispatch without locks in their hot paths.
func (a *App) initializeAdapters() {
	a.adaptersOnce.Do(func() {
		a.connectors = map[string]Connector{
			"ssh": protocolConnector{"ssh", func(ctx context.Context, term *terminalSession, h host, initial bool) (*terminalBackend, error) {
				return term.dialSSH(ctx, h, initial)
			}},
			"telnet": protocolConnector{"telnet", func(ctx context.Context, term *terminalSession, h host, _ bool) (*terminalBackend, error) {
				return term.dialTelnet(ctx, h)
			}},
			"local": protocolConnector{"local", func(ctx context.Context, term *terminalSession, _ host, _ bool) (*terminalBackend, error) {
				return term.dialLocal(ctx)
			}},
			"serial": protocolConnector{"serial", func(ctx context.Context, term *terminalSession, h host, _ bool) (*terminalBackend, error) {
				return term.dialSerial(ctx, h)
			}},
		}
		a.metricProviders = map[string]MetricProvider{
			"ssh":   metricProviderFunc(a.collectSSHMetricsContext),
			"agent": metricProviderFunc(a.collectAgentMetricsContext),
		}
	})
}

func (term *terminalSession) dial(ctx context.Context, h host, initial bool) (*terminalBackend, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	term.app.initializeAdapters()
	protocol := h.Protocol
	if protocol == "" {
		protocol = "ssh"
	}
	connector := term.app.connectors[protocol]
	if connector == nil {
		if protocol == "rdp" || protocol == "vnc" {
			return nil, fmt.Errorf("远程桌面请使用桌面连接按钮")
		}
		return nil, fmt.Errorf("不支持的终端协议: %s", protocol)
	}
	return connector.Open(ctx, term, h, initial)
}

func (a *App) collectRawMetricsContext(ctx context.Context, h host, previous cpuSample, exists bool) (map[string]any, cpuSample, error) {
	if err := ctx.Err(); err != nil {
		return nil, cpuSample{}, err
	}
	a.initializeAdapters()
	source := h.CollectMode
	if source == "" {
		source = "ssh"
	}
	provider := a.metricProviders[source]
	if provider == nil {
		return nil, cpuSample{}, fmt.Errorf("不支持的指标来源: %s", source)
	}
	return provider.Collect(ctx, h, previous, exists)
}

func (b *terminalBackend) Read(p []byte) (int, error)  { return b.stdout.Read(p) }
func (b *terminalBackend) Write(p []byte) (int, error) { return b.stdin.Write(p) }
func (b *terminalBackend) Close() error                { b.close(); return nil }
func (b *terminalBackend) Resize(ctx context.Context, rows, cols int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if rows < 1 || cols < 1 || rows > 500 || cols > 1000 {
		return fmt.Errorf("terminal size is out of range")
	}
	if b.session != nil {
		return b.session.WindowChange(rows, cols)
	}
	if stream, ok := b.native.(interface{ resize(int, int) error }); ok {
		return stream.resize(rows, cols)
	}
	return fmt.Errorf("当前终端不支持调整窗口大小")
}

var _ Connector = protocolConnector{}
var _ ConnectorSession = (*terminalBackend)(nil)
var _ MetricProvider = metricProviderFunc(nil)
