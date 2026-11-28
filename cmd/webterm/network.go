package main

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/netip"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// Collect each address family separately: old ss versions print IPv4
// wildcard listeners as "*", while IPv6 listeners must remain distinct.
const networkListCommand = `export LC_ALL=C; exec 2>/dev/null; printf '__BEGIN__\n'
printf '__ENDIAN__\n'; printf '\001\000' | od -An -tu2
ss_ok=0
if command -v ss >/dev/null 2>&1; then
  for family in 4 6; do
    if sockets=$(ss -tunapie -$family) || sockets=$(ss -tunapi -$family) || sockets=$(ss -tunap -$family) || sockets=$(ss -tuna -$family); then
      printf '__SS%s__\n%s\n__OK__\n' "$family" "$sockets"; ss_ok=1
    else
      printf '__PROC__\n'
      suffix=''; if test "$family" -eq 6; then suffix=6; fi
      for table in tcp$suffix udp$suffix; do
        if test -r /proc/net/$table; then
          printf '__TABLE_%s__\n' "$table"; if cat /proc/net/$table; then printf '__OK__\n'; ss_ok=1; fi
        fi
      done
    fi
  done
fi
if test "$ss_ok" -eq 0 && command -v netstat >/dev/null 2>&1; then
  if sockets=$(netstat -tunap) || sockets=$(netstat -tuna) || sockets=$(netstat -an); then
    printf '__NETSTAT__\n%s\n__OK__\n' "$sockets"; ss_ok=1
  fi
fi
if test "$ss_ok" -eq 0; then
  printf '__PROC__\n'
  for table in tcp tcp6 udp udp6; do
    if test -r /proc/net/$table; then
      printf '__TABLE_%s__\n' "$table"; if cat /proc/net/$table; then printf '__OK__\n'; fi
    fi
  done
fi
printf '__CT__\n'
if test -r /proc/net/nf_conntrack; then head -n 4000 /proc/net/nf_conntrack
elif test -r /proc/net/ip_conntrack; then head -n 4000 /proc/net/ip_conntrack; fi
printf '__DEV__\n'; cat /proc/net/dev
printf '__END__\n'; true`

const unixNetworkCommand = `export LC_ALL=C; exec 2>/dev/null; printf '__BEGIN__\n'
network_ok=0
if command -v ss >/dev/null 2>&1; then
  printf '__SS4__\n'; if ss -tunapi -4 || ss -tunap -4; then printf '__OK__\n'; network_ok=1; fi
  printf '__SS6__\n'; if ss -tunapi -6 || ss -tunap -6; then printf '__OK__\n'; network_ok=1; fi
fi
if test "$network_ok" -eq 0 && command -v sockstat >/dev/null 2>&1; then
  printf '__SOCKSTAT__\n'; if sockstat -46; then printf '__OK__\n'; network_ok=1; fi
fi
if test "$network_ok" -eq 0 && command -v netstat >/dev/null 2>&1; then
  # BSD/macOS expose address families with -f. A few vendor Unix netstat
  # implementations reject that flag, so fall back to their portable -an form.
  netstat_family=0
  printf '__BSDNETSTAT__\n'; if netstat -an -f inet; then printf '__OK__\n'; netstat_family=1; fi
  printf '__BSDNETSTAT__\n'; if netstat -an -f inet6; then printf '__OK__\n'; netstat_family=1; fi
  if test "$netstat_family" -eq 0; then
    printf '__NETSTAT__\n'; if netstat -an; then printf '__OK__\n'; network_ok=1; fi
  else
    network_ok=1
  fi
fi
printf '__IFACES__\n'; netstat -ibn
printf '__END__\n'; true`

const windowsNetworkScript = `$ErrorActionPreference='SilentlyContinue'
$names=@{}; Get-Process | ForEach-Object { $names[[int]$_.Id]=$_.ProcessName }
$rows=@(); $tcpRows=@(); $udpRows=@()
$tcpOK=$false; $udpOK=$false
$tcpGetter=Get-Command Get-NetTCPConnection -ErrorAction SilentlyContinue
if ($null -ne $tcpGetter) {
  try { $tcpRows=@(Get-NetTCPConnection -ErrorAction Stop); $tcpOK=$true } catch {}
  $rows += @($tcpRows | ForEach-Object {
    @{pid=[int]$_.OwningProcess; name=$names[[int]$_.OwningProcess]; proto='tcp';
      local_ip=$_.LocalAddress; port=[int]$_.LocalPort; remote=$_.RemoteAddress;
      peer_port=[int]$_.RemotePort; state=[string]$_.State}
  })
  try { $udpRows=@(Get-NetUDPEndpoint -ErrorAction Stop); $udpOK=$true } catch {}
  $rows += @($udpRows | ForEach-Object {
    @{pid=[int]$_.OwningProcess; name=$names[[int]$_.OwningProcess]; proto='udp';
      local_ip=$_.LocalAddress; port=[int]$_.LocalPort; remote=''; peer_port=0; state='UNCONN'}
  })
}
if (-not $tcpOK -or -not $udpOK) {
  # Get-NetTCPConnection is absent on older Windows Server releases.  Parse
  # the built-in netstat output so those hosts still expose sockets and PIDs.
  function Add-NetstatEndpoint([string]$line) {
    $parts=$line.Trim() -split '\s+'
    if ($parts.Count -lt 4) { return }
    $proto=$parts[0].ToLowerInvariant()
    if ($proto -eq 'tcp' -and $parts.Count -ge 5) {
      $local=$parts[1]; $remote=$parts[2]; $state=$parts[3]; $ownerId=0; [void][int]::TryParse($parts[4],[ref]$ownerId)
    } elseif ($proto -eq 'udp' -and $parts.Count -ge 4) {
      $local=$parts[1]; $remote=$parts[2]; $state='UNCONN'; $ownerId=0; [void][int]::TryParse($parts[3],[ref]$ownerId)
    } else { return }
    $localIP=$local; $localPort=0; $remoteIP=$remote; $remotePort=0
    if ($local -match '^\[(.*)\]:(\d+)$') { $localIP=$Matches[1]; $localPort=[int]$Matches[2] }
    elseif ($local -match '^(.+):(\d+)$') { $localIP=$Matches[1]; $localPort=[int]$Matches[2] }
    if ($remote -match '^\[(.*)\]:(\d+)$') { $remoteIP=$Matches[1]; $remotePort=[int]$Matches[2] }
    elseif ($remote -match '^(.+):(\d+)$') { $remoteIP=$Matches[1]; $remotePort=[int]$Matches[2] }
    elseif ($remote -eq '*:*' -or $remote -eq '*') { $remoteIP=''; $remotePort=0 }
    $script:rows += @{pid=$ownerId; name=$names[$ownerId]; proto=$proto; local_ip=$localIP; port=$localPort;
      remote=$remoteIP; peer_port=$remotePort; state=$state}
  }
  if (-not $tcpOK) {
    netstat -ano -p tcp | ForEach-Object { Add-NetstatEndpoint $_ }; $tcpOK=($LASTEXITCODE -eq 0)
  }
  if (-not $udpOK) {
    netstat -ano -p udp | ForEach-Object { Add-NetstatEndpoint $_ }; $udpOK=($LASTEXITCODE -eq 0)
  }
}
$rx=0L; $tx=0L; $dev=$false
try { Get-NetAdapterStatistics -ErrorAction Stop | ForEach-Object {
  $rx+=[long]$_.ReceivedBytes; $tx+=[long]$_.SentBytes; $dev=$true
} } catch {}
if (-not $dev) {
  $rx=0L; $tx=0L
  try { [System.Net.NetworkInformation.NetworkInterface]::GetAllNetworkInterfaces() | ForEach-Object {
    if ($_.NetworkInterfaceType -ne [System.Net.NetworkInformation.NetworkInterfaceType]::Loopback) {
      $stats=$_.GetIPv4Statistics(); $rx+=[long]$stats.BytesReceived; $tx+=[long]$stats.BytesSent; $dev=$true
    }
  } } catch {}
}
[Console]::WriteLine('__WINDOWS__')
@{sockets=@($rows); socket_available=($tcpOK -or $udpOK); connections_partial=(-not $tcpOK -or -not $udpOK);
  device_rx=$rx; device_tx=$tx; device_available=$dev} | ConvertTo-Json -Depth 5 -Compress`

func windowsNetworkCommand() string {
	chars := utf16.Encode([]rune(windowsNetworkScript))
	data := make([]byte, len(chars)*2)
	for i, char := range chars {
		binary.LittleEndian.PutUint16(data[i*2:], char)
	}
	return "powershell.exe -NoProfile -NonInteractive -EncodedCommand " + base64.StdEncoding.EncodeToString(data)
}

var (
	networkUsersPattern = regexp.MustCompile(`\("([^"]+)",pid=(\d+)`)
	networkInodePattern = regexp.MustCompile(`\bino:(\d+)`)
	networkBytesPattern = regexp.MustCompile(`\b(bytes_sent|bytes_acked|bytes_received):(\d+)`)
)

type socketRecord struct {
	pid, port, peerPort  int
	name, proto, state   string
	localIP, remote      string
	family, inode        string
	up, down             uint64
	hasUp, hasDown       bool
	upSource, downSource string
}

func dportOf(address string) string {
	index := strings.LastIndex(address, ":")
	if index < 0 {
		return ""
	}
	return address[index+1:]
}

func networkIP(ip string) string {
	ip = strings.Trim(ip, "[]")
	if addr, err := netip.ParseAddr(ip); err == nil {
		return addr.Unmap().String()
	}
	return ip
}

func networkAddress(value string, bsd bool) (string, int) {
	index := strings.LastIndex(value, ":")
	// BSD uses 127.0.0.1.22 / ::1.22 while Linux and Windows use a
	// colon. Portable netstat fallbacks may use either layout.
	if dot := strings.LastIndex(value, "."); dot > index {
		index = dot
	}
	if index < 0 {
		return "", 0
	}
	port, _ := strconv.Atoi(value[index+1:])
	return strings.Trim(value[:index], "[]"), port
}

func networkFamily(ip string) string {
	if strings.Contains(ip, ":") {
		return "6"
	}
	return "4"
}

func networkState(state string) string {
	switch strings.ToUpper(strings.ReplaceAll(state, "_", "-")) {
	case "LISTEN", "LISTENING":
		return "LISTEN"
	case "ESTABLISHED", "ESTAB":
		return "ESTAB"
	case "SYNRECEIVED", "SYN-RECV":
		return "SYN-RECV"
	case "TIMEWAIT", "TIME-WAIT":
		return "TIME-WAIT"
	case "CLOSEWAIT", "CLOSE-WAIT":
		return "CLOSE-WAIT"
	case "CLOSED", "CLOSE":
		return "CLOSE"
	case "SYNSENT", "SYN-SENT":
		return "SYN-SENT"
	case "FINWAIT1", "FIN-WAIT-1":
		return "FIN-WAIT-1"
	case "FINWAIT2", "FIN-WAIT-2":
		return "FIN-WAIT-2"
	case "LASTACK", "LAST-ACK":
		return "LAST-ACK"
	case "":
		return "UNCONN"
	default:
		return strings.ToUpper(state)
	}
}

func (s socketRecord) listening() bool {
	return s.state == "LISTEN" || (s.proto == "udp" && s.peerPort == 0)
}

func (s socketRecord) key() string {
	// inode distinguishes reopened sockets that reuse a four-tuple.
	return fmt.Sprintf("%s|%s|%s:%d|%s:%d|%s", s.proto, s.family,
		s.localIP, s.port, s.remote, s.peerPort, s.inode)
}

func parseNetworkRecord(line, mode, family string) (socketRecord, bool) {
	var s socketRecord
	fields := strings.Fields(line)
	if mode == "sockstat" {
		if len(fields) < 7 || (!strings.HasPrefix(fields[4], "tcp") && !strings.HasPrefix(fields[4], "udp")) {
			return s, false
		}
		s.name, s.pid = fields[1], mustInt(fields[2])
		s.proto, s.family = fields[4][:3], strings.TrimPrefix(fields[4], fields[4][:3])
		s.localIP, s.port = networkAddress(fields[5], false)
		s.remote, s.peerPort = networkAddress(fields[6], false)
		s.state = "ESTAB"
		if s.peerPort == 0 {
			s.state = "UNCONN"
			if s.proto == "tcp" {
				s.state = "LISTEN"
			}
		}
	} else {
		if len(fields) < 5 || (!strings.HasPrefix(fields[0], "tcp") && !strings.HasPrefix(fields[0], "udp")) {
			return s, false
		}
		s.proto = fields[0][:3]
		ss := mode == "ss" || (len(fields) >= 6 && !isNetworkNumber(fields[1]))
		if ss {
			if len(fields) < 6 {
				return s, false
			}
			s.state = networkState(fields[1])
			s.localIP, s.port = networkAddress(fields[4], false)
			s.remote, s.peerPort = networkAddress(fields[5], false)
			owners := networkUsersPattern.FindAllStringSubmatch(line, -1)
			for _, owner := range owners {
				pid := mustInt(owner[2])
				// Prefer the oldest owner of an inherited/shared listener.
				if s.pid == 0 || pid < s.pid {
					s.name, s.pid = owner[1], pid
				}
			}
			if match := networkInodePattern.FindStringSubmatch(line); match != nil {
				s.inode = match[1]
			}
		} else {
			bsd := mode == "bsd"
			s.localIP, s.port = networkAddress(fields[3], bsd)
			s.remote, s.peerPort = networkAddress(fields[4], bsd)
			s.state = "UNCONN"
			ownerIndex := 5
			if s.proto == "tcp" && len(fields) > 5 {
				s.state = networkState(fields[5])
				ownerIndex = 6
			}
			if ownerIndex < len(fields) {
				if owner := strings.SplitN(fields[ownerIndex], "/", 2); len(owner) == 2 {
					s.pid, s.name = mustInt(owner[0]), owner[1]
				}
			}
			if strings.HasSuffix(fields[0], "6") {
				family = "6"
			}
		}
	}
	if s.port <= 0 || s.port > 65535 {
		return s, false
	}
	if family != "" {
		s.family = family
	}
	if s.family == "" {
		s.family = networkFamily(s.localIP)
	}
	if s.localIP == "*" {
		s.localIP = "0.0.0.0"
		if strings.Contains(s.family, "6") {
			s.localIP = "::"
		}
	}
	s.localIP, s.remote = networkIP(s.localIP), networkIP(s.remote)
	return s, true
}

func mustInt(value string) int {
	n, _ := strconv.Atoi(value)
	return n
}

func isNetworkNumber(value string) bool {
	_, err := strconv.ParseUint(value, 10, 64)
	return err == nil
}

func readTCPInfo(s *socketRecord, line string) {
	values := map[string]uint64{}
	for _, match := range networkBytesPattern.FindAllStringSubmatch(line, -1) {
		values[match[1]], _ = strconv.ParseUint(match[2], 10, 64)
	}
	if up, ok := values["bytes_sent"]; ok {
		s.up, s.hasUp = up, true
		s.upSource = "tcp_sent"
	} else if up, ok := values["bytes_acked"]; ok {
		s.up, s.hasUp = up, true
		s.upSource = "tcp_acked"
	}
	if down, ok := values["bytes_received"]; ok {
		s.down, s.hasDown = down, true
		s.downSource = "tcp_received"
	}
}

// Parse complete samples even when the socket list is genuinely empty.
// A missing final marker, an unsupported command, or arbitrary shell output
// must not replace a valid snapshot.
func parseNetworkSockets(raw string) map[string]any {
	if strings.Contains(raw, "__BEGIN__") && !strings.Contains(raw, "__END__") {
		return nil
	}
	if index := strings.Index(raw, "__WINDOWS__"); index >= 0 {
		return parseWindowsNetwork(raw[index+len("__WINDOWS__"):])
	}
	var records []socketRecord
	var ctLines []string
	mode, family, section, table := "", "", "sockets", ""
	var procOrder binary.ByteOrder = binary.LittleEndian
	current := -1
	success, device, conntrack := false, false, false
	devRx, devTx := uint64(0), uint64(0)
	ifaceHeader := []string{}
	ifaces := map[string]portCounters{}
	for _, rawLine := range strings.Split(raw, "\n") {
		line := strings.TrimSpace(rawLine)
		switch line {
		case "__BEGIN__":
			records = nil
			current = -1
			continue
		case "__SS4__", "__SS6__":
			section, mode, family, current = "sockets", "ss", line[4:5], -1
			continue
		case "__NETSTAT__", "__BSDNETSTAT__", "__SOCKSTAT__":
			section, family, current = "sockets", "", -1
			mode = map[string]string{"__NETSTAT__": "netstat", "__BSDNETSTAT__": "bsd", "__SOCKSTAT__": "sockstat"}[line]
			continue
		case "__PROC__":
			section = "proc"
			continue
		case "__ENDIAN__":
			section = "endian"
			continue
		case "__OK__":
			success = true
			continue
		case "__CT__":
			section, current = "conntrack", -1
			continue
		case "__DEV__":
			section, current = "dev", -1
			continue
		case "__IFACES__":
			section, current = "ifaces", -1
			continue
		case "__CONNTRACK_ON__":
			section = "ctflag"
			continue
		case "__END__":
			section = "end"
			continue
		}
		if line == "" || section == "end" {
			continue
		}
		switch section {
		case "endian":
			if line == "256" {
				procOrder = binary.BigEndian
			}
		case "ctflag":
			conntrack = line == "yes"
		case "conntrack":
			ctLines = append(ctLines, line)
			conntrack = true
		case "dev":
			if index := strings.Index(line, ":"); index > 0 {
				fields := strings.Fields(line[index+1:])
				if len(fields) >= 9 {
					rx, rxErr := strconv.ParseUint(fields[0], 10, 64)
					tx, txErr := strconv.ParseUint(fields[8], 10, 64)
					if rxErr == nil && txErr == nil {
						devRx, devTx, device = devRx+rx, devTx+tx, true
					}
				}
			}
		case "ifaces":
			fields := strings.Fields(line)
			if strings.HasPrefix(line, "Name") {
				ifaceHeader = fields
			} else {
				for i, label := range ifaceHeader {
					if i < len(fields) && (label == "Ibytes" || label == "Obytes") {
						value, err := strconv.ParseUint(fields[i], 10, 64)
						if err == nil {
							counters := ifaces[fields[0]]
							if label == "Ibytes" && value > counters.down {
								counters.down = value
							}
							if label == "Obytes" && value > counters.up {
								counters.up = value
							}
							ifaces[fields[0]], device = counters, true
						}
					}
				}
			}
		case "proc":
			if strings.HasPrefix(line, "__TABLE_") {
				table = strings.TrimSuffix(strings.TrimPrefix(line, "__TABLE_"), "__")
			} else if s, ok := parseProcSocketOrder(line, table, procOrder); ok {
				records = append(records, s)
			}
		case "sockets":
			if s, ok := parseNetworkRecord(line, mode, family); ok {
				readTCPInfo(&s, line)
				records = append(records, s)
				current = len(records) - 1
			} else if current >= 0 && !strings.HasPrefix(line, "tcp") && !strings.HasPrefix(line, "udp") {
				readTCPInfo(&records[current], line)
			} else {
				current = -1
			}
		}
	}
	for _, counters := range ifaces {
		devRx, devTx = devRx+counters.down, devTx+counters.up
	}
	if len(records) == 0 && !success {
		return nil
	}
	supplementConntrack(records, ctLines)
	result := groupNetworkSockets(records)
	result["conntrack"], result["device_available"] = conntrack, device
	result["device_rx"], result["device_tx"] = devRx, devTx
	result["captured_at"] = time.Now().UnixMilli()
	return result
}

func parseProcSocket(line, table string) (socketRecord, bool) {
	return parseProcSocketOrder(line, table, binary.LittleEndian)
}

func parseProcSocketOrder(line, table string, order binary.ByteOrder) (socketRecord, bool) {
	var s socketRecord
	fields := strings.Fields(line)
	if len(fields) < 10 || !strings.HasSuffix(fields[0], ":") || len(table) < 3 {
		return s, false
	}
	decode := func(value string) (string, int) {
		parts := strings.SplitN(value, ":", 2)
		if len(parts) != 2 {
			return "", 0
		}
		port, _ := strconv.ParseUint(parts[1], 16, 16)
		var data []byte
		for i := 0; i+8 <= len(parts[0]); i += 8 {
			word, err := strconv.ParseUint(parts[0][i:i+8], 16, 32)
			if err != nil {
				return "", 0
			}
			block := make([]byte, 4)
			order.PutUint32(block, uint32(word))
			data = append(data, block...)
		}
		addr, ok := netip.AddrFromSlice(data)
		if !ok {
			return "", 0
		}
		return addr.Unmap().String(), int(port)
	}
	s.localIP, s.port = decode(fields[1])
	s.remote, s.peerPort = decode(fields[2])
	// tx_queue:rx_queue and tr:tm_when each occupy one whitespace field, so
	// inode is normally field 9.  Vendor kernels occasionally insert one
	// accounting column; retain field 10 only when the documented slot is a
	// zero placeholder and the alternate slot is a real inode.
	s.proto, s.family, s.inode = table[:3], "4", procSocketInode(fields)
	if strings.HasSuffix(table, "6") {
		s.family = "6"
	}
	states := map[string]string{"01": "ESTAB", "02": "SYN-SENT", "03": "SYN-RECV",
		"04": "FIN-WAIT-1", "05": "FIN-WAIT-2", "06": "TIME-WAIT", "07": "UNCONN",
		"08": "CLOSE-WAIT", "09": "LAST-ACK", "0A": "LISTEN", "0B": "CLOSING"}
	s.state = states[strings.ToUpper(fields[3])]
	return s, s.port > 0
}

func procSocketInode(fields []string) string {
	if len(fields) > 10 {
		first, firstErr := strconv.ParseUint(fields[9], 10, 64)
		alternate, alternateErr := strconv.ParseUint(fields[10], 10, 64)
		if firstErr == nil && alternateErr == nil && first == 0 && alternate > 0 {
			return fields[10]
		}
	}
	return fields[9]
}

func supplementConntrack(records []socketRecord, lines []string) {
	counters := map[string]portCounters{}
	key := func(proto, local string, port int, remote string, peerPort int) string {
		return fmt.Sprintf("%s|%s:%d|%s:%d", proto, networkIP(local), port, networkIP(remote), peerPort)
	}
	for _, line := range lines {
		original, reply := map[string]string{}, map[string]string{}
		direction, proto := original, ""
		for _, field := range strings.Fields(line) {
			if field == "tcp" || field == "udp" {
				proto = field
			}
			pair := strings.SplitN(field, "=", 2)
			if len(pair) != 2 {
				continue
			}
			if pair[0] == "src" && original["src"] != "" {
				direction = reply
			}
			direction[pair[0]] = pair[1]
		}
		if proto == "" {
			continue
		}
		requestBytes, requestOK := original["bytes"]
		replyBytes, replyOK := reply["bytes"]
		// Also support older accounting extensions with reply_bytes.
		if value := original["reply_bytes"]; value != "" {
			replyBytes, replyOK = value, true
		}
		if value := reply["reply_bytes"]; value != "" {
			requestBytes, requestOK = replyBytes, replyOK
			replyBytes, replyOK = value, true
		}
		if !requestOK && !replyOK {
			continue
		}
		sent, _ := strconv.ParseUint(requestBytes, 10, 64)
		received, _ := strconv.ParseUint(replyBytes, 10, 64)
		counters[key(proto, original["src"], mustInt(original["sport"]), original["dst"], mustInt(original["dport"]))] = portCounters{up: sent, down: received, hasUp: requestOK, hasDown: replyOK}
		counters[key(proto, original["dst"], mustInt(original["dport"]), original["src"], mustInt(original["sport"]))] = portCounters{up: received, down: sent, hasUp: replyOK, hasDown: requestOK}
	}
	for i := range records {
		s := &records[i]
		if before, ok := counters[key(s.proto, s.localIP, s.port, s.remote, s.peerPort)]; ok {
			if !s.hasUp && before.hasUp {
				s.up, s.hasUp = before.up, true
				s.upSource = "conntrack"
			}
			if !s.hasDown && before.hasDown {
				s.down, s.hasDown = before.down, true
				s.downSource = "conntrack"
			}
		}
	}
}

type networkRow struct {
	id, localIP, name, proto, state string
	pid, port                       int
	peers                           []map[string]any
}

func groupNetworkSockets(records []socketRecord) map[string]any {
	records = uniqueNetworkSockets(records)
	rows := map[string]*networkRow{}
	listeners := map[string][]*networkRow{}
	order := []string{}
	listenerKey := func(s socketRecord) string { return fmt.Sprintf("%s|%s|%d", s.proto, s.family, s.port) }
	for _, s := range records {
		if !s.listening() {
			continue
		}
		id := fmt.Sprintf("listen|%s|%s|%s|%d", s.proto, s.family, s.localIP, s.port)
		row := rows[id]
		if row == nil {
			row = &networkRow{id: id, localIP: s.localIP, pid: s.pid, name: s.name, proto: s.proto, port: s.port, state: s.state, peers: []map[string]any{}}
			rows[id], order = row, append(order, id)
			listeners[listenerKey(s)] = append(listeners[listenerKey(s)], row)
		} else if s.pid > 0 && (row.pid == 0 || s.pid < row.pid) {
			row.pid, row.name = s.pid, s.name
		}
	}
	for _, s := range records {
		// A listening socket is not a connection. Closed/TIME-WAIT sockets
		// are excluded from live process connection totals.
		if s.listening() || s.peerPort <= 0 || s.state == "TIME-WAIT" || s.state == "UNCONN" || s.state == "CLOSE" {
			continue
		}
		var row *networkRow
		candidates := listeners[listenerKey(s)]
		if s.family != "46" {
			candidates = append(append([]*networkRow(nil), candidates...), listeners[fmt.Sprintf("%s|46|%d", s.proto, s.port)]...)
		}
		for _, candidate := range candidates {
			if candidate.localIP == s.localIP {
				row = candidate
				break
			}
			if candidate.localIP == "0.0.0.0" || candidate.localIP == "::" {
				row = candidate
			}
		}
		if row == nil {
			id := fmt.Sprintf("out|%s|%d|%s", s.proto, s.pid, s.name)
			// Without PID permission, keep distinct local addresses/ports
			// instead of attributing all unknown processes to one row.
			if s.pid == 0 {
				id += fmt.Sprintf("|%s|%d", s.localIP, s.port)
			}
			row = rows[id]
			if row == nil {
				row = &networkRow{id: id, localIP: "-", pid: s.pid, name: s.name, proto: s.proto, state: s.state, peers: []map[string]any{}}
				rows[id], order = row, append(order, id)
			}
		}
		row.peers = append(row.peers, map[string]any{"id": s.key(), "pid": s.pid, "name": s.name, "remote": s.remote,
			"peer_port": s.peerPort, "local_ip": s.localIP, "local_port": s.port, "state": s.state,
			"upload": s.up, "download": s.down, "upload_available": s.hasUp, "download_available": s.hasDown,
			"upload_source": s.upSource, "download_source": s.downSource})
	}
	items := make([]map[string]any, 0, len(order))
	for _, id := range order {
		row := rows[id]
		if row.name == "" {
			row.name = "-"
		}
		remoteIPs := map[string]bool{}
		up, down := uint64(0), uint64(0)
		upCount, downCount := 0, 0
		for _, peer := range row.peers {
			remoteIPs[peer["remote"].(string)] = true
			up += peer["upload"].(uint64)
			down += peer["download"].(uint64)
			if peer["upload_available"].(bool) {
				upCount++
			}
			if peer["download_available"].(bool) {
				downCount++
			}
		}
		sort.Slice(row.peers, func(i, j int) bool { return row.peers[i]["id"].(string) < row.peers[j]["id"].(string) })
		items = append(items, map[string]any{"id": row.id, "pid": row.pid, "name": row.name, "proto": row.proto,
			"port": row.port, "local_ip": row.localIP, "ips": []string{row.localIP}, "ip_count": len(remoteIPs),
			"connections": len(row.peers), "state": row.state, "upload": up, "download": down,
			"upload_available": upCount > 0 || len(row.peers) == 0, "download_available": downCount > 0 || len(row.peers) == 0,
			"upload_partial": upCount > 0 && upCount < len(row.peers), "download_partial": downCount > 0 && downCount < len(row.peers),
			"peers": row.peers, "peer_count": len(row.peers)})
	}
	sort.Slice(items, func(i, j int) bool { return items[i]["id"].(string) < items[j]["id"].(string) })
	return map[string]any{"items": items}
}

// sockstat can report an inherited descriptor once per owner. Count the
// physical connection once, preserving the oldest available owner and counters.
func uniqueNetworkSockets(records []socketRecord) []socketRecord {
	result := make([]socketRecord, 0, len(records))
	indices := make(map[string]int, len(records))
	for _, s := range records {
		key := s.key()
		if i, ok := indices[key]; ok {
			current := &result[i]
			if s.pid > 0 && (current.pid == 0 || s.pid < current.pid) {
				current.pid, current.name = s.pid, s.name
			}
			if s.hasUp && (!current.hasUp || s.up > current.up) {
				current.up, current.hasUp, current.upSource = s.up, true, s.upSource
			}
			if s.hasDown && (!current.hasDown || s.down > current.down) {
				current.down, current.hasDown, current.downSource = s.down, true, s.downSource
			}
			continue
		}
		indices[key] = len(result)
		result = append(result, s)
	}
	return result
}

func parseWindowsNetwork(raw string) map[string]any {
	var sample struct {
		Sockets []struct {
			PID      int    `json:"pid"`
			Name     string `json:"name"`
			Proto    string `json:"proto"`
			LocalIP  string `json:"local_ip"`
			Port     int    `json:"port"`
			Remote   string `json:"remote"`
			PeerPort int    `json:"peer_port"`
			State    string `json:"state"`
		} `json:"sockets"`
		RX               uint64 `json:"device_rx"`
		TX               uint64 `json:"device_tx"`
		Device           bool   `json:"device_available"`
		SocketsAvailable *bool  `json:"socket_available"`
		Partial          bool   `json:"connections_partial"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(raw)), &sample) != nil || sample.Sockets == nil || (sample.SocketsAvailable != nil && !*sample.SocketsAvailable) {
		return nil
	}
	records := make([]socketRecord, 0, len(sample.Sockets))
	for _, s := range sample.Sockets {
		if s.Port <= 0 || (s.Proto != "tcp" && s.Proto != "udp") {
			continue
		}
		records = append(records, socketRecord{pid: s.PID, name: s.Name, proto: s.Proto, port: s.Port,
			localIP: networkIP(s.LocalIP), remote: networkIP(s.Remote), peerPort: s.PeerPort,
			state: networkState(s.State), family: networkFamily(s.LocalIP)})
	}
	result := groupNetworkSockets(records)
	result["device_rx"], result["device_tx"], result["device_available"] = sample.RX, sample.TX, sample.Device
	result["conntrack"], result["captured_at"] = false, time.Now().UnixMilli()
	result["connections_partial"] = sample.Partial
	return result
}

type portCounters struct {
	up, down             uint64
	hasUp, hasDown       bool
	upSource, downSource string
}

func rateKey(port, pid int, name string) string {
	return fmt.Sprintf("%d|%d|%s", port, pid, name)
}

func networkDelta(before, after portCounters, elapsed float64) (float64, float64) {
	if elapsed <= 0 {
		return 0, 0
	}
	up, down := float64(0), float64(0)
	if after.up >= before.up {
		up = float64(after.up-before.up) / elapsed
	}
	if after.down >= before.down {
		down = float64(after.down-before.down) / elapsed
	}
	return math.Round(up), math.Round(down)
}

// Diff each physical socket before aggregating. Closing one busy connection
// must not reset the rates of all the remaining connections on that port.
func (a *App) withRates(hostID string, result map[string]any) map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.withRatesLocked(hostID, result)
}

func (a *App) withRatesLocked(hostID string, result map[string]any) map[string]any {
	items, ok := result["items"].([]map[string]any)
	if !ok {
		return result
	}
	now := time.Now()
	if a.netCounters == nil {
		a.netCounters = map[string]map[string]portCounters{}
	}
	if a.netCountersAt == nil {
		a.netCountersAt = map[string]time.Time{}
	}
	if a.netDevice == nil {
		a.netDevice = map[string]portCounters{}
	}
	previous, elapsed := a.netCounters[hostID], now.Sub(a.netCountersAt[hostID]).Seconds()
	if previous == nil || elapsed <= 0 || elapsed > 30 {
		elapsed = 0
	}
	next := map[string]portCounters{}
	for _, item := range items {
		upRate, downRate := float64(0), float64(0)
		if peers, ok := item["peers"].([]map[string]any); ok {
			for _, peer := range peers {
				key := peer["id"].(string)
				up, _ := peer["upload"].(uint64)
				down, _ := peer["download"].(uint64)
				after := portCounters{up: up, down: down}
				after.hasUp, _ = peer["upload_available"].(bool)
				after.hasDown, _ = peer["download_available"].(bool)
				after.upSource, _ = peer["upload_source"].(string)
				after.downSource, _ = peer["download_source"].(string)
				next[key] = after
				upDelta, downDelta := float64(0), float64(0)
				if before, ok := previous[key]; ok {
					upDelta, downDelta = networkDelta(before, after, elapsed)
					// Changing from TCP payload counters to IP/conntrack counters
					// is a new baseline, not a burst of traffic.
					if !before.hasUp || !after.hasUp || before.upSource != after.upSource {
						upDelta = 0
					}
					if !before.hasDown || !after.hasDown || before.downSource != after.downSource {
						downDelta = 0
					}
				}
				peer["upload_rate"], peer["download_rate"] = upDelta, downDelta
				upRate, downRate = upRate+upDelta, downRate+downDelta
			}
		} else {
			// Compatibility with earlier saved snapshots.
			key := rateKey(item["port"].(int), item["pid"].(int), item["name"].(string))
			up, _ := item["upload"].(uint64)
			down, _ := item["download"].(uint64)
			next[key] = portCounters{up: up, down: down}
			if before, ok := previous[key]; ok {
				upRate, downRate = networkDelta(before, next[key], elapsed)
			}
		}
		item["upload_rate"], item["download_rate"] = upRate, downRate
		item["total_upload"], item["total_download"] = item["upload"], item["download"]
	}
	rx, _ := result["device_rx"].(uint64)
	tx, _ := result["device_tx"].(uint64)
	result["device_rx_rate"], result["device_tx_rate"] = float64(0), float64(0)
	deviceAvailable, _ := result["device_available"].(bool)
	if before, ok := a.netDevice[hostID]; ok && deviceAvailable {
		rxRate, txRate := networkDelta(before, portCounters{up: rx, down: tx}, elapsed)
		result["device_rx_rate"], result["device_tx_rate"] = rxRate, txRate
	}
	if deviceAvailable {
		a.netDevice[hostID] = portCounters{up: rx, down: tx}
	} else {
		delete(a.netDevice, hostID)
	}
	a.netCounters[hostID], a.netCountersAt[hostID] = next, now
	result["processes"] = networkProcesses(items)
	return result
}

type networkCollection struct {
	done   chan struct{}
	result map[string]any
	err    error
}

func (a *App) networkPlatform(ctx context.Context, h host) (string, error) {
	a.mu.Lock()
	platform := a.netPlatform[h.ID]
	epoch := a.netEpoch[h.ID]
	a.mu.Unlock()
	if platform != "" {
		return platform, nil
	}
	raw, unameErr := a.runHostCommandContext(ctx, h, "uname -s")
	if unameErr == nil {
		for _, line := range strings.Split(raw, "\n") {
			name := strings.TrimSpace(line)
			if name == "" {
				continue
			}
			lower := strings.ToLower(name)
			switch {
			case lower == "windows" || strings.Contains(lower, "mingw") || strings.Contains(lower, "msys") || strings.Contains(lower, "cygwin"):
				platform = "Windows"
			case lower == "linux":
				platform = "Linux"
			case lower == "darwin":
				platform = "Darwin"
			case lower == "freebsd", lower == "openbsd", lower == "netbsd", lower == "dragonfly":
				platform = name
			case lower == "sunos", lower == "aix", lower == "hp-ux", lower == "unix":
				platform = name
			}
			if platform != "" {
				break
			}
		}
		if platform == "" && strings.TrimSpace(raw) != "" {
			platform = "Unix"
		}
	}
	var platformErr error = unameErr
	if platform == "" && ctx.Err() == nil {
		raw, platformErr = a.runHostCommandContext(ctx, h, "cmd.exe /c ver")
		if platformErr == nil && strings.Contains(strings.ToLower(raw), "windows") {
			platform = "Windows"
		}
	}
	if platform == "" {
		if platformErr != nil {
			return "", platformErr
		}
		return "", fmt.Errorf("无法识别远端网络采集能力")
	}
	a.mu.Lock()
	if a.netPlatform == nil {
		a.netPlatform = map[string]string{}
	}
	if a.netEpoch[h.ID] == epoch {
		a.netPlatform[h.ID] = platform
	}
	a.mu.Unlock()
	return platform, nil
}

func (a *App) cachedNetwork(hostID string) (map[string]any, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	snapshot, ok := a.netCache[hostID]
	return snapshot, ok
}

func (a *App) storeNetworkLocked(hostID string, result map[string]any) {
	if a.netCache == nil {
		a.netCache = map[string]map[string]any{}
	}
	if a.netAt == nil {
		a.netAt = map[string]time.Time{}
	}
	a.netCache[hostID], a.netAt[hostID] = result, time.Now()
}

func (a *App) invalidateNetwork(hostID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.netEpoch == nil {
		a.netEpoch = map[string]uint64{}
	}
	a.netEpoch[hostID]++
	delete(a.netCache, hostID)
	delete(a.netAt, hostID)
	delete(a.netPlatform, hostID)
	delete(a.netPending, hostID)
	delete(a.netCounters, hostID)
	delete(a.netCountersAt, hostID)
	delete(a.netDevice, hostID)
}

// HTTP fallback, hover, and SSE share one in-flight collection per host.
// A cancelled subscriber does not cancel another subscriber's sample.
func (a *App) collectNetwork(ctx context.Context, h host) (map[string]any, error) {
	a.mu.Lock()
	if snapshot := a.netCache[h.ID]; snapshot != nil && time.Since(a.netAt[h.ID]) < 700*time.Millisecond {
		a.mu.Unlock()
		return snapshot, nil
	}
	if a.netPending == nil {
		a.netPending = map[string]*networkCollection{}
	}
	pending := a.netPending[h.ID]
	if pending == nil {
		pending = &networkCollection{done: make(chan struct{})}
		a.netPending[h.ID] = pending
		epoch := a.netEpoch[h.ID]
		go func() {
			collectCtx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			platform, err := a.networkPlatform(collectCtx, h)
			var result map[string]any
			if err == nil {
				command := networkListCommand
				if platform == "Windows" {
					command = windowsNetworkCommand()
				} else if platform != "Linux" {
					command = unixNetworkCommand
				}
				// A remote shell can occasionally lose the first channel frame even
				// though the SSH transport is healthy. Retry an empty/incomplete
				// sample inside the same collection slot so the UI keeps one stable
				// stream instead of publishing a false outage.
				for attempt := 0; attempt < 2; attempt++ {
					var raw string
					raw, err = a.runHostCommandContextLimit(collectCtx, h, command, 8<<20)
					if err == nil {
						result = parseNetworkSockets(raw)
						if result != nil {
							break
						}
						err = fmt.Errorf("网络采集命令不可用或返回不完整")
					}
					if attempt == 0 && collectCtx.Err() == nil {
						continue
					}
				}
			}
			a.mu.Lock()
			if a.netEpoch[h.ID] != epoch {
				result, err = nil, fmt.Errorf("主机配置已更新，正在重新采集")
			} else if err == nil {
				result["platform"] = platform
				result = a.withRatesLocked(h.ID, result)
				a.storeNetworkLocked(h.ID, result)
			}
			pending.result, pending.err = result, err
			if a.netPending[h.ID] == pending {
				delete(a.netPending, h.ID)
			}
			close(pending.done)
			a.mu.Unlock()
		}()
	}
	a.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-pending.done:
		return pending.result, pending.err
	}
}

func networkStale(snapshot map[string]any, err error) map[string]any {
	copy := make(map[string]any, len(snapshot)+2)
	for key, value := range snapshot {
		copy[key] = value
	}
	copy["stale"], copy["collection_error"] = true, err.Error()
	return copy
}

func (a *App) streamNetwork(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		apiError(w, 500, "STREAM_UNSUPPORTED", "当前服务器不支持实时数据流")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	_, _ = fmt.Fprint(w, "retry: 1000\n: connected\n\n")
	flusher.Flush()
	if cached, ok := a.cachedNetwork(h.ID); ok {
		frame := cached
		captured, _ := cached["captured_at"].(int64)
		if time.Since(time.UnixMilli(captured)) > 3*time.Second {
			frame = networkStale(cached, fmt.Errorf("正在更新连接数据"))
		}
		if writeSSE(w, flusher, "network", frame) != nil {
			return
		}
	}
	ticker := time.NewTicker(streamInterval(r))
	defer ticker.Stop()
	for {
		result, err := a.collectNetwork(r.Context(), h)
		if r.Context().Err() != nil {
			return
		}
		if err != nil {
			if cached, ok := a.cachedNetwork(h.ID); ok {
				if writeSSE(w, flusher, "network", networkStale(cached, err)) != nil {
					return
				}
			} else if writeSSE(w, flusher, "network-error", map[string]string{"message": err.Error()}) != nil {
				return
			}
		} else if writeSSE(w, flusher, "network", result) != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) getNetwork(w http.ResponseWriter, r *http.Request, u user) {
	h, ok := a.hostFromRequest(w, r, u)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	result, err := a.collectNetwork(r.Context(), h)
	if err == nil {
		jsonOut(w, 200, result)
		return
	}
	if cached, ok := a.cachedNetwork(h.ID); ok {
		jsonOut(w, 200, networkStale(cached, err))
		return
	}
	apiError(w, 502, "NETWORK_FAILED", "读取网络连接失败: "+err.Error())
}
