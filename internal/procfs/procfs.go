// Package procfs reads process, file descriptor, network and host
// statistics from /proc.
//
// With `pid: "service:<hpb>"` the processes of the HPB container are visible,
// and with `network_mode: "service:<hpb>"` /proc/net describes the HPB
// container's network namespace.
package procfs

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ClockTicks is USER_HZ, which is 100 on all mainstream Linux platforms.
const ClockTicks = 100

// Process is one process sample.
type Process struct {
	PID        int
	Comm       string
	Cmdline    string
	State      string
	CPUTicks   uint64 // utime + stime
	StartTicks uint64
	RSSBytes   uint64
	Threads    int
	FDs        int    // -1 if unreadable
	FDErr      string // reason if FDs could not be read
	FDSoft     uint64 // 0 = unknown, math.MaxUint64 = unlimited
	FDHard     uint64
	UID        int // real UID, -1 if unknown
	GID        int // real GID, -1 if unknown
}

// FS reads from a proc mount.
type FS struct{ root string }

// New returns a reader for the given proc root (normally /proc).
func New(root string) *FS { return &FS{root: root} }

func (f *FS) path(p ...string) string { return filepath.Join(append([]string{f.root}, p...)...) }

// ProcPath returns a path below the proc root, e.g. ProcPath("42", "root").
func (f *FS) ProcPath(p ...string) string { return f.path(p...) }

// Processes lists all visible processes.
func (f *FS) Processes() ([]Process, error) {
	entries, err := os.ReadDir(f.root)
	if err != nil {
		return nil, err
	}
	var out []Process
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		p, err := f.Process(pid)
		if err != nil {
			continue // process exited meanwhile
		}
		out = append(out, p)
	}
	return out, nil
}

// Process reads one process.
func (f *FS) Process(pid int) (Process, error) {
	p := Process{PID: pid, FDs: -1, UID: -1, GID: -1}
	ps := strconv.Itoa(pid)
	stat, err := os.ReadFile(f.path(ps, "stat"))
	if err != nil {
		return p, err
	}
	s := string(stat)
	open, close := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if open < 0 || close < open {
		return p, fmt.Errorf("malformed stat")
	}
	p.Comm = s[open+1 : close]
	fields := strings.Fields(s[close+1:])
	// fields[0] is state (field 3); utime is field 14, stime 15, starttime 22.
	if len(fields) > 19 {
		p.State = fields[0]
		ut, _ := strconv.ParseUint(fields[11], 10, 64)
		st, _ := strconv.ParseUint(fields[12], 10, 64)
		p.CPUTicks = ut + st
		p.StartTicks, _ = strconv.ParseUint(fields[19], 10, 64)
	}
	if b, err := os.ReadFile(f.path(ps, "cmdline")); err == nil {
		p.Cmdline = strings.TrimSpace(strings.ReplaceAll(string(b), "\x00", " "))
	}
	if b, err := os.ReadFile(f.path(ps, "status")); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			switch {
			case strings.HasPrefix(line, "VmRSS:"):
				p.RSSBytes = parseKB(line)
			case strings.HasPrefix(line, "Uid:"):
				p.UID = firstInt(strings.TrimPrefix(line, "Uid:"))
			case strings.HasPrefix(line, "Gid:"):
				p.GID = firstInt(strings.TrimPrefix(line, "Gid:"))
			case strings.HasPrefix(line, "Threads:"):
				p.Threads, _ = strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "Threads:")))
			}
		}
	}
	if fds, err := os.ReadDir(f.path(ps, "fd")); err == nil {
		p.FDs = len(fds)
	} else if os.IsPermission(err) {
		p.FDErr = "permission denied"
	} else {
		p.FDErr = err.Error()
	}
	if b, err := os.ReadFile(f.path(ps, "limits")); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "Max open files") {
				fs := strings.Fields(strings.TrimPrefix(line, "Max open files"))
				if len(fs) >= 2 {
					p.FDSoft = parseLimit(fs[0])
					p.FDHard = parseLimit(fs[1])
				}
			}
		}
	}
	return p, nil
}

// firstInt returns the first number of a status line such as "Uid: 1000 1000
// 1000 1000" (real, effective, saved, filesystem), or -1.
func firstInt(s string) int {
	f := strings.Fields(s)
	if len(f) == 0 {
		return -1
	}
	n, err := strconv.Atoi(f[0])
	if err != nil {
		return -1
	}
	return n
}

func parseKB(line string) uint64 {
	f := strings.Fields(line)
	if len(f) < 2 {
		return 0
	}
	n, _ := strconv.ParseUint(f[1], 10, 64)
	return n * 1024
}

func parseLimit(s string) uint64 {
	if s == "unlimited" {
		return ^uint64(0)
	}
	n, _ := strconv.ParseUint(s, 10, 64)
	return n
}

// CPUStat is the aggregate "cpu" line of /proc/stat.
type CPUStat struct {
	Total, Idle uint64
	CPUs        int
}

// HostCPU reads /proc/stat.
func (f *FS) HostCPU() (CPUStat, error) {
	var c CPUStat
	file, err := os.Open(f.path("stat"))
	if err != nil {
		return c, err
	}
	defer file.Close()
	sc := bufio.NewScanner(file)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "cpu ") {
			fs := strings.Fields(line)[1:]
			for i, v := range fs {
				n, _ := strconv.ParseUint(v, 10, 64)
				if i >= 8 { // guest and guest_nice are already part of user/nice
					break
				}
				c.Total += n
				if i == 3 || i == 4 { // idle + iowait
					c.Idle += n
				}
			}
		} else if strings.HasPrefix(line, "cpu") {
			c.CPUs++
		}
	}
	return c, sc.Err()
}

// LoadAvg reads /proc/loadavg.
func (f *FS) LoadAvg() ([3]float64, error) {
	var l [3]float64
	b, err := os.ReadFile(f.path("loadavg"))
	if err != nil {
		return l, err
	}
	fs := strings.Fields(string(b))
	for i := 0; i < 3 && i < len(fs); i++ {
		l[i], _ = strconv.ParseFloat(fs[i], 64)
	}
	return l, nil
}

// MemInfo returns MemTotal and MemAvailable in bytes.
func (f *FS) MemInfo() (total, avail uint64, err error) {
	b, err := os.ReadFile(f.path("meminfo"))
	if err != nil {
		return 0, 0, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		switch {
		case strings.HasPrefix(line, "MemTotal:"):
			total = parseKB(line)
		case strings.HasPrefix(line, "MemAvailable:"):
			avail = parseKB(line)
		}
	}
	return total, avail, nil
}

// FileNr returns allocated and maximum file handles of the host kernel.
func (f *FS) FileNr() (alloc, max uint64, err error) {
	b, err := os.ReadFile(f.path("sys", "fs", "file-nr"))
	if err != nil {
		return 0, 0, err
	}
	fs := strings.Fields(string(b))
	if len(fs) < 3 {
		return 0, 0, fmt.Errorf("malformed file-nr")
	}
	alloc, _ = strconv.ParseUint(fs[0], 10, 64)
	max, _ = strconv.ParseUint(fs[2], 10, 64)
	return alloc, max, nil
}

// NetDev is one line of /proc/net/dev.
type NetDev struct {
	Name                                  string
	RxBytes, RxPackets, RxErrors, RxDrops uint64
	TxBytes, TxPackets, TxErrors, TxDrops uint64
}

// NetDevs reads /proc/net/dev (network namespace of this process).
func (f *FS) NetDevs() ([]NetDev, error) {
	b, err := os.ReadFile(f.path("net", "dev"))
	if err != nil {
		return nil, err
	}
	var out []NetDev
	for _, line := range strings.Split(string(b), "\n") {
		colon := strings.IndexByte(line, ':')
		if colon < 0 {
			continue
		}
		name := strings.TrimSpace(line[:colon])
		fs := strings.Fields(line[colon+1:])
		if len(fs) < 16 {
			continue
		}
		n := func(i int) uint64 { v, _ := strconv.ParseUint(fs[i], 10, 64); return v }
		out = append(out, NetDev{
			Name:    name,
			RxBytes: n(0), RxPackets: n(1), RxErrors: n(2), RxDrops: n(3),
			TxBytes: n(8), TxPackets: n(9), TxErrors: n(10), TxDrops: n(11),
		})
	}
	return out, nil
}

// SockStat holds socket counts from /proc/net/sockstat(6).
type SockStat struct {
	TCPInUse, TCPOrphan, TCPTimeWait, TCPAlloc uint64
	UDPInUse                                   uint64
}

// SockStats reads /proc/net/sockstat and sockstat6.
func (f *FS) SockStats() (SockStat, error) {
	var s SockStat
	parse := func(file string, v6 bool) error {
		b, err := os.ReadFile(f.path("net", file))
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(b), "\n") {
			fs := strings.Fields(line)
			if len(fs) < 3 {
				continue
			}
			kv := map[string]uint64{}
			for i := 1; i+1 < len(fs); i += 2 {
				kv[fs[i]], _ = strconv.ParseUint(fs[i+1], 10, 64)
			}
			switch fs[0] {
			case "TCP:", "TCP6:":
				s.TCPInUse += kv["inuse"]
				if !v6 {
					s.TCPOrphan += kv["orphan"]
					s.TCPTimeWait += kv["tw"]
					s.TCPAlloc += kv["alloc"]
				}
			case "UDP:", "UDP6:":
				s.UDPInUse += kv["inuse"]
			}
		}
		return nil
	}
	if err := parse("sockstat", false); err != nil {
		return s, err
	}
	_ = parse("sockstat6", true)
	return s, nil
}

// UDPStat holds cumulative UDP counters (IPv4 + IPv6).
type UDPStat struct {
	InDatagrams, OutDatagrams, InErrors, RcvbufErrors, SndbufErrors, NoPorts uint64
}

// UDPStats reads /proc/net/snmp and /proc/net/snmp6.
func (f *FS) UDPStats() (UDPStat, error) {
	var u UDPStat
	b, err := os.ReadFile(f.path("net", "snmp"))
	if err != nil {
		return u, err
	}
	lines := strings.Split(string(b), "\n")
	for i := 0; i+1 < len(lines); i++ {
		if !strings.HasPrefix(lines[i], "Udp: ") || !strings.HasPrefix(lines[i+1], "Udp: ") {
			continue
		}
		keys := strings.Fields(lines[i])[1:]
		vals := strings.Fields(lines[i+1])[1:]
		for j := 0; j < len(keys) && j < len(vals); j++ {
			v, _ := strconv.ParseUint(vals[j], 10, 64)
			u.add(keys[j], v)
		}
		break
	}
	if b, err := os.ReadFile(f.path("net", "snmp6")); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			fs := strings.Fields(line)
			if len(fs) == 2 && strings.HasPrefix(fs[0], "Udp6") {
				v, _ := strconv.ParseUint(fs[1], 10, 64)
				u.add(strings.TrimPrefix(fs[0], "Udp6"), v)
			}
		}
	}
	return u, nil
}

func (u *UDPStat) add(key string, v uint64) {
	switch key {
	case "InDatagrams":
		u.InDatagrams += v
	case "OutDatagrams":
		u.OutDatagrams += v
	case "InErrors":
		u.InErrors += v
	case "RcvbufErrors":
		u.RcvbufErrors += v
	case "SndbufErrors":
		u.SndbufErrors += v
	case "NoPorts":
		u.NoPorts += v
	}
}

// Uptime returns the host uptime in seconds (used to compute process ages).
func (f *FS) Uptime() (float64, error) {
	b, err := os.ReadFile(f.path("uptime"))
	if err != nil {
		return 0, err
	}
	fs := strings.Fields(string(b))
	if len(fs) == 0 {
		return 0, fmt.Errorf("malformed uptime")
	}
	return strconv.ParseFloat(fs[0], 64)
}

// Environ returns the selected variables from a process's initial environment.
// Only the requested keys are returned, so unrelated secrets never leave this
// function.
func (f *FS) Environ(pid int, keys ...string) (map[string]string, error) {
	b, err := os.ReadFile(f.path(strconv.Itoa(pid), "environ"))
	if err != nil {
		return nil, err
	}
	want := make(map[string]bool, len(keys))
	for _, k := range keys {
		want[k] = true
	}
	out := map[string]string{}
	for _, kv := range strings.Split(string(b), "\x00") {
		k, v, ok := strings.Cut(kv, "=")
		if ok && want[k] {
			out[k] = v
		}
	}
	return out, nil
}
