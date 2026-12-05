//go:build windows

package windev

import (
	"fmt"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"
	"wdev/internal/version"

	"golang.org/x/sys/windows"
)

var (
	modKernel32               = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalMemoryStatusEx  = modKernel32.NewProc("GlobalMemoryStatusEx")
	procGetTickCount64        = modKernel32.NewProc("GetTickCount64")
	procGetSystemTimes        = modKernel32.NewProc("GetSystemTimes")
	procGetLogicalDriveStrsW  = modKernel32.NewProc("GetLogicalDriveStringsW")
)

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

type fileTime struct {
	LowDateTime  uint32
	HighDateTime uint32
}

func (ft fileTime) uint64() uint64 {
	return (uint64(ft.HighDateTime) << 32) | uint64(ft.LowDateTime)
}

var cpuSampleState struct {
	mu          sync.Mutex
	prevIdle    uint64
	prevKernel  uint64
	prevUser    uint64
	initialized bool
}

// ServiceStatus matches frontend SystemStats.services item schema.
type ServiceStatus struct {
	Name              string   `json:"name"`
	DisplayName       string   `json:"display_name"`
	Category          string   `json:"category"`
	Active            bool     `json:"active"`
	Starting          bool     `json:"starting,omitempty"`
	StatusText        string   `json:"status_text"`
	Version           string   `json:"version,omitempty"`
	Port              string   `json:"port,omitempty"`
	Installed         bool     `json:"installed"`
	HasUpdate         bool     `json:"has_update"`
	InstallComponent  string   `json:"install_component,omitempty"`
	ConfigPreset      string   `json:"config_preset,omitempty"`
	DefaultVersion    string   `json:"default_version,omitempty"`
	AvailableVersions []string `json:"available_versions,omitempty"`
}

// MountDriveInfo matches frontend SystemStats.mount_drives item schema.
type MountDriveInfo struct {
	Name         string  `json:"name"`
	MountPoint   string  `json:"mount_point"`
	Device       string  `json:"device,omitempty"`
	FSType       string  `json:"fs_type,omitempty"`
	TotalGB      int64   `json:"total_gb"`
	UsedGB       int64   `json:"used_gb"`
	FreeGB       int64   `json:"free_gb"`
	TotalBytes   uint64  `json:"total_bytes"`
	UsedBytes    uint64  `json:"used_bytes"`
	Percent      int     `json:"percent"`
	PercentExact float64 `json:"percent_exact,omitempty"`
}

// SystemStats matches frontend SystemStats schema cleanly for Windows.
type SystemStats struct {
	WdevVersion     string            `json:"wdev_version,omitempty"`
	OSPlatform      string            `json:"os_platform"`
	Edition         string            `json:"edition"`
	Hostname        string            `json:"hostname"`
	OSName          string            `json:"os_name"`
	Kernel          string            `json:"kernel"`
	UptimeString    string            `json:"uptime_string"`
	UptimeSeconds   int64             `json:"uptime_seconds,omitempty"`
	LoadAvg         string            `json:"load_avg"`
	CPUCores        int               `json:"cpu_cores,omitempty"`
	CPUUsagePercent float64           `json:"cpu_usage_percent,omitempty"`
	MemTotalMB      int64             `json:"mem_total_mb"`
	MemUsedMB       int64             `json:"mem_used_mb"`
	MemPercent      int               `json:"mem_percent"`
	MemTotalBytes   uint64            `json:"mem_total_bytes,omitempty"`
	MemUsedBytes    uint64            `json:"mem_used_bytes,omitempty"`
	MemPercentExact float64           `json:"mem_percent_exact,omitempty"`
	DiskTotalGB     int64             `json:"disk_total_gb"`
	DiskUsedGB      int64             `json:"disk_used_gb"`
	DiskPercent     int               `json:"disk_percent"`
	DiskTotalBytes  uint64            `json:"disk_total_bytes,omitempty"`
	DiskUsedBytes   uint64            `json:"disk_used_bytes,omitempty"`
	DiskPercentExact float64          `json:"disk_percent_exact,omitempty"`
	MountDrives     []MountDriveInfo  `json:"mount_drives,omitempty"`
	LanIP           string            `json:"lan_ip"`
	NetbirdIP       string            `json:"netbird_ip"`
	ServerMode      string            `json:"server_mode,omitempty"`
	Services        []ServiceStatus   `json:"services"`
	Runtimes        map[string]string `json:"runtimes"`
}

// CollectSystemStats gathers Windows CPU, RAM, disk drives, network IP, and local services/runtimes.
func (e *Engine) CollectSystemStats() *SystemStats {
	hostname, _ := os.Hostname()
	osName, kernel := windowsOSInfo()
	uptimeSec := windowsUptimeSeconds()
	memTotal, memUsed, memPct, memPctExact := windowsMemoryInfo()

	sysDrive := strings.TrimSpace(os.Getenv("SystemDrive"))
	if sysDrive == "" {
		sysDrive = "C:"
	}
	rootDrive := sysDrive + `\`
	diskTotalGB, diskUsedGB, _, diskTotalB, diskUsedB, diskPct, diskPctExact := windowsDiskUsage(rootDrive)
	drives := detectWindowsDrives()

	cpuPct := sampleWindowsCPUUsage()

	return &SystemStats{
		WdevVersion:      version.Version,
		OSPlatform:       "windows",
		Edition:          "win-dev",
		Hostname:         hostname,
		OSName:           osName,
		Kernel:           kernel,
		UptimeString:     formatUptime(uptimeSec),
		UptimeSeconds:    uptimeSec,
		LoadAvg:          fmt.Sprintf("%.1f%%", cpuPct),
		CPUCores:         runtime.NumCPU(),
		CPUUsagePercent:  cpuPct,
		MemTotalMB:       int64(memTotal / (1024 * 1024)),
		MemUsedMB:        int64(memUsed / (1024 * 1024)),
		MemPercent:       memPct,
		MemTotalBytes:    memTotal,
		MemUsedBytes:     memUsed,
		MemPercentExact:  memPctExact,
		DiskTotalGB:      diskTotalGB,
		DiskUsedGB:       diskUsedGB,
		DiskPercent:      diskPct,
		DiskTotalBytes:   diskTotalB,
		DiskUsedBytes:    diskUsedB,
		DiskPercentExact: diskPctExact,
		MountDrives:      drives,
		LanIP:            detectLanIP(),
		NetbirdIP:        "-",
		ServerMode:       "local",
		Services:         e.collectServiceStatuses(),
		Runtimes:         e.collectRuntimeSummary(),
	}
}

func windowsOSInfo() (string, string) {
	v := windows.RtlGetVersion()
	if v == nil {
		return "Windows", "NT"
	}
	name := fmt.Sprintf("Windows %d", v.MajorVersion)
	if v.MajorVersion == 10 && v.BuildNumber >= 22000 {
		name = "Windows 11"
	} else if v.MajorVersion == 10 {
		name = "Windows 10"
	}
	kernel := fmt.Sprintf("%d.%d.%d", v.MajorVersion, v.MinorVersion, v.BuildNumber)
	return name, kernel
}

func windowsUptimeSeconds() int64 {
	r1, _, _ := procGetTickCount64.Call()
	return int64(r1 / 1000)
}

func formatUptime(sec int64) string {
	d := sec / 86400
	h := (sec % 86400) / 3600
	m := (sec % 3600) / 60
	if d > 0 {
		return fmt.Sprintf("%dd %dh %dm", d, h, m)
	}
	if h > 0 {
		return fmt.Sprintf("%dh %dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}

func windowsMemoryInfo() (total, used uint64, pct int, pctExact float64) {
	var st memoryStatusEx
	st.Length = uint32(unsafe.Sizeof(st))
	r1, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&st)))
	if r1 == 0 || st.TotalPhys == 0 {
		return 0, 0, 0, 0
	}
	total = st.TotalPhys
	if st.AvailPhys <= total {
		used = total - st.AvailPhys
	}
	pctExact = float64(used) / float64(total) * 100.0
	pct = int(pctExact + 0.5)
	return total, used, pct, float64(int(pctExact*100)) / 100.0
}

func windowsDiskUsage(path string) (totalGB, usedGB, freeGB int64, totalB, usedB uint64, pct int, pctExact float64) {
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return
	}
	var freeAvailable, totalBytes, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(p16, &freeAvailable, &totalBytes, &totalFree); err != nil || totalBytes == 0 {
		return
	}
	totalB = totalBytes
	if totalFree <= totalBytes {
		usedB = totalBytes - totalFree
	}
	const gb = 1024 * 1024 * 1024
	totalGB = int64(totalB / gb)
	usedGB = int64(usedB / gb)
	freeGB = int64(totalFree / gb)
	pctExact = float64(usedB) / float64(totalB) * 100.0
	pct = int(pctExact + 0.5)
	pctExact = float64(int(pctExact*100)) / 100.0
	return
}

func detectWindowsDrives() []MountDriveInfo {
	buf := make([]uint16, 256)
	n, _, _ := procGetLogicalDriveStrsW.Call(uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])))
	if n == 0 {
		return nil
	}
	var drives []MountDriveInfo
	i := 0
	for i < int(n) {
		end := i
		for end < int(n) && buf[end] != 0 {
			end++
		}
		if end == i {
			break
		}
		drv := windows.UTF16ToString(buf[i:end])
		i = end + 1
		tGB, uGB, fGB, tB, uB, pct, pctEx := windowsDiskUsage(drv)
		if tB == 0 {
			continue
		}
		drives = append(drives, MountDriveInfo{
			Name:         "Drive " + strings.TrimSuffix(drv, `\`),
			MountPoint:   drv,
			TotalGB:      tGB,
			UsedGB:       uGB,
			FreeGB:       fGB,
			TotalBytes:   tB,
			UsedBytes:    uB,
			Percent:      pct,
			PercentExact: pctEx,
		})
	}
	return drives
}

func sampleWindowsCPUUsage() float64 {
	var idle, kernel, user fileTime
	r1, _, _ := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user)),
	)
	if r1 == 0 {
		return 0
	}
	iNow, kNow, uNow := idle.uint64(), kernel.uint64(), user.uint64()

	cpuSampleState.mu.Lock()
	defer cpuSampleState.mu.Unlock()
	if !cpuSampleState.initialized {
		cpuSampleState.prevIdle = iNow
		cpuSampleState.prevKernel = kNow
		cpuSampleState.prevUser = uNow
		cpuSampleState.initialized = true
		return 0
	}
	dIdle := iNow - cpuSampleState.prevIdle
	dKernel := kNow - cpuSampleState.prevKernel
	dUser := uNow - cpuSampleState.prevUser
	cpuSampleState.prevIdle = iNow
	cpuSampleState.prevKernel = kNow
	cpuSampleState.prevUser = uNow

	total := dKernel + dUser
	if total == 0 || dIdle > total {
		return 0
	}
	pct := float64(total-dIdle) / float64(total) * 100.0
	return float64(int(pct*10)) / 10.0
}

func detectLanIP() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "127.0.0.1"
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			if ipnet, ok := addr.(*net.IPNet); ok && ipnet.IP != nil {
				ip4 := ipnet.IP.To4()
				if ip4 != nil && !ip4.IsLoopback() {
					return ip4.String()
				}
			}
		}
	}
	return "127.0.0.1"
}

func (e *Engine) collectServiceStatuses() []ServiceStatus {
	nginxBin := e.paths.FindTool("nginx")
	nginxActive := e.isNginxRunning()

	phpVer := e.ActivePHPVersion()
	phpBin := e.paths.FindTool("php-cgi", "php")
	phpActive := e.isAnyPHPCGIRunning()

	pgVer := e.ActivePostgresVersion()
	pgInstalled := pgVer != "" || e.paths.FindTool("postgres", "pg_ctl") != ""
	pgActive := pgVer != "" && e.isPostgresRunning(pgVer)

	redisBin := e.paths.FindTool("redis-server")
	redisActive := e.isRedisRunning()

	cfSt := e.cfMgr.GetStatus()

	nginxStarting := !nginxActive && e.isServiceStarting("nginx")
	phpStarting := !phpActive && e.isServiceStarting("php-fpm")
	pgStarting := !pgActive && e.isServiceStarting("postgresql")
	redisStarting := !redisActive && e.isServiceStarting("redis")
	cfStarting := !cfSt.Active && e.isServiceStarting("cloudflared")

	nginxPreset := ""
	if nginxBin != "" {
		nginxPreset = e.detectServicePreset("nginx")
	}
	phpPreset := ""
	if phpBin != "" {
		phpPreset = e.detectServicePreset("php-fpm")
	}
	pgPreset := ""
	if pgInstalled {
		pgPreset = e.detectServicePreset("postgresql")
	}
	redisPreset := ""
	if redisBin != "" {
		redisPreset = e.detectServicePreset("redis")
	}

	phpDefault := majorMinorOrNone(phpVer)
	if phpDefault == "" || phpDefault == "None" {
		phpDefault = "8.4"
	}
	pgDefault := majorPartOrNone(pgVer)
	if pgDefault == "" || pgDefault == "None" {
		pgDefault = "17"
	}

	return []ServiceStatus{
		{
			Name:             "nginx",
			DisplayName:      "Nginx Web Server",
			Category:         "web",
			Active:           nginxActive,
			Starting:         nginxStarting,
			StatusText:       activeLabel(nginxBin != "", nginxActive, nginxStarting),
			Version:          e.probeNginxVersion(),
			Port:             "80/443",
			Installed:        nginxBin != "",
			InstallComponent: "nginx",
			ConfigPreset:     nginxPreset,
		},
		{
			Name:              "php-fpm",
			DisplayName:       "PHP FastCGI (php-cgi)",
			Category:          "web",
			Active:            phpActive,
			Starting:          phpStarting,
			StatusText:        activeLabel(phpBin != "", phpActive, phpStarting),
			Version:           phpVer,
			Port:              "90xx",
			Installed:         phpBin != "",
			InstallComponent:  "php",
			ConfigPreset:      phpPreset,
			DefaultVersion:    phpDefault,
			AvailableVersions: mergeCandidateVersions(e.listInstalledDirs("php"), defaultPHPVersions...),
		},
		{
			Name:              "postgresql",
			DisplayName:       "PostgreSQL",
			Category:          "database",
			Active:            pgActive,
			Starting:          pgStarting,
			StatusText:        activeLabel(pgInstalled, pgActive, pgStarting),
			Version:           pgVer,
			Port:              fmt.Sprintf("%d", e.PostgresPort(pgVer)),
			Installed:         pgInstalled,
			InstallComponent:  "postgres",
			ConfigPreset:      pgPreset,
			DefaultVersion:    pgDefault,
			AvailableVersions: mergeCandidateVersions(e.listInstalledDirs("postgres"), defaultPostgresVersions...),
		},
		{
			Name:             "redis",
			DisplayName:      "Redis",
			Category:         "database",
			Active:           redisActive,
			Starting:         redisStarting,
			StatusText:       activeLabel(redisBin != "", redisActive, redisStarting),
			Version:          e.probeRedisVersion(),
			Port:             fmt.Sprintf("%d", e.RedisPort()),
			Installed:        redisBin != "",
			InstallComponent: "redis",
			ConfigPreset:     redisPreset,
		},
		{
			Name:             "cloudflared",
			DisplayName:      "Cloudflare Tunnel",
			Category:         "network",
			Active:           cfSt.Active,
			Starting:         cfStarting,
			StatusText:       activeLabel(cfSt.Installed, cfSt.Active, cfStarting),
			Installed:        cfSt.Installed,
			InstallComponent: "cloudflared",
		},
	}
}

const presetCustom = "Custom"

func detectNginxPreset(cfg NginxConfig) string {
	wp := strings.TrimSpace(cfg.WorkerProcesses)
	maxBody := strings.ToLower(strings.TrimSpace(cfg.ClientMaxBodySize))

	switch {
	case strings.EqualFold(wp, "auto") &&
		cfg.WorkerConnections == 1024 &&
		maxBody == "64m" &&
		cfg.KeepaliveTimeout == 65 &&
		cfg.Gzip &&
		cfg.ServerTokens:
		return "Dev Standar (64M)"
	case strings.EqualFold(wp, "auto") &&
		cfg.WorkerConnections == 2048 &&
		maxBody == "256m" &&
		cfg.KeepaliveTimeout == 120 &&
		cfg.Gzip &&
		!cfg.ServerTokens:
		return "Upload Besar (256M)"
	case strings.EqualFold(wp, "auto") &&
		cfg.WorkerConnections == 4096 &&
		maxBody == "64m" &&
		cfg.KeepaliveTimeout == 65 &&
		cfg.Gzip &&
		!cfg.ServerTokens:
		return "Production Hardened"
	default:
		return presetCustom
	}
}

func detectPHPPreset(cfg PHPConfig) string {
	tz := strings.TrimSpace(cfg.Timezone)
	mem := strings.ToLower(strings.TrimSpace(cfg.MemoryLimit))
	up := strings.ToLower(strings.TrimSpace(cfg.UploadMaxFilesize))
	post := strings.ToLower(strings.TrimSpace(cfg.PostMaxSize))
	pm := strings.ToLower(strings.TrimSpace(cfg.PM))

	switch {
	case tz == "Asia/Jakarta" &&
		mem == "512m" &&
		up == "128m" &&
		post == "128m" &&
		cfg.MaxExecutionTime == 300 &&
		cfg.MaxInputVars == 5000 &&
		cfg.DisplayErrors &&
		cfg.OpcacheEnable &&
		cfg.OpcacheMemoryConsumption == 128 &&
		pm == "ondemand" &&
		cfg.PMMaxChildren == 10 &&
		cfg.PMMaxRequests == 500:
		return "Development (Debug On)"
	case tz == "Asia/Jakarta" &&
		mem == "512m" &&
		up == "64m" &&
		post == "64m" &&
		cfg.MaxExecutionTime == 120 &&
		cfg.MaxInputVars == 3000 &&
		!cfg.DisplayErrors &&
		cfg.OpcacheEnable &&
		cfg.OpcacheMemoryConsumption == 256 &&
		pm == "dynamic" &&
		cfg.PMMaxChildren == 20 &&
		cfg.PMStartServers == 4 &&
		cfg.PMMinSpareServers == 2 &&
		cfg.PMMaxSpareServers == 6 &&
		cfg.PMMaxRequests == 500:
		return "Laravel / WordPress Optimal"
	default:
		return presetCustom
	}
}

func detectPostgresPreset(cfg PostgresConfig) string {
	sb := strings.ToLower(strings.TrimSpace(cfg.SharedBuffers))
	ecs := strings.ToLower(strings.TrimSpace(cfg.EffectiveCacheSize))
	wm := strings.ToLower(strings.TrimSpace(cfg.WorkMem))
	mwm := strings.ToLower(strings.TrimSpace(cfg.MaintenanceWorkMem))
	tz := strings.TrimSpace(cfg.Timezone)

	switch {
	case cfg.MaxConnections == 50 &&
		sb == "128mb" &&
		ecs == "512mb" &&
		wm == "4mb" &&
		mwm == "64mb" &&
		cfg.LogMinDurationStatement == 250:
		return "Dev Hemat RAM"
	case cfg.MaxConnections == 150 &&
		sb == "512mb" &&
		ecs == "2gb" &&
		wm == "16mb" &&
		mwm == "128mb" &&
		tz == "Asia/Jakarta" &&
		cfg.LogMinDurationStatement == 500:
		return "Balanced (2-4GB RAM)"
	case cfg.MaxConnections == 300 &&
		sb == "1gb" &&
		ecs == "4gb" &&
		wm == "32mb" &&
		mwm == "256mb" &&
		tz == "Asia/Jakarta" &&
		cfg.LogMinDurationStatement == 1000:
		return "High Throughput"
	default:
		return presetCustom
	}
}

func detectRedisPreset(cfg RedisConfig) string {
	maxmem := strings.ToLower(strings.TrimSpace(cfg.MaxMemory))
	policy := strings.ToLower(strings.TrimSpace(cfg.MaxMemoryPolicy))
	pers := strings.ToLower(strings.TrimSpace(cfg.PersistenceMode))
	bind := strings.TrimSpace(cfg.Bind)
	pm := strings.ToLower(strings.TrimSpace(cfg.ProtectedMode))

	isLocalBind := bind == "127.0.0.1 -::1" || bind == "127.0.0.1 ::1" || bind == "127.0.0.1"

	switch {
	case cfg.Port == 6379 &&
		isLocalBind &&
		pm == "yes" &&
		maxmem == "256mb" &&
		policy == "noeviction" &&
		pers == "rdb":
		return "Dev Lokal"
	case maxmem == "256mb" &&
		policy == "allkeys-lru" &&
		pers == "none":
		return "Cache LRU (256MB)"
	case maxmem == "512mb" &&
		policy == "noeviction" &&
		pers == "aof":
		return "Queue / Laravel Horizon"
	default:
		return presetCustom
	}
}

func (e *Engine) detectServicePreset(service string) string {
	switch strings.ToLower(strings.TrimSpace(service)) {
	case "nginx":
		cfg, err := e.GetNginxConfig()
		if err != nil || cfg == nil {
			return ""
		}
		return detectNginxPreset(*cfg)
	case "php-fpm", "php":
		cfg, err := e.GetPHPConfig("")
		if err != nil || cfg == nil {
			return ""
		}
		return detectPHPPreset(*cfg)
	case "postgresql", "postgres":
		cfg, err := e.GetPostgresConfig("")
		if err != nil || cfg == nil {
			return ""
		}
		return detectPostgresPreset(*cfg)
	case "redis", "valkey":
		cfg, err := e.GetRedisConfig()
		if err != nil || cfg == nil {
			return ""
		}
		return detectRedisPreset(*cfg)
	default:
		return ""
	}
}

func activeLabel(installed, active, starting bool) string {
	if !installed {
		return "not_installed"
	}
	if active {
		return "active"
	}
	if starting {
		return "starting"
	}
	return "inactive"
}

func (e *Engine) collectRuntimeSummary() map[string]string {
	m := make(map[string]string)
	for _, tc := range e.GetToolchainStatuses(false) {
		if tc.Installed && tc.InstalledVersion != "" {
			m[tc.ID] = tc.InstalledVersion
		}
	}
	_ = time.Now()
	return m
}
