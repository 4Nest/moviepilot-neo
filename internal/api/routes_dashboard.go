package api

import (
	"context"
	"net/http"
	"os"
	"runtime"
	"runtime/metrics"
	"sync"
	"syscall"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/config"
)

var (
	processStartedAt = time.Now()

	dashStatCacheMu     sync.RWMutex
	dashStatCacheData   map[string]any
	dashStatCacheExpiry time.Time
)

// readProcessMemNoSTW 使用 Go runtime/metrics 无 STW 读取进程堆内存与总内存占用，彻底消除高频轮询 runtime.ReadMemStats 引发的全局停顿。
func readProcessMemNoSTW() (heapBytes uint64, sysBytes uint64) {
	samples := []metrics.Sample{
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/memory/classes/total:bytes"},
	}
	metrics.Read(samples)
	if samples[0].Value.Kind() == metrics.KindUint64 {
		heapBytes = samples[0].Value.Uint64()
	}
	if samples[1].Value.Kind() == metrics.KindUint64 {
		sysBytes = samples[1].Value.Uint64()
	}
	return heapBytes, sysBytes
}

func (s *Server) registerDashboardRoutes() {
	s.mux.HandleFunc("GET /api/v1/dashboard/statistic", s.RequireAdmin(s.handleDashboardStatistic))
	s.mux.HandleFunc("GET /api/v1/dashboard/statistic2", s.RequireAPITokenQuery(s.handleDashboardStatistic))

	s.mux.HandleFunc("GET /api/v1/dashboard/storage", s.RequireAdmin(s.handleDashboardStorage))
	s.mux.HandleFunc("GET /api/v1/dashboard/storage2", s.RequireAPITokenQuery(s.handleDashboardStorage))

	s.mux.HandleFunc("GET /api/v1/dashboard/system", s.RequireAdmin(s.handleDashboardSystem))
	s.mux.HandleFunc("GET /api/v1/dashboard/processes", s.RequireAdmin(s.handleDashboardProcesses))

	s.mux.HandleFunc("GET /api/v1/dashboard/downloader", s.RequireAdmin(s.handleDashboardDownloader))
	s.mux.HandleFunc("GET /api/v1/dashboard/downloader2", s.RequireAPITokenQuery(s.handleDashboardDownloader))

	s.mux.HandleFunc("GET /api/v1/dashboard/schedule", s.RequireAdmin(s.handleDashboardSchedule))
	s.mux.HandleFunc("GET /api/v1/dashboard/schedule2", s.RequireAPITokenQuery(s.handleDashboardSchedule))
	s.mux.HandleFunc("GET /api/v1/dashboard/schedule/history", s.RequireAdmin(s.handleDashboardScheduleHistory))

	s.mux.HandleFunc("GET /api/v1/dashboard/transfer", s.RequireAdmin(s.handleDashboardTransfer))

	s.mux.HandleFunc("GET /api/v1/dashboard/cpu", s.RequireAdmin(s.handleDashboardCPU))
	s.mux.HandleFunc("GET /api/v1/dashboard/cpu2", s.RequireAPITokenQuery(s.handleDashboardCPU))

	s.mux.HandleFunc("GET /api/v1/dashboard/memory", s.RequireAdmin(s.handleDashboardMemory))
	s.mux.HandleFunc("GET /api/v1/dashboard/memory2", s.RequireAPITokenQuery(s.handleDashboardMemory))

	s.mux.HandleFunc("GET /api/v1/dashboard/network", s.RequireAdmin(s.handleDashboardNetwork))
	s.mux.HandleFunc("GET /api/v1/dashboard/network2", s.RequireAPITokenQuery(s.handleDashboardNetwork))
}

func (s *Server) handleDashboardStatistic(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	dashStatCacheMu.RLock()
	if dashStatCacheData != nil && now.Before(dashStatCacheExpiry) {
		cached := dashStatCacheData
		dashStatCacheMu.RUnlock()
		writeJSON(w, http.StatusOK, cached)
		return
	}
	dashStatCacheMu.RUnlock()

	ctx := r.Context()
	movies, tvs, _ := s.deps.DB.CountMediaServerItems(ctx)
	userCount, _ := s.deps.DB.CountUsers(ctx)
	monthly, _ := s.deps.DB.GetMonthlyTransferStats(ctx)

	payload := map[string]any{
		"movie_count":         movies,
		"tv_count":            tvs,
		"episode_count":       nil,
		"user_count":          userCount,
		"movie_count_month":   monthly.MovieCount,
		"tv_count_month":      monthly.TVCount,
		"episode_count_month": monthly.EpisodeCount,
	}
	dashStatCacheMu.Lock()
	dashStatCacheData = payload
	dashStatCacheExpiry = now.Add(15 * time.Second)
	dashStatCacheMu.Unlock()

	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) resolveLocalStorageUsagePath() string {
	if s.deps.Config != nil && s.deps.Config.Bootstrap != nil && s.deps.Config.Bootstrap.ConfigDir != "" {
		return s.deps.Config.Bootstrap.ConfigDir
	}
	return "/"
}

func (s *Server) handleDashboardStorage(w http.ResponseWriter, r *http.Request) {
	targetPath := s.resolveLocalStorageUsagePath()
	total, used := diskUsageBytes(targetPath)
	resp := map[string]any{
		"total_storage": total,
		"used_storage":  used,
	}
	if s.deps.Cloud115 != nil && s.deps.Cloud115.HasOpenAPIChannel() {
		uCtx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		info, err := s.deps.Cloud115.AccountInfo(uCtx)
		cancel()
		if err == nil && info != nil {
			resp["cloud115_total"] = info.Total
			resp["cloud115_used"] = info.Used
			resp["cloud115_available"] = info.Available
			resp["cloud115_account"] = info
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func diskUsageBytes(path string) (total uint64, used uint64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0
	}
	bsize := uint64(st.Bsize)
	total = st.Blocks * bsize
	avail := st.Bavail * bsize
	if total >= avail {
		used = total - avail
	}
	return total, used
}

func (s *Server) handleDashboardSystem(w http.ResponseWriter, _ *http.Request) {
	heapBytes, _ := readProcessMemNoSTW()
	hostname, _ := os.Hostname()
	writeJSON(w, http.StatusOK, map[string]any{
		"version":        config.AppVersion,
		"go_version":     runtime.Version(),
		"os":             runtime.GOOS,
		"arch":           runtime.GOARCH,
		"hostname":       hostname,
		"cpu_count":      runtime.NumCPU(),
		"goroutines":     runtime.NumGoroutine(),
		"uptime_seconds": int64(time.Since(processStartedAt).Seconds()),
		"memory_alloc":   heapBytes,
	})
}

func (s *Server) handleDashboardProcesses(w http.ResponseWriter, _ *http.Request) {
	heapBytes, _ := readProcessMemNoSTW()
	snap := defaultSysMetrics.Snapshot()
	writeJSON(w, http.StatusOK, []map[string]any{
		{
			"pid":         os.Getpid(),
			"name":        "mp-neo",
			"status":      "running",
			"cpu":         snap.cpuPercent,
			"memory":      float64(heapBytes) / (1024 * 1024),
			"run_time":    int64(time.Since(processStartedAt).Seconds()),
			"create_time": processStartedAt.Unix(),
		},
	})
}

func (s *Server) handleDashboardDownloader(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	var dlSpeed, ulSpeed, dlSize, ulSize, freeSpace int64
	if s.deps.DashboardProvider != nil {
		dlSpeed, ulSpeed, dlSize, ulSize, freeSpace = s.deps.DashboardProvider.DownloaderSummary(r.Context(), name)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"download_speed": dlSpeed,
		"upload_speed":   ulSpeed,
		"download_size":  dlSize,
		"upload_size":    ulSize,
		"free_space":     freeSpace,
	})
}

func (s *Server) handleDashboardSchedule(w http.ResponseWriter, r *http.Request) {
	var list []map[string]any
	if s.deps.DashboardProvider != nil {
		list = s.deps.DashboardProvider.ScheduleList(r.Context())
	}
	if list == nil {
		list = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleDashboardScheduleHistory(w http.ResponseWriter, r *http.Request) {
	limit := parseIntQuery(r, "limit", 100)
	failedOnly := r.URL.Query().Get("failed_only") == "true" || r.URL.Query().Get("failed_only") == "1"
	list, err := s.deps.DB.ListSchedulerHistory(r.Context(), limit, failedOnly)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询调度历史失败")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleDashboardTransfer(w http.ResponseWriter, r *http.Request) {
	days := parseIntQuery(r, "days", 7)
	counts, err := s.deps.DB.GetTransferDailyCounts(r.Context(), days)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询整理统计失败")
		return
	}
	writeJSON(w, http.StatusOK, counts)
}

func (s *Server) handleDashboardCPU(w http.ResponseWriter, _ *http.Request) {
	snap := defaultSysMetrics.Snapshot()
	writeJSON(w, http.StatusOK, snap.cpuPercent)
}

func (s *Server) handleDashboardMemory(w http.ResponseWriter, _ *http.Request) {
	heapBytes, sysBytes := readProcessMemNoSTW()
	snap := defaultSysMetrics.Snapshot()
	total := snap.memTotalBytes
	if total == 0 {
		total = sysBytes
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"process_memory":   heapBytes,
		"process_sys":      sysBytes,
		"memory_usage":     snap.memUsedPercent,
		"memory_available": snap.memAvailBytes,
		"memory_total":     total,
	})
}

func (s *Server) handleDashboardNetwork(w http.ResponseWriter, _ *http.Request) {
	snap := defaultSysMetrics.Snapshot()
	writeJSON(w, http.StatusOK, []int64{snap.netUpBps, snap.netDownBps})
}

// Unused import guard for context if needed by future extensions.
var _ context.Context
