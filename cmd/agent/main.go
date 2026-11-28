package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	gnet "github.com/shirou/gopsutil/v4/net"
	"github.com/shirou/gopsutil/v4/sensors"
)

type collector struct {
	previous        map[string]gnet.IOCountersStat
	at              time.Time
	previousDisk    map[string]disk.IOCountersStat
	diskAt          time.Time
	previousSwapIn  uint64
	previousSwapOut uint64
	swapAt          time.Time
	hardware        map[string]any
	hardwareAt      time.Time
}

var smartHealthPattern = regexp.MustCompile(`(?i)SMART overall-health self-assessment test result:\s*([^\r\n]+)`)
var smartTemperaturePattern = regexp.MustCompile(`(?im)^(?:194\s+)?Temperature[^\r\n]*?([0-9]+)(?:\s|$)`)

func parseNVIDIACSV(raw string) []map[string]any {
	reader := csv.NewReader(strings.NewReader(raw))
	reader.TrimLeadingSpace = true
	reader.FieldsPerRecord = -1
	items := []map[string]any{}
	for {
		fields, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil || len(fields) < 2 {
			continue
		}
		for i := range fields {
			fields[i] = strings.TrimSpace(fields[i])
		}
		item := map[string]any{"index": fields[0], "name": fields[1]}
		if len(fields) > 2 {
			if value, err := strconv.ParseFloat(fields[2], 64); err == nil {
				item["temperature_c"] = value
			}
		}
		if len(fields) > 3 {
			if value, err := strconv.ParseFloat(fields[3], 64); err == nil {
				item["utilization_percent"] = value
			}
		}
		if len(fields) > 4 {
			if value, err := strconv.ParseFloat(fields[4], 64); err == nil {
				item["memory_total_mib"] = value
			}
		}
		if len(fields) > 5 {
			if value, err := strconv.ParseFloat(fields[5], 64); err == nil {
				item["memory_used_mib"] = value
			}
		}
		if len(fields) > 6 {
			if value, err := strconv.ParseFloat(fields[6], 64); err == nil {
				item["fan_percent"] = value
			}
		}
		if len(fields) > 7 {
			if value, err := strconv.ParseFloat(fields[7], 64); err == nil {
				item["power_watts"] = value
			}
		}
		if len(fields) > 8 {
			if value, err := strconv.ParseFloat(fields[8], 64); err == nil {
				item["power_limit_watts"] = value
			}
		}
		items = append(items, item)
	}
	return items
}

func optionalHardware(ctx context.Context) map[string]any {
	result := map[string]any{}
	if values, err := sensors.TemperaturesWithContext(ctx); err == nil && len(values) > 0 {
		temperatures := make([]map[string]any, 0, len(values))
		for _, value := range values {
			if value.Temperature == 0 && value.High == 0 && value.Critical == 0 {
				continue
			}
			temperatures = append(temperatures, map[string]any{"sensor": value.SensorKey, "temperature_c": value.Temperature, "high_c": value.High, "critical_c": value.Critical})
		}
		if len(temperatures) > 0 {
			result["temperatures"] = temperatures
		}
	}
	if executable, err := exec.LookPath("nvidia-smi"); err == nil {
		commandCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		raw, runErr := exec.CommandContext(commandCtx, executable, "--query-gpu=index,name,temperature.gpu,utilization.gpu,memory.total,memory.used,fan.speed,power.draw,power.limit", "--format=csv,noheader,nounits").Output()
		cancel()
		if runErr == nil {
			if gpus := parseNVIDIACSV(string(raw)); len(gpus) > 0 {
				result["gpus"] = gpus
			}
		}
	}
	if executable, err := exec.LookPath("smartctl"); err == nil {
		commandCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		scan, runErr := exec.CommandContext(commandCtx, executable, "--scan-open").CombinedOutput()
		cancel()
		if runErr == nil {
			devices := []map[string]any{}
			for _, line := range strings.Split(string(scan), "\n") {
				fields := strings.Fields(line)
				if len(fields) == 0 || !strings.HasPrefix(fields[0], "/dev/") {
					continue
				}
				device := map[string]any{"device": fields[0], "available": true}
				deviceType := ""
				if len(fields) >= 3 && fields[1] == "-d" {
					deviceType = fields[2]
				} else if len(fields) >= 2 && strings.HasPrefix(fields[1], "-d") {
					deviceType = strings.TrimPrefix(fields[1], "-d")
				}
				if deviceType != "" {
					device["type"] = deviceType
				}
				checkCtx, checkCancel := context.WithTimeout(commandCtx, 500*time.Millisecond)
				args := []string{"-H", "-A", fields[0]}
				if deviceType != "" {
					args = []string{"-d", deviceType, "-H", "-A", fields[0]}
				}
				check, checkErr := exec.CommandContext(checkCtx, executable, args...).CombinedOutput()
				checkCancel()
				if checkErr == nil || len(check) > 0 {
					if match := smartHealthPattern.FindStringSubmatch(string(check)); len(match) == 2 {
						device["health"] = strings.TrimSpace(match[1])
					}
					if match := smartTemperaturePattern.FindStringSubmatch(string(check)); len(match) == 2 {
						if value, parseErr := strconv.ParseFloat(match[1], 64); parseErr == nil {
							device["temperature_c"] = value
						}
					}
				}
				devices = append(devices, device)
				if len(devices) >= 16 {
					break
				}
			}
			if len(devices) > 0 {
				result["smart"] = devices
			}
		}
	}
	return result
}

func (c *collector) sample(ctx context.Context) (map[string]any, error) {
	v, err := mem.VirtualMemoryWithContext(ctx)
	if err != nil {
		return nil, err
	}
	result := map[string]any{"memory_total": v.Total, "memory_used": v.Total - v.Available, "memory_free": v.Free, "memory_available": v.Available, "memory_buffers": v.Buffers, "memory_cached": v.Cached, "memory_shared": v.Shared, "memory_percent": float64(v.Total-v.Available) / float64(v.Total) * 100}
	if percentages, err := cpu.PercentWithContext(ctx, 0, false); err == nil && len(percentages) > 0 {
		result["cpu"] = percentages[0]
	}
	if percentages, err := cpu.PercentWithContext(ctx, 0, true); err == nil {
		result["cpu_cores"] = percentages
	}
	if times, err := cpu.TimesWithContext(ctx, false); err == nil {
		result["cpu_times"] = times
	}
	if info, err := cpu.InfoWithContext(ctx); err == nil && len(info) > 0 {
		result["cpu_model"] = info[0].ModelName
	}
	if avg, err := load.AvgWithContext(ctx); err == nil {
		result["load1"] = avg.Load1
		result["load5"] = avg.Load5
		result["load15"] = avg.Load15
	}
	if swap, err := mem.SwapMemoryWithContext(ctx); err == nil {
		result["swap_total"] = swap.Total
		result["swap_used"] = swap.Used
		result["swap"] = swap
		now := time.Now()
		if !c.swapAt.IsZero() && now.After(c.swapAt) {
			seconds := now.Sub(c.swapAt).Seconds()
			if seconds > 0 && swap.Sin >= c.previousSwapIn {
				result["swap_in_rate"] = float64(swap.Sin-c.previousSwapIn) / seconds
			}
			if seconds > 0 && swap.Sout >= c.previousSwapOut {
				result["swap_out_rate"] = float64(swap.Sout-c.previousSwapOut) / seconds
			}
		}
		c.previousSwapIn, c.previousSwapOut, c.swapAt = swap.Sin, swap.Sout, now
	}
	root := "/"
	if os.PathSeparator == '\\' {
		root = os.Getenv("SystemDrive") + "\\"
	}
	usage, err := disk.UsageWithContext(ctx, root)
	if err != nil {
		return nil, err
	}
	result["disk_total"] = usage.Total
	result["disk_used"] = usage.Used
	result["disk_percent"] = usage.UsedPercent
	partitions, _ := disk.PartitionsWithContext(ctx, false)
	disks := []map[string]any{}
	for _, p := range partitions {
		if d, e := disk.UsageWithContext(ctx, p.Mountpoint); e == nil {
			disks = append(disks, map[string]any{"device": p.Device, "mountpoint": p.Mountpoint, "fstype": p.Fstype, "total": d.Total, "used": d.Used, "free": d.Free, "percent": d.UsedPercent, "inodes_total": d.InodesTotal, "inodes_used": d.InodesUsed, "inodes_percent": d.InodesUsedPercent})
		}
	}
	result["disks"] = disks
	if counters, err := disk.IOCountersWithContext(ctx); err == nil {
		result["disk_io_counters"] = counters
		now := time.Now()
		items := make([]map[string]any, 0, len(counters))
		seconds := now.Sub(c.diskAt).Seconds()
		for name, current := range counters {
			item := map[string]any{
				"name":        name,
				"read_bytes":  current.ReadBytes,
				"write_bytes": current.WriteBytes,
				"read_rate":   0.0,
				"write_rate":  0.0,
			}
			if previous, ok := c.previousDisk[name]; ok && seconds > 0 {
				if current.ReadBytes >= previous.ReadBytes {
					item["read_rate"] = float64(current.ReadBytes-previous.ReadBytes) / seconds
				}
				if current.WriteBytes >= previous.WriteBytes {
					item["write_rate"] = float64(current.WriteBytes-previous.WriteBytes) / seconds
				}
			}
			items = append(items, item)
		}
		if len(items) > 0 {
			sort.Slice(items, func(i, j int) bool { return fmt.Sprint(items[i]["name"]) < fmt.Sprint(items[j]["name"]) })
			if len(items) > 128 {
				items = items[:128]
			}
			result["disk_io"] = items
		}
		c.previousDisk, c.diskAt = counters, now
	}
	if info, err := host.InfoWithContext(ctx); err == nil {
		result["hostname"] = info.Hostname
		result["os"] = info.Platform + " " + info.PlatformVersion
		result["kernel"] = info.KernelVersion
		result["uptime_seconds"] = info.Uptime
		result["boot_time"] = info.BootTime
		result["process_count"] = info.Procs
		result["platform"] = info.OS
	}
	if c.hardware == nil || time.Since(c.hardwareAt) >= 10*time.Second {
		c.hardware = optionalHardware(ctx)
		c.hardwareAt = time.Now()
	}
	for key, value := range c.hardware {
		result[key] = value
	}
	now := time.Now()
	stats, _ := gnet.IOCountersWithContext(ctx, true)
	interfaces := []map[string]any{}
	var rx, tx float64
	next := map[string]gnet.IOCountersStat{}
	for _, s := range stats {
		next[s.Name] = s
		if s.Name == "lo" || strings.Contains(strings.ToLower(s.Name), "loopback") {
			continue
		}
		var down, up float64
		if prev, ok := c.previous[s.Name]; ok && now.After(c.at) {
			sec := now.Sub(c.at).Seconds()
			if s.BytesRecv >= prev.BytesRecv {
				down = float64(s.BytesRecv-prev.BytesRecv) / sec
			}
			if s.BytesSent >= prev.BytesSent {
				up = float64(s.BytesSent-prev.BytesSent) / sec
			}
		}
		rx += down
		tx += up
		interfaces = append(interfaces, map[string]any{"name": s.Name, "network_rx": down, "network_tx": up, "rx_total": s.BytesRecv, "tx_total": s.BytesSent, "rx_errors": s.Errin, "tx_errors": s.Errout, "rx_drops": s.Dropin, "tx_drops": s.Dropout})
	}
	c.previous = next
	c.at = now
	result["interfaces"] = interfaces
	result["network_rx"] = rx
	result["network_tx"] = tx
	result["at"] = now.Unix()
	result["source"] = "agent"
	return result, nil
}

func main() {
	endpoint := flag.String("url", os.Getenv("WEBTERM_AGENT_URL"), "Host metrics POST URL")
	tokenFile := flag.String("token-file", os.Getenv("WEBTERM_AGENT_TOKEN_FILE"), "File containing host-scoped bearer token")
	interval := flag.Duration("interval", time.Second, "Collection interval (100ms to 60s)")
	once := flag.Bool("once", false, "Collect one sample and print JSON without uploading")
	flag.Parse()
	if *interval < 100*time.Millisecond || *interval > time.Minute {
		log.Fatal("interval must be 100ms to 60s")
	}
	p, err := url.Parse(*endpoint)
	if !*once && (err != nil || p.Hostname() == "" || p.Scheme != "https" && p.Scheme != "http") {
		log.Fatal("url must be an HTTP/HTTPS host metrics endpoint")
	}
	token := strings.TrimSpace(os.Getenv("WEBTERM_AGENT_TOKEN"))
	if *tokenFile != "" {
		b, err := os.ReadFile(*tokenFile)
		if err != nil {
			log.Fatal("cannot read token file")
		}
		token = strings.TrimSpace(string(b))
	}
	if !*once && token == "" {
		log.Fatal("set WEBTERM_AGENT_TOKEN or --token-file")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	c := &collector{}
	ticker := time.NewTicker(*interval)
	defer ticker.Stop()
	for {
		metrics, err := c.sample(ctx)
		if err != nil {
			log.Printf("collection failed: %v", err)
		} else if *once {
			_ = json.NewEncoder(os.Stdout).Encode(metrics)
			return
		} else {
			body, _ := json.Marshal(map[string]any{"at": time.Now().Unix(), "metrics": metrics})
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, *endpoint, bytes.NewReader(body))
			if err != nil {
				log.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				if ctx.Err() == nil {
					log.Printf("upload failed: %v", err)
				}
			} else {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				resp.Body.Close()
				if resp.StatusCode != http.StatusAccepted {
					log.Printf("upload failed: HTTP %d", resp.StatusCode)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
