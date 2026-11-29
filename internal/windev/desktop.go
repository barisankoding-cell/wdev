//go:build windows

package windev

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	procGetConsoleWindow      = modKernel32.NewProc("GetConsoleWindow")
	procGetConsoleProcessList = modKernel32.NewProc("GetConsoleProcessList")
	procFreeConsole           = modKernel32.NewProc("FreeConsole")
	procAttachConsole         = modKernel32.NewProc("AttachConsole")
	procSetConsoleCtrlHandler = modKernel32.NewProc("SetConsoleCtrlHandler")
	procShowWindow            = modUser32.NewProc("ShowWindow")
)

const (
	swHide              = 0
	attachParentProcess = ^uint32(0)
)

var (
	consoleCtrlMu      sync.Mutex
	consoleCtrlHandler uintptr
	consoleCloseHook   func()
	retainedStdFiles   []*os.File
)

// RegisterConsoleCloseHandler ensures closing the console window (X button), Ctrl+C,
// Ctrl+Break, or Windows logoff/shutdown runs onClose cleanly before the process exits.
func RegisterConsoleCloseHandler(onClose func()) {
	if onClose == nil {
		return
	}
	consoleCtrlMu.Lock()
	defer consoleCtrlMu.Unlock()
	consoleCloseHook = onClose
	if consoleCtrlHandler == 0 {
		cb := syscall.NewCallback(func(ctrlType uint32) uintptr {
			consoleCtrlMu.Lock()
			fn := consoleCloseHook
			consoleCtrlMu.Unlock()
			if fn != nil {
				fn()
			}
			return 1
		})
		consoleCtrlHandler = cb
		_, _, _ = procSetConsoleCtrlHandler.Call(cb, 1)
	}
}

// AcquireSingleInstanceMutex ensures only one wdev-win serve instance runs for the current user session.
// Returns (handle, true, nil) if this process is the primary instance, or (0, false, nil) if already running.
func AcquireSingleInstanceMutex() (windows.Handle, bool, error) {
	return acquireNamedMutex(`Local\WdevWinServeSingleInstance`)
}

func acquireNamedMutex(mutexName string) (windows.Handle, bool, error) {
	name, err := windows.UTF16PtrFromString(mutexName)
	if err != nil {
		return 0, true, err
	}
	h, err := windows.CreateMutex(nil, false, name)
	if err == windows.ERROR_ALREADY_EXISTS {
		if h != 0 {
			_ = windows.CloseHandle(h)
		}
		return 0, false, nil
	}
	if err != nil {
		return 0, true, err
	}
	return h, true, nil
}

// ReleaseSingleInstanceMutex releases the named single-instance mutex handle.
func ReleaseSingleInstanceMutex(h windows.Handle) {
	if h != 0 {
		_ = windows.CloseHandle(h)
	}
}

// AttachParentConsole attaches a Windows GUI-subsystem binary to the parent terminal
// when invoked with CLI arguments from CMD/PowerShell/Windows Terminal, preserving
// any existing redirected pipes/files.
func AttachParentConsole() {
	// If stdout is already a valid pipe or file (e.g. redirected output), keep it untouched.
	if hOut, err := windows.GetStdHandle(windows.STD_OUTPUT_HANDLE); err == nil && hOut != 0 && hOut != windows.InvalidHandle {
		if ft, fErr := windows.GetFileType(hOut); fErr == nil && (ft == windows.FILE_TYPE_PIPE || ft == windows.FILE_TYPE_DISK) {
			return
		}
	}

	r1, _, _ := procAttachConsole.Call(uintptr(attachParentProcess))
	if r1 == 0 {
		return
	}

	if outFile, err := os.OpenFile("CONOUT$", os.O_RDWR, 0); err == nil {
		retainedStdFiles = append(retainedStdFiles, os.Stdout, os.Stderr, outFile)
		_ = windows.SetStdHandle(windows.STD_OUTPUT_HANDLE, windows.Handle(outFile.Fd()))
		_ = windows.SetStdHandle(windows.STD_ERROR_HANDLE, windows.Handle(outFile.Fd()))
		os.Stdout = outFile
		os.Stderr = outFile
	}
	if inFile, err := os.OpenFile("CONIN$", os.O_RDWR, 0); err == nil {
		retainedStdFiles = append(retainedStdFiles, os.Stdin, inFile)
		_ = windows.SetStdHandle(windows.STD_INPUT_HANDLE, windows.Handle(inFile.Fd()))
		os.Stdin = inFile
	}
}

// HideConsoleIfStandalone ensures stdout/stderr are logged to wdev-win.log in GUI/background mode
// and hides the Windows console window if the binary was built without -H=windowsgui.
func HideConsoleIfStandalone(logDir string) bool {
	redirectStdToLog := func() {
		if logDir == "" {
			return
		}
		_ = os.MkdirAll(logDir, 0755)
		logPath := filepath.Join(logDir, "wdev-win.log")
		if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644); err == nil {
			// Retain original std handles so GC finalizers never close active handles.
			retainedStdFiles = append(retainedStdFiles, os.Stdout, os.Stderr, f)
			_ = windows.SetStdHandle(windows.STD_OUTPUT_HANDLE, windows.Handle(f.Fd()))
			_ = windows.SetStdHandle(windows.STD_ERROR_HANDLE, windows.Handle(f.Fd()))
			os.Stdout = f
			os.Stderr = f
		}
	}

	hwnd, _, _ := procGetConsoleWindow.Call()
	if hwnd == 0 {
		// GUI subsystem (-H=windowsgui): no console window exists; log stdout/stderr to file.
		redirectStdToLog()
		return true
	}

	var pids [4]uint32
	count, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	// If count > 1, we were launched inside an existing shell (PowerShell/CMD/Windows Terminal).
	if count > 1 {
		return false
	}

	redirectStdToLog()
	_, _, _ = procShowWindow.Call(hwnd, swHide)
	return true
}

const (
	winRunRegSubkey = `Software\Microsoft\Windows\CurrentVersion\Run`
	winRunValueName = "wdev-win"
)

// IsAutoStartAtLoginInstalled reports whether wdev-win is registered in HKCU Run for auto-start at Windows login.
func IsAutoStartAtLoginInstalled() bool {
	return isAutoStartAtLoginInstalledIn(registry.CURRENT_USER, winRunRegSubkey, winRunValueName)
}

func isAutoStartAtLoginInstalledIn(root registry.Key, subkey, name string) bool {
	k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	val, _, err := k.GetStringValue(name)
	return err == nil && strings.TrimSpace(val) != ""
}

// InstallAutoStartAtLogin registers the current wdev-win executable in HKCU Run so it starts automatically after Windows login.
func InstallAutoStartAtLogin() (string, error) {
	exePath, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, rErr := filepath.EvalSymlinks(exePath); rErr == nil && resolved != "" {
		exePath = resolved
	}
	exePath = filepath.Clean(exePath)
	if err := installAutoStartAtLoginIn(registry.CURRENT_USER, winRunRegSubkey, winRunValueName, exePath); err != nil {
		return "", err
	}
	return exePath, nil
}

func installAutoStartAtLoginIn(root registry.Key, subkey, name, exePath string) error {
	k, _, err := registry.CreateKey(root, subkey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	cmd := `"` + filepath.Clean(exePath) + `"`
	return k.SetStringValue(name, cmd)
}

// UninstallAutoStartAtLogin removes wdev-win from HKCU Run so it no longer starts automatically at Windows login.
func UninstallAutoStartAtLogin() error {
	return uninstallAutoStartAtLoginIn(registry.CURRENT_USER, winRunRegSubkey, winRunValueName)
}

func uninstallAutoStartAtLoginIn(root registry.Key, subkey, name string) error {
	k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE|registry.SET_VALUE)
	if err == registry.ErrNotExist {
		return nil
	}
	if err != nil {
		return err
	}
	defer k.Close()
	err = k.DeleteValue(name)
	if err == registry.ErrNotExist {
		return nil
	}
	return err
}
