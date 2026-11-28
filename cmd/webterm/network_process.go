package main

import (
	"fmt"
	"sort"
)

// Attribute accepted sockets to their actual owning PID rather than the
// listener's master process. Reuse the per-socket counters and rate baselines.
func networkProcesses(items []map[string]any) []map[string]any {
	type aggregate struct {
		row                map[string]any
		ports, ips         map[string]bool
		upCount, downCount int
	}
	groups := map[string]*aggregate{}
	get := func(pid int, name, key string) *aggregate {
		if pid > 0 {
			key = fmt.Sprintf("process|%d", pid)
		}
		if name == "" {
			name = "-"
		}
		g := groups[key]
		if g == nil {
			g = &aggregate{row: map[string]any{"id": key, "pid": pid, "name": name, "port": 0, "local_ip": "-", "state": "ACTIVE", "connections": 0, "upload": uint64(0), "download": uint64(0), "upload_rate": float64(0), "download_rate": float64(0), "peers": []map[string]any{}}, ports: map[string]bool{}, ips: map[string]bool{}}
			groups[key] = g
		}
		return g
	}
	for _, row := range items {
		pid, _ := row["pid"].(int)
		name, _ := row["name"].(string)
		if port, _ := row["port"].(int); port > 0 {
			key, _ := row["id"].(string)
			g := get(pid, name, "unknown|"+key)
			g.ports[fmt.Sprintf("%v:%d", row["proto"], port)] = true
		}
		peers, _ := row["peers"].([]map[string]any)
		for _, peer := range peers {
			owner, _ := peer["pid"].(int)
			process, _ := peer["name"].(string)
			if process == "" && owner == pid {
				process = name
			}
			key, _ := peer["id"].(string)
			g := get(owner, process, "unknown|"+key)
			g.row["connections"] = g.row["connections"].(int) + 1
			g.row["peers"] = append(g.row["peers"].([]map[string]any), peer)
			ip, _ := peer["remote"].(string)
			g.ips[ip] = true
			for _, direction := range []string{"upload", "download"} {
				available, _ := peer[direction+"_available"].(bool)
				if available {
					if direction == "upload" {
						g.upCount++
					} else {
						g.downCount++
					}
				}
				bytes, _ := peer[direction].(uint64)
				rate, _ := peer[direction+"_rate"].(float64)
				g.row[direction] = g.row[direction].(uint64) + bytes
				g.row[direction+"_rate"] = g.row[direction+"_rate"].(float64) + rate
			}
		}
	}
	result := make([]map[string]any, 0, len(groups))
	for _, g := range groups {
		ports := []string{}
		for port := range g.ports {
			ports = append(ports, port)
		}
		sort.Strings(ports)
		count := g.row["connections"].(int)
		g.row["listening_ports"] = ports
		g.row["ip_count"] = len(g.ips)
		g.row["upload_available"] = g.upCount > 0 || count == 0
		g.row["download_available"] = g.downCount > 0 || count == 0
		g.row["upload_partial"] = g.upCount > 0 && g.upCount < count
		g.row["download_partial"] = g.downCount > 0 && g.downCount < count
		g.row["total_upload"] = g.row["upload"]
		g.row["total_download"] = g.row["download"]
		result = append(result, g.row)
	}
	sort.Slice(result, func(i, j int) bool { return result[i]["id"].(string) < result[j]["id"].(string) })
	return result
}
