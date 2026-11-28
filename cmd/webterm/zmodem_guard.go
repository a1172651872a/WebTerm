package main

import (
	"encoding/hex"
	"strings"
	"time"
)

func zmodemCRC(data []byte) uint16 {
	var crc uint16
	for _, b := range data {
		crc ^= uint16(b) << 8
		for bit := 0; bit < 8; bit++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

func (g *terminalLineGuard) observeZmodem(data []byte) {
	value := g.zmodemTail + string(data)
	for {
		i := strings.Index(value, "**\x18B")
		if i < 0 {
			break
		}
		value = value[i:]
		if len(value) < 18 {
			break
		}
		raw, err := hex.DecodeString(value[4:18])
		if err == nil && len(raw) == 7 && zmodemCRC(raw[:5]) == uint16(raw[5])<<8|uint16(raw[6]) {
			switch raw[0] {
			case 0, 1:
				g.zmodemKind = raw[0]
				g.zmodemUntil = time.Now().Add(15 * time.Minute)
				g.reset()
			case 7, 8, 12:
				g.zmodemUntil = time.Time{}
				g.reset()
			}
		}
		value = value[18:]
	}
	if len(value) > 32 {
		value = value[len(value)-32:]
	}
	g.zmodemTail = value
}
