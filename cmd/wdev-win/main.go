//go:build windows

package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"wdev/internal/config"
	"wdev/internal/runner"
	"wdev/internal/store"
	"wdev/internal/version"
	"wdev/internal/windev"
)

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		cfg := config.Load()
		url := fmt.Sprintf("http://127.0.0.1:%s", cfg.HTTPPort)
		mtx, primary, _ := windev.AcquireSingleInstanceMutex()
		if !primary {
			windev.OpenBrowserURL(url)
			return
		}
		defer windev.ReleaseSingleInstanceMutex(mtx)

		paths := windev.NewPaths(cfg)
		windev.HideConsoleIfStandalone(paths.LogsDir)

		st, err := store.New(cfg.DBPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Gagal membuka database %s: %v\n", cfg.DBPath, err)
			os.Exit(1)
		}
		defer st.Close()

		run := runner.New(st)
		eng := windev.NewEngine(cfg, st, run)

		serveDashboard(eng, cfg.HTTPHost, cfg.HTTPPort, false, true)
		return
	}

	windev.AttachParentConsole()

	cfg := config.Load()
	st, err := store.New(cfg.DBPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Gagal membuka database %s: %v\n", cfg.DBPath, err)
		os.Exit(1)
	}
	defer st.Close()

	run := runner.New(st)
	eng := windev.NewEngine(cfg, st, run)

	cmd := strings.ToLower(strings.TrimSpace(args[0]))
	switch cmd {
	case "version", "-v", "--version":
		fmt.Printf("wdev-win v%s (Windows Developer Edition)\n", version.Version)

	case "help", "-h", "--help":
		printHelp()

	case "serve", "web", "dashboard":
		port := cfg.HTTPPort
		host := cfg.HTTPHost
		openBrowser := false
		enableTray := true
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--port", "-p":
				if i+1 < len(args) {
					port = args[i+1]
					i++
				}
			case "--host":
				if i+1 < len(args) {
					host = args[i+1]
					i++
				}
			case "--open":
				openBrowser = true
			case "--no-tray":
				enableTray = false
			}
		}
		mtx, primary, _ := windev.AcquireSingleInstanceMutex()
		if !primary {
			url := fmt.Sprintf("http://127.0.0.1:%s", port)
			fmt.Printf("wdev-win sudah berjalan di %s\n", url)
			if openBrowser {
				windev.OpenBrowserURL(url)
			}
			return
		}
		defer windev.ReleaseSingleInstanceMutex(mtx)
		serveDashboard(eng, host, port, openBrowser, enableTray)

	case "env":
		sub := "status"
		if len(args) >= 2 {
			sub = args[1]
		}
		if sub == "sync" {
			res, err := windev.SyncUserEnv(eng.Paths())
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			for _, l := range res.Report {
				fmt.Println(l)
			}
			return
		}
		res := windev.InspectUserEnv(eng.Paths())
		for _, l := range res.Report {
			fmt.Println(l)
		}

	case "audit":
		fix := false
		for _, a := range args[1:] {
			if a == "--fix" || a == "-f" || a == "fix" {
				fix = true
			}
		}
		cb := func(line string) { fmt.Println(line) }
		if fix {
			if err := eng.AuditAndRepairToolchain(context.Background(), cb); err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
		} else {
			eng.AuditToolchain(context.Background(), cb)
		}

	case "install", "setup":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Penggunaan: wdev.exe install <git|go|node|php|python|composer|java|rust|nasm|flutter|android-sdk|nginx|mkcert|postgres|redis|cloudflared|php-stack|full-dev> [versi]")
			os.Exit(1)
		}
		ver := ""
		if len(args) >= 3 {
			ver = args[2]
		}
		if err := eng.InstallComponent(context.Background(), func(line string) { fmt.Println(line) }, args[1], ver); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}

	case "switch":
		if len(args) >= 2 && strings.EqualFold(args[1], "list") {
			info := eng.GetSwitchers()
			fmt.Println("=== Multi-Versi Runtime (Windows) ===")
			for _, key := range []string{"go", "node", "php", "python", "pg", "java", "sdkmanager"} {
				if item, ok := info[key]; ok {
					fmt.Printf("%s:\n  Versi Aktif: %s\n  Tersedia:    %s\n", item.Name, item.ActiveVersion, strings.Join(item.AvailableVersions, ", "))
				}
			}
			return
		}
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "Penggunaan: wdev.exe switch <go|node|php|python|postgres|java|sdkmanager> <versi>")
			os.Exit(1)
		}
		if err := eng.SwitchRuntime(context.Background(), func(line string) { fmt.Println(line) }, args[1], args[2]); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}

	case "site":
		handleSiteCLI(eng, args[1:])

	case "cf":
		handleCFCLI(eng, args[1:])

	case "service":
		handleServiceCLI(eng, args[1:])

	case "startup":
		handleStartupCLI(args[1:])

	case "status":
		stats := eng.CollectSystemStats()
		fmt.Printf("wdev-win v%s | %s (%s) | CPU %.1f%% | RAM %d/%d MB\n",
			stats.WdevVersion, stats.Hostname, stats.OSName, stats.CPUUsagePercent, stats.MemUsedMB, stats.MemTotalMB)
		for _, svc := range stats.Services {
			fmt.Printf("  %-22s %-14s port=%s ver=%s\n", svc.DisplayName, svc.StatusText, svc.Port, svc.Version)
		}

	case "update":
		if len(args) >= 2 && args[1] == "--check" {
			st := windev.CheckWindowsUpdate(context.Background())
			fmt.Printf("Current: v%s | Latest: v%s | %s\n", st.Current, st.Latest, st.Message)
			return
		}
		if err := windev.ApplyWindowsUpdate(context.Background(), func(line string) { fmt.Println(line) }); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}

	default:
		fmt.Fprintf(os.Stderr, "Perintah tidak dikenal: %s\n", cmd)
		printHelp()
		os.Exit(1)
	}
}

func serveDashboard(eng *windev.Engine, host, port string, openBrowser, enableTray bool) {
	defer eng.Close()
	servicesReady := make(chan struct{})
	go func() {
		defer close(servicesReady)
		eng.StartCoreServices()
		eng.StartAutoStartApps()
	}()
	// Wait briefly (up to 5s) so Core Services are already active when the browser loads.
	select {
	case <-servicesReady:
	case <-time.After(5 * time.Second):
	}
	srv := windev.NewServer(eng)
	addr := host + ":" + port
	httpSrv := &http.Server{
		Addr:    addr,
		Handler: srv.Handler(),
	}

	url := fmt.Sprintf("http://127.0.0.1:%s", port)
	fmt.Printf("wdev-win v%s berjalan di %s\n", version.Version, url)
	if openBrowser {
		windev.OpenBrowserURL(url)
	}

	var shutdownOnce sync.Once
	shutdownAll := func() {
		shutdownOnce.Do(func() {
			srv.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			defer cancel()
			_ = httpSrv.Shutdown(ctx)
			_ = httpSrv.Close()
			eng.Close()
			windev.CloseActiveTray()
		})
	}

	windev.RegisterConsoleCloseHandler(shutdownAll)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		shutdownAll()
	}()

	if enableTray {
		go func() {
			if err := windev.RunTray(
				fmt.Sprintf("wdev-win v%s (%s)", version.Version, url),
				func() { windev.OpenBrowserURL(url) },
				shutdownAll,
			); err != nil {
				fmt.Fprintf(os.Stderr, "Systray tidak aktif: %v\n", err)
			}
		}()
	}

	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		shutdownAll()
		fmt.Fprintf(os.Stderr, "Server error: %v\n", err)
		os.Exit(1)
	}
	shutdownAll()
}

func handleSiteCLI(eng *windev.Engine, args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Penggunaan: wdev.exe site <list|create|delete> ...")
		os.Exit(1)
	}
	switch args[0] {
	case "list", "ls":
		sites, err := eng.ListSites()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		for _, s := range sites {
			target := s.RootPath
			if s.ProxyPort > 0 {
				target = fmt.Sprintf("127.0.0.1:%d", s.ProxyPort)
			}
			fmt.Printf("%-28s %-10s ssl=%-5v target=%s\n", s.Domain, s.Framework, s.SSLEnabled, target)
		}
	case "create", "add":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Penggunaan: wdev.exe site create <domain> [--root <path>] [--php 8.4] [--fw laravel|proxy|static] [--port 3000] [--ssl]")
			os.Exit(1)
		}
		opts := windev.CreateSiteOptions{Domain: args[1], Framework: "laravel", PHPVersion: eng.ActivePHPVersion()}
		for i := 2; i < len(args); i++ {
			switch args[i] {
			case "--root":
				if i+1 < len(args) {
					opts.RootPath = args[i+1]
					i++
				}
			case "--php":
				if i+1 < len(args) {
					opts.PHPVersion = args[i+1]
					i++
				}
			case "--fw":
				if i+1 < len(args) {
					opts.Framework = args[i+1]
					i++
				}
			case "--port", "--proxy-port":
				if i+1 < len(args) {
					if p, pErr := strconv.Atoi(strings.TrimSpace(args[i+1])); pErr == nil {
						opts.ProxyPort = p
					}
					i++
				}
			case "--ssl":
				opts.SSLEnabled = true
			}
		}
		if err := eng.CreateSite(opts); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("✓ VHost %s berhasil dibuat\n", opts.Domain)
	case "delete", "rm":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Penggunaan: wdev.exe site delete <domain>")
			os.Exit(1)
		}
		if err := eng.DeleteSite(args[1]); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("✓ VHost %s dihapus\n", args[1])
	}
}

func handleCFCLI(eng *windev.Engine, args []string) {
	if len(args) == 0 || args[0] == "status" {
		st := eng.CFManager().GetStatus()
		fmt.Printf("cloudflared installed=%v active=%v profiles=%d exposures=%d\n",
			st.Installed, st.Active, len(st.ProfileDetails), len(st.Exposures))
		for _, p := range st.ProfileDetails {
			fmt.Printf("  %-18s mode=%s active=%v routes=%d\n", p.Name, p.AuthMode, p.Active, p.RouteCount)
		}
		return
	}
	switch args[0] {
	case "expose":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "Penggunaan: wdev.exe cf expose <local-domain> <public-host> [profile]")
			os.Exit(1)
		}
		prof := ""
		if len(args) >= 4 {
			prof = args[3]
		}
		if err := eng.CFManager().Expose(args[1], args[2], prof); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("✓ %s diekspos ke https://%s\n", args[1], args[2])
	case "unexpose":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Penggunaan: wdev.exe cf unexpose <local-domain>")
			os.Exit(1)
		}
		if err := eng.CFManager().Unexpose(args[1]); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("✓ Exposure %s dihapus\n", args[1])
	}
}

func handleServiceCLI(eng *windev.Engine, args []string) {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "Penggunaan: wdev.exe service <nginx|php|postgres|redis> <start|stop|restart>")
		os.Exit(1)
	}
	svc, act := strings.ToLower(args[0]), strings.ToLower(args[1])
	var err error
	switch svc {
	case "nginx":
		if act == "start" {
			err = eng.StartNginx()
		} else if act == "stop" {
			err = eng.StopNginx()
		} else {
			err = eng.ReloadOrStartNginx()
		}
	case "php":
		ver := eng.ActivePHPVersion()
		if act == "start" || act == "restart" {
			_, err = eng.EnsurePHPCGIRunning(ver)
		}
	case "postgres", "postgresql":
		ver := eng.ActivePostgresVersion()
		if act == "start" {
			err = eng.StartPostgres(ver)
		} else if act == "stop" {
			err = eng.StopPostgres(ver)
		} else {
			_ = eng.StopPostgres(ver)
			err = eng.StartPostgres(ver)
		}
	case "redis":
		if act == "start" {
			err = eng.StartRedis()
		} else if act == "stop" {
			err = eng.StopRedis()
		} else {
			_ = eng.StopRedis()
			err = eng.StartRedis()
		}
	default:
		err = fmt.Errorf("layanan tidak dikenal: %s", svc)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("✓ %s %s selesai\n", svc, act)
}

func handleStartupCLI(args []string) {
	act := "status"
	if len(args) > 0 {
		act = strings.ToLower(strings.TrimSpace(args[0]))
	}
	switch act {
	case "install", "enable":
		exePath, err := windev.InstallAutoStartAtLogin()
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("✓ Auto-start saat login Windows dipasang (%s)\n", exePath)
	case "uninstall", "remove", "disable":
		if err := windev.UninstallAutoStartAtLogin(); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("✓ Auto-start saat login Windows dihapus")
	case "status":
		if windev.IsAutoStartAtLoginInstalled() {
			fmt.Println("Auto-start saat login Windows: terpasang")
		} else {
			fmt.Println("Auto-start saat login Windows: belum terpasang")
		}
	default:
		fmt.Fprintln(os.Stderr, "Penggunaan: wdev-win.exe startup <status|install|uninstall>")
		os.Exit(1)
	}
}

func printHelp() {
	fmt.Printf(`wdev-win v%s — Windows Developer Environment & Local Webstack

Penggunaan:
  wdev-win.exe                         (double-click: jalankan layanan & dashboard di systray)
  wdev-win.exe serve [--port 3200] [--host 127.0.0.1] [--open] [--no-tray]
  wdev-win.exe startup <status|install|uninstall>
  wdev-win.exe status
  wdev-win.exe install <komponen> [versi]
  wdev-win.exe switch <list|go|node|php|python|postgres|java|sdkmanager> [versi]
  wdev-win.exe env [status|sync]
  wdev-win.exe audit [--fix]
  wdev-win.exe site <list|create|delete> ...
  wdev.exe service <nginx|php|postgres|redis> <start|stop|restart>
  wdev.exe cf <status|expose|unexpose> ...
  wdev.exe update [--check]
`, version.Version)
}
