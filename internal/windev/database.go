//go:build windows

package windev

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// PostgresConfig matches frontend PostgresConfig schema.
type PostgresConfig struct {
	Version                 string   `json:"version"`
	AvailableVersions       []string `json:"available_versions"`
	ConfigPath              string   `json:"config_path"`
	HbaPath                 string   `json:"hba_path"`
	ServiceUnit             string   `json:"service_unit"`
	Active                  bool     `json:"active"`
	Port                    int      `json:"port"`
	ListenAddresses         string   `json:"listen_addresses"`
	MaxConnections          int      `json:"max_connections"`
	SharedBuffers           string   `json:"shared_buffers"`
	EffectiveCacheSize      string   `json:"effective_cache_size"`
	WorkMem                 string   `json:"work_mem"`
	MaintenanceWorkMem      string   `json:"maintenance_work_mem"`
	PasswordEncryption      string   `json:"password_encryption"`
	Timezone                string   `json:"timezone"`
	LogMinDurationStatement int      `json:"log_min_duration_statement"`
	RemoteAccessMode        string   `json:"remote_access_mode"`
	NewPostgresPassword     string   `json:"new_postgres_password,omitempty"`
	Restart                 bool     `json:"restart,omitempty"`
}

// PostgresInspectResult matches frontend PostgresInspectResult schema.
type PostgresInspectResult struct {
	Version     string `json:"version"`
	Port        int    `json:"port"`
	Databases   []PGDB `json:"databases"`
	Roles       []PGRole `json:"roles"`
	Connections []PGConn `json:"connections"`
}

type PGDB struct {
	Name  string `json:"name"`
	Owner string `json:"owner"`
	Size  string `json:"size"`
}

type PGRole struct {
	Name        string   `json:"name"`
	Superuser   bool     `json:"superuser"`
	CanLogin    bool     `json:"can_login"`
	CreateDB    bool     `json:"create_db,omitempty"`
	CreateRole  bool     `json:"create_role,omitempty"`
	Replication bool     `json:"replication,omitempty"`
	BypassRLS   bool     `json:"bypass_rls,omitempty"`
	ConnLimit   int      `json:"conn_limit,omitempty"`
	Databases   []string `json:"databases,omitempty"`
}

type PGConn struct {
	PID        int    `json:"pid"`
	Database   string `json:"database"`
	User       string `json:"user"`
	ClientAddr string `json:"client_addr"`
	State      string `json:"state"`
	Query      string `json:"query"`
}

// RedisConfig matches frontend RedisConfig schema.
type RedisConfig struct {
	ConfigPath      string `json:"config_path"`
	ServiceUnit     string `json:"service_unit"`
	Active          bool   `json:"active"`
	Port            int    `json:"port"`
	Bind            string `json:"bind"`
	ProtectedMode   string `json:"protected_mode"`
	HasPassword     bool   `json:"has_password"`
	Password        string `json:"password,omitempty"`
	ClearPassword   bool   `json:"clear_password,omitempty"`
	MaxMemory       string `json:"maxmemory"`
	MaxMemoryPolicy string `json:"maxmemory_policy"`
	PersistenceMode string `json:"persistence_mode"`
	MaxClients      int    `json:"maxclients"`
	Databases       int    `json:"databases"`
	Restart         bool   `json:"restart,omitempty"`
}

// RedisInspectResult matches frontend RedisInspectResult schema.
type RedisInspectResult struct {
	Version                string            `json:"version"`
	Mode                   string            `json:"mode"`
	UptimeSeconds          int64             `json:"uptime_seconds"`
	ConnectedClients       int               `json:"connected_clients"`
	UsedMemoryHuman        string            `json:"used_memory_human"`
	PeakMemoryHuman        string            `json:"peak_memory_human"`
	MaxMemoryHuman         string            `json:"maxmemory_human"`
	TotalCommandsProcessed int64             `json:"total_commands_processed"`
	KeyspaceHits           int64             `json:"keyspace_hits"`
	KeyspaceMisses         int64             `json:"keyspace_misses"`
	HitRatePercent         float64           `json:"hit_rate_percent"`
	Keyspaces              []RedisKeyspace   `json:"keyspaces"`
}

type RedisKeyspace struct {
	DB      string `json:"db"`
	Index   int    `json:"index"`
	Keys    int64  `json:"keys"`
	Expires int64  `json:"expires"`
	AvgTTL  int64  `json:"avg_ttl"`
}

// PHPExtensionItem describes an available built-in or PECL PHP extension on Windows.
type PHPExtensionItem struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Source      string `json:"source"` // "builtin" | "pecl"
	Zend        bool   `json:"zend,omitempty"`
	DLLPresent  bool   `json:"dll_present"`
	Enabled     bool   `json:"enabled"`
}

// PHPConfig matches frontend PHPConfig schema.
type PHPConfig struct {
	Version                  string             `json:"version"`
	AvailableVersions        []string           `json:"available_versions"`
	IniPath                  string             `json:"ini_path"`
	DropinPath               string             `json:"dropin_path"`
	PoolPath                 string             `json:"pool_path"`
	ServiceUnit              string             `json:"service_unit"`
	Active                   bool               `json:"active"`
	MemoryLimit              string             `json:"memory_limit"`
	UploadMaxFilesize        string             `json:"upload_max_filesize"`
	PostMaxSize              string             `json:"post_max_size"`
	MaxExecutionTime         int                `json:"max_execution_time"`
	MaxInputVars             int                `json:"max_input_vars"`
	Timezone                 string             `json:"timezone"`
	DisplayErrors            bool               `json:"display_errors"`
	OpcacheEnable            bool               `json:"opcache_enable"`
	OpcacheMemoryConsumption int                `json:"opcache_memory_consumption"`
	SyncCLI                  bool               `json:"sync_cli"`
	PM                       string             `json:"pm"`
	PMMaxChildren            int                `json:"pm_max_children"`
	PMStartServers           int                `json:"pm_start_servers"`
	PMMinSpareServers        int                `json:"pm_min_spare_servers"`
	PMMaxSpareServers        int                `json:"pm_max_spare_servers"`
	PMMaxRequests            int                `json:"pm_max_requests"`
	Extensions               []PHPExtensionItem `json:"extensions,omitempty"`
	Restart                  bool               `json:"restart,omitempty"`
}

// NginxConfig matches frontend NginxConfig schema.
type NginxConfig struct {
	ConfigPath        string `json:"config_path"`
	ServiceUnit       string `json:"service_unit"`
	Active            bool   `json:"active"`
	WorkerProcesses   string `json:"worker_processes"`
	WorkerConnections int    `json:"worker_connections"`
	ClientMaxBodySize string `json:"client_max_body_size"`
	KeepaliveTimeout  int    `json:"keepalive_timeout"`
	Gzip              bool   `json:"gzip"`
	ServerTokens      bool   `json:"server_tokens"`
	Restart           bool   `json:"restart,omitempty"`
}

var pgIdentRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)

func (e *Engine) pgDataDir(major string) string {
	return filepath.Join(e.paths.DataDir, "postgres", major)
}

func (e *Engine) pgBinPath(major, exe string) string {
	return filepath.Join(e.paths.ToolsDir, "postgres", major, "bin", exe)
}

// EnsurePostgresClusterInitialized runs initdb.exe if PG_VERSION does not exist yet.
func (e *Engine) EnsurePostgresClusterInitialized(major string) error {
	dataDir := e.pgDataDir(major)
	if fileExists(filepath.Join(dataDir, "PG_VERSION")) {
		return nil
	}
	initdb := e.pgBinPath(major, "initdb.exe")
	if !fileExists(initdb) {
		return fmt.Errorf("initdb.exe tidak ditemukan di %s", initdb)
	}
	_ = os.MkdirAll(dataDir, 0755)
	cmd := exec.Command(initdb, "-D", dataDir, "-U", "postgres", "-E", "UTF8", "--locale=C", "--auth=trust")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("initdb gagal: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (e *Engine) isPostgresRunning(major string) bool {
	if major == "" {
		return false
	}
	pgCtl := e.pgBinPath(major, "pg_ctl.exe")
	if !fileExists(pgCtl) {
		return false
	}
	_, err := runHiddenCmd(pgCtl, "-D", e.pgDataDir(major), "status")
	return err == nil
}

func (e *Engine) StartPostgres(major string) error {
	if major == "" {
		major = e.ActivePostgresVersion()
	}
	if major == "" {
		return fmt.Errorf("PostgreSQL belum terpasang")
	}
	if err := e.EnsurePostgresClusterInitialized(major); err != nil {
		return err
	}
	if e.isPostgresRunning(major) {
		return nil
	}
	pgCtl := e.pgBinPath(major, "pg_ctl.exe")
	logFile := filepath.Join(e.paths.LogsDir, "postgres-"+major+".log")
	_ = os.MkdirAll(filepath.Dir(logFile), 0755)

	// Redirect pg_ctl stdout/stderr to a file (not Go pipes) so cmd.Wait() does not
	// hang waiting for EOF when detached postgres.exe inherits the OS handles.
	tmpOut, err := os.CreateTemp("", "wdev-pgctl-*.log")
	if err != nil {
		return err
	}
	tmpOutPath := tmpOut.Name()
	defer os.Remove(tmpOutPath)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, pgCtl, "-D", e.pgDataDir(major), "-l", logFile, "-w", "start")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Stdout = tmpOut
	cmd.Stderr = tmpOut
	runErr := cmd.Run()
	_ = tmpOut.Close()

	if runErr != nil {
		outBytes, _ := os.ReadFile(tmpOutPath)
		return fmt.Errorf("gagal menjalankan PostgreSQL %s: %w (%s)", major, runErr, strings.TrimSpace(string(outBytes)))
	}
	return nil
}

func (e *Engine) StopPostgres(major string) error {
	if major == "" {
		major = e.ActivePostgresVersion()
	}
	if major == "" {
		return nil
	}
	dataDir := e.pgDataDir(major)
	pidPath := filepath.Join(dataDir, "postmaster.pid")
	running := e.isPostgresRunning(major)
	if !running && !fileExists(pidPath) && !isProcessRunningInDir(filepath.Join(e.paths.ToolsDir, "postgres", major), "postgres.exe") {
		return nil
	}

	pgCtl := e.pgBinPath(major, "pg_ctl.exe")
	runPgCtlStop := func(mode string, waitSec int, timeout time.Duration) error {
		if !fileExists(pgCtl) {
			return fmt.Errorf("pg_ctl.exe tidak ditemukan")
		}
		tmpOut, err := os.CreateTemp("", "wdev-pgstop-*.log")
		if err != nil {
			return err
		}
		tmpOutPath := tmpOut.Name()
		defer os.Remove(tmpOutPath)

		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, pgCtl, "-D", dataDir, "-m", mode, "-w", "-t", strconv.Itoa(waitSec), "stop")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		cmd.Stdout = tmpOut
		cmd.Stderr = tmpOut
		runErr := cmd.Run()
		_ = tmpOut.Close()
		if runErr != nil {
			outBytes, _ := os.ReadFile(tmpOutPath)
			return fmt.Errorf("%w (%s)", runErr, strings.TrimSpace(string(outBytes)))
		}
		return nil
	}

	var stopErr error
	if running {
		stopErr = runPgCtlStop("fast", 5, 7*time.Second)
		if stopErr != nil || e.isPostgresRunning(major) {
			stopErr = runPgCtlStop("immediate", 3, 5*time.Second)
		}
	}

	if e.isPostgresRunning(major) || isProcessRunningInDir(filepath.Join(e.paths.ToolsDir, "postgres", major), "postgres.exe") {
		if raw, rErr := os.ReadFile(pidPath); rErr == nil {
			lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
			if len(lines) > 0 {
				if pidStr := strings.TrimSpace(lines[0]); pidStr != "" {
					if _, aErr := strconv.Atoi(pidStr); aErr == nil {
						_, _ = runHiddenCmd("taskkill", "/F", "/T", "/PID", pidStr)
					}
				}
			}
		}
		terminateProcessesInDir(filepath.Join(e.paths.ToolsDir, "postgres", major), "postgres.exe")
		stopErr = nil
	}

	if !isProcessRunningInDir(filepath.Join(e.paths.ToolsDir, "postgres", major), "postgres.exe") {
		_ = os.Remove(pidPath)
	}
	if stopErr != nil {
		return fmt.Errorf("gagal menghentikan PostgreSQL %s: %v", major, stopErr)
	}
	return nil
}

func (e *Engine) PostgresPort(major string) int {
	if major == "" {
		return 5432
	}
	conf := filepath.Join(e.pgDataDir(major), "postgresql.conf")
	data, err := os.ReadFile(conf)
	if err != nil {
		return 5432
	}
	val := readConfKey(string(data), "port", "=")
	return parseIntDefault(val, 5432)
}

func (e *Engine) setPostgresClusterPort(major string, port int) error {
	conf := filepath.Join(e.pgDataDir(major), "postgresql.conf")
	data, err := os.ReadFile(conf)
	if err != nil {
		return err
	}
	updated := upsertConfEquals(string(data), "port", strconv.Itoa(port))
	return os.WriteFile(conf, []byte(updated), 0644)
}

func (e *Engine) GetPostgresConfig(version string) (*PostgresConfig, error) {
	avail := e.listInstalledDirs("postgres")
	ver := strings.TrimSpace(version)
	if ver == "" {
		ver = e.ActivePostgresVersion()
	}
	if ver == "" && len(avail) > 0 {
		ver = avail[0]
	}
	if ver == "" {
		return nil, fmt.Errorf("PostgreSQL belum terpasang")
	}
	confPath := filepath.Join(e.pgDataDir(ver), "postgresql.conf")
	hbaPath := filepath.Join(e.pgDataDir(ver), "pg_hba.conf")
	data, err := os.ReadFile(confPath)
	if err != nil {
		return nil, err
	}
	txt := string(data)
	hbaRaw, _ := os.ReadFile(hbaPath)
	remoteMode := detectPostgresRemoteAccessMode(string(hbaRaw))

	return &PostgresConfig{
		Version:                 ver,
		AvailableVersions:       avail,
		ConfigPath:              confPath,
		HbaPath:                 hbaPath,
		ServiceUnit:             "postgresql-" + ver,
		Active:                  e.isPostgresRunning(ver),
		Port:                    parseIntDefault(readConfKey(txt, "port", "="), 5432),
		ListenAddresses:         defaultStr(unquote(readConfKey(txt, "listen_addresses", "=")), "localhost"),
		MaxConnections:          parseIntDefault(readConfKey(txt, "max_connections", "="), 100),
		SharedBuffers:           defaultStr(unquote(readConfKey(txt, "shared_buffers", "=")), "128MB"),
		EffectiveCacheSize:      defaultStr(unquote(readConfKey(txt, "effective_cache_size", "=")), "512MB"),
		WorkMem:                 defaultStr(unquote(readConfKey(txt, "work_mem", "=")), "4MB"),
		MaintenanceWorkMem:      defaultStr(unquote(readConfKey(txt, "maintenance_work_mem", "=")), "64MB"),
		PasswordEncryption:      defaultStr(unquote(readConfKey(txt, "password_encryption", "=")), "scram-sha-256"),
		Timezone:                defaultStr(unquote(readConfKey(txt, "timezone", "=")), "UTC"),
		LogMinDurationStatement: parseIntSigned(readConfKey(txt, "log_min_duration_statement", "="), -1),
		RemoteAccessMode:        remoteMode,
	}, nil
}

func parseIntSigned(raw string, def int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil {
		return v
	}
	return def
}

func detectPostgresRemoteAccessMode(hba string) string {
	const begin = "# --- wdev-remote-access ---"
	if strings.Contains(hba, "0.0.0.0/0") && strings.Contains(hba, begin) {
		return "all"
	}
	if strings.Contains(hba, "100.64.0.0/10") && strings.Contains(hba, begin) {
		return "private_vpn"
	}
	return "local"
}

func updatePostgresHBA(hba, mode string) string {
	const begin = "# --- wdev-remote-access ---"
	const end = "# --- /wdev-remote-access ---"
	if idx := strings.Index(hba, begin); idx >= 0 {
		if endIdx := strings.Index(hba[idx:], end); endIdx >= 0 {
			before := strings.TrimRight(hba[:idx], "\r\n")
			after := strings.TrimLeft(hba[idx+endIdx+len(end):], "\r\n")
			if after != "" {
				hba = before + "\n" + after
			} else {
				hba = before + "\n"
			}
		}
	}
	var block string
	switch mode {
	case "private_vpn":
		block = begin + "\nhost    all    all    100.64.0.0/10    scram-sha-256\nhost    all    all    192.168.0.0/16   scram-sha-256\nhost    all    all    10.0.0.0/8       scram-sha-256\n" + end + "\n"
	case "all":
		block = begin + "\nhost    all    all    0.0.0.0/0        scram-sha-256\nhost    all    all    ::/0             scram-sha-256\n" + end + "\n"
	default:
		return strings.TrimRight(hba, "\r\n") + "\n"
	}
	return strings.TrimRight(hba, "\r\n") + "\n\n" + block
}

func (e *Engine) SavePostgresConfig(cfg PostgresConfig) (*PostgresConfig, error) {
	cur, err := e.GetPostgresConfig(cfg.Version)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(cur.ConfigPath)
	if err != nil {
		return nil, err
	}
	txt := string(data)
	if cfg.Port > 0 {
		txt = upsertConfEquals(txt, "port", strconv.Itoa(cfg.Port))
	}
	if cfg.ListenAddresses != "" {
		txt = upsertConfEquals(txt, "listen_addresses", "'"+strings.TrimSpace(cfg.ListenAddresses)+"'")
	}
	if cfg.MaxConnections > 0 {
		txt = upsertConfEquals(txt, "max_connections", strconv.Itoa(cfg.MaxConnections))
	}
	if cfg.SharedBuffers != "" {
		txt = upsertConfEquals(txt, "shared_buffers", strings.TrimSpace(cfg.SharedBuffers))
	}
	if cfg.EffectiveCacheSize != "" {
		txt = upsertConfEquals(txt, "effective_cache_size", strings.TrimSpace(cfg.EffectiveCacheSize))
	}
	if cfg.WorkMem != "" {
		txt = upsertConfEquals(txt, "work_mem", strings.TrimSpace(cfg.WorkMem))
	}
	if cfg.MaintenanceWorkMem != "" {
		txt = upsertConfEquals(txt, "maintenance_work_mem", strings.TrimSpace(cfg.MaintenanceWorkMem))
	}
	if cfg.PasswordEncryption != "" {
		txt = upsertConfEquals(txt, "password_encryption", strings.TrimSpace(cfg.PasswordEncryption))
	}
	if cfg.Timezone != "" {
		txt = upsertConfEquals(txt, "timezone", "'"+strings.TrimSpace(cfg.Timezone)+"'")
	}
	txt = upsertConfEquals(txt, "log_min_duration_statement", strconv.Itoa(cfg.LogMinDurationStatement))

	if err := os.WriteFile(cur.ConfigPath, []byte(txt), 0644); err != nil {
		return nil, err
	}
	if cfg.RemoteAccessMode != "" {
		hbaRaw, _ := os.ReadFile(cur.HbaPath)
		updatedHBA := updatePostgresHBA(string(hbaRaw), cfg.RemoteAccessMode)
		if err := os.WriteFile(cur.HbaPath, []byte(updatedHBA), 0644); err != nil {
			return nil, err
		}
	}
	if cfg.NewPostgresPassword != "" && e.isPostgresRunning(cur.Version) {
		escaped := strings.ReplaceAll(cfg.NewPostgresPassword, "'", "''")
		if _, pErr := e.runPsql(context.Background(), cur.Version, cur.Port, fmt.Sprintf(`ALTER USER postgres WITH PASSWORD '%s';`, escaped)); pErr != nil {
			return nil, pErr
		}
	}
	if cfg.Restart && e.isPostgresRunning(cur.Version) {
		_ = e.StopPostgres(cur.Version)
		if sErr := e.StartPostgres(cur.Version); sErr != nil {
			return nil, sErr
		}
	}
	return e.GetPostgresConfig(cur.Version)
}

func (e *Engine) runPsql(ctx context.Context, major string, port int, sqlQuery string) (string, error) {
	if major == "" {
		major = e.ActivePostgresVersion()
	}
	psqlBin := e.pgBinPath(major, "psql.exe")
	if !fileExists(psqlBin) {
		psqlBin = e.paths.FindTool("psql")
	}
	if psqlBin == "" {
		return "", fmt.Errorf("psql.exe tidak ditemukan")
	}
	if port <= 0 {
		port = e.PostgresPort(major)
	}
	cmd := exec.CommandContext(ctx, psqlBin, "-h", "127.0.0.1", "-p", strconv.Itoa(port), "-U", "postgres", "-At", "-F", "\t", "-v", "ON_ERROR_STOP=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Stdin = strings.NewReader(sqlQuery + "\n")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (e *Engine) InspectPostgres(ctx context.Context, version string) (*PostgresInspectResult, error) {
	cfg, err := e.GetPostgresConfig(version)
	if err != nil {
		return nil, err
	}
	res := &PostgresInspectResult{
		Version:     cfg.Version,
		Port:        cfg.Port,
		Databases:   []PGDB{},
		Roles:       []PGRole{},
		Connections: []PGConn{},
	}
	if !cfg.Active {
		return res, nil
	}

	dbOut, err := e.runPsql(ctx, cfg.Version, cfg.Port,
		`SELECT d.datname, pg_get_userbyid(d.datdba), pg_size_pretty(pg_database_size(d.datname)) FROM pg_database d WHERE NOT d.datistemplate ORDER BY d.datname;`)
	if err == nil {
		for _, line := range strings.Split(dbOut, "\n") {
			cols := strings.Split(strings.TrimSpace(line), "\t")
			if len(cols) >= 3 {
				res.Databases = append(res.Databases, PGDB{Name: cols[0], Owner: cols[1], Size: cols[2]})
			}
		}
	}

	roleOut, err := e.runPsql(ctx, cfg.Version, cfg.Port,
		`SELECT r.rolname, r.rolsuper, r.rolcanlogin, r.rolcreatedb, r.rolcreaterole, r.rolreplication, r.rolbypassrls, r.rolconnlimit FROM pg_roles r WHERE r.rolname NOT LIKE 'pg_%' ORDER BY r.rolname;`)
	if err == nil {
		for _, line := range strings.Split(roleOut, "\n") {
			cols := strings.Split(strings.TrimSpace(line), "\t")
			if len(cols) >= 8 {
				lim, _ := strconv.Atoi(cols[7])
				res.Roles = append(res.Roles, PGRole{
					Name:        cols[0],
					Superuser:   cols[1] == "t",
					CanLogin:    cols[2] == "t",
					CreateDB:    cols[3] == "t",
					CreateRole:  cols[4] == "t",
					Replication: cols[5] == "t",
					BypassRLS:   cols[6] == "t",
					ConnLimit:   lim,
				})
			}
		}
	}
	return res, nil
}

func (e *Engine) CreatePostgresDatabase(ctx context.Context, version, dbName, owner, password string) error {
	if !pgIdentRe.MatchString(dbName) {
		return fmt.Errorf("nama database tidak valid: %q", dbName)
	}
	cfg, err := e.GetPostgresConfig(version)
	if err != nil {
		return err
	}
	if owner == "" {
		owner = "postgres"
	}
	if !pgIdentRe.MatchString(owner) {
		return fmt.Errorf("nama owner tidak valid: %q", owner)
	}
	if owner != "postgres" && password != "" {
		escaped := strings.ReplaceAll(password, "'", "''")
		_, _ = e.runPsql(ctx, cfg.Version, cfg.Port, fmt.Sprintf(`DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '%s') THEN CREATE ROLE "%s" WITH LOGIN PASSWORD '%s'; END IF; END $$;`, owner, owner, escaped))
	}
	_, err = e.runPsql(ctx, cfg.Version, cfg.Port, fmt.Sprintf(`CREATE DATABASE "%s" OWNER "%s";`, dbName, owner))
	return err
}

func (e *Engine) SavePostgresRole(ctx context.Context, version, role, password string, canLogin, superuser, createDB, createRole bool, connLimit int) error {
	if !pgIdentRe.MatchString(role) {
		return fmt.Errorf("nama role tidak valid: %q", role)
	}
	cfg, err := e.GetPostgresConfig(version)
	if err != nil {
		return err
	}
	opts := []string{}
	if canLogin {
		opts = append(opts, "LOGIN")
	} else {
		opts = append(opts, "NOLOGIN")
	}
	if superuser {
		opts = append(opts, "SUPERUSER")
	} else {
		opts = append(opts, "NOSUPERUSER")
	}
	if createDB {
		opts = append(opts, "CREATEDB")
	}
	if createRole {
		opts = append(opts, "CREATEROLE")
	}
	if connLimit >= 0 {
		opts = append(opts, fmt.Sprintf("CONNECTION LIMIT %d", connLimit))
	}
	if password != "" {
		opts = append(opts, fmt.Sprintf("PASSWORD '%s'", strings.ReplaceAll(password, "'", "''")))
	}
	optStr := strings.Join(opts, " ")
	sql := fmt.Sprintf(`DO $$ BEGIN IF EXISTS (SELECT FROM pg_roles WHERE rolname = '%s') THEN ALTER ROLE "%s" WITH %s; ELSE CREATE ROLE "%s" WITH %s; END IF; END $$;`, role, role, optStr, role, optStr)
	_, err = e.runPsql(ctx, cfg.Version, cfg.Port, sql)
	return err
}

func (e *Engine) DeletePostgresRole(ctx context.Context, version, role string) error {
	if !pgIdentRe.MatchString(role) || role == "postgres" {
		return fmt.Errorf("role tidak dapat dihapus: %q", role)
	}
	cfg, err := e.GetPostgresConfig(version)
	if err != nil {
		return err
	}
	_, err = e.runPsql(ctx, cfg.Version, cfg.Port, fmt.Sprintf(`DROP ROLE IF EXISTS "%s";`, role))
	return err
}

// --- Redis Portable ---

func (e *Engine) redisDir() string {
	return filepath.Join(e.paths.ToolsDir, "redis")
}

func (e *Engine) redisConfPath() string {
	return filepath.Join(e.paths.DataDir, "redis", "redis.windows.conf")
}

func (e *Engine) EnsureRedisConf() error {
	conf := e.redisConfPath()
	if fileExists(conf) {
		return nil
	}
	_ = os.MkdirAll(filepath.Dir(conf), 0755)
	body := fmt.Sprintf("port 6379\nbind 127.0.0.1\nprotected-mode yes\ndir \"%s\"\ndatabases 16\nmaxmemory-policy noeviction\nappendonly no\n", filepath.ToSlash(filepath.Dir(conf)))
	return os.WriteFile(conf, []byte(body), 0644)
}

func (e *Engine) probeRedisVersion() string {
	bin := e.paths.FindTool("redis-server")
	if bin == "" {
		return ""
	}
	out, _ := runHiddenCmd(bin, "--version")
	return extractVersionNumber(out)
}

func (e *Engine) isRedisRunning() bool {
	if e.procMgr.IsRunning("redis") {
		return true
	}
	return isProcessRunningInDir(e.redisDir(), "redis-server.exe")
}

func (e *Engine) RedisPort() int {
	data, err := os.ReadFile(e.redisConfPath())
	if err != nil {
		return 6379
	}
	return parseIntDefault(readSpaceConfKey(string(data), "port"), 6379)
}

func (e *Engine) redisStartSpec() (workDir, confArg string) {
	conf := e.redisConfPath()
	return filepath.Dir(conf), filepath.Base(conf)
}

func (e *Engine) StartRedis() error {
	bin := e.paths.FindTool("redis-server")
	if bin == "" {
		return fmt.Errorf("redis-server.exe belum terpasang")
	}
	if err := e.EnsureRedisConf(); err != nil {
		return err
	}
	// Stop any orphaned redis-server.exe outside procMgr so it runs cleanly under our Job Object.
	if !e.procMgr.IsRunning("redis") && isProcessRunningInDir(e.redisDir(), "redis-server.exe") {
		_ = e.StopRedis()
	}
	// Run inside data/redis with a relative config filename so MSYS2/Cygwin builds
	// (redis-windows 8.x) never misparse backslash C:\... paths as relative to cwd.
	workDir, confArg := e.redisStartSpec()
	logPath := filepath.Join(e.paths.LogsDir, "redis.log")
	if err := e.procMgr.Start("redis", bin, []string{confArg}, workDir, nil, logPath); err != nil {
		return err
	}
	time.Sleep(250 * time.Millisecond)
	if !e.procMgr.IsRunning("redis") {
		snippet := strings.TrimSpace(e.procMgr.ReadLogs("redis", logPath, 8))
		if snippet == "" {
			snippet = "proses redis-server langsung berhenti"
		}
		return fmt.Errorf("redis-server gagal berjalan: %s", snippet)
	}
	return nil
}

func (e *Engine) StopRedis() error {
	if cli := e.paths.FindTool("redis-cli"); cli != "" && e.isRedisRunning() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		cmd := exec.CommandContext(ctx, cli, "-h", "127.0.0.1", "-p", strconv.Itoa(e.RedisPort()), "shutdown")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = cmd.Run()
		cancel()
	}
	err := e.procMgr.Stop("redis")
	terminateProcessesInDir(e.redisDir(), "redis-server.exe")
	return err
}

func (e *Engine) GetRedisConfig() (*RedisConfig, error) {
	_ = e.EnsureRedisConf()
	data, err := os.ReadFile(e.redisConfPath())
	if err != nil {
		return nil, err
	}
	txt := string(data)
	pass := readSpaceConfKey(txt, "requirepass")
	aof := strings.EqualFold(readSpaceConfKey(txt, "appendonly"), "yes")
	saveVal := readSpaceConfKey(txt, "save")
	rdbDisabled := saveVal == `""` || saveVal == "''"
	persist := "rdb"
	switch {
	case aof && rdbDisabled:
		persist = "aof"
	case aof && !rdbDisabled:
		persist = "both"
	case !aof && rdbDisabled:
		persist = "none"
	default:
		persist = "rdb"
	}
	return &RedisConfig{
		ConfigPath:      e.redisConfPath(),
		ServiceUnit:     "redis",
		Active:          e.isRedisRunning(),
		Port:            parseIntDefault(readSpaceConfKey(txt, "port"), 6379),
		Bind:            defaultStr(readSpaceConfKey(txt, "bind"), "127.0.0.1"),
		ProtectedMode:   defaultStr(readSpaceConfKey(txt, "protected-mode"), "yes"),
		HasPassword:     pass != "",
		MaxMemory:       defaultStr(readSpaceConfKey(txt, "maxmemory"), "0"),
		MaxMemoryPolicy: defaultStr(readSpaceConfKey(txt, "maxmemory-policy"), "noeviction"),
		PersistenceMode: persist,
		MaxClients:      parseIntDefault(readSpaceConfKey(txt, "maxclients"), 10000),
		Databases:       parseIntDefault(readSpaceConfKey(txt, "databases"), 16),
	}, nil
}

func (e *Engine) SaveRedisConfig(cfg RedisConfig) (*RedisConfig, error) {
	_ = e.EnsureRedisConf()
	data, err := os.ReadFile(e.redisConfPath())
	if err != nil {
		return nil, err
	}
	txt := string(data)
	if cfg.Port > 0 {
		txt = upsertSpaceConf(txt, "port", strconv.Itoa(cfg.Port))
	}
	if cfg.Bind != "" {
		txt = upsertSpaceConf(txt, "bind", cfg.Bind)
	}
	if cfg.ProtectedMode != "" {
		txt = upsertSpaceConf(txt, "protected-mode", cfg.ProtectedMode)
	}
	if cfg.MaxMemory != "" {
		txt = upsertSpaceConf(txt, "maxmemory", cfg.MaxMemory)
	}
	if cfg.MaxMemoryPolicy != "" {
		txt = upsertSpaceConf(txt, "maxmemory-policy", cfg.MaxMemoryPolicy)
	}
	if cfg.MaxClients > 0 {
		txt = upsertSpaceConf(txt, "maxclients", strconv.Itoa(cfg.MaxClients))
	}
	if cfg.Databases > 0 {
		txt = upsertSpaceConf(txt, "databases", strconv.Itoa(cfg.Databases))
	}
	switch strings.ToLower(strings.TrimSpace(cfg.PersistenceMode)) {
	case "none":
		txt = upsertSpaceConf(txt, "appendonly", "no")
		txt = removeSpaceConfKey(txt, "save")
		txt = upsertSpaceConf(txt, "save", `""`)
	case "aof":
		txt = upsertSpaceConf(txt, "appendonly", "yes")
		txt = removeSpaceConfKey(txt, "save")
		txt = upsertSpaceConf(txt, "save", `""`)
	case "both":
		txt = upsertSpaceConf(txt, "appendonly", "yes")
		txt = removeSpaceConfKey(txt, "save")
	case "rdb":
		txt = upsertSpaceConf(txt, "appendonly", "no")
		txt = removeSpaceConfKey(txt, "save")
	}
	if cfg.ClearPassword {
		txt = removeSpaceConfKey(txt, "requirepass")
	} else if cfg.Password != "" {
		txt = upsertSpaceConf(txt, "requirepass", cfg.Password)
	}
	if err := os.WriteFile(e.redisConfPath(), []byte(txt), 0644); err != nil {
		return nil, err
	}
	if cfg.Restart && e.isRedisRunning() {
		_ = e.StopRedis()
		if sErr := e.StartRedis(); sErr != nil {
			return nil, sErr
		}
	}
	return e.GetRedisConfig()
}

func (e *Engine) InspectRedis() (*RedisInspectResult, error) {
	cli := e.paths.FindTool("redis-cli")
	if cli == "" {
		return nil, fmt.Errorf("redis-cli.exe tidak ditemukan")
	}
	port := e.RedisPort()
	args := []string{"-h", "127.0.0.1", "-p", strconv.Itoa(port), "INFO"}
	out, err := runHiddenCmd(cli, args...)
	if err != nil {
		return nil, fmt.Errorf("gagal membaca Redis INFO: %w (%s)", err, out)
	}
	res := &RedisInspectResult{Keyspaces: []RedisKeyspace{}}
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		kv := strings.SplitN(line, ":", 2)
		if len(kv) != 2 {
			continue
		}
		k, v := kv[0], kv[1]
		switch k {
		case "redis_version":
			res.Version = v
		case "redis_mode":
			res.Mode = v
		case "uptime_in_seconds":
			res.UptimeSeconds, _ = strconv.ParseInt(v, 10, 64)
		case "connected_clients":
			res.ConnectedClients, _ = strconv.Atoi(v)
		case "used_memory_human":
			res.UsedMemoryHuman = v
		case "used_memory_peak_human":
			res.PeakMemoryHuman = v
		case "maxmemory_human":
			res.MaxMemoryHuman = v
		case "total_commands_processed":
			res.TotalCommandsProcessed, _ = strconv.ParseInt(v, 10, 64)
		case "keyspace_hits":
			res.KeyspaceHits, _ = strconv.ParseInt(v, 10, 64)
		case "keyspace_misses":
			res.KeyspaceMisses, _ = strconv.ParseInt(v, 10, 64)
		default:
			if strings.HasPrefix(k, "db") {
				idx, _ := strconv.Atoi(strings.TrimPrefix(k, "db"))
				var keys, expires, avgTTL int64
				for _, part := range strings.Split(v, ",") {
					p := strings.SplitN(part, "=", 2)
					if len(p) != 2 {
						continue
					}
					switch p[0] {
					case "keys":
						keys, _ = strconv.ParseInt(p[1], 10, 64)
					case "expires":
						expires, _ = strconv.ParseInt(p[1], 10, 64)
					case "avg_ttl":
						avgTTL, _ = strconv.ParseInt(p[1], 10, 64)
					}
				}
				res.Keyspaces = append(res.Keyspaces, RedisKeyspace{DB: k, Index: idx, Keys: keys, Expires: expires, AvgTTL: avgTTL})
			}
		}
	}
	tot := res.KeyspaceHits + res.KeyspaceMisses
	if tot > 0 {
		res.HitRatePercent = float64(res.KeyspaceHits) / float64(tot) * 100.0
	}
	return res, nil
}

func (e *Engine) FlushRedisDB(dbIndex int) error {
	cli := e.paths.FindTool("redis-cli")
	if cli == "" {
		return fmt.Errorf("redis-cli.exe tidak ditemukan")
	}
	port := e.RedisPort()
	var args []string
	if dbIndex < 0 {
		args = []string{"-h", "127.0.0.1", "-p", strconv.Itoa(port), "FLUSHALL"}
	} else {
		args = []string{"-h", "127.0.0.1", "-p", strconv.Itoa(port), "-n", strconv.Itoa(dbIndex), "FLUSHDB"}
	}
	out, err := runHiddenCmd(cli, args...)
	if err != nil {
		return fmt.Errorf("flush Redis gagal: %w (%s)", err, out)
	}
	return nil
}

type winPHPPoolMeta struct {
	PM                string `json:"pm"`
	PMMaxChildren     int    `json:"pm_max_children"`
	PMStartServers    int    `json:"pm_start_servers"`
	PMMinSpareServers int    `json:"pm_min_spare_servers"`
	PMMaxSpareServers int    `json:"pm_max_spare_servers"`
	PMMaxRequests     int    `json:"pm_max_requests"`
}

func (e *Engine) phpPoolMetaPath(ver string) string {
	return filepath.Join(e.paths.ToolsDir, "php", ver, "wdev-pool.json")
}

func (e *Engine) GetPHPConfig(version string) (*PHPConfig, error) {
	avail := e.listInstalledDirs("php")
	ver := strings.TrimSpace(version)
	if ver == "" {
		ver = e.ActivePHPVersion()
	}
	if ver == "" && len(avail) > 0 {
		ver = avail[0]
	}
	if ver == "" {
		return nil, fmt.Errorf("PHP belum terpasang")
	}
	iniPath := filepath.Join(e.paths.ToolsDir, "php", ver, "php.ini")
	data, _ := os.ReadFile(iniPath)
	txt := string(data)

	pool := winPHPPoolMeta{
		PM:                "ondemand",
		PMMaxChildren:     10,
		PMStartServers:    2,
		PMMinSpareServers: 1,
		PMMaxSpareServers: 4,
		PMMaxRequests:     500,
	}
	if rawPool, err := os.ReadFile(e.phpPoolMetaPath(ver)); err == nil {
		_ = json.Unmarshal(rawPool, &pool)
	}

	return &PHPConfig{
		Version:                  ver,
		AvailableVersions:        avail,
		IniPath:                  iniPath,
		DropinPath:               iniPath,
		PoolPath:                 fmt.Sprintf("127.0.0.1:%d", PHPFastCGIPort(ver)),
		ServiceUnit:              phpProcKey(ver),
		Active:                   e.procMgr.IsRunning(phpProcKey(ver)),
		MemoryLimit:              defaultStr(readConfKey(txt, "memory_limit", "="), "256M"),
		UploadMaxFilesize:        defaultStr(readConfKey(txt, "upload_max_filesize", "="), "64M"),
		PostMaxSize:              defaultStr(readConfKey(txt, "post_max_size", "="), "64M"),
		MaxExecutionTime:         parseIntDefault(readConfKey(txt, "max_execution_time", "="), 60),
		MaxInputVars:             parseIntDefault(readConfKey(txt, "max_input_vars", "="), 3000),
		Timezone:                 defaultStr(unquote(readConfKey(txt, "date.timezone", "=")), "UTC"),
		DisplayErrors:            strings.EqualFold(readConfKey(txt, "display_errors", "="), "On"),
		OpcacheEnable:            readConfKey(txt, "opcache.enable", "=") != "0",
		OpcacheMemoryConsumption: parseIntDefault(readConfKey(txt, "opcache.memory_consumption", "="), 128),
		SyncCLI:                  true,
		PM:                       defaultStr(pool.PM, "ondemand"),
		PMMaxChildren:            pool.PMMaxChildren,
		PMStartServers:           pool.PMStartServers,
		PMMinSpareServers:        pool.PMMinSpareServers,
		PMMaxSpareServers:        pool.PMMaxSpareServers,
		PMMaxRequests:            pool.PMMaxRequests,
		Extensions:               e.listPHPExtensionsFrom(ver, txt),
	}, nil
}

type peclCatalogEntry struct {
	Name        string
	Description string
	Zend        bool
}

var windowsPECLCatalog = []peclCatalogEntry{
	{Name: "redis", Description: "Redis client (phpredis) untuk cache, session & Laravel queue"},
	{Name: "igbinary", Description: "Serializer biner cepat (opsional untuk Redis & APCu)"},
	{Name: "apcu", Description: "APCu in-memory user data cache"},
	{Name: "imagick", Description: "ImageMagick image processing extension"},
	{Name: "mongodb", Description: "MongoDB database driver"},
	{Name: "xdebug", Description: "Debugger & profiler PHP (zend_extension)", Zend: true},
	{Name: "msgpack", Description: "MessagePack binary serialization"},
	{Name: "yaml", Description: "YAML 1.1 parser & emitter"},
}

var phpExtIdentRe = regexp.MustCompile(`^[a-zA-Z0-9_]+$`)

func normalizePHPExtName(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.Trim(s, `"'`)
	s = strings.TrimSuffix(s, ".dll")
	s = strings.TrimPrefix(s, "php_")
	return s
}

func parseEnabledPHPExtensions(iniContent string) map[string]bool {
	enabled := make(map[string]bool)
	for _, raw := range strings.Split(strings.ReplaceAll(iniContent, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(parts[0]))
		if key != "extension" && key != "zend_extension" {
			continue
		}
		val := strings.TrimSpace(parts[1])
		if idx := strings.IndexAny(val, ";#"); idx >= 0 {
			val = strings.TrimSpace(val[:idx])
		}
		name := normalizePHPExtName(filepath.Base(val))
		if name != "" {
			enabled[name] = true
		}
	}
	return enabled
}

func (e *Engine) listPHPExtensionsFrom(ver, iniText string) []PHPExtensionItem {
	extDir := filepath.Join(e.paths.ToolsDir, "php", ver, "ext")
	enabledMap := parseEnabledPHPExtensions(iniText)

	peclMeta := make(map[string]peclCatalogEntry, len(windowsPECLCatalog))
	for _, p := range windowsPECLCatalog {
		peclMeta[p.Name] = p
	}

	itemsMap := make(map[string]PHPExtensionItem)
	for _, p := range windowsPECLCatalog {
		dll := filepath.Join(extDir, "php_"+p.Name+".dll")
		itemsMap[p.Name] = PHPExtensionItem{
			Name:        p.Name,
			Description: p.Description,
			Source:      "pecl",
			Zend:        p.Zend,
			DLLPresent:  fileExists(dll),
			Enabled:     enabledMap[p.Name],
		}
	}

	if entries, err := os.ReadDir(extDir); err == nil {
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			fname := strings.ToLower(ent.Name())
			if !strings.HasPrefix(fname, "php_") || !strings.HasSuffix(fname, ".dll") {
				continue
			}
			name := normalizePHPExtName(fname)
			if name == "" || name == "opcache" || name == "dl_test" || name == "zend_test" {
				continue
			}
			if cur, exists := itemsMap[name]; exists {
				cur.DLLPresent = true
				cur.Enabled = enabledMap[name]
				itemsMap[name] = cur
				continue
			}
			itemsMap[name] = PHPExtensionItem{
				Name:       name,
				Source:     "builtin",
				DLLPresent: true,
				Enabled:    enabledMap[name],
			}
		}
	}

	out := make([]PHPExtensionItem, 0, len(itemsMap))
	for _, it := range itemsMap {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Source != out[j].Source {
			return out[i].Source == "pecl"
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func setPHPIniExtensionEnabled(iniContent, extName string, zend, enable bool) string {
	targetDirective := "extension"
	if zend {
		targetDirective = "zend_extension"
	}
	lines := strings.Split(strings.ReplaceAll(iniContent, "\r\n", "\n"), "\n")
	var out []string
	found := false

	for _, raw := range lines {
		trim := strings.TrimSpace(raw)
		uncommented := strings.TrimSpace(strings.TrimLeft(trim, ";"))
		parts := strings.SplitN(uncommented, "=", 2)
		if len(parts) == 2 {
			k := strings.ToLower(strings.TrimSpace(parts[0]))
			if k == "extension" || k == "zend_extension" {
				val := strings.TrimSpace(parts[1])
				if idx := strings.IndexAny(val, ";#"); idx >= 0 {
					val = strings.TrimSpace(val[:idx])
				}
				if normalizePHPExtName(filepath.Base(val)) == extName {
					if enable {
						if !found {
							out = append(out, targetDirective+"="+extName)
							found = true
						}
						continue
					}
					// Disable: comment out or omit
					continue
				}
			}
		}
		out = append(out, raw)
	}

	if enable && !found {
		out = append(out, targetDirective+"="+extName)
	}
	return strings.Join(out, "\n")
}

func (e *Engine) ManagePHPExtension(ctx context.Context, version, extName, action string, restart bool) (*PHPConfig, error) {
	name := normalizePHPExtName(extName)
	if name == "" || !phpExtIdentRe.MatchString(name) {
		return nil, fmt.Errorf("nama ekstensi PHP tidak valid: %q", extName)
	}
	cur, err := e.GetPHPConfig(version)
	if err != nil {
		return nil, err
	}
	phpDir := filepath.Join(e.paths.ToolsDir, "php", cur.Version)
	extDir := filepath.Join(phpDir, "ext")
	dllPath := filepath.Join(extDir, "php_"+name+".dll")

	isZend := name == "xdebug"
	for _, p := range windowsPECLCatalog {
		if p.Name == name {
			isZend = p.Zend
			break
		}
	}

	act := strings.ToLower(strings.TrimSpace(action))
	origIni, _ := os.ReadFile(cur.IniPath)
	txt := string(origIni)

	switch act {
	case "enable", "install":
		if !fileExists(dllPath) {
			if err := installWindowsPECLExtension(ctx, name, cur.Version, phpDir); err != nil {
				return nil, err
			}
		}
		updated := setPHPIniExtensionEnabled(txt, name, isZend, true)
		if err := os.WriteFile(cur.IniPath, []byte(updated), 0644); err != nil {
			return nil, err
		}
		phpExe := filepath.Join(phpDir, "php.exe")
		if fileExists(phpExe) {
			out, mErr := e.runCanonicalCmd(phpExe, "-m")
			if mErr != nil || strings.Contains(strings.ToLower(out), "unable to load dynamic library") && strings.Contains(strings.ToLower(out), name) {
				_ = os.WriteFile(cur.IniPath, origIni, 0644)
				return nil, fmt.Errorf("ekstensi %s gagal dimuat oleh PHP %s: %s", name, cur.Version, strings.TrimSpace(out))
			}
		}
	case "disable":
		updated := setPHPIniExtensionEnabled(txt, name, isZend, false)
		if err := os.WriteFile(cur.IniPath, []byte(updated), 0644); err != nil {
			return nil, err
		}
	case "uninstall":
		updated := setPHPIniExtensionEnabled(txt, name, isZend, false)
		if err := os.WriteFile(cur.IniPath, []byte(updated), 0644); err != nil {
			return nil, err
		}
		if fileExists(dllPath) {
			_ = os.Remove(dllPath)
		}
	default:
		return nil, fmt.Errorf("aksi ekstensi tidak dikenal: %s", action)
	}

	if restart && e.procMgr.IsRunning(phpProcKey(cur.Version)) {
		_ = e.procMgr.Stop(phpProcKey(cur.Version))
		_, _ = e.EnsurePHPCGIRunning(cur.Version)
	}
	return e.GetPHPConfig(cur.Version)
}

func installWindowsPECLExtension(ctx context.Context, extName, phpMajorMinor, phpDir string) error {
	baseURL := "https://windows.php.net/downloads/pecl/releases/" + extName + "/"
	client := &http.Client{Timeout: 15 * time.Second}

	fetchText := func(url string) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", "wdev-win")
		resp, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 400 {
			return "", fmt.Errorf("HTTP %d dari %s", resp.StatusCode, url)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if err != nil {
			return "", err
		}
		return string(raw), nil
	}

	indexHTML, err := fetchText(baseURL)
	if err != nil {
		return fmt.Errorf("gagal mengambil daftar rilis PECL %s: %w", extName, err)
	}
	verRe := regexp.MustCompile(`href="([0-9]+\.[0-9]+[^"/]*)/"`)
	var stableVers, allVers []string
	for _, m := range verRe.FindAllStringSubmatch(indexHTML, -1) {
		if len(m) < 2 {
			continue
		}
		v := m[1]
		allVers = append(allVers, v)
		low := strings.ToLower(v)
		if !strings.Contains(low, "rc") && !strings.Contains(low, "alpha") && !strings.Contains(low, "beta") && !strings.Contains(low, "dev") {
			stableVers = append(stableVers, v)
		}
	}
	candidates := stableVers
	if len(candidates) == 0 {
		candidates = allVers
	}
	if len(candidates) == 0 {
		return fmt.Errorf("rilis PECL Windows untuk %s tidak ditemukan", extName)
	}
	sortVersionsDesc(candidates)

	arch := "x64"
	if runtime.GOARCH == "386" {
		arch = "x86"
	}
	zipRe := regexp.MustCompile(`(?i)php_` + regexp.QuoteMeta(extName) + `-[^"<> ]*-` + regexp.QuoteMeta(phpMajorMinor) + `-nts-(?:vc\d+|vs\d+)-` + arch + `\.zip`)

	var zipURL string
	for _, peclVer := range candidates {
		if len(zipURL) > 0 {
			break
		}
		dirHTML, dErr := fetchText(baseURL + peclVer + "/")
		if dErr != nil {
			continue
		}
		if match := zipRe.FindString(dirHTML); match != "" {
			zipURL = baseURL + peclVer + "/" + match
			break
		}
	}
	if zipURL == "" {
		return fmt.Errorf("paket PECL %s untuk PHP %s (%s NTS) tidak tersedia di windows.php.net", extName, phpMajorMinor, arch)
	}

	tmpZip := filepath.Join(os.TempDir(), fmt.Sprintf("wdev-pecl-%s-%d.zip", extName, time.Now().UnixNano()))
	defer os.Remove(tmpZip)
	if err := downloadFile(ctx, zipURL, tmpZip); err != nil {
		return err
	}

	r, err := zip.OpenReader(tmpZip)
	if err != nil {
		return err
	}
	defer r.Close()

	extDir := filepath.Join(phpDir, "ext")
	_ = os.MkdirAll(extDir, 0755)
	targetDLLName := "php_" + extName + ".dll"
	installedMain := false

	for _, f := range r.File {
		if f.FileInfo().IsDir() {
			continue
		}
		base := filepath.Base(filepath.FromSlash(f.Name))
		low := strings.ToLower(base)
		if !strings.HasSuffix(low, ".dll") {
			continue
		}
		var dstPath string
		if low == targetDLLName {
			dstPath = filepath.Join(extDir, targetDLLName)
			installedMain = true
		} else {
			// Companion runtime DLLs (e.g. CORE_RL_*.dll for imagick) belong in PHP root dir.
			dstPath = filepath.Join(phpDir, base)
		}
		rc, oErr := f.Open()
		if oErr != nil {
			return oErr
		}
		out, wErr := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
		if wErr != nil {
			_ = rc.Close()
			return wErr
		}
		_, cErr := io.Copy(out, rc)
		_ = out.Close()
		_ = rc.Close()
		if cErr != nil {
			return cErr
		}
	}
	if !installedMain {
		return fmt.Errorf("berkas %s tidak ditemukan di dalam arsip %s", targetDLLName, zipURL)
	}
	return nil
}

func (e *Engine) SavePHPConfig(cfg PHPConfig) (*PHPConfig, error) {
	cur, err := e.GetPHPConfig(cfg.Version)
	if err != nil {
		return nil, err
	}
	data, _ := os.ReadFile(cur.IniPath)
	txt := string(data)
	if cfg.MemoryLimit != "" {
		txt = upsertConfEquals(txt, "memory_limit", cfg.MemoryLimit)
	}
	if cfg.UploadMaxFilesize != "" {
		txt = upsertConfEquals(txt, "upload_max_filesize", cfg.UploadMaxFilesize)
	}
	if cfg.PostMaxSize != "" {
		txt = upsertConfEquals(txt, "post_max_size", cfg.PostMaxSize)
	}
	if cfg.MaxExecutionTime > 0 {
		txt = upsertConfEquals(txt, "max_execution_time", strconv.Itoa(cfg.MaxExecutionTime))
	}
	if cfg.MaxInputVars > 0 {
		txt = upsertConfEquals(txt, "max_input_vars", strconv.Itoa(cfg.MaxInputVars))
	}
	if cfg.Timezone != "" {
		txt = upsertConfEquals(txt, "date.timezone", cfg.Timezone)
	}
	disp := "Off"
	if cfg.DisplayErrors {
		disp = "On"
	}
	txt = upsertConfEquals(txt, "display_errors", disp)
	opEn := "0"
	if cfg.OpcacheEnable {
		opEn = "1"
	}
	txt = upsertConfEquals(txt, "opcache.enable", opEn)
	if cfg.OpcacheMemoryConsumption > 0 {
		txt = upsertConfEquals(txt, "opcache.memory_consumption", strconv.Itoa(cfg.OpcacheMemoryConsumption))
	}
	if err := os.WriteFile(cur.IniPath, []byte(txt), 0644); err != nil {
		return nil, err
	}

	pool := winPHPPoolMeta{
		PM:                defaultStr(cfg.PM, cur.PM),
		PMMaxChildren:     cfg.PMMaxChildren,
		PMStartServers:    cfg.PMStartServers,
		PMMinSpareServers: cfg.PMMinSpareServers,
		PMMaxSpareServers: cfg.PMMaxSpareServers,
		PMMaxRequests:     cfg.PMMaxRequests,
	}
	if pool.PMMaxChildren <= 0 {
		pool.PMMaxChildren = cur.PMMaxChildren
	}
	if poolBytes, mErr := json.MarshalIndent(pool, "", "  "); mErr == nil {
		_ = os.WriteFile(e.phpPoolMetaPath(cur.Version), poolBytes, 0644)
	}

	if cfg.Restart && e.procMgr.IsRunning(phpProcKey(cur.Version)) {
		_ = e.procMgr.Stop(phpProcKey(cur.Version))
		_, _ = e.EnsurePHPCGIRunning(cur.Version)
	}
	return e.GetPHPConfig(cur.Version)
}

// PHPInspectResult matches frontend PHPInspectResult schema.
type PHPInspectResult struct {
	TargetVersion      string   `json:"target_version"`
	AvailableVersions  []string `json:"available_versions"`
	CLIBinary          string   `json:"cli_binary"`
	CLIVersion         string   `json:"cli_version"`
	DefaultCLIBinary   string   `json:"default_cli_binary"`
	DefaultCLIVersion  string   `json:"default_cli_version"`
	SAPI               string   `json:"sapi"`
	ZendVersion        string   `json:"zend_version"`
	FPMBinary          string   `json:"fpm_binary"`
	FPMVersion         string   `json:"fpm_version"`
	ComposerVersion    string   `json:"composer_version"`
	LoadedIni          string   `json:"loaded_ini"`
	AdditionalIniFiles []string `json:"additional_ini_files"`
	ExtensionDir       string   `json:"extension_dir"`
	IncludePath        string   `json:"include_path"`
	MemoryLimit        string   `json:"memory_limit"`
	MaxExecutionTime   string   `json:"max_execution_time"`
	UploadMaxFilesize  string   `json:"upload_max_filesize"`
	PostMaxSize        string   `json:"post_max_size"`
	Timezone           string   `json:"timezone"`
	OpcacheEnabled     bool     `json:"opcache_enabled"`
	OpcacheCLIEnabled  bool     `json:"opcache_cli_enabled"`
	DisabledFunctions  []string `json:"disabled_functions"`
	Extensions         []string `json:"extensions"`
}

func (e *Engine) InspectPHP(version string) (*PHPInspectResult, error) {
	cfg, err := e.GetPHPConfig(version)
	if err != nil {
		return nil, err
	}
	phpExe := filepath.Join(e.paths.ToolsDir, "php", cfg.Version, "php.exe")
	cgiExe := filepath.Join(e.paths.ToolsDir, "php", cfg.Version, "php-cgi.exe")
	if !fileExists(phpExe) {
		return nil, fmt.Errorf("php.exe untuk PHP %s tidak ditemukan", cfg.Version)
	}

	res := &PHPInspectResult{
		TargetVersion:      cfg.Version,
		AvailableVersions:  cfg.AvailableVersions,
		CLIBinary:          phpExe,
		DefaultCLIBinary:   e.paths.FindTool("php"),
		FPMBinary:          cgiExe,
		AdditionalIniFiles: []string{},
		DisabledFunctions:  []string{},
		Extensions:         []string{},
	}

	script := `echo json_encode([
		'cli_version'=>PHP_VERSION,
		'sapi'=>php_sapi_name(),
		'zend_version'=>zend_version(),
		'loaded_ini'=>php_ini_loaded_file() ?: '',
		'extension_dir'=>ini_get('extension_dir') ?: '',
		'include_path'=>ini_get('include_path') ?: '',
		'memory_limit'=>ini_get('memory_limit') ?: '',
		'max_execution_time'=>ini_get('max_execution_time') ?: '',
		'upload_max_filesize'=>ini_get('upload_max_filesize') ?: '',
		'post_max_size'=>ini_get('post_max_size') ?: '',
		'timezone'=>ini_get('date.timezone') ?: '',
		'opcache_enabled'=>ini_get('opcache.enable')==='1',
		'opcache_cli_enabled'=>ini_get('opcache.enable_cli')==='1',
		'disabled_functions'=>array_values(array_filter(array_map('trim', explode(',', ini_get('disable_functions') ?: '')))),
		'extensions'=>get_loaded_extensions()
	]);`
	if out, rErr := e.runCanonicalCmd(phpExe, "-r", script); rErr == nil {
		var parsed struct {
			CLIVersion        string   `json:"cli_version"`
			SAPI              string   `json:"sapi"`
			ZendVersion       string   `json:"zend_version"`
			LoadedIni         string   `json:"loaded_ini"`
			ExtensionDir      string   `json:"extension_dir"`
			IncludePath       string   `json:"include_path"`
			MemoryLimit       string   `json:"memory_limit"`
			MaxExecutionTime  string   `json:"max_execution_time"`
			UploadMaxFilesize string   `json:"upload_max_filesize"`
			PostMaxSize       string   `json:"post_max_size"`
			Timezone          string   `json:"timezone"`
			OpcacheEnabled    bool     `json:"opcache_enabled"`
			OpcacheCLIEnabled bool     `json:"opcache_cli_enabled"`
			DisabledFunctions []string `json:"disabled_functions"`
			Extensions        []string `json:"extensions"`
		}
		if json.Unmarshal([]byte(out), &parsed) == nil {
			res.CLIVersion = parsed.CLIVersion
			res.FPMVersion = parsed.CLIVersion
			res.DefaultCLIVersion = parsed.CLIVersion
			res.SAPI = parsed.SAPI
			res.ZendVersion = parsed.ZendVersion
			res.LoadedIni = parsed.LoadedIni
			res.ExtensionDir = parsed.ExtensionDir
			res.IncludePath = parsed.IncludePath
			res.MemoryLimit = parsed.MemoryLimit
			res.MaxExecutionTime = parsed.MaxExecutionTime
			res.UploadMaxFilesize = parsed.UploadMaxFilesize
			res.PostMaxSize = parsed.PostMaxSize
			res.Timezone = parsed.Timezone
			res.OpcacheEnabled = parsed.OpcacheEnabled
			res.OpcacheCLIEnabled = parsed.OpcacheCLIEnabled
			if parsed.DisabledFunctions != nil {
				res.DisabledFunctions = parsed.DisabledFunctions
			}
			if parsed.Extensions != nil {
				res.Extensions = parsed.Extensions
			}
		}
	}
	if comp := e.paths.FindTool("composer"); comp != "" {
		if out, err := e.runCanonicalCmd(comp, "--version"); err == nil {
			res.ComposerVersion = extractVersionNumber(out)
		}
	}
	return res, nil
}

var nginxDirectiveRe = regexp.MustCompile(`(?m)^(\s*)([a-z_]+)(\s+)([^;{}\r\n]+);`)

func readNginxDirective(confText, key string) string {
	for _, m := range nginxDirectiveRe.FindAllStringSubmatch(confText, -1) {
		if len(m) >= 5 && strings.EqualFold(m[2], key) {
			return strings.TrimSpace(m[4])
		}
	}
	return ""
}

func upsertNginxDirective(confText, key, val, sectionHint string) string {
	replaced := false
	lines := strings.Split(strings.ReplaceAll(confText, "\r\n", "\n"), "\n")
	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		if strings.HasPrefix(trim, key+" ") || strings.HasPrefix(trim, key+"\t") {
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			lines[i] = indent + key + "  " + val + ";"
			replaced = true
		}
	}
	if !replaced {
		for i, line := range lines {
			if strings.Contains(line, sectionHint+" {") {
				lines = append(lines[:i+1], append([]string{"    " + key + "  " + val + ";"}, lines[i+1:]...)...)
				replaced = true
				break
			}
		}
	}
	if !replaced && sectionHint == "" {
		lines = append([]string{key + "  " + val + ";"}, lines...)
	}
	return strings.Join(lines, "\n")
}

func (e *Engine) GetNginxConfig() (*NginxConfig, error) {
	if err := e.EnsureNginxBaseConfig(); err != nil {
		return nil, err
	}
	raw, _ := os.ReadFile(e.paths.NginxConfPath)
	txt := string(raw)

	wp := defaultStr(readNginxDirective(txt, "worker_processes"), "1")
	wc := parseIntDefault(readNginxDirective(txt, "worker_connections"), 1024)
	bodySize := defaultStr(readNginxDirective(txt, "client_max_body_size"), "260m")
	keepalive := parseIntDefault(readNginxDirective(txt, "keepalive_timeout"), 65)
	gzipOn := strings.EqualFold(readNginxDirective(txt, "gzip"), "on")
	tokensOn := strings.EqualFold(readNginxDirective(txt, "server_tokens"), "on")

	return &NginxConfig{
		ConfigPath:        e.paths.NginxConfPath,
		ServiceUnit:       "nginx",
		Active:            e.isNginxRunning(),
		WorkerProcesses:   wp,
		WorkerConnections: wc,
		ClientMaxBodySize: bodySize,
		KeepaliveTimeout:  keepalive,
		Gzip:              gzipOn,
		ServerTokens:      tokensOn,
	}, nil
}

func (e *Engine) SaveNginxConfig(cfg NginxConfig) (*NginxConfig, error) {
	if err := e.EnsureNginxBaseConfig(); err != nil {
		return nil, err
	}
	origBytes, err := os.ReadFile(e.paths.NginxConfPath)
	if err != nil {
		return nil, err
	}
	txt := string(origBytes)
	if strings.TrimSpace(cfg.WorkerProcesses) != "" {
		txt = upsertNginxDirective(txt, "worker_processes", strings.TrimSpace(cfg.WorkerProcesses), "")
	}
	if cfg.WorkerConnections > 0 {
		txt = upsertNginxDirective(txt, "worker_connections", strconv.Itoa(cfg.WorkerConnections), "events")
	}
	if strings.TrimSpace(cfg.ClientMaxBodySize) != "" {
		txt = upsertNginxDirective(txt, "client_max_body_size", strings.TrimSpace(cfg.ClientMaxBodySize), "http")
	}
	if cfg.KeepaliveTimeout >= 0 {
		txt = upsertNginxDirective(txt, "keepalive_timeout", strconv.Itoa(cfg.KeepaliveTimeout), "http")
	}
	gzipVal := "off"
	if cfg.Gzip {
		gzipVal = "on"
	}
	txt = upsertNginxDirective(txt, "gzip", gzipVal, "http")
	tokVal := "off"
	if cfg.ServerTokens {
		tokVal = "on"
	}
	txt = upsertNginxDirective(txt, "server_tokens", tokVal, "http")

	if err := os.WriteFile(e.paths.NginxConfPath, []byte(txt), 0644); err != nil {
		return nil, err
	}
	if e.paths.FindTool("nginx") != "" {
		if err := e.TestNginxConfig(); err != nil {
			_ = os.WriteFile(e.paths.NginxConfPath, origBytes, 0644)
			return nil, err
		}
		if cfg.Restart && e.isNginxRunning() {
			_ = e.ReloadOrStartNginx()
		}
	}
	return e.GetNginxConfig()
}

// Conf helpers
func readConfKey(content, key, sep string) string {
	for _, raw := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		parts := strings.SplitN(line, sep, 2)
		if len(parts) != 2 {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(parts[0]), key) {
			val := strings.TrimSpace(parts[1])
			if idx := strings.IndexAny(val, "#;"); idx >= 0 {
				val = strings.TrimSpace(val[:idx])
			}
			return val
		}
	}
	return ""
}

func upsertConfEquals(content, key, val string) string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	replaced := false
	for i, raw := range lines {
		trim := strings.TrimSpace(raw)
		if trim == "" || strings.HasPrefix(trim, "#") || strings.HasPrefix(trim, ";") {
			continue
		}
		parts := strings.SplitN(trim, "=", 2)
		if len(parts) == 2 && strings.EqualFold(strings.TrimSpace(parts[0]), key) {
			lines[i] = key + " = " + val
			replaced = true
		}
	}
	if !replaced {
		lines = append(lines, key+" = "+val)
	}
	return strings.Join(lines, "\n")
}

func readSpaceConfKey(content, key string) string {
	for _, raw := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		trim := strings.TrimSpace(raw)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		if strings.HasPrefix(trim, key+" ") || strings.HasPrefix(trim, key+"\t") {
			return strings.TrimSpace(trim[len(key):])
		}
	}
	return ""
}

func upsertSpaceConf(content, key, val string) string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	replaced := false
	for i, raw := range lines {
		trim := strings.TrimSpace(raw)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		if strings.HasPrefix(trim, key+" ") || strings.HasPrefix(trim, key+"\t") {
			lines[i] = key + " " + val
			replaced = true
		}
	}
	if !replaced {
		lines = append(lines, key+" "+val)
	}
	return strings.Join(lines, "\n")
}

func removeSpaceConfKey(content, key string) string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var out []string
	for _, raw := range lines {
		trim := strings.TrimSpace(raw)
		if strings.HasPrefix(trim, key+" ") || strings.HasPrefix(trim, key+"\t") {
			continue
		}
		out = append(out, raw)
	}
	return strings.Join(out, "\n")
}

func unquote(s string) string {
	return strings.Trim(strings.TrimSpace(s), `"'`)
}

func defaultStr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func unusedTimeRef() { _ = time.Second }
