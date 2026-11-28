package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"go.bug.st/serial"
)

func runtimeUnix() bool { return runtime.GOOS != "windows" }

// serialConfig is kept on the host so a serial device can be opened either by
// the browser (Web Serial) or by the WebTerm service itself.  The service mode
// is opt-in and always restricted to an explicit device path.
type serialConfig struct {
	Target   string `json:"target"`
	Device   string `json:"device"`
	BaudRate int    `json:"baud_rate"`
	DataBits int    `json:"data_bits"`
	StopBits int    `json:"stop_bits"`
	Parity   string `json:"parity"`
}

var serialDevicePattern = regexp.MustCompile(`^(?:/dev/(?:tty|cu\.|serial/|pts/)[A-Za-z0-9._+\-/]+|COM[1-9][0-9]*)$`)

func validSerialDevice(device string) bool {
	return serialDevicePattern.MatchString(device) && (strings.HasPrefix(device, "COM") || filepath.ToSlash(filepath.Clean(device)) == device)
}

func (c *serialConfig) normalize() error {
	if c.Target == "" {
		c.Target = "browser"
	}
	if c.Target != "browser" && c.Target != "server" {
		return fmt.Errorf("串口连接方式无效")
	}
	if c.BaudRate == 0 {
		c.BaudRate = 115200
	}
	if c.DataBits == 0 {
		c.DataBits = 8
	}
	if c.StopBits == 0 {
		c.StopBits = 1
	}
	if c.Parity == "" {
		c.Parity = "none"
	}
	if c.BaudRate < 1200 || c.BaudRate > 4000000 || c.DataBits < 5 || c.DataBits > 8 || (c.StopBits != 1 && c.StopBits != 2) || (c.Parity != "none" && c.Parity != "even" && c.Parity != "odd") {
		return fmt.Errorf("串口参数无效")
	}
	if c.Target == "server" {
		c.Device = strings.TrimSpace(c.Device)
		if !validSerialDevice(c.Device) {
			return fmt.Errorf("服务端串口设备必须是 /dev/ttyUSB0、/dev/ttyACM0 或 COM3 这类明确路径")
		}
	} else {
		c.Device = ""
		if c.DataBits != 7 && c.DataBits != 8 {
			return fmt.Errorf("浏览器串口只支持 7 或 8 个数据位")
		}
	}
	return nil
}

func (a *App) allowServerSerial(userID, device string) error {
	if os.Getenv("WEBTERM_SERVER_SERIAL_ENABLED") != "1" {
		return fmt.Errorf("服务端串口未启用，请设置 WEBTERM_SERVER_SERIAL_ENABLED=1")
	}
	var role string
	if a.db.QueryRow("SELECT role FROM users WHERE id=? AND disabled=0", userID).Scan(&role) != nil || role != "admin" {
		return fmt.Errorf("服务端串口仅允许管理员使用")
	}
	if !validSerialDevice(device) {
		return fmt.Errorf("服务端串口设备路径无效")
	}
	if !runtimeUnix() {
		ports, err := serial.GetPortsList()
		if err != nil {
			return fmt.Errorf("读取串口设备失败: %w", err)
		}
		for _, port := range ports {
			if strings.EqualFold(port, device) {
				return nil
			}
		}
		return fmt.Errorf("串口设备不可用: %s", device)
	}
	info, err := os.Stat(device)
	if err != nil {
		return fmt.Errorf("串口设备不可用: %w", err)
	}
	if info.Mode()&os.ModeCharDevice == 0 {
		return fmt.Errorf("串口路径必须指向字符设备")
	}
	return nil
}

func (a *App) listSerialDevices(w http.ResponseWriter, r *http.Request, u user) {
	if os.Getenv("WEBTERM_SERVER_SERIAL_ENABLED") != "1" || u.Role != "admin" {
		apiError(w, 403, "SERIAL_UNAVAILABLE", "服务端串口未启用或当前账户无权限")
		return
	}
	devices, err := serial.GetPortsList()
	if err != nil {
		apiError(w, 502, "SERIAL_LIST_FAILED", err.Error())
		return
	}
	if runtimeUnix() {
		matches, _ := filepath.Glob("/dev/serial/by-id/*")
		devices = append(devices, matches...)
	}
	seen := map[string]bool{}
	items := []map[string]any{}
	for _, device := range devices {
		if seen[device] || !validSerialDevice(device) {
			continue
		}
		if runtimeUnix() {
			info, err := os.Stat(device)
			if err != nil || info.Mode()&os.ModeCharDevice == 0 {
				continue
			}
		}
		seen[device] = true
		items = append(items, map[string]any{"device": device, "name": filepath.Base(device)})
	}
	sort.Slice(items, func(i, j int) bool { return items[i]["device"].(string) < items[j]["device"].(string) })
	jsonOut(w, 200, map[string]any{"items": items, "enabled": true})
}

func (term *terminalSession) dialSerial(ctx context.Context, h host) (*terminalBackend, error) {
	if h.Serial.Target != "server" {
		return nil, fmt.Errorf("当前串口配置由浏览器连接")
	}
	if err := term.app.allowServerSerial(term.UserID, h.Serial.Device); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// The native driver applies the requested mode on Linux, macOS and Windows
	// and rejects unsupported settings instead of silently using OS defaults.
	mode := serial.Mode{BaudRate: h.Serial.BaudRate, DataBits: h.Serial.DataBits, StopBits: serial.OneStopBit, Parity: serial.NoParity}
	if h.Serial.StopBits == 2 {
		mode.StopBits = serial.TwoStopBits
	}
	if h.Serial.Parity == "even" {
		mode.Parity = serial.EvenParity
	} else if h.Serial.Parity == "odd" {
		mode.Parity = serial.OddParity
	}
	stream, err := serial.Open(h.Serial.Device, &mode)
	if err != nil {
		return nil, fmt.Errorf("打开串口失败: %w", err)
	}
	if err := ctx.Err(); err != nil {
		stream.Close()
		return nil, err
	}
	term.Persistent = false
	return &terminalBackend{stdin: stream, stdout: stream, native: stream, release: func(bool) { _ = stream.Close() }, done: make(chan struct{})}, nil
}
