package main

import (
	"encoding/binary"
	"testing"
)

func TestParseProcSocketAddressOrders(t *testing.T) {
	// Linux emits IPv4 words in host order.  The same textual fields on a
	// big-endian kernel need the opposite conversion.
	line := "0: 0100007F:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000 100 0 123456 1"
	s, ok := parseProcSocketOrder(line, "tcp", binary.LittleEndian)
	if !ok || s.localIP != "127.0.0.1" || s.port != 22 || s.state != "LISTEN" {
		t.Fatalf("little-endian proc row parsed as %+v, ok=%v", s, ok)
	}
	bigLine := "0: 7F000001:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000 100 0 123456 1"
	s, ok = parseProcSocketOrder(bigLine, "tcp", binary.BigEndian)
	if !ok || s.localIP != "127.0.0.1" || s.port != 22 {
		t.Fatalf("big-endian proc row parsed as %+v, ok=%v", s, ok)
	}
}
