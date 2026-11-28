package main

import (
	"context"
	"testing"
	"time"
)

func TestJanitorStopsWithoutWaitingForNextSweep(t *testing.T) {
	a := &App{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		a.janitor(ctx)
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("janitor remained active after application cancellation")
	}
}
