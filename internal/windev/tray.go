//go:build windows

package windev

import (
	"fmt"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
	"wdev/web"

	"golang.org/x/sys/windows"
)

var (
	modShell32                 = windows.NewLazySystemDLL("shell32.dll")
	procShellNotifyIconW       = modShell32.NewProc("Shell_NotifyIconW")
	procRegisterClassExW       = modUser32.NewProc("RegisterClassExW")
	procUnregisterClassW       = modUser32.NewProc("UnregisterClassW")
	procCreateWindowExW        = modUser32.NewProc("CreateWindowExW")
	procDefWindowProcW         = modUser32.NewProc("DefWindowProcW")
	procDestroyWindow          = modUser32.NewProc("DestroyWindow")
	procGetMessageW            = modUser32.NewProc("GetMessageW")
	procTranslateMessage       = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW       = modUser32.NewProc("DispatchMessageW")
	procPostQuitMessage        = modUser32.NewProc("PostQuitMessage")
	procPostMessageW           = modUser32.NewProc("PostMessageW")
	procCreatePopupMenu        = modUser32.NewProc("CreatePopupMenu")
	procDestroyMenu            = modUser32.NewProc("DestroyMenu")
	procAppendMenuW            = modUser32.NewProc("AppendMenuW")
	procSetMenuDefaultItem     = modUser32.NewProc("SetMenuDefaultItem")
	procTrackPopupMenu         = modUser32.NewProc("TrackPopupMenu")
	procGetCursorPos           = modUser32.NewProc("GetCursorPos")
	procSetForegroundWindow    = modUser32.NewProc("SetForegroundWindow")
	procLoadIconW              = modUser32.NewProc("LoadIconW")
	procDestroyIcon            = modUser32.NewProc("DestroyIcon")
	procCreateIconFromResEx    = modUser32.NewProc("CreateIconFromResourceEx")
	procRegisterWindowMessageW = modUser32.NewProc("RegisterWindowMessageW")
	procFindWindowW            = modUser32.NewProc("FindWindowW")
	procGetModuleHandleW       = modKernel32.NewProc("GetModuleHandleW")
)

const (
	wmNull            = 0x0000
	wmDestroy         = 0x0002
	wmClose           = 0x0010
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
	wmCommand         = 0x0111
	wmApp           = 0x8000
	wmTrayIcon      = wmApp + 1
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205

	nimAdd     = 0x00000000
	nimModify  = 0x00000001
	nimDelete  = 0x00000002
	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010
	niifInfo   = 0x00000001
	niifError  = 0x00000003

	mfString    = 0x00000000
	mfGrayed    = 0x00000001
	mfChecked   = 0x00000008
	mfSeparator = 0x00000800
	tpmBottom   = 0x0020
	tpmLeft     = 0x0000
	idiApp      = 32512

	menuIDOpenWebUI        = 1001
	menuIDExit             = 1002
	menuIDInstallStartup   = 1003
	menuIDUninstallStartup = 1004
)

type wndClassExW struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   windows.Handle
	Icon       windows.Handle
	Cursor     windows.Handle
	Background windows.Handle
	MenuName   *uint16
	ClassName  *uint16
	IconSm     windows.Handle
}

type point struct {
	X int32
	Y int32
}

type msg struct {
	HWnd    windows.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type notifyIconDataW struct {
	CbSize           uint32
	HWnd             windows.Handle
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            windows.Handle
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         windows.GUID
	HBalloonIcon     windows.Handle
}

// TrayController manages the Windows system tray icon and its context menu.
type TrayController struct {
	mu      sync.Mutex
	hwnd    windows.Handle
	hicon   windows.Handle
	nid     notifyIconDataW
	taskMsg uint32
	ready   bool
	closed  bool
	doneCh  chan struct{}
	onOpen  func()
	onExit  func()
}

var (
	activeTrayMu sync.Mutex
	activeTray   *TrayController
)

// OpenBrowserURL launches the given URL in the user's default Windows browser.
func OpenBrowserURL(url string) {
	cmd := exec.Command("cmd", "/c", "start", "", url)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Start()
}

// RunTray runs a blocking Win32 message loop for the system tray icon until Close() or Exit is clicked.
// Must be called from a goroutine dedicated to the tray (locks its OS thread).
func RunTray(tooltip string, onOpen, onExit func()) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	className, err := syscall.UTF16PtrFromString("WdevWinTrayWindowClass")
	if err != nil {
		return err
	}
	winTitle, err := syscall.UTF16PtrFromString("wdev-win tray")
	if err != nil {
		return err
	}

	hicon := loadTrayIcon()
	tc := &TrayController{
		hicon:  hicon,
		doneCh: make(chan struct{}),
		onOpen: onOpen,
		onExit: onExit,
	}
	defer close(tc.doneCh)
	taskCreatedName, _ := syscall.UTF16PtrFromString("TaskbarCreated")
	rTask, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(taskCreatedName)))
	tc.taskMsg = uint32(rTask)

	activeTrayMu.Lock()
	activeTray = tc
	activeTrayMu.Unlock()

	wndProc := syscall.NewCallback(trayWndProc)
	wcx := wndClassExW{
		Size:      uint32(unsafe.Sizeof(wndClassExW{})),
		WndProc:   wndProc,
		Instance:  windows.Handle(hInst),
		Icon:      hicon,
		ClassName: className,
		IconSm:    hicon,
	}
	atom, _, regErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcx)))
	if atom == 0 && regErr != windows.ERROR_CLASS_ALREADY_EXISTS {
		if hicon != 0 {
			_, _, _ = procDestroyIcon.Call(uintptr(hicon))
		}
		return fmt.Errorf("RegisterClassExW gagal: %w", regErr)
	}
	defer procUnregisterClassW.Call(uintptr(unsafe.Pointer(className)), hInst)

	hwndRaw, _, createErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(winTitle)),
		0, 0, 0, 0, 0,
		0, 0, hInst, 0,
	)
	if hwndRaw == 0 {
		if hicon != 0 {
			_, _, _ = procDestroyIcon.Call(uintptr(hicon))
		}
		return fmt.Errorf("CreateWindowExW gagal: %w", createErr)
	}
	hwnd := windows.Handle(hwndRaw)

	var tip [128]uint16
	if tipUTF16, tErr := syscall.UTF16FromString(tooltip); tErr == nil {
		copy(tip[:len(tip)-1], tipUTF16)
		tip[len(tip)-1] = 0
	}
	nid := notifyIconDataW{
		CbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		HWnd:             hwnd,
		UID:              1,
		UFlags:           nifMessage | nifIcon | nifTip,
		UCallbackMessage: wmTrayIcon,
		HIcon:            hicon,
		SzTip:            tip,
	}

	tc.mu.Lock()
	tc.hwnd = hwnd
	tc.nid = nid
	tc.mu.Unlock()

	var okAdd uintptr
	var addErr error
	for attempt := 0; attempt < 10; attempt++ {
		okAdd, _, addErr = procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
		if okAdd != 0 {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if okAdd == 0 {
		_, _, _ = procDestroyWindow.Call(uintptr(hwnd))
		activeTrayMu.Lock()
		if activeTray == tc {
			activeTray = nil
		}
		activeTrayMu.Unlock()
		return fmt.Errorf("Shell_NotifyIconW(NIM_ADD) gagal (cbSize=%d): %w", nid.CbSize, addErr)
	}

	tc.mu.Lock()
	tc.ready = true
	tc.mu.Unlock()

	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}

	activeTrayMu.Lock()
	if activeTray == tc {
		activeTray = nil
	}
	activeTrayMu.Unlock()
	return nil
}

// CloseActiveTray requests the running tray window to clean up and waits briefly for NIM_DELETE.
func CloseActiveTray() {
	activeTrayMu.Lock()
	tc := activeTray
	activeTrayMu.Unlock()
	if tc == nil {
		return
	}
	tc.mu.Lock()
	hwnd := tc.hwnd
	closed := tc.closed
	doneCh := tc.doneCh
	tc.mu.Unlock()
	if hwnd != 0 && !closed {
		_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmClose, 0, 0)
	}
	if doneCh != nil {
		select {
		case <-doneCh:
		case <-time.After(2 * time.Second):
		}
	}
}

func trayWndProc(hwnd, umsg, wparam, lparam uintptr) uintptr {
	activeTrayMu.Lock()
	tc := activeTray
	activeTrayMu.Unlock()

	if tc != nil && tc.taskMsg != 0 && uint32(umsg) == tc.taskMsg {
		tc.mu.Lock()
		nid := tc.nid
		tc.mu.Unlock()
		_, _, _ = procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
		return 0
	}

	switch uint32(umsg) {
	case wmTrayIcon:
		switch uint32(lparam) {
		case wmLButtonDblClk:
			if tc != nil && tc.onOpen != nil {
				go tc.onOpen()
			}
		case wmRButtonUp, wmLButtonUp:
			if tc != nil {
				tc.showContextMenu(windows.Handle(hwnd))
			}
		}
		return 0

	case wmCommand:
		cmdID := uint32(wparam) & 0xffff
		switch cmdID {
		case menuIDOpenWebUI:
			if tc != nil && tc.onOpen != nil {
				go tc.onOpen()
			}
		case menuIDInstallStartup:
			if tc != nil {
				go func() {
					if _, err := InstallAutoStartAtLogin(); err != nil {
						tc.showNotification("wdev-win", "Gagal memasang auto-start login: "+err.Error(), true)
					} else {
						tc.showNotification("wdev-win", "Auto-start saat login Windows berhasil dipasang.", false)
					}
				}()
			}
		case menuIDUninstallStartup:
			if tc != nil {
				go func() {
					if err := UninstallAutoStartAtLogin(); err != nil {
						tc.showNotification("wdev-win", "Gagal menghapus auto-start login: "+err.Error(), true)
					} else {
						tc.showNotification("wdev-win", "Auto-start saat login Windows berhasil dihapus.", false)
					}
				}()
			}
		case menuIDExit:
			if tc != nil && tc.onExit != nil {
				go tc.onExit()
			}
			_, _, _ = procDestroyWindow.Call(hwnd)
		}
		return 0

	case wmQueryEndSession:
		return 1

	case wmEndSession:
		if wparam != 0 && tc != nil && tc.onExit != nil {
			tc.onExit()
		}
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0

	case wmClose:
		_, _, _ = procDestroyWindow.Call(hwnd)
		return 0

	case wmDestroy:
		if tc != nil {
			tc.mu.Lock()
			if !tc.closed {
				tc.closed = true
				nid := tc.nid
				hicon := tc.hicon
				tc.mu.Unlock()
				_, _, _ = procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
				if hicon != 0 {
					_, _, _ = procDestroyIcon.Call(uintptr(hicon))
				}
			} else {
				tc.mu.Unlock()
			}
		}
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, umsg, wparam, lparam)
	return r
}

func (tc *TrayController) showNotification(title, message string, isError bool) {
	tc.mu.Lock()
	if tc.closed || tc.hwnd == 0 {
		tc.mu.Unlock()
		return
	}
	nid := tc.nid
	tc.mu.Unlock()

	nid.UFlags = nifInfo
	if isError {
		nid.DwInfoFlags = niifError
	} else {
		nid.DwInfoFlags = niifInfo
	}
	if t16, err := syscall.UTF16FromString(title); err == nil {
		copy(nid.SzInfoTitle[:len(nid.SzInfoTitle)-1], t16)
		nid.SzInfoTitle[len(nid.SzInfoTitle)-1] = 0
	}
	if m16, err := syscall.UTF16FromString(message); err == nil {
		copy(nid.SzInfo[:len(nid.SzInfo)-1], m16)
		nid.SzInfo[len(nid.SzInfo)-1] = 0
	}
	_, _, _ = procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func (tc *TrayController) showContextMenu(hwnd windows.Handle) {
	hmenuRaw, _, _ := procCreatePopupMenu.Call()
	if hmenuRaw == 0 {
		return
	}
	defer procDestroyMenu.Call(hmenuRaw)

	installed := IsAutoStartAtLoginInstalled()

	openLabel, _ := syscall.UTF16PtrFromString("Open Web UI")
	installLabel, _ := syscall.UTF16PtrFromString("Install Auto-Start (Login Windows)")
	uninstallLabel, _ := syscall.UTF16PtrFromString("Uninstall Auto-Start (Login Windows)")
	exitLabel, _ := syscall.UTF16PtrFromString("Exit")

	installFlags := uintptr(mfString)
	uninstallFlags := uintptr(mfString)
	if installed {
		installFlags |= mfChecked | mfGrayed
	} else {
		uninstallFlags |= mfGrayed
	}

	_, _, _ = procAppendMenuW.Call(hmenuRaw, mfString, menuIDOpenWebUI, uintptr(unsafe.Pointer(openLabel)))
	_, _, _ = procAppendMenuW.Call(hmenuRaw, mfSeparator, 0, 0)
	_, _, _ = procAppendMenuW.Call(hmenuRaw, installFlags, menuIDInstallStartup, uintptr(unsafe.Pointer(installLabel)))
	_, _, _ = procAppendMenuW.Call(hmenuRaw, uninstallFlags, menuIDUninstallStartup, uintptr(unsafe.Pointer(uninstallLabel)))
	_, _, _ = procAppendMenuW.Call(hmenuRaw, mfSeparator, 0, 0)
	_, _, _ = procAppendMenuW.Call(hmenuRaw, mfString, menuIDExit, uintptr(unsafe.Pointer(exitLabel)))
	_, _, _ = procSetMenuDefaultItem.Call(hmenuRaw, menuIDOpenWebUI, 0)

	var pt point
	_, _, _ = procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	_, _, _ = procSetForegroundWindow.Call(uintptr(hwnd))
	_, _, _ = procTrackPopupMenu.Call(
		hmenuRaw,
		tpmBottom|tpmLeft,
		uintptr(pt.X),
		uintptr(pt.Y),
		0,
		uintptr(hwnd),
		0,
	)
	_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmNull, 0, 0)
}

func loadTrayIcon() windows.Handle {
	pngBytes := web.FaviconPNG()
	if len(pngBytes) > 0 {
		hiconRaw, _, _ := procCreateIconFromResEx.Call(
			uintptr(unsafe.Pointer(&pngBytes[0])),
			uintptr(len(pngBytes)),
			1,          // fIcon = TRUE
			0x00030000, // dwVer
			32, 32,
			0,
		)
		if hiconRaw != 0 {
			return windows.Handle(hiconRaw)
		}
	}
	hiconRaw, _, _ := procLoadIconW.Call(0, idiApp)
	return windows.Handle(hiconRaw)
}
