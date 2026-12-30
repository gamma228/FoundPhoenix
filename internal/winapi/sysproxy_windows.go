//go:build windows

package winapi

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows/registry"
)

const (
	internetSettingsKeyPath       = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`
	internetOptionRefresh         = 37
	internetOptionSettingsChanged = 39
)

var (
	wininet                  = syscall.NewLazyDLL("wininet.dll")
	procInternetSetOptionW   = wininet.NewProc("InternetSetOptionW")
	procSetConsoleCtrlHandle = kernel32.NewProc("SetConsoleCtrlHandler")
)

type SysProxyInfo struct {
	AutoConfigURL string `json:"auto_config_url"`
	ProxyEnable   bool   `json:"proxy_enable"`
	ProxyServer   string `json:"proxy_server"`
}

type savedOrigPAC struct {
	HadAutoConfig bool   `json:"had_auto_config"`
	AutoConfigURL string `json:"auto_config_url"`
}

type PACChainStatus struct {
	Active         bool   `json:"active"`
	FoundPhoenixPAC string `json:"foundphoenix_pac"`
	OriginalPAC    string `json:"original_pac"`
	CurrentPAC     string `json:"current_pac"`
	ProxyEnable    bool   `json:"proxy_enable"`
	ProxyServer    string `json:"proxy_server"`
	Conflict       bool   `json:"conflict"`
	ConflictReason string `json:"conflict_reason,omitempty"`
}

type PACChainManager struct {
	mu           sync.Mutex
	stateFile    string
	proxyPort    int
	dashPort     int
	pacURL       string
	active       bool
	origPACURL   string
	hadOrigPAC   bool
	cachedOrigJS string
	cachedAt     time.Time
	httpCli      *http.Client
}

func NewPACChainManager(dataDir string, proxyPort, dashPort int) *PACChainManager {
	m := &PACChainManager{
		stateFile: filepath.Join(dataDir, "orig_pac.json"),
		proxyPort: proxyPort,
		dashPort:  dashPort,
		pacURL:    fmt.Sprintf("http://127.0.0.1:%d/proxy.pac", dashPort),
		httpCli: &http.Client{
			Timeout: 2 * time.Second,
			Transport: &http.Transport{
				Proxy: nil, // Never loop through system proxy when fetching upstream PAC!
			},
		},
	}
	m.loadSavedOrigLocked()
	return m
}

func GetSystemProxy() SysProxyInfo {
	var info SysProxyInfo
	k, err := registry.OpenKey(registry.CURRENT_USER, internetSettingsKeyPath, registry.QUERY_VALUE)
	if err != nil {
		return info
	}
	defer k.Close()

	if v, _, err := k.GetStringValue("AutoConfigURL"); err == nil {
		info.AutoConfigURL = strings.TrimSpace(v)
	}
	if v, _, err := k.GetIntegerValue("ProxyEnable"); err == nil && v != 0 {
		info.ProxyEnable = true
	}
	if v, _, err := k.GetStringValue("ProxyServer"); err == nil {
		info.ProxyServer = strings.TrimSpace(v)
	}
	return info
}

func setAutoConfigURL(val string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, internetSettingsKeyPath, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	if val == "" {
		err = k.DeleteValue("AutoConfigURL")
		if err != nil && err != registry.ErrNotExist {
			return err
		}
	} else {
		if err := k.SetStringValue("AutoConfigURL", val); err != nil {
			return err
		}
	}
	notifyWinInetChanged()
	return nil
}

func notifyWinInetChanged() {
	_, _, _ = procInternetSetOptionW.Call(0, internetOptionSettingsChanged, 0, 0)
	_, _, _ = procInternetSetOptionW.Call(0, internetOptionRefresh, 0, 0)
}

func (m *PACChainManager) isOwnPAC(u string) bool {
	lu := strings.ToLower(strings.TrimSpace(u))
	return lu == strings.ToLower(m.pacURL) || (strings.HasPrefix(lu, "http://127.0.0.1:") && strings.HasSuffix(lu, "/proxy.pac"))
}

func (m *PACChainManager) loadSavedOrigLocked() {
	b, err := os.ReadFile(m.stateFile)
	if err != nil {
		return
	}
	var s savedOrigPAC
	if err := json.Unmarshal(b, &s); err == nil {
		m.hadOrigPAC = s.HadAutoConfig
		m.origPACURL = s.AutoConfigURL
	}
}

func (m *PACChainManager) saveOrigLocked() {
	b, err := json.MarshalIndent(savedOrigPAC{
		HadAutoConfig: m.hadOrigPAC,
		AutoConfigURL: m.origPACURL,
	}, "", "  ")
	if err == nil {
		_ = os.WriteFile(m.stateFile, b, 0644)
	}
}

// SyncIfNeeded detects if Windows has an external AutoConfigURL (such as Nebula/VPN split-tunnel PAC)
// that overrides Discord Phoenix's HTTPS_PROXY, and transparently chains it through FoundPhoenix's /proxy.pac.
func (m *PACChainManager) SyncIfNeeded() (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	sys := GetSystemProxy()
	cur := sys.AutoConfigURL

	// Already pointing to FoundPhoenix's PAC
	if cur != "" && m.isOwnPAC(cur) {
		m.active = true
		return true, nil
	}

	// No external AutoConfigURL and no manual proxy -> HTTPS_PROXY works natively without touching registry!
	if cur == "" && !sys.ProxyEnable {
		return false, nil
	}

	// External PAC (or manual proxy) detected: chain it so Phoenix routes discord.com/*.discord.gg via FoundPhoenix
	// while every other domain keeps using the original PAC/proxy untouched.
	m.hadOrigPAC = cur != ""
	m.origPACURL = cur
	m.cachedOrigJS = ""
	m.cachedAt = time.Time{}
	m.saveOrigLocked()

	if err := setAutoConfigURL(m.pacURL); err != nil {
		return false, err
	}
	m.active = true
	log.Printf("[SysProxy] Chained Windows PAC -> %s (original AutoConfigURL=%q, manualProxy=%v:%q)",
		m.pacURL, cur, sys.ProxyEnable, sys.ProxyServer)
	return true, nil
}

// ForceChain explicitly activates PAC chaining even if no external PAC was set.
func (m *PACChainManager) ForceChain() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	sys := GetSystemProxy()
	if !m.isOwnPAC(sys.AutoConfigURL) {
		m.hadOrigPAC = sys.AutoConfigURL != ""
		m.origPACURL = sys.AutoConfigURL
		m.cachedOrigJS = ""
		m.cachedAt = time.Time{}
		m.saveOrigLocked()
	}
	if err := setAutoConfigURL(m.pacURL); err != nil {
		return err
	}
	m.active = true
	log.Printf("[SysProxy] Enabled PAC chaining -> %s (original=%q)", m.pacURL, m.origPACURL)
	return nil
}

// Restore restores Windows's original AutoConfigURL (e.g. Nebula PAC) and removes saved state.
func (m *PACChainManager) Restore() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.loadSavedOrigLocked()
	sys := GetSystemProxy()

	// Only touch registry if we actually activated chaining OR AutoConfigURL currently points to us
	if !m.active && !m.isOwnPAC(sys.AutoConfigURL) {
		_ = os.Remove(m.stateFile)
		return nil
	}

	// If another app already changed AutoConfigURL away from us, don't clobber their new setting
	if !m.isOwnPAC(sys.AutoConfigURL) && sys.AutoConfigURL != "" {
		m.active = false
		_ = os.Remove(m.stateFile)
		return nil
	}

	restoreVal := ""
	if m.hadOrigPAC && !m.isOwnPAC(m.origPACURL) {
		restoreVal = m.origPACURL
	}
	if err := setAutoConfigURL(restoreVal); err != nil {
		return err
	}
	m.active = false
	_ = os.Remove(m.stateFile)
	log.Printf("[SysProxy] Restored original Windows AutoConfigURL: %q", restoreVal)
	return nil
}

func (m *PACChainManager) Status() PACChainStatus {
	m.mu.Lock()
	defer m.mu.Unlock()

	sys := GetSystemProxy()
	isMine := m.isOwnPAC(sys.AutoConfigURL)
	st := PACChainStatus{
		Active:          isMine,
		FoundPhoenixPAC: m.pacURL,
		OriginalPAC:     m.origPACURL,
		CurrentPAC:      sys.AutoConfigURL,
		ProxyEnable:     sys.ProxyEnable,
		ProxyServer:     sys.ProxyServer,
	}
	if !isMine && sys.AutoConfigURL != "" {
		st.Conflict = true
		st.ConflictReason = fmt.Sprintf("Системный PAC (%s) перебивает HTTPS_PROXY у Discord Phoenix", sys.AutoConfigURL)
	} else if !isMine && sys.ProxyEnable && sys.ProxyServer != "" {
		st.Conflict = true
		st.ConflictReason = fmt.Sprintf("Системный прокси (%s) перебивает HTTPS_PROXY у Discord Phoenix", sys.ProxyServer)
	}
	return st
}

// FetchOriginalPAC fetches the upstream PAC script (e.g. Nebula) with a short cache & Proxy:nil transport.
func (m *PACChainManager) fetchOriginalPACLocked() string {
	orig := m.origPACURL
	if orig == "" || m.isOwnPAC(orig) {
		return ""
	}
	if m.cachedOrigJS != "" && time.Since(m.cachedAt) < 30*time.Second {
		return m.cachedOrigJS
	}
	resp, err := m.httpCli.Get(orig)
	if err == nil && resp != nil {
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			if body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024)); err == nil && len(body) > 0 {
				m.cachedOrigJS = string(body)
				m.cachedAt = time.Now()
				return m.cachedOrigJS
			}
		}
	}
	return m.cachedOrigJS
}

// ServePACScript generates an ES3/WinHTTP-compatible PAC script that routes ONLY discord.com & *.discord.gg
// through FoundPhoenix's local proxy and delegates everything else to the original system PAC (or manual proxy/DIRECT).
func (m *PACChainManager) ServePACScript() string {
	m.mu.Lock()
	origJS := m.fetchOriginalPACLocked()
	proxyPort := m.proxyPort
	sys := GetSystemProxy()
	manualFallback := ""
	if origJS == "" && sys.ProxyEnable && sys.ProxyServer != "" {
		manualFallback = sys.ProxyServer
	}
	m.mu.Unlock()

	return BuildChainedPACScript(proxyPort, origJS, manualFallback)
}

// BuildChainedPACScript produces a strict ES3 JScript-safe PAC file (compatible with Windows WinHttpGetProxyForUrl).
func BuildChainedPACScript(proxyPort int, origPACJS string, manualProxyFallback string) string {
	var fallbackBody string
	if strings.TrimSpace(origPACJS) != "" {
		// Wrap the original PAC inside an inner function scope so its FindProxyForURL does not collide.
		fallbackBody = fmt.Sprintf(`  try {
    return (function() {
%s
      if (typeof FindProxyForURL === "function") {
        return FindProxyForURL(url, host);
      }
      return "DIRECT";
    })();
  } catch (e) {
    return "DIRECT";
  }`, origPACJS)
	} else if strings.TrimSpace(manualProxyFallback) != "" {
		clean := strings.ReplaceAll(strings.TrimSpace(manualProxyFallback), `"`, "")
		fallbackBody = fmt.Sprintf(`  return "PROXY %s; DIRECT";`, clean)
	} else {
		fallbackBody = `  return "DIRECT";`
	}

	return fmt.Sprintf(`// FoundPhoenix Chained PAC (ES3 / WinHTTP compatible)
function __fpIsDiscordHost(h) {
  if (h === "discord.com" || h === "canary.discord.com" || h === "ptb.discord.com" || h === "gateway.discord.gg") {
    return true;
  }
  if (dnsDomainIs(h, ".discord.com") || dnsDomainIs(h, ".discord.gg")) {
    return true;
  }
  return false;
}

function __fpOrigFindProxyForURL(url, host) {
%s
}

function FindProxyForURL(url, host) {
  if (!host) return "DIRECT";
  var h = ("" + host).toLowerCase();
  if (__fpIsDiscordHost(h)) {
    return "PROXY 127.0.0.1:%d; DIRECT";
  }
  return __fpOrigFindProxyForURL(url, host);
}
`, fallbackBody, proxyPort)
}

// RegisterConsoleCloseHandler ensures cleanup (such as restoring Windows AutoConfigURL)
// executes synchronously even when the user closes the console window via the X button.
func RegisterConsoleCloseHandler(onClose func()) {
	if onClose == nil {
		return
	}
	var once sync.Once
	cb := syscall.NewCallback(func(ctrlType uint32) uintptr {
		once.Do(onClose)
		return 0 // Allow default handler to terminate cleanly after cleanup
	})
	_, _, _ = procSetConsoleCtrlHandle.Call(cb, 1)
}
