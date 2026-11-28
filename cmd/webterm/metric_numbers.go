package main

import (
	"encoding/json"
	"strconv"
)

func metricUint(value any) (uint64, bool) {
	switch n := value.(type) {
	case uint64:
		return n, true
	case uint:
		return uint64(n), true
	case int:
		return uint64(n), n >= 0
	case int64:
		return uint64(n), n >= 0
	case float64:
		return uint64(n), n >= 0 && n == float64(uint64(n))
	case json.Number:
		u, err := strconv.ParseUint(string(n), 10, 64)
		return u, err == nil
	default:
		return 0, false
	}
}
