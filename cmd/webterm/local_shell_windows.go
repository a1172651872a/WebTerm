//go:build windows

package main

import (
	"context"
	"io"
	"sync"

	"github.com/UserExistsError/conpty"
)

type localPTY struct {
	*conpty.ConPty
	once sync.Once
}

func (p *localPTY) resize(rows, cols int) error { return p.Resize(cols, rows) }
func (p *localPTY) Close() error                { p.once.Do(func() { _ = p.ConPty.Close() }); return nil }

func startLocalShell(directory string) (io.ReadWriteCloser, error) {
	process, err := conpty.Start(env("WEBTERM_LOCAL_SHELL", "powershell.exe -NoLogo -NoProfile"), conpty.ConPtyDimensions(100, 30), conpty.ConPtyWorkDir(directory), conpty.ConPtyEnv(localShellEnv()))
	if err != nil {
		return nil, err
	}
	stream := &localPTY{ConPty: process}
	go func() { _, _ = process.Wait(context.Background()); _ = stream.Close() }()
	return stream, nil
}
