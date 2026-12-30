//go:build windows

package winapi

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procSetWindowsHookExW        = user32.NewProc("SetWindowsHookExW")
	procCallNextHookEx           = user32.NewProc("CallNextHookEx")
	procUnhookWindowsHookEx      = user32.NewProc("UnhookWindowsHookEx")
	procGetMessageW              = user32.NewProc("GetMessageW")
	procTranslateMessage         = user32.NewProc("TranslateMessage")
	procDispatchMessageW         = user32.NewProc("DispatchMessageW")
	procRegisterHotKey           = user32.NewProc("RegisterHotKey")
	procUnregisterHotKey         = user32.NewProc("UnregisterHotKey")
	procGetForegroundWindow      = user32.NewProc("GetForegroundWindow")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")

	procOpenProcess              = kernel32.NewProc("OpenProcess")
	procCloseHandle              = kernel32.NewProc("CloseHandle")
	procQueryFullProcessImageW   = kernel32.NewProc("QueryFullProcessImageNameW")
)

const (
	whKeyboardLL = 13
	wmKeyDown    = 0x0100
	wmSysKeyDown = 0x0104
	wmHotKey     = 0x0312
	vkF1         = 0x70

	modAlt      = 0x0001
	modControl  = 0x0002
	modShift    = 0x0004
	modNoRepeat = 0x4000

	processQueryLimitedInformation = 0x1000
)

const (
	HotkeyFakeDeafen     = 1
	HotkeyActivity       = 2
	HotkeySilentMessage  = 3
	HotkeyReadAll        = 4
	HotkeyOpenDashboard  = 5
	HotkeyCommandPalette = 6
	HotkeyPaletteAlt     = 7
)

type kbdLLHookStruct struct {
	VkCode      uint32
	ScanCode    uint32
	Flags       uint32
	Time        uint32
	DwExtraInfo uintptr
}

type point struct{ X, Y int32 }

type msg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type Manager struct {
	isNoF1Enabled func() bool
	onHotkey      func(id int)

	toastMu   sync.Mutex
	lastToast time.Time
}

func NewManager(isNoF1Enabled func() bool, onHotkey func(id int)) *Manager {
	return &Manager{
		isNoF1Enabled: isNoF1Enabled,
		onHotkey:      onHotkey,
	}
}

// StartMessageLoop starts a locked OS thread hosting the Win32 NoF1 hook and global hotkeys.
func (m *Manager) StartMessageLoop() {
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		// Register global hotkeys
		type hkDef struct {
			mod uint32
			vk  uint32
		}
		hotkeys := map[int]hkDef{
			HotkeyFakeDeafen:     {modControl | modShift | modNoRepeat, 'D'},
			HotkeyActivity:       {modControl | modShift | modNoRepeat, 'A'},
			HotkeySilentMessage:  {modControl | modShift | modNoRepeat, 'S'},
			HotkeyReadAll:        {modControl | modShift | modNoRepeat, 'R'},
			HotkeyOpenDashboard:  {modControl | modShift | modNoRepeat, 'P'},
			HotkeyCommandPalette: {modAlt | modNoRepeat, 'P'},
			HotkeyPaletteAlt:     {modControl | modShift | modNoRepeat, 'K'},
		}
		for id, hk := range hotkeys {
			r, _, _ := procRegisterHotKey.Call(0, uintptr(id), uintptr(hk.mod), uintptr(hk.vk))
			if r == 0 {
				log.Printf("[WinAPI] RegisterHotKey id=%d failed (may already be bound)", id)
			}
		}
		defer func() {
			for id := range hotkeys {
				procUnregisterHotKey.Call(0, uintptr(id))
			}
		}()

		// Install low-level keyboard hook for NoF1
		cb := syscall.NewCallback(func(nCode int, wParam uintptr, lParam uintptr) uintptr {
			if nCode >= 0 && (wParam == wmKeyDown || wParam == wmSysKeyDown) && m.isNoF1Enabled != nil && m.isNoF1Enabled() {
				ptr := lParam
				kb := *(*kbdLLHookStruct)(*(*unsafe.Pointer)(unsafe.Pointer(&ptr)))
				if kb.VkCode == vkF1 && isPhoenixForeground() {
					return 1 // Swallow F1 when Discord Phoenix is active
				}
			}
			r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
			return r
		})
		hook, _, _ := procSetWindowsHookExW.Call(whKeyboardLL, cb, 0, 0)
		if hook != 0 {
			defer procUnhookWindowsHookEx.Call(hook)
		}

		var message msg
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&message)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			if message.Message == wmHotKey && m.onHotkey != nil {
				id := int(message.WParam)
				go m.onHotkey(id)
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&message)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&message)))
		}
	}()
}

func isPhoenixForeground() bool {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return false
	}
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if pid == 0 {
		return false
	}
	hProc, _, _ := procOpenProcess.Call(processQueryLimitedInformation, 0, uintptr(pid))
	if hProc == 0 {
		return false
	}
	defer procCloseHandle.Call(hProc)

	buf := make([]uint16, 512)
	size := uint32(len(buf))
	r, _, _ := procQueryFullProcessImageW.Call(hProc, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r == 0 {
		return false
	}
	exe := strings.ToLower(filepath.Base(syscall.UTF16ToString(buf[:size])))
	return strings.Contains(exe, "discord") || strings.Contains(exe, "phoenix")
}

// ShowToast displays a native Windows Toast notification without blocking the caller.
func (m *Manager) ShowToast(title, body string) {
	m.toastMu.Lock()
	if time.Since(m.lastToast) < 1200*time.Millisecond {
		m.toastMu.Unlock()
		return
	}
	m.lastToast = time.Now()
	m.toastMu.Unlock()

	go func() {
		// Sanitize strings for XML and pass via environment variables (zero shell injection risk)
		safeTitle := xmlEscape(truncate(title, 90))
		safeBody := xmlEscape(truncate(body, 200))

		script := `
[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] | Out-Null
[Windows.Data.Xml.Dom.XmlDocument, Windows.Data.Xml.Dom.XmlDocument, ContentType = WindowsRuntime] | Out-Null
$xml = New-Object Windows.Data.Xml.Dom.XmlDocument
$xml.LoadXml("<toast><visual><binding template='ToastGeneric'><text>$($env:FP_TOAST_TITLE)</text><text>$($env:FP_TOAST_BODY)</text></binding></visual></toast>")
$toast = [Windows.UI.Notifications.ToastNotification]::new($xml)
[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier("FoundPhoenix").Show($toast)
`
		cmd := exec.Command("powershell", "-NoProfile", "-WindowStyle", "Hidden", "-Command", script)
		cmd.Env = append(os.Environ(), "FP_TOAST_TITLE="+safeTitle, "FP_TOAST_BODY="+safeBody)
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = cmd.Run()
	}()
}

func OpenURL(u string) {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	_ = cmd.Start()
}

// LaunchPhoenix starts DiscordDevelopment.exe wired directly to FoundPhoenix's local proxy.
func LaunchPhoenix(exePath string, proxyPort int, certBundlePath string, restartIfRunning bool) error {
	if _, err := os.Stat(exePath); err != nil {
		return fmt.Errorf("Phoenix executable not found at %s", exePath)
	}

	if restartIfRunning {
		killCmd := exec.Command("taskkill", "/F", "/T", "/IM", filepath.Base(exePath))
		killCmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = killCmd.Run()
		time.Sleep(1200 * time.Millisecond)
	}

	proxyURL := fmt.Sprintf("http://127.0.0.1:%d", proxyPort)
	cmd := exec.Command(exePath)
	cmd.Dir = filepath.Dir(exePath)

	env := make([]string, 0, len(os.Environ())+12)
	for _, kv := range os.Environ() {
		upper := strings.ToUpper(kv)
		if strings.HasPrefix(upper, "HTTP_PROXY=") ||
			strings.HasPrefix(upper, "HTTPS_PROXY=") ||
			strings.HasPrefix(upper, "ALL_PROXY=") ||
			strings.HasPrefix(upper, "NO_PROXY=") ||
			strings.HasPrefix(upper, "SSL_CERT_FILE=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"HTTP_PROXY="+proxyURL,
		"http_proxy="+proxyURL,
		"HTTPS_PROXY="+proxyURL,
		"https_proxy="+proxyURL,
		"ALL_PROXY="+proxyURL,
		"all_proxy="+proxyURL,
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
	)
	if certBundlePath != "" {
		env = append(env, "SSL_CERT_FILE="+certBundlePath)
	}
	cmd.Env = env
	return cmd.Start()
}

func IsPhoenixRunning(exePath string) bool {
	base := filepath.Base(exePath)
	cmd := exec.Command("tasklist", "/FI", "IMAGENAME eq "+base, "/NH")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToLower(string(out)), strings.ToLower(base))
}

func xmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")
	return r.Replace(s)
}

func truncate(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-3]) + "..."
}
