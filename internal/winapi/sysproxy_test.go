//go:build windows

package winapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func TestBuildChainedPACScriptES3AndWinHTTP(t *testing.T) {
	nebulaPAC := `// Nebula sample PAC
function FindProxyForURL(url, host) {
  host = host.toLowerCase();
  if (host === "chatgpt.com" || dnsDomainIs(host, ".chatgpt.com")) {
    return "PROXY 127.0.0.1:10808; DIRECT";
  }
  return "DIRECT";
}
`
	pac := BuildChainedPACScript(48921, nebulaPAC, "")

	// Ensure zero ES6-only constructs in our wrapper that break WinHTTP legacy JScript
	if strings.Contains(pac, ".endsWith(") || strings.Contains(pac, "=>") {
		t.Fatalf("PAC script contains ES6 syntax unsupported by WinHTTP JScript:\n%s", pac)
	}
	if !strings.Contains(pac, "PROXY 127.0.0.1:48921; DIRECT") {
		t.Fatalf("PAC script missing FoundPhoenix proxy directive")
	}

	// Serve the generated PAC over localhost and actually evaluate it with REAL Windows WinHttpGetProxyForUrl!
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig")
		_, _ = w.Write([]byte(pac))
	}))
	defer srv.Close()

	checkURL := func(targetURL, wantSubstr string) {
		t.Helper()
		got, err := evalWinHTTPPAC(srv.URL+"/proxy.pac", targetURL)
		if err != nil {
			t.Fatalf("WinHttpGetProxyForUrl(%s) error: %v", targetURL, err)
		}
		if !strings.Contains(got, wantSubstr) {
			t.Fatalf("WinHttpGetProxyForUrl(%s) = %q, want substring %q", targetURL, got, wantSubstr)
		}
	}

	checkURL("https://discord.com/api/v9/users/@me", "127.0.0.1:48921")
	checkURL("https://gateway.discord.gg/?encoding=json&v=9", "127.0.0.1:48921")
	checkURL("https://gateway-us-east1-d.discord.gg/", "127.0.0.1:48921")
	checkURL("https://chatgpt.com/", "127.0.0.1:10808")
	checkURL("https://example.com/", "DIRECT")
}

type winhttpAutoProxyOptions struct {
	dwFlags                uint32
	dwAutoDetectFlags      uint32
	lpszAutoConfigUrl      *uint16
	lpvReserved            uintptr
	dwReserved             uint32
	fAutoLogonIfChallenged int32
}

type winhttpProxyInfo struct {
	dwAccessType    uint32
	lpszProxy       *uint16
	lpszProxyBypass *uint16
}

func evalWinHTTPPAC(pacURL, targetURL string) (string, error) {
	winhttp := syscall.NewLazyDLL("winhttp.dll")
	pOpen := winhttp.NewProc("WinHttpOpen")
	pClose := winhttp.NewProc("WinHttpCloseHandle")
	pGetProxy := winhttp.NewProc("WinHttpGetProxyForUrl")
	pGlobalFree := kernel32.NewProc("GlobalFree")

	ua, _ := syscall.UTF16PtrFromString("FoundPhoenixTest/1.0")
	hSess, _, err := pOpen.Call(uintptr(unsafe.Pointer(ua)), 1, 0, 0, 0)
	if hSess == 0 {
		return "", err
	}
	defer pClose.Call(hSess)

	pacPtr, _ := syscall.UTF16PtrFromString(pacURL)
	urlPtr, _ := syscall.UTF16PtrFromString(targetURL)
	opts := winhttpAutoProxyOptions{
		dwFlags:           0x00000002, // WINHTTP_AUTOPROXY_CONFIG_URL
		lpszAutoConfigUrl: pacPtr,
	}
	var info winhttpProxyInfo
	r, _, callErr := pGetProxy.Call(
		hSess,
		uintptr(unsafe.Pointer(urlPtr)),
		uintptr(unsafe.Pointer(&opts)),
		uintptr(unsafe.Pointer(&info)),
	)
	if r == 0 {
		return "", callErr
	}
	if info.lpszProxy != nil {
		defer pGlobalFree.Call(uintptr(unsafe.Pointer(info.lpszProxy)))
	}
	if info.lpszProxyBypass != nil {
		defer pGlobalFree.Call(uintptr(unsafe.Pointer(info.lpszProxyBypass)))
	}
	if info.dwAccessType == 1 || info.lpszProxy == nil {
		return "DIRECT", nil
	}
	return syscall.UTF16ToString((*[4096]uint16)(unsafe.Pointer(info.lpszProxy))[:]), nil
}
