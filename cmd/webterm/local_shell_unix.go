//go:build !windows

package main

import (
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"

	"github.com/creack/pty"
)

type localPTY struct {
	*os.File
	cmd  *exec.Cmd
	once sync.Once
}

func (p *localPTY) resize(rows, cols int) error {
	return pty.Setsize(p.File, &pty.Winsize{Rows: uint16(rows), Cols: uint16(cols)})
}
func (p *localPTY) Close() error {
	p.once.Do(func() { _ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGHUP); _ = p.File.Close() })
	return nil
}

func startLocalShell(directory string) (io.ReadWriteCloser, error) {
	shell := os.Getenv("WEBTERM_LOCAL_SHELL")
	if shell == "" {
		shell = "/bin/bash"
		if _, err := os.Stat(shell); err != nil {
			shell = "/bin/sh"
		}
	}
	cmd := exec.Command(shell, "-l")
	cmd.Env = localShellEnv()
	cmd.Dir = directory
	file, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 30, Cols: 100})
	if err != nil {
		return nil, err
	}
	stream := &localPTY{File: file, cmd: cmd}
	go func() { _ = cmd.Wait(); _ = stream.Close() }()
	return stream, nil
}
