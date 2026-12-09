package collector

import (
	"os"
	"sort"
	"strings"
	"time"

	"github.com/commifreak/hpb-live/internal/procfs"
)

type procKey struct {
	pid   int
	start uint64
}

type systemPrev struct {
	at      time.Time
	procs   map[procKey]uint64 // cpu ticks
	hostCPU procfs.CPUStat
	net     map[string]procfs.NetDev
	udp     procfs.UDPStat
	haveUDP bool
}

// roleOf maps a process name to its role inside the AIO Talk container.
func roleOf(p procfs.Process, self int) string {
	if p.PID == self {
		return "hpb-live"
	}
	comm := p.Comm
	switch {
	case comm == "janus":
		return "janus"
	case strings.HasPrefix(comm, "nextcloud-sprea"), strings.Contains(p.Cmdline, "nextcloud-spreed-signaling"):
		return "signaling"
	case comm == "nats-server":
		return "nats"
	case comm == "beam.smp", comm == "erl_child_setup", comm == "epmd", comm == "inet_gethost",
		comm == "heart", strings.Contains(p.Cmdline, "eturnal"):
		return "eturnal"
	case comm == "dinit":
		return "dinit"
	}
	return "other"
}

var roleOrder = map[string]int{"janus": 0, "signaling": 1, "eturnal": 2, "nats": 3, "dinit": 4, "other": 5, "hpb-live": 6}

func buildSystem(fs *procfs.FS, prev *systemPrev, now time.Time, ifaces []string) (SystemSnapshot, *systemPrev) {
	var sys SystemSnapshot
	next := &systemPrev{at: now, procs: map[procKey]uint64{}, net: map[string]procfs.NetDev{}}
	dt := 0.0
	if prev != nil {
		dt = now.Sub(prev.at).Seconds()
	}
	uptime, _ := fs.Uptime()
	sys.Host.UptimeSecs = uptime

	procs, err := fs.Processes()
	if err != nil {
		sys.Error = err.Error()
	}
	self := os.Getpid()
	groups := map[string]*ProcGroup{}
	for _, p := range procs {
		role := roleOf(p, self)
		if role != "hpb-live" && role != "other" {
			sys.PIDNamespaceShared = true
		}
		g, ok := groups[role]
		if !ok {
			g = &ProcGroup{Role: role, PIDs: []int{}, UID: p.UID, GID: p.GID}
			groups[role] = g
		}
		g.Count++
		g.PIDs = append(g.PIDs, p.PID)
		g.RSS += p.RSSBytes
		g.Threads += p.Threads
		key := procKey{p.PID, p.StartTicks}
		next.procs[key] = p.CPUTicks
		if prev != nil && dt > 0 {
			if old, ok := prev.procs[key]; ok && p.CPUTicks >= old {
				g.CPUPct += float64(p.CPUTicks-old) / procfs.ClockTicks / dt * 100
			}
		}
		if age := uptime - float64(p.StartTicks)/procfs.ClockTicks; age > g.UptimeS {
			g.UptimeS = age
		}
		if p.FDs >= 0 {
			if g.FDs >= 0 {
				g.FDs += p.FDs
			}
			if p.FDSoft > 0 && p.FDSoft != ^uint64(0) {
				pct := float64(p.FDs) / float64(p.FDSoft) * 100
				if pct > g.FDPct {
					g.FDPct = pct
					g.FDLimit = p.FDSoft
				}
				if g.FDLimit == 0 {
					g.FDLimit = p.FDSoft
				}
			}
		} else {
			g.FDs = -1
			g.FDErr = p.FDErr
		}
	}
	for _, g := range groups {
		sort.Ints(g.PIDs)
		sys.Processes = append(sys.Processes, *g)
	}
	sort.Slice(sys.Processes, func(i, j int) bool {
		return roleOrder[sys.Processes[i].Role] < roleOrder[sys.Processes[j].Role]
	})

	// Host
	if c, err := fs.HostCPU(); err == nil {
		sys.Host.CPUs = c.CPUs
		next.hostCPU = c
		if prev != nil && c.Total > prev.hostCPU.Total {
			total := float64(c.Total - prev.hostCPU.Total)
			idle := float64(c.Idle - prev.hostCPU.Idle)
			sys.Host.CPUPct = (total - idle) / total * 100
		}
	}
	sys.Host.Load, _ = fs.LoadAvg()
	if t, a, err := fs.MemInfo(); err == nil && t > 0 {
		sys.Host.MemTotal, sys.Host.MemAvail = t, a
		sys.Host.MemPct = float64(t-a) / float64(t) * 100
	}
	sys.Host.FileAlloc, sys.Host.FileMax, _ = fs.FileNr()

	// Network namespace
	if devs, err := fs.NetDevs(); err == nil {
		for _, d := range devs {
			if d.Name == "lo" {
				continue
			}
			if len(ifaces) > 0 && !contains(ifaces, d.Name) {
				continue
			}
			next.net[d.Name] = d
			ii := IfaceInfo{Name: d.Name, Errors: d.RxErrors + d.TxErrors, Drops: d.RxDrops + d.TxDrops}
			if prev != nil && dt > 0 {
				if o, ok := prev.net[d.Name]; ok && d.RxBytes >= o.RxBytes && d.TxBytes >= o.TxBytes {
					ii.RxBps = float64(d.RxBytes-o.RxBytes) * 8 / dt
					ii.TxBps = float64(d.TxBytes-o.TxBytes) * 8 / dt
					ii.RxPps = float64(d.RxPackets-o.RxPackets) / dt
					ii.TxPps = float64(d.TxPackets-o.TxPackets) / dt
				}
			}
			sys.Net.RxBps += ii.RxBps
			sys.Net.TxBps += ii.TxBps
			sys.Net.RxPps += ii.RxPps
			sys.Net.TxPps += ii.TxPps
			sys.Net.Interfaces = append(sys.Net.Interfaces, ii)
		}
	}
	if ss, err := fs.SockStats(); err == nil {
		sys.Net.TCPInUse = ss.TCPInUse
		sys.Net.TCPTimeWait = ss.TCPTimeWait
		sys.Net.UDPInUse = ss.UDPInUse
	}
	if u, err := fs.UDPStats(); err == nil {
		next.udp, next.haveUDP = u, true
		if prev != nil && prev.haveUDP && dt > 0 {
			r := func(cur, old uint64) float64 {
				if cur < old {
					return 0
				}
				return float64(cur-old) / dt
			}
			sys.Net.UDPInErrPS = r(u.InErrors, prev.udp.InErrors)
			sys.Net.UDPRcvbufErrPS = r(u.RcvbufErrors, prev.udp.RcvbufErrors)
			sys.Net.UDPSndbufErrPS = r(u.SndbufErrors, prev.udp.SndbufErrors)
			sys.Net.UDPInPS = r(u.InDatagrams, prev.udp.InDatagrams)
			sys.Net.UDPOutPS = r(u.OutDatagrams, prev.udp.OutDatagrams)
		}
	}
	return sys, next
}
