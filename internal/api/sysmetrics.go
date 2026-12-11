package api

import (
	"bufio"
	"bytes"
	"context"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type sysMetricsSnapshot struct {
	cpuPercent     float64
	memTotalBytes  uint64
	memAvailBytes  uint64
	memUsedPercent float64
	netUpBps       int64
	netDownBps     int64
	sampledAt      time.Time
}

type sysMetricsCollector struct {
	mu           sync.Mutex
	snap         sysMetricsSnapshot
	prevCPUIdle  uint64
	prevCPUTotal uint64
	prevNetRx    uint64
	prevNetTx    uint64
	prevNetAt    time.Time
}

var defaultSysMetrics = &sysMetricsCollector{}

func (c *sysMetricsCollector) Snapshot() sysMetricsSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if !c.snap.sampledAt.IsZero() && now.Sub(c.snap.sampledAt) < 2500*time.Millisecond {
		return c.snap
	}
	c.sampleLocked(now)
	return c.snap
}

func (c *sysMetricsCollector) sampleLocked(now time.Time) {
	switch runtime.GOOS {
	case "linux":
		c.sampleLinuxLocked(now)
	case "darwin":
		c.sampleDarwinLocked(now)
	default:
		c.sampleFallbackLocked(now)
	}
	c.snap.sampledAt = now
}

func (c *sysMetricsCollector) sampleLinuxLocked(now time.Time) {
	// CPU: /proc/stat
	if raw, err := os.ReadFile("/proc/stat"); err == nil {
		sc := bufio.NewScanner(bytes.NewReader(raw))
		if sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) >= 5 && fields[0] == "cpu" {
				var total, idle uint64
				for i := 1; i < len(fields); i++ {
					v, _ := strconv.ParseUint(fields[i], 10, 64)
					total += v
					if i == 4 || i == 5 {
						idle += v
					}
				}
				if c.prevCPUTotal > 0 && total > c.prevCPUTotal {
					dt := total - c.prevCPUTotal
					di := uint64(0)
					if idle >= c.prevCPUIdle {
						di = idle - c.prevCPUIdle
					}
					pct := (1.0 - float64(di)/float64(dt)) * 100.0
					c.snap.cpuPercent = clampPercent(pct)
				}
				c.prevCPUTotal = total
				c.prevCPUIdle = idle
			}
		}
	}

	// Memory: /proc/meminfo
	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		var memTotalKB, memAvailKB, memFreeKB, buffersKB, cachedKB uint64
		sc := bufio.NewScanner(bytes.NewReader(raw))
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) < 2 {
				continue
			}
			v, _ := strconv.ParseUint(fields[1], 10, 64)
			switch strings.TrimSuffix(fields[0], ":") {
			case "MemTotal":
				memTotalKB = v
			case "MemAvailable":
				memAvailKB = v
			case "MemFree":
				memFreeKB = v
			case "Buffers":
				buffersKB = v
			case "Cached":
				cachedKB = v
			}
		}
		if memTotalKB > 0 {
			if memAvailKB == 0 {
				memAvailKB = memFreeKB + buffersKB + cachedKB
			}
			c.snap.memTotalBytes = memTotalKB * 1024
			c.snap.memAvailBytes = memAvailKB * 1024
			if c.snap.memTotalBytes >= c.snap.memAvailBytes {
				c.snap.memUsedPercent = clampPercent(float64(c.snap.memTotalBytes-c.snap.memAvailBytes) * 100.0 / float64(c.snap.memTotalBytes))
			}
		}
	}

	// Network: /proc/net/dev
	if raw, err := os.ReadFile("/proc/net/dev"); err == nil {
		var rx, tx uint64
		sc := bufio.NewScanner(bytes.NewReader(raw))
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			colon := strings.IndexByte(line, ':')
			if colon <= 0 {
				continue
			}
			iface := strings.TrimSpace(line[:colon])
			if iface == "lo" || strings.HasPrefix(iface, "lo") {
				continue
			}
			fields := strings.Fields(line[colon+1:])
			if len(fields) >= 9 {
				r, _ := strconv.ParseUint(fields[0], 10, 64)
				t, _ := strconv.ParseUint(fields[8], 10, 64)
				rx += r
				tx += t
			}
		}
		c.updateNetRateLocked(rx, tx, now)
	}
}

func (c *sysMetricsCollector) sampleDarwinLocked(now time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()

	// 1. Memory: sysctl -n hw.memsize + vm_stat
	if out, err := exec.CommandContext(ctx, "sysctl", "-n", "hw.memsize").Output(); err == nil {
		if totalMem, perr := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 64); perr == nil && totalMem > 0 {
			c.snap.memTotalBytes = totalMem
		}
	}
	if out, err := exec.CommandContext(ctx, "vm_stat").Output(); err == nil {
		pageSize := uint64(os.Getpagesize())
		var freePages, inactivePages, speculativePages, purgeablePages uint64
		sc := bufio.NewScanner(bytes.NewReader(out))
		for sc.Scan() {
			line := sc.Text()
			if strings.Contains(line, "page size of") {
				for _, f := range strings.Fields(line) {
					if ps, err := strconv.ParseUint(f, 10, 64); err == nil && ps >= 4096 {
						pageSize = ps
					}
				}
				continue
			}
			parts := strings.SplitN(line, ":", 2)
			if len(parts) != 2 {
				continue
			}
			key := strings.TrimSpace(parts[0])
			valStr := strings.TrimRight(strings.TrimSpace(parts[1]), ".")
			val, err := strconv.ParseUint(valStr, 10, 64)
			if err != nil {
				continue
			}
			switch key {
			case "Pages free":
				freePages = val
			case "Pages inactive":
				inactivePages = val
			case "Pages speculative":
				speculativePages = val
			case "Pages purgeable":
				purgeablePages = val
			}
		}
		avail := (freePages + inactivePages + speculativePages + purgeablePages) * pageSize
		if c.snap.memTotalBytes > 0 {
			if avail > c.snap.memTotalBytes {
				avail = c.snap.memTotalBytes
			}
			c.snap.memAvailBytes = avail
			used := c.snap.memTotalBytes - avail
			c.snap.memUsedPercent = clampPercent(float64(used) * 100.0 / float64(c.snap.memTotalBytes))
		}
	}

	// 2. CPU: ps -A -o %cpu 按逻辑核数归一化（纯 Go 无 CGO 且响应 <20ms）
	if out, err := exec.CommandContext(ctx, "ps", "-A", "-o", "%cpu").Output(); err == nil {
		var sum float64
		sc := bufio.NewScanner(bytes.NewReader(out))
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if v, err := strconv.ParseFloat(line, 64); err == nil && v >= 0 {
				sum += v
			}
		}
		cores := float64(runtime.NumCPU())
		if cores < 1 {
			cores = 1
		}
		c.snap.cpuPercent = clampPercent(sum / cores)
	}

	// 3. Network: netstat -ibn 汇总非回环物理链路字节数算速率
	if out, err := exec.CommandContext(ctx, "netstat", "-ibn").Output(); err == nil {
		var rx, tx uint64
		seenLink := make(map[string]bool)
		sc := bufio.NewScanner(bytes.NewReader(out))
		for sc.Scan() {
			fields := strings.Fields(sc.Text())
			if len(fields) < 10 {
				continue
			}
			iface := fields[0]
			if iface == "Name" || strings.HasPrefix(iface, "lo") || !strings.HasPrefix(fields[2], "<Link#") {
				continue
			}
			if seenLink[iface] {
				continue
			}
			seenLink[iface] = true
			// netstat -ibn <Link#> 行: Name Mtu Network Address Ipkts Ierrs Ibytes Opkts Oerrs Obytes [Coll]
			// 若 Address 缺省导致字段数=10，则 Ibytes=fields[5], Obytes=fields[8]；字段数>=11 则 Ibytes=fields[6], Obytes=fields[9]
			var ib, ob uint64
			if len(fields) >= 11 {
				ib, _ = strconv.ParseUint(fields[6], 10, 64)
				ob, _ = strconv.ParseUint(fields[9], 10, 64)
			} else {
				ib, _ = strconv.ParseUint(fields[5], 10, 64)
				ob, _ = strconv.ParseUint(fields[8], 10, 64)
			}
			rx += ib
			tx += ob
		}
		c.updateNetRateLocked(rx, tx, now)
	}
}

func (c *sysMetricsCollector) sampleFallbackLocked(_ time.Time) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	c.snap.memTotalBytes = ms.Sys
	if ms.Sys >= ms.Alloc {
		c.snap.memAvailBytes = ms.Sys - ms.Alloc
	}
	if ms.Sys > 0 {
		c.snap.memUsedPercent = clampPercent(float64(ms.Alloc) * 100.0 / float64(ms.Sys))
	}
}

func (c *sysMetricsCollector) updateNetRateLocked(rx, tx uint64, now time.Time) {
	if !c.prevNetAt.IsZero() {
		elapsed := now.Sub(c.prevNetAt).Seconds()
		if elapsed >= 0.2 {
			if rx >= c.prevNetRx {
				c.snap.netDownBps = int64(float64(rx-c.prevNetRx) / elapsed)
			}
			if tx >= c.prevNetTx {
				c.snap.netUpBps = int64(float64(tx-c.prevNetTx) / elapsed)
			}
		}
	}
	c.prevNetRx = rx
	c.prevNetTx = tx
	c.prevNetAt = now
}

func clampPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return math.Round(v*10) / 10
}
