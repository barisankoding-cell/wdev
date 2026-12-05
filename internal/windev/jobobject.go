//go:build windows

package windev

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modPsapi                = windows.NewLazySystemDLL("psapi.dll")
	procGetProcessMemoryInf = modPsapi.NewProc("GetProcessMemoryInfo")
)

type processMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

type managedProcess struct {
	key       string
	cmd       *exec.Cmd
	pid       int
	startedAt time.Time
	logPath   string
	doneCh    chan struct{}
	mu        sync.Mutex
	lines     []string
	subs      map[chan string]struct{}
}

// ProcessSnapshot describes the runtime state of a managed background process.
type ProcessSnapshot struct {
	Key         string
	Running     bool
	PID         int
	MemoryBytes uint64
	StartedAt   string
}

// ProcessManager manages background Windows child processes inside a single Job Object
// so child process trees terminate cleanly when stopped or when wdev exits.
type ProcessManager struct {
	mu    sync.Mutex
	job   windows.Handle
	procs map[string]*managedProcess
}

// NewProcessManager initializes a Job Object configured with KILL_ON_JOB_CLOSE.
func NewProcessManager() *ProcessManager {
	pm := &ProcessManager{
		procs: make(map[string]*managedProcess),
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err == nil && job != 0 {
		var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		_, _ = windows.SetInformationJobObject(
			job,
			windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)),
			uint32(unsafe.Sizeof(info)),
		)
		pm.job = job
	}
	return pm
}

// Close stops all tracked processes and closes the Job Object handle.
func (pm *ProcessManager) Close() {
	pm.mu.Lock()
	keys := make([]string, 0, len(pm.procs))
	for k := range pm.procs {
		keys = append(keys, k)
	}
	pm.mu.Unlock()

	for _, k := range keys {
		_ = pm.Stop(k)
	}

	pm.mu.Lock()
	if pm.job != 0 {
		_ = windows.CloseHandle(pm.job)
		pm.job = 0
	}
	pm.mu.Unlock()
}

// Start launches a background process under the Job Object and streams its output to a ring buffer and log file.
func (pm *ProcessManager) Start(key, bin string, args []string, dir string, env []string, logPath string) error {
	_ = pm.Stop(key)

	if strings.TrimSpace(logPath) != "" {
		_ = os.MkdirAll(filepath.Dir(logPath), 0755)
	}

	cmd := exec.Command(bin, args...)
	if strings.TrimSpace(dir) != "" {
		cmd.Dir = dir
	}
	if len(env) > 0 {
		cmd.Env = env
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW,
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}

	if err := cmd.Start(); err != nil {
		return err
	}

	mp := &managedProcess{
		key:       key,
		cmd:       cmd,
		pid:       cmd.Process.Pid,
		startedAt: time.Now().UTC(),
		logPath:   logPath,
		doneCh:    make(chan struct{}),
		subs:      make(map[chan string]struct{}),
	}

	pm.mu.Lock()
	if pm.job != 0 {
		if h, oErr := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(mp.pid)); oErr == nil {
			_ = windows.AssignProcessToJobObject(pm.job, h)
			_ = windows.CloseHandle(h)
		}
	}
	pm.procs[key] = mp
	pm.mu.Unlock()

	var logFile *os.File
	if strings.TrimSpace(logPath) != "" {
		logFile, _ = os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	}

	var ioWg sync.WaitGroup
	ioWg.Add(2)
	var fileMu sync.Mutex
	readPipe := func(r io.Reader) {
		defer ioWg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 16*1024), 512*1024)
		for sc.Scan() {
			line := sc.Text()
			mp.appendLine(line)
			if logFile != nil {
				fileMu.Lock()
				_, _ = fmt.Fprintln(logFile, line)
				fileMu.Unlock()
			}
		}
	}
	go readPipe(stdout)
	go readPipe(stderr)

	go func() {
		ioWg.Wait()
		waitErr := cmd.Wait()
		if waitErr != nil || cmd.ProcessState != nil {
			msg := fmt.Sprintf("[wdev-proc] %s exited (pid=%d): err=%v state=%v", key, mp.pid, waitErr, cmd.ProcessState)
			mp.appendLine(msg)
			if logFile != nil {
				fileMu.Lock()
				_, _ = fmt.Fprintln(logFile, msg)
				fileMu.Unlock()
			}
			fmt.Fprintln(os.Stderr, msg)
		}
		if logFile != nil {
			_ = logFile.Close()
		}
		close(mp.doneCh)
	}()

	return nil
}

// Stop terminates the managed process and its descendant tree.
func (pm *ProcessManager) Stop(key string) error {
	pm.mu.Lock()
	mp, ok := pm.procs[key]
	if ok {
		delete(pm.procs, key)
	}
	pm.mu.Unlock()
	if !ok || mp == nil {
		return nil
	}

	select {
	case <-mp.doneCh:
		return nil
	default:
	}

	if mp.pid > 0 {
		// taskkill /F /T kills the entire child process tree cleanly on Windows.
		tk := exec.Command("taskkill", "/F", "/T", "/PID", fmt.Sprintf("%d", mp.pid))
		tk.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = tk.Run()
	}
	if mp.cmd != nil && mp.cmd.Process != nil {
		_ = mp.cmd.Process.Kill()
	}

	select {
	case <-mp.doneCh:
	case <-time.After(3 * time.Second):
	}
	return nil
}

// StopPrefix terminates all managed processes whose keys start with prefix.
func (pm *ProcessManager) StopPrefix(prefix string) {
	pm.mu.Lock()
	var keys []string
	for k := range pm.procs {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	pm.mu.Unlock()
	for _, k := range keys {
		_ = pm.Stop(k)
	}
}

// IsPrefixRunning reports whether any managed process whose key starts with prefix is alive.
func (pm *ProcessManager) IsPrefixRunning(prefix string) bool {
	pm.mu.Lock()
	var keys []string
	for k := range pm.procs {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	pm.mu.Unlock()
	for _, k := range keys {
		if pm.IsRunning(k) {
			return true
		}
	}
	return false
}

// Snapshot returns current running state, PID, and memory usage for a managed process key.
func (pm *ProcessManager) Snapshot(key string) ProcessSnapshot {
	pm.mu.Lock()
	mp, ok := pm.procs[key]
	pm.mu.Unlock()
	if !ok || mp == nil {
		return ProcessSnapshot{Key: key}
	}

	select {
	case <-mp.doneCh:
		return ProcessSnapshot{Key: key}
	default:
	}

	return ProcessSnapshot{
		Key:         key,
		Running:     true,
		PID:         mp.pid,
		MemoryBytes: queryProcessTreeMemoryBytes(mp.pid),
		StartedAt:   mp.startedAt.Format(time.RFC3339),
	}
}

// IsRunning reports whether a managed process key is still alive.
func (pm *ProcessManager) IsRunning(key string) bool {
	return pm.Snapshot(key).Running
}

// ReadLogs returns up to n recent log lines from memory or fallback log file.
func (pm *ProcessManager) ReadLogs(key, fallbackLogPath string, n int) string {
	if n <= 0 {
		n = 100
	}
	pm.mu.Lock()
	mp, ok := pm.procs[key]
	pm.mu.Unlock()

	if ok && mp != nil {
		mp.mu.Lock()
		lines := append([]string(nil), mp.lines...)
		mp.mu.Unlock()
		if len(lines) > 0 {
			if len(lines) > n {
				lines = lines[len(lines)-n:]
			}
			return strings.Join(lines, "\n")
		}
	}

	if strings.TrimSpace(fallbackLogPath) != "" {
		if data, err := os.ReadFile(fallbackLogPath); err == nil {
			all := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
			if len(all) > n {
				all = all[len(all)-n:]
			}
			return strings.TrimSpace(strings.Join(all, "\n"))
		}
	}
	return ""
}

// SubscribeLogs registers a live log channel for a managed process.
func (pm *ProcessManager) SubscribeLogs(ctx context.Context, key string) (<-chan string, bool) {
	pm.mu.Lock()
	mp, ok := pm.procs[key]
	pm.mu.Unlock()
	if !ok || mp == nil {
		return nil, false
	}

	ch := make(chan string, 128)
	mp.mu.Lock()
	for _, l := range mp.lines {
		select {
		case ch <- l:
		default:
		}
	}
	mp.subs[ch] = struct{}{}
	mp.mu.Unlock()

	go func() {
		select {
		case <-ctx.Done():
		case <-mp.doneCh:
		}
		mp.mu.Lock()
		delete(mp.subs, ch)
		close(ch)
		mp.mu.Unlock()
	}()
	return ch, true
}

func (mp *managedProcess) appendLine(line string) {
	mp.mu.Lock()
	defer mp.mu.Unlock()
	mp.lines = append(mp.lines, line)
	if len(mp.lines) > 1000 {
		mp.lines = mp.lines[len(mp.lines)-1000:]
	}
	for ch := range mp.subs {
		select {
		case ch <- line:
		default:
		}
	}
}

func queryProcessTreeMemoryBytes(rootPID int) uint64 {
	if rootPID <= 0 {
		return 0
	}
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return queryProcessMemoryBytes(rootPID)
	}
	defer windows.CloseHandle(snap)

	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := windows.Process32First(snap, &pe); err != nil {
		return queryProcessMemoryBytes(rootPID)
	}

	children := make(map[uint32][]uint32)
	for {
		if pe.ProcessID != 0 {
			children[pe.ParentProcessID] = append(children[pe.ParentProcessID], pe.ProcessID)
		}
		if err := windows.Process32Next(snap, &pe); err != nil {
			break
		}
	}

	var total uint64
	visited := make(map[uint32]bool)
	queue := []uint32{uint32(rootPID)}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if visited[cur] {
			continue
		}
		visited[cur] = true
		total += queryProcessMemoryBytes(int(cur))
		for _, ch := range children[cur] {
			if !visited[ch] {
				queue = append(queue, ch)
			}
		}
	}
	return total
}

func queryProcessMemoryBytes(pid int) uint64 {
	if pid <= 0 {
		return 0
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_VM_READ, false, uint32(pid))
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(h)

	var pmc processMemoryCounters
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	r1, _, _ := procGetProcessMemoryInf.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB))
	if r1 == 0 {
		return 0
	}
	return uint64(pmc.WorkingSetSize)
}

func findProcessesInDir(dir string, exeNames ...string) []uint32 {
	cleanDir := strings.ToLower(strings.TrimRight(filepath.Clean(dir), `\/`))
	if cleanDir == "" || len(exeNames) == 0 {
		return nil
	}
	dirPrefix := cleanDir + `\`
	wantNames := make(map[string]bool, len(exeNames))
	for _, n := range exeNames {
		wantNames[strings.ToLower(strings.TrimSpace(n))] = true
	}

	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snap)

	var pe windows.ProcessEntry32
	pe.Size = uint32(unsafe.Sizeof(pe))
	if err := windows.Process32First(snap, &pe); err != nil {
		return nil
	}

	var pids []uint32
	for {
		exe := strings.ToLower(windows.UTF16ToString(pe.ExeFile[:]))
		if wantNames[exe] && pe.ProcessID != 0 {
			if img := queryProcessImagePath(pe.ProcessID); img != "" {
				imgLower := strings.ToLower(filepath.Clean(img))
				if strings.HasPrefix(imgLower, dirPrefix) {
					pids = append(pids, pe.ProcessID)
				}
			}
		}
		if err := windows.Process32Next(snap, &pe); err != nil {
			break
		}
	}
	return pids
}

func isProcessRunningInDir(dir string, exeNames ...string) bool {
	return len(findProcessesInDir(dir, exeNames...)) > 0
}

func terminateProcessesInDir(dir string, exeNames ...string) {
	pids := findProcessesInDir(dir, exeNames...)
	for _, pid := range pids {
		tk := exec.Command("taskkill", "/F", "/T", "/PID", fmt.Sprintf("%d", pid))
		tk.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if err := tk.Run(); err != nil {
			if h, oErr := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid); oErr == nil {
				_ = windows.TerminateProcess(h, 1)
				_ = windows.CloseHandle(h)
			}
		}
	}
}

func queryProcessImagePath(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)

	buf := make([]uint16, 1024)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:n])
}
