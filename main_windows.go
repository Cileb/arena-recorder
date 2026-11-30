//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

func init() {
	// The Win32 window and message loop must stay on one OS thread.
	runtime.LockOSThread()
	extraLogFolderCandidates = wowFoldersFromRegistry
}

// ---------------------------------------------------------------------------
// Win32 bindings
// ---------------------------------------------------------------------------

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	advapi32 = syscall.NewLazyDLL("advapi32.dll")

	pRegisterClassExW       = user32.NewProc("RegisterClassExW")
	pCreateWindowExW        = user32.NewProc("CreateWindowExW")
	pDefWindowProcW         = user32.NewProc("DefWindowProcW")
	pGetMessageW            = user32.NewProc("GetMessageW")
	pTranslateMessage       = user32.NewProc("TranslateMessage")
	pDispatchMessageW       = user32.NewProc("DispatchMessageW")
	pPostMessageW           = user32.NewProc("PostMessageW")
	pPostQuitMessage        = user32.NewProc("PostQuitMessage")
	pCreatePopupMenu        = user32.NewProc("CreatePopupMenu")
	pAppendMenuW            = user32.NewProc("AppendMenuW")
	pTrackPopupMenu         = user32.NewProc("TrackPopupMenu")
	pDestroyMenu            = user32.NewProc("DestroyMenu")
	pSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	pGetCursorPos           = user32.NewProc("GetCursorPos")
	pSetTimer               = user32.NewProc("SetTimer")
	pRegisterWindowMessageW = user32.NewProc("RegisterWindowMessageW")
	pCreateIconIndirect     = user32.NewProc("CreateIconIndirect")
	pGetDC                  = user32.NewProc("GetDC")
	pReleaseDC              = user32.NewProc("ReleaseDC")
	pGetSystemMetrics       = user32.NewProc("GetSystemMetrics")
	pMessageBoxW            = user32.NewProc("MessageBoxW")
	pSetProcessDPIAware     = user32.NewProc("SetProcessDPIAware")
	pShellNotifyIconW       = shell32.NewProc("Shell_NotifyIconW")
	pShellExecuteW          = shell32.NewProc("ShellExecuteW")
	pGetModuleHandleW       = kernel32.NewProc("GetModuleHandleW")
	pCreateMutexW           = kernel32.NewProc("CreateMutexW")
	pCreateDIBSection       = gdi32.NewProc("CreateDIBSection")
	pCreateBitmap           = gdi32.NewProc("CreateBitmap")
	pDeleteObject           = gdi32.NewProc("DeleteObject")
	pRegOpenKeyExW          = advapi32.NewProc("RegOpenKeyExW")
	pRegSetValueExW         = advapi32.NewProc("RegSetValueExW")
	pRegDeleteValueW        = advapi32.NewProc("RegDeleteValueW")
	pRegCloseKey            = advapi32.NewProc("RegCloseKey")
	pRegGetValueW           = advapi32.NewProc("RegGetValueW")

	pCreateToolhelp32Snapshot = kernel32.NewProc("CreateToolhelp32Snapshot")
	pProcess32FirstW          = kernel32.NewProc("Process32FirstW")
	pProcess32NextW           = kernel32.NewProc("Process32NextW")
	pCloseHandle              = kernel32.NewProc("CloseHandle")
	pOpenProcess              = kernel32.NewProc("OpenProcess")
	pTerminateProcess         = kernel32.NewProc("TerminateProcess")
	pEnumWindows              = user32.NewProc("EnumWindows")
	pGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
)

const (
	wmDestroy          = 0x0002
	wmClose            = 0x0010
	wmQueryEndSession  = 0x0011
	wmEndSession       = 0x0016
	wmTimer            = 0x0113
	wmLButtonUp        = 0x0202
	wmRButtonUp        = 0x0205
	wmApp              = 0x8000
	wmAppTray          = wmApp + 1
	wmAppStatus        = wmApp + 2
	wmAppNotify        = wmApp + 3
	wmAppOpenFolder    = wmApp + 4
	wmAppQuit          = wmApp + 5
	nimAdd             = 0
	nimModify          = 1
	nimDelete          = 2
	nifMessage         = 0x1
	nifIcon            = 0x2
	nifTip             = 0x4
	nifInfo            = 0x10
	niifInfo           = 0x1
	niifWarning        = 0x2
	mfString           = 0x0
	mfGrayed           = 0x1
	mfChecked          = 0x8
	mfSeparator        = 0x800
	tpmRightButton     = 0x2
	tpmBottomAlign     = 0x20
	tpmNoNotify        = 0x80
	tpmReturnCmd       = 0x100
	smCxSmIcon         = 49
	hkeyCurrentUser    = 0x80000001
	hkeyLocalMachine   = 0x80000002
	keyQueryValue      = 0x1
	keySetValue        = 0x2
	regSZ              = 1
	rrfRtRegSZ         = 0x2
	mbOK               = 0x0
	mbIconError        = 0x10
	mbIconInformation  = 0x40
	mbYesNo            = 0x4
	mbIconQuestion     = 0x20
	idYes              = 6
	swShowNormal       = 1
	errorAlreadyExists = 183
	th32csSnapProcess  = 0x2
	processTerminate   = 0x1
	invalidHandle      = ^uintptr(0)
)

type point struct{ X, Y int32 }

type processEntry32W struct {
	DwSize              uint32
	CntUsage            uint32
	Th32ProcessID       uint32
	Th32DefaultHeapID   uintptr
	Th32ModuleID        uint32
	CntThreads          uint32
	Th32ParentProcessID uint32
	PcPriClassBase      int32
	DwFlags             uint32
	SzExeFile           [260]uint16
}

type msgT struct {
	Hwnd     uintptr
	Message  uint32
	WParam   uintptr
	LParam   uintptr
	Time     uint32
	Pt       point
	LPrivate uint32
}

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

type notifyIconDataW struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         guid
	HBalloonIcon     uintptr
}

type bitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type iconInfo struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	HbmMask  uintptr
	HbmColor uintptr
}

func u16(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

func copyU16(dst []uint16, s string) {
	w, _ := syscall.UTF16FromString(s)
	if len(w) > len(dst) {
		w = w[:len(dst)]
		w[len(w)-1] = 0
	}
	copy(dst, w)
}

func messageBox(text, title string, flags uintptr) int {
	r, _, _ := pMessageBoxW.Call(0, uintptr(unsafe.Pointer(u16(text))), uintptr(unsafe.Pointer(u16(title))), flags)
	return int(r)
}

func shellOpen(file, params string) {
	var p uintptr
	if params != "" {
		p = uintptr(unsafe.Pointer(u16(params)))
	}
	pShellExecuteW.Call(0, uintptr(unsafe.Pointer(u16("open"))), uintptr(unsafe.Pointer(u16(file))), p, 0, swShowNormal)
}

// ---------------------------------------------------------------------------
// Registry helpers
// ---------------------------------------------------------------------------

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`
const runValue = "ArenaRecorder"

func regGetString(root uintptr, key, value string) (string, bool) {
	buf := make([]uint16, 1024)
	size := uint32(len(buf) * 2)
	r, _, _ := pRegGetValueW.Call(root, uintptr(unsafe.Pointer(u16(key))), uintptr(unsafe.Pointer(u16(value))),
		rrfRtRegSZ, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r != 0 {
		return "", false
	}
	return syscall.UTF16ToString(buf), true
}

func startupCommand() string {
	exe, _ := os.Executable()
	return `"` + exe + `"`
}

func startWithWindows() bool {
	_, ok := regGetString(hkeyCurrentUser, runKey, runValue)
	return ok
}

func setStartWithWindows(on bool) error {
	var h uintptr
	if r, _, _ := pRegOpenKeyExW.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(u16(runKey))), 0, keySetValue|keyQueryValue, uintptr(unsafe.Pointer(&h))); r != 0 {
		return fmt.Errorf("couldn't open the startup registry key (error %d)", r)
	}
	defer pRegCloseKey.Call(h)
	if !on {
		pRegDeleteValueW.Call(h, uintptr(unsafe.Pointer(u16(runValue))))
		return nil
	}
	data, _ := syscall.UTF16FromString(startupCommand())
	r, _, _ := pRegSetValueExW.Call(h, uintptr(unsafe.Pointer(u16(runValue))), 0, regSZ,
		uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)*2))
	if r != 0 {
		return fmt.Errorf("couldn't write the startup registry value (error %d)", r)
	}
	return nil
}

func wowFoldersFromRegistry() []string {
	var out []string
	for _, key := range []string{
		`SOFTWARE\WOW6432Node\Blizzard Entertainment\World of Warcraft`,
		`SOFTWARE\Blizzard Entertainment\World of Warcraft`,
	} {
		p, ok := regGetString(hkeyLocalMachine, key, "InstallPath")
		if !ok || p == "" {
			continue
		}
		p = strings.TrimRight(p, `\`)
		if strings.EqualFold(filepath.Base(p), "_retail_") {
			out = append(out, filepath.Join(p, "Logs"))
		} else {
			out = append(out, filepath.Join(p, "_retail_", "Logs"), filepath.Join(p, "Logs"))
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Managing OBS: process list, finding, starting and closing it
// ---------------------------------------------------------------------------

type winPlatform struct{}

func (winPlatform) ProcessNames() (map[int]string, error) {
	snap, _, err := pCreateToolhelp32Snapshot.Call(th32csSnapProcess, 0)
	if snap == invalidHandle || snap == 0 {
		return nil, err
	}
	defer pCloseHandle.Call(snap)
	out := map[int]string{}
	var pe processEntry32W
	pe.DwSize = uint32(unsafe.Sizeof(pe))
	r, _, _ := pProcess32FirstW.Call(snap, uintptr(unsafe.Pointer(&pe)))
	for r != 0 {
		out[int(pe.Th32ProcessID)] = syscall.UTF16ToString(pe.SzExeFile[:])
		r, _, _ = pProcess32NextW.Call(snap, uintptr(unsafe.Pointer(&pe)))
	}
	return out, nil
}

func (winPlatform) FindOBS(setting string) (string, error) {
	var candidates []string
	if dir, ok := regGetString(hkeyLocalMachine, `SOFTWARE\OBS Studio`, ""); ok && dir != "" {
		candidates = append(candidates, filepath.Join(dir, "bin", "64bit", "obs64.exe"))
	}
	for _, env := range []string{"ProgramFiles", "ProgramW6432", "ProgramFiles(x86)"} {
		if base := os.Getenv(env); base != "" {
			candidates = append(candidates,
				filepath.Join(base, "obs-studio", "bin", "64bit", "obs64.exe"),
				filepath.Join(base, "Steam", "steamapps", "common", "OBS Studio", "bin", "64bit", "obs64.exe"))
		}
	}
	for _, d := range "CDEFGH" {
		candidates = append(candidates,
			string(d)+`:\SteamLibrary\steamapps\common\OBS Studio\bin\64bit\obs64.exe`,
			string(d)+`:\Program Files\obs-studio\bin\64bit\obs64.exe`)
	}
	exists := func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && !st.IsDir()
	}
	return findOBSIn(setting, candidates, exists)
}

func (winPlatform) LaunchOBS(path string) (int, error) {
	// OBS has to be started from its own folder to find its files.
	// --disable-shutdown-check stops OBS offering "safe mode" if it was ever
	// closed forcefully.
	cmd := exec.Command(path, "--minimize-to-tray", "--disable-shutdown-check")
	cmd.Dir = filepath.Dir(path)
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	go func() { _ = cmd.Wait() }()
	return pid, nil
}

var (
	enumMu      sync.Mutex
	enumPID     uint32
	enumWindows []uintptr
	enumCB      = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		var pid uint32
		pGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if pid == enumPID {
			enumWindows = append(enumWindows, hwnd)
		}
		return 1
	})
)

func windowsOf(pid int) []uintptr {
	enumMu.Lock()
	defer enumMu.Unlock()
	enumPID = uint32(pid)
	enumWindows = nil
	pEnumWindows.Call(enumCB, 0)
	return append([]uintptr(nil), enumWindows...)
}

func (p winPlatform) CloseProcess(pid int, timeout time.Duration) error {
	alive := func() bool {
		procs, err := p.ProcessNames()
		if err != nil {
			return false
		}
		_, ok := procs[pid]
		return ok
	}
	// Ask nicely: the same as clicking the window's X.
	for _, h := range windowsOf(pid) {
		pPostMessageW.Call(h, wmClose, 0, 0)
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !alive() {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	// Still running: end it.
	h, _, err := pOpenProcess.Call(processTerminate, 0, uintptr(pid))
	if h == 0 {
		return fmt.Errorf("couldn't end OBS: %v", err)
	}
	defer pCloseHandle.Call(h)
	if r, _, err := pTerminateProcess.Call(h, 0); r == 0 {
		return fmt.Errorf("couldn't end OBS: %v", err)
	}
	return errors.New("OBS didn't close by itself, so it was ended")
}

// ---------------------------------------------------------------------------
// Tray icons (drawn in code: a colored dot)
// ---------------------------------------------------------------------------

type rgb struct{ R, G, B uint8 }

var (
	colGray  = rgb{138, 143, 152}
	colGreen = rgb{47, 179, 68}
	colRed   = rgb{229, 72, 77}
	colAmber = rgb{245, 165, 36}
)

func makeDotIcon(size int, c rgb) uintptr {
	bi := bitmapInfoHeader{BiWidth: int32(size), BiHeight: -int32(size), BiPlanes: 1, BiBitCount: 32}
	bi.BiSize = uint32(unsafe.Sizeof(bi))
	hdc, _, _ := pGetDC.Call(0)
	var bits unsafe.Pointer
	hbm, _, _ := pCreateDIBSection.Call(hdc, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	pReleaseDC.Call(0, hdc)
	if hbm == 0 || bits == nil {
		return 0
	}
	copy(unsafe.Slice((*uint32)(bits), size*size), DotPixels(size, c.R, c.G, c.B))
	mask, _, _ := pCreateBitmap.Call(uintptr(size), uintptr(size), 1, 1, 0)
	ii := iconInfo{FIcon: 1, HbmMask: mask, HbmColor: hbm}
	h, _, _ := pCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	pDeleteObject.Call(hbm)
	pDeleteObject.Call(mask)
	return h
}

// ---------------------------------------------------------------------------
// The tray app
// ---------------------------------------------------------------------------

type trayApp struct {
	hwnd           uintptr
	engine         *Engine
	configPath     string
	logPath        string
	settings       *SettingsUI
	icons          map[rgb]uintptr
	currentIcon    rgb
	taskbarCreated uint32
	quitting       bool

	nmu        sync.Mutex
	noteTitle  string
	noteBody   string
	noteWarn   bool
	folderPath string

	updates *UpdateManager
}

var app *trayApp

const (
	cmdStatus = iota + 1
	cmdLastSaved
	cmdPause
	cmdNotifications
	cmdStartup
	cmdManageOBS
	cmdCloseOBS
	cmdOpenFolder
	cmdSettings
	cmdViewLog
	cmdCheckUpdate
	cmdInstallUpdate
	cmdQuit
)

func statusText(s Status) (string, rgb) {
	switch {
	case s.Recording:
		el := time.Since(s.RecordingFrom).Round(time.Second)
		return fmt.Sprintf("Recording %s – %d:%02d", s.Match.Label(), int(el.Minutes()), int(el.Seconds())%60), colRed
	case s.ConfigErr != "":
		return "Settings problem – open Settings to fix config.json", colGray
	case s.LogsFolderErr != "":
		return "Can't find WoW's Logs folder – open Settings", colGray
	case s.OBSLaunchErr != "" && s.OBS != OBSConnected:
		return "Couldn't start OBS – open Settings to set obsPath", colGray
	case s.CombatLogOff:
		return "WoW isn't writing a combat log – type /combatlog in WoW", colGray
	case s.SceneMissing:
		return "OBS's scene doesn't show WoW – open Settings to fix", colGray
	case s.OBSWebSocketOff:
		return "OBS needs a restart – close OBS so it can be set up", colGray
	case s.OBS == OBSNeedsPassword:
		return "OBS needs its WebSocket password – open Settings", colGray
	case s.OBS == OBSBadPassword:
		return "OBS rejected the password – open Settings", colGray
	case s.Paused:
		return "Paused – matches aren't being recorded", colAmber
	case s.DiskLow:
		return "Low on disk space for recordings – open Settings", colAmber
	case s.OBS != OBSConnected && s.ManageOBS && s.StartOBSWithWoW && !s.WowRunning:
		return "Ready – OBS will start when WoW does", colGreen
	case s.OBS != OBSConnected && s.ManageOBS:
		return "Starting OBS…", colGray
	case s.OBS == OBSConnecting:
		return "Connecting to OBS…", colGray
	case s.OBS == OBSUnreachable:
		return "Waiting for OBS (open it, with its WebSocket server on)", colGray
	default:
		return "Ready – waiting for an arena match", colGreen
	}
}

func (a *trayApp) nid() notifyIconDataW {
	var n notifyIconDataW
	n.CbSize = uint32(unsafe.Sizeof(n))
	n.HWnd = a.hwnd
	n.UID = 1
	return n
}

func (a *trayApp) addIcon() {
	n := a.nid()
	n.UFlags = nifMessage | nifIcon | nifTip
	n.UCallbackMessage = wmAppTray
	text, col := statusText(a.engine.Snapshot())
	a.currentIcon = col
	n.HIcon = a.icons[col]
	copyU16(n.SzTip[:], "Arena Recorder\n"+text)
	pShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&n)))
}

func (a *trayApp) refresh() {
	text, col := statusText(a.engine.Snapshot())
	n := a.nid()
	n.UFlags = nifTip | nifIcon
	n.HIcon = a.icons[col]
	a.currentIcon = col
	copyU16(n.SzTip[:], "Arena Recorder\n"+text)
	pShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&n)))
}

func (a *trayApp) balloon(title, body string, warn bool) {
	n := a.nid()
	n.UFlags = nifInfo
	copyU16(n.SzInfoTitle[:], title)
	copyU16(n.SzInfo[:], body)
	n.DwInfoFlags = niifInfo
	if warn {
		n.DwInfoFlags = niifWarning
	}
	pShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&n)))
}

func appendMenu(menu uintptr, flags uintptr, id int, text string) {
	var p uintptr
	if text != "" {
		p = uintptr(unsafe.Pointer(u16(text)))
	}
	pAppendMenuW.Call(menu, flags, uintptr(id), p)
}

func checked(b bool) uintptr {
	if b {
		return mfChecked
	}
	return 0
}

func (a *trayApp) showMenu() {
	s := a.engine.Snapshot()
	text, _ := statusText(s)
	menu, _, _ := pCreatePopupMenu.Call()
	defer pDestroyMenu.Call(menu)

	appendMenu(menu, mfString|mfGrayed, cmdStatus, text)
	if s.LastSaved != "" {
		appendMenu(menu, mfString|mfGrayed, cmdLastSaved, "Last saved: "+s.LastSaved)
	}
	appendMenu(menu, mfSeparator, 0, "")
	appendMenu(menu, mfString|checked(s.Paused), cmdPause, "Pause auto-recording")
	appendMenu(menu, mfString|checked(s.ShowNotifications), cmdNotifications, "Show notifications")
	appendMenu(menu, mfString|checked(startWithWindows()), cmdStartup, "Start with Windows")
	appendMenu(menu, mfSeparator, 0, "")
	startLabel := "Start OBS automatically (with WoW)"
	if !s.StartOBSWithWoW {
		startLabel = "Start OBS automatically"
	}
	appendMenu(menu, mfString|checked(s.ManageOBS), cmdManageOBS, startLabel)
	closeFlags := uintptr(mfString) | checked(s.CloseOBSWithWoW)
	if !s.ManageOBS {
		closeFlags |= mfGrayed
	}
	appendMenu(menu, closeFlags, cmdCloseOBS, "Close OBS when WoW closes")
	appendMenu(menu, mfSeparator, 0, "")
	appendMenu(menu, mfString, cmdOpenFolder, "Open recordings folder")
	appendMenu(menu, mfString, cmdSettings, "Settings…")
	appendMenu(menu, mfString, cmdViewLog, "View log")
	if a.updates != nil {
		if st := a.updates.State(); st.Enabled {
			if st.Available != nil {
				appendMenu(menu, mfString, cmdInstallUpdate, "Update to version "+st.Available.Version+"…")
			} else if st.Checking || st.Installing {
				appendMenu(menu, mfString|mfGrayed, cmdCheckUpdate, "Checking for updates…")
			} else {
				appendMenu(menu, mfString, cmdCheckUpdate, "Check for updates")
			}
		}
	}
	appendMenu(menu, mfSeparator, 0, "")
	appendMenu(menu, mfString, cmdQuit, "Quit")

	var pt point
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	pSetForegroundWindow.Call(a.hwnd)
	cmd, _, _ := pTrackPopupMenu.Call(menu, tpmRightButton|tpmBottomAlign|tpmReturnCmd|tpmNoNotify,
		uintptr(pt.X), uintptr(pt.Y), 0, a.hwnd, 0)
	pPostMessageW.Call(a.hwnd, 0, 0, 0)

	switch int(cmd) {
	case cmdPause:
		a.engine.SetPaused(!s.Paused)
	case cmdNotifications:
		a.engine.SetShowNotifications(!s.ShowNotifications)
	case cmdStartup:
		if err := setStartWithWindows(!startWithWindows()); err != nil {
			messageBox(err.Error(), "Arena Recorder", mbOK|mbIconError)
		}
	case cmdManageOBS:
		a.engine.SetManageOBS(!s.ManageOBS)
	case cmdCloseOBS:
		a.engine.SetCloseOBSWithWoW(!s.CloseOBSWithWoW)
	case cmdOpenFolder:
		go func() {
			dir := a.engine.RecordingFolder()
			a.nmu.Lock()
			a.folderPath = dir
			a.nmu.Unlock()
			pPostMessageW.Call(a.hwnd, wmAppOpenFolder, 0, 0)
		}()
	case cmdSettings:
		a.openSettings()
	case cmdViewLog:
		shellOpen("notepad.exe", `"`+a.logPath+`"`)
	case cmdCheckUpdate:
		go func() {
			a.updates.Check(true)
			st := a.updates.State()
			switch {
			case st.Error != "":
				a.notifyAsync("Arena Recorder", st.Error)
			case st.Available != nil:
				a.notifyAsync("Update available", "Version "+st.Available.Version+" is ready. Right-click the tray icon > Update to install it.")
			default:
				a.notifyAsync("Up to date", "You have the latest version ("+version+").")
			}
		}()
	case cmdInstallUpdate:
		st := a.updates.State()
		if st.Available == nil {
			return
		}
		if s.Recording {
			messageBox("A match is being recorded. Install the update after it ends.", "Arena Recorder", mbOK|mbIconInformation)
			return
		}
		if messageBox("Install Arena Recorder "+st.Available.Version+" now?\n\nIt restarts by itself, and OBS stays open.", "Arena Recorder", mbYesNo|mbIconQuestion) != idYes {
			return
		}
		go func() {
			if err := a.updates.Install(); err != nil {
				a.notifyAsync("Arena Recorder", "Update failed: "+err.Error())
			}
		}()
	case cmdQuit:
		a.quit()
	}
}

// notifyAsync shows a balloon from any goroutine.
func (a *trayApp) notifyAsync(title, body string) {
	a.nmu.Lock()
	a.noteTitle, a.noteBody = title, body
	a.noteWarn = title == "Arena Recorder"
	a.nmu.Unlock()
	pPostMessageW.Call(a.hwnd, wmAppNotify, 0, 0)
}

// restartForUpdate starts the new exe and quits this one, leaving OBS open
// for the new version to look after.
func (a *trayApp) restartForUpdate(exePath string) error {
	pid := a.engine.DetachOBS()
	cmd := exec.Command(exePath, "--after-update", fmt.Sprintf("--adopt-obs=%d", pid))
	cmd.Dir = filepath.Dir(exePath)
	if err := cmd.Start(); err != nil {
		if pid != 0 {
			a.engine.ReattachOBS(pid)
		}
		return err
	}
	go func() { _ = cmd.Process.Release() }()
	pPostMessageW.Call(a.hwnd, wmAppQuit, 0, 0)
	return nil
}

func (a *trayApp) quit() {
	if a.quitting {
		return
	}
	a.quitting = true
	if a.engine.Snapshot().Recording {
		n := a.nid()
		n.UFlags = nifTip
		copyU16(n.SzTip[:], "Arena Recorder\nStopping the recording…")
		pShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&n)))
	}
	a.engine.Shutdown()
	n := a.nid()
	pShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&n)))
	pPostQuitMessage.Call(0)
}

// openSettings shows the settings page in its own window: Edge in app mode
// (no tabs or address bar), or the default browser if Edge isn't there.
func (a *trayApp) openSettings() {
	if a.settings == nil {
		shellOpen("notepad.exe", `"`+a.configPath+`"`)
		return
	}
	url := a.settings.URL()
	if edge := findEdge(); edge != "" {
		cmd := exec.Command(edge, "--app="+url, "--window-size=680,920")
		if cmd.Start() == nil {
			go func() { _ = cmd.Wait() }()
			return
		}
	}
	shellOpen(url, "")
}

func findEdge() string {
	var candidates []string
	if p, ok := regGetString(hkeyLocalMachine, `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\msedge.exe`, ""); ok && p != "" {
		candidates = append(candidates, strings.Trim(p, `"`))
	}
	for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
		if base := os.Getenv(env); base != "" {
			candidates = append(candidates, filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"))
		}
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

func wndProc(hwnd, msg, wparam, lparam uintptr) uintptr {
	a := app
	switch uint32(msg) {
	case wmAppTray:
		switch uint32(lparam) & 0xFFFF {
		case wmLButtonUp, wmRButtonUp:
			a.showMenu()
		}
		return 0
	case wmAppStatus:
		if !a.quitting {
			a.refresh()
		}
		return 0
	case wmAppNotify:
		a.nmu.Lock()
		t, b, w := a.noteTitle, a.noteBody, a.noteWarn
		a.nmu.Unlock()
		if t != "" && !a.quitting {
			a.balloon(t, b, w)
		}
		return 0
	case wmAppQuit:
		a.quit()
		return 0
	case wmAppOpenFolder:
		a.nmu.Lock()
		dir := a.folderPath
		a.nmu.Unlock()
		if dir == "" {
			if home, err := os.UserHomeDir(); err == nil {
				dir = filepath.Join(home, "Videos")
			}
		}
		shellOpen(dir, "")
		return 0
	case wmTimer:
		if a.engine.Snapshot().Recording && !a.quitting {
			a.refresh()
		}
		return 0
	case wmQueryEndSession:
		return 1
	case wmEndSession:
		if wparam != 0 {
			a.quit()
		}
		return 0
	case wmClose:
		a.quit()
		return 0
	case wmDestroy:
		return 0
	}
	if a != nil && a.taskbarCreated != 0 && uint32(msg) == a.taskbarCreated {
		// Explorer restarted: put the icon back.
		a.addIcon()
		return 0
	}
	r, _, _ := pDefWindowProcW.Call(hwnd, msg, wparam, lparam)
	return r
}

func main() {
	pSetProcessDPIAware.Call()

	afterUpdate, adoptPID := false, 0
	for _, arg := range os.Args[1:] {
		switch {
		case arg == "--after-update":
			afterUpdate = true
		case strings.HasPrefix(arg, "--adopt-obs="):
			adoptPID, _ = strconv.Atoi(strings.TrimPrefix(arg, "--adopt-obs="))
		}
	}

	var mutex uintptr
	var err error
	for tries := 0; ; tries++ {
		mutex, _, err = pCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(u16(`Local\ArenaRecorderSingleInstance`))))
		if mutex == 0 || err != syscall.Errno(errorAlreadyExists) || !afterUpdate || tries >= 60 {
			break
		}
		// The previous version is still closing after installing this one.
		pCloseHandle.Call(mutex)
		time.Sleep(250 * time.Millisecond)
	}
	if mutex != 0 && err == syscall.Errno(errorAlreadyExists) {
		messageBox("Arena Recorder is already running. Look for its dot in the system tray (you may need to click the ^ arrow next to the clock).",
			"Arena Recorder", mbOK|mbIconInformation)
		return
	}

	dir := AppDir()
	_ = os.MkdirAll(dir, 0o755)
	configPath := filepath.Join(dir, "config.json")
	logPath := filepath.Join(dir, "recorder.log")
	_ = os.Remove(filepath.Join(dir, "settings-help.txt")) // replaced by the settings window
	_, statErr := os.Stat(configPath)
	firstRun := os.IsNotExist(statErr)

	log := NewLogger(logPath)
	log.Printf("Arena Recorder %s started.", version)
	exePath, _ := os.Executable()
	if p, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = p
	}
	go RemoveOldExe(exePath)

	// If "Start with Windows" is on but the exe has moved, point it at the new place.
	if cur, ok := regGetString(hkeyCurrentUser, runKey, runValue); ok && cur != startupCommand() {
		_ = setStartWithWindows(true)
	}

	app = &trayApp{configPath: configPath, logPath: logPath, icons: map[rgb]uintptr{}}
	size := 16
	if s, _, _ := pGetSystemMetrics.Call(smCxSmIcon); s > 0 {
		size = int(s)
	}
	for _, c := range []rgb{colGray, colGreen, colRed, colAmber} {
		app.icons[c] = makeDotIcon(size, c)
	}

	hInst, _, _ := pGetModuleHandleW.Call(0)
	className := u16("ArenaRecorderTray")
	wc := wndClassExW{LpfnWndProc: syscall.NewCallback(wndProc), HInstance: hInst, LpszClassName: className}
	wc.CbSize = uint32(unsafe.Sizeof(wc))
	if r, _, _ := pRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		messageBox("Couldn't start Arena Recorder (window class).", "Arena Recorder", mbOK|mbIconError)
		return
	}
	hwnd, _, _ := pCreateWindowExW.Call(0, uintptr(unsafe.Pointer(className)), uintptr(unsafe.Pointer(u16("Arena Recorder"))),
		0, 0, 0, 0, 0, 0, 0, hInst, 0)
	if hwnd == 0 {
		messageBox("Couldn't start Arena Recorder (window).", "Arena Recorder", mbOK|mbIconError)
		return
	}
	app.hwnd = hwnd
	tc, _, _ := pRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(u16("TaskbarCreated"))))
	app.taskbarCreated = uint32(tc)

	e := NewEngine(configPath, log)
	app.engine = e
	e.OnChange = func() { pPostMessageW.Call(hwnd, wmAppStatus, 0, 0) }
	e.Notify = func(title, body string) {
		app.nmu.Lock()
		app.noteTitle, app.noteBody = title, body
		app.noteWarn = title == "Arena Recorder"
		app.nmu.Unlock()
		pPostMessageW.Call(hwnd, wmAppNotify, 0, 0)
	}
	e.Platform = winPlatform{}
	e.AdoptOBSPID = adoptPID
	e.Start()
	app.updates = NewUpdateManager(e, log, exePath)
	app.updates.Restart = app.restartForUpdate
	go app.updates.Run(e.quit)
	app.addIcon()
	if ui, err := NewSettingsUI(e); err == nil {
		ui.GetStartup = startWithWindows
		ui.SetStartup = setStartWithWindows
		ui.Updates = app.updates
		ui.OpenURL = func(u string) { shellOpen(u, "") }
		app.settings = ui
	} else {
		log.Printf("Couldn't start the settings window: %v", err)
	}
	pSetTimer.Call(hwnd, 1, 1000, 0)

	if afterUpdate {
		app.balloon("Arena Recorder updated", "You're now on version "+version+".", false)
	}
	if firstRun {
		app.balloon("Arena Recorder is running",
			"It lives here in the system tray. Right-click the dot > Settings any time.", false)
		app.openSettings()
	}

	var m msgT
	for {
		r, _, _ := pGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		pTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		pDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	log.Printf("Arena Recorder closed.")
}
