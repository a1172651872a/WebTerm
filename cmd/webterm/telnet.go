package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

type telnetStream struct {
	conn       net.Conn
	reader     *bufio.Reader
	mu         sync.Mutex
	stateMu    sync.Mutex
	naws       bool
	cols, rows int
}

func (t *telnetStream) send(raw []byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, err := t.conn.Write(raw)
	return err
}
func (t *telnetStream) Read(p []byte) (int, error) {
	n := 0
	for n < len(p) {
		if n > 0 && t.reader.Buffered() == 0 {
			return n, nil
		}
		b, err := t.reader.ReadByte()
		if err != nil {
			return n, err
		}
		if b != 255 {
			p[n] = b
			n++
			continue
		}
		command, err := t.reader.ReadByte()
		if err != nil {
			return n, err
		}
		if command == 255 {
			p[n] = 255
			n++
			continue
		}
		switch command {
		case 251, 252, 253, 254:
			option, err := t.reader.ReadByte()
			if err != nil {
				return n, err
			}
			reply := byte(254)
			if command == 251 {
				if option == 1 || option == 3 {
					reply = 253
				}
				_ = t.send([]byte{255, reply, option})
			}
			if command == 253 {
				reply = 252
				if option == 3 || option == 24 || option == 31 {
					reply = 251
				}
				_ = t.send([]byte{255, reply, option})
				if option == 31 {
					t.stateMu.Lock()
					t.naws = true
					rows, cols := t.rows, t.cols
					t.stateMu.Unlock()
					_ = t.resize(rows, cols)
				}
			}
		case 250:
			block := []byte{}
			for len(block) < 2048 {
				b, err := t.reader.ReadByte()
				if err != nil {
					return n, err
				}
				if b == 255 {
					next, err := t.reader.ReadByte()
					if err != nil {
						return n, err
					}
					if next == 240 {
						break
					}
					b = next
				}
				block = append(block, b)
			}
			if len(block) > 1 && block[0] == 24 && block[1] == 1 {
				_ = t.send(append([]byte{255, 250, 24, 0}, append([]byte("xterm-256color"), 255, 240)...))
			}
		}
	}
	return n, nil
}
func (t *telnetStream) Write(p []byte) (int, error) {
	raw := make([]byte, 0, len(p))
	for _, b := range p {
		raw = append(raw, b)
		if b == 255 {
			raw = append(raw, 255)
		}
	}
	err := t.send(raw)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}
func (t *telnetStream) Close() error { return t.conn.Close() }
func (t *telnetStream) resize(rows, cols int) error {
	t.stateMu.Lock()
	t.rows, t.cols = rows, cols
	naws := t.naws
	t.stateMu.Unlock()
	if !naws {
		return nil
	}
	block := []byte{byte(cols >> 8), byte(cols), byte(rows >> 8), byte(rows)}
	raw := []byte{255, 250, 31}
	for _, b := range block {
		raw = append(raw, b)
		if b == 255 {
			raw = append(raw, 255)
		}
	}
	return t.send(append(raw, 255, 240))
}

func (term *terminalSession) dialTelnet(ctx context.Context, h host) (*terminalBackend, error) {
	conn, err := (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 20 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(h.Address, fmt.Sprint(h.Port)))
	if err != nil {
		return nil, err
	}
	stream := &telnetStream{conn: conn, reader: bufio.NewReaderSize(conn, 32*1024), cols: 100, rows: 30}
	term.Persistent = false
	return &terminalBackend{stdin: stream, stdout: stream, native: stream, release: func(bool) { _ = stream.Close() }, done: make(chan struct{})}, nil
}

var _ io.ReadWriteCloser = (*telnetStream)(nil)
