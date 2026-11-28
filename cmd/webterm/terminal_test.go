package main

import (
	"bytes"
	"testing"
)

func TestTerminalReplayWrap(t *testing.T) {
	var replay terminalReplay
	first := bytes.Repeat([]byte("a"), terminalReplayLimit-10)
	replay.append(first)
	replay.append([]byte("12345678901234567890"))
	snapshot := replay.snapshot()
	if len(snapshot) != terminalReplayLimit || !bytes.Equal(snapshot[:10], first[len(first)-10:]) || string(snapshot[len(snapshot)-20:]) != "12345678901234567890" {
		t.Fatal("replay did not retain the newest data in order")
	}
	replay.append(bytes.Repeat([]byte("z"), terminalReplayLimit+50))
	if got := replay.snapshot(); len(got) != terminalReplayLimit || !bytes.Equal(got, bytes.Repeat([]byte("z"), terminalReplayLimit)) {
		t.Fatal("large write did not replace replay data")
	}
}
