//go:build windows

package winapi

import (
	"log"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

var (
	gdi32 = syscall.NewLazyDLL("gdi32.dll")

	procRegisterClassExW        = user32.NewProc("RegisterClassExW")
	procCreateWindowExW         = user32.NewProc("CreateWindowExW")
	procDefWindowProcW          = user32.NewProc("DefWindowProcW")
	procShowWindow              = user32.NewProc("ShowWindow")
	procSetWindowPos            = user32.NewProc("SetWindowPos")
	procSetForegroundWindow     = user32.NewProc("SetForegroundWindow")
	procGetWindowRect           = user32.NewProc("GetWindowRect")
	procGetSystemMetrics        = user32.NewProc("GetSystemMetrics")
	procInvalidateRect          = user32.NewProc("InvalidateRect")
	procBeginPaint              = user32.NewProc("BeginPaint")
	procEndPaint                = user32.NewProc("EndPaint")
	procPostMessageW            = user32.NewProc("PostMessageW")
	procSetWindowRgn            = user32.NewProc("SetWindowRgn")
	procTrackMouseEvent         = user32.NewProc("TrackMouseEvent")
	procDrawTextW               = user32.NewProc("DrawTextW")
	procLoadCursorW             = user32.NewProc("LoadCursorW")
	procSetProcessDpiAwarenessC = user32.NewProc("SetProcessDpiAwarenessContext")
	procGetModuleHandleW        = kernel32.NewProc("GetModuleHandleW")

	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatibleBitmap = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
	procBitBlt                 = gdi32.NewProc("BitBlt")
	procCreateSolidBrush       = gdi32.NewProc("CreateSolidBrush")
	procCreatePen              = gdi32.NewProc("CreatePen")
	procRoundRect              = gdi32.NewProc("RoundRect")
	procEllipse                = gdi32.NewProc("Ellipse")
	procCreateRoundRectRgn     = gdi32.NewProc("CreateRoundRectRgn")
	procSetBkMode              = gdi32.NewProc("SetBkMode")
	procSetTextColor           = gdi32.NewProc("SetTextColor")
	procCreateFontW            = gdi32.NewProc("CreateFontW")
)

const (
	wsPopup = 0x80000000

	wsExTopmost    = 0x00000008
	wsExToolWindow = 0x00000080

	swHide        = 0
	swShow        = 5
	swpShowWindow = 0x0040
	hwndTopmost   = ^uintptr(0)

	wmDestroy    = 0x0002
	wmActivate   = 0x0006
	wmPaint      = 0x000F
	wmEraseBkgnd = 0x0014
	wmMouseMove  = 0x0200
	wmLButtonDown = 0x0201
	wmMouseLeave = 0x02A3
	wmAppRefresh = 0x8001
	wmAppToggle  = 0x8002

	waInactive = 0
	tmeLeave   = 0x00000002

	vkEscape = 0x1B
	vkReturn = 0x0D
	vkUp     = 0x26
	vkDown   = 0x28

	idcHand     = 32649
	srccopy     = 0x00CC0020
	psSolid     = 0
	transparent = 1

	dtLeft       = 0x00000000
	dtCenter     = 0x00000001
	dtVCenter    = 0x00000004
	dtSingleLine = 0x00000020

	smCxScreen = 0
	smCyScreen = 1

	palWidth   = int32(386)
	palHeaderH = int32(48)
	palRowH    = int32(36)
	palFooterH = int32(28)
)

type rect struct {
	Left, Top, Right, Bottom int32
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

type paintStruct struct {
	Hdc         uintptr
	FErase      int32
	RcPaint     rect
	FRestore    int32
	FIncUpdate  int32
	RgbReserved [32]byte
}

type trackMouseEventStruct struct {
	CbSize      uint32
	DwFlags     uint32
	HwndTrack   uintptr
	DwHoverTime uint32
}

// PaletteItem is a single toggle or action row inside the Alt+P Command Palette.
type PaletteItem struct {
	ID          string
	Title       string
	Subtitle    string
	HotkeyHint  string
	ActiveColor uint32
	IsToggle    bool
	IsActive    func() bool
	OnTrigger   func()
}

type PaletteManager struct {
	items []PaletteItem

	mu          sync.Mutex
	hwnd        uintptr
	height      int32
	visible     bool
	selectedIdx int
	tracking    bool

	fontTitle uintptr
	fontRow   uintptr
	fontSmall uintptr
}

func rgb(r, g, b uint8) uint32 {
	return uint32(r) | (uint32(g) << 8) | (uint32(b) << 16)
}

func EnablePerMonitorDPI() {
	ctx := ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2
	_, _, _ = procSetProcessDpiAwarenessC.Call(ctx)
}

func NewPaletteManager(items []PaletteItem) *PaletteManager {
	h := palHeaderH + int32(len(items))*palRowH + palFooterH + 12
	return &PaletteManager{
		items:       items,
		height:      h,
		selectedIdx: 0,
	}
}

func (pm *PaletteManager) Start() {
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hInst, _, _ := procGetModuleHandleW.Call(0)
		className, _ := syscall.UTF16PtrFromString("FoundPhoenixCommandPalette")
		cursor, _, _ := procLoadCursorW.Call(0, idcHand)

		faceName, _ := syscall.UTF16PtrFromString("Segoe UI")
		pm.fontTitle, _, _ = procCreateFontW.Call(uintptr(^uint32(16)+1), 0, 0, 0, 700, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(faceName)))
		pm.fontRow, _, _ = procCreateFontW.Call(uintptr(^uint32(14)+1), 0, 0, 0, 600, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(faceName)))
		pm.fontSmall, _, _ = procCreateFontW.Call(uintptr(^uint32(11)+1), 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(faceName)))

		wndProc := syscall.NewCallback(pm.wndProc)
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			LpfnWndProc:   wndProc,
			HInstance:     hInst,
			HCursor:       cursor,
			LpszClassName: className,
		}
		atom, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 {
			log.Printf("[Palette] RegisterClassExW failed: %v", err)
			return
		}

		tPtr, _ := syscall.UTF16PtrFromString("FoundPhoenix Command Palette")
		exStyle := uintptr(wsExTopmost | wsExToolWindow)
		hwnd, _, _ := procCreateWindowExW.Call(
			exStyle,
			uintptr(unsafe.Pointer(className)),
			uintptr(unsafe.Pointer(tPtr)),
			wsPopup,
			0, 0, uintptr(palWidth), uintptr(pm.height),
			0, 0, hInst, 0,
		)
		if hwnd == 0 {
			log.Printf("[Palette] CreateWindowExW failed")
			return
		}

		rgn, _, _ := procCreateRoundRectRgn.Call(0, 0, uintptr(palWidth+1), uintptr(pm.height+1), 16, 16)
		if rgn != 0 {
			procSetWindowRgn.Call(hwnd, rgn, 1)
		}

		pm.mu.Lock()
		pm.hwnd = hwnd
		pm.mu.Unlock()

		var m msg
		for {
			ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(ret) <= 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
	}()
}

// Toggle opens the Command Palette centered over the foreground window (or hides it if open).
func (pm *PaletteManager) Toggle() {
	pm.mu.Lock()
	h := pm.hwnd
	pm.mu.Unlock()
	if h != 0 {
		procPostMessageW.Call(h, wmAppToggle, 0, 0)
	}
}

func (pm *PaletteManager) Refresh() {
	pm.mu.Lock()
	h := pm.hwnd
	pm.mu.Unlock()
	if h != 0 {
		procPostMessageW.Call(h, wmAppRefresh, 0, 0)
	}
}

func (pm *PaletteManager) showCentered(hwnd uintptr) {
	// Center over currently focused window (e.g. Discord Phoenix), fallback to primary screen
	var cx, cy int32
	fg, _, _ := procGetForegroundWindow.Call()
	var r rect
	if fg != 0 && fg != hwnd {
		if ok, _, _ := procGetWindowRect.Call(fg, uintptr(unsafe.Pointer(&r))); ok != 0 && (r.Right-r.Left) > 300 {
			cx = (r.Left + r.Right) / 2
			cy = (r.Top + r.Bottom) / 2
		}
	}
	if cx == 0 && cy == 0 {
		sw, _, _ := procGetSystemMetrics.Call(smCxScreen)
		sh, _, _ := procGetSystemMetrics.Call(smCyScreen)
		cx = int32(sw) / 2
		cy = int32(sh) / 2
	}
	x := cx - palWidth/2
	y := cy - pm.height/2
	if x < 10 {
		x = 10
	}
	if y < 10 {
		y = 10
	}

	pm.visible = true
	pm.selectedIdx = 0
	procSetWindowPos.Call(hwnd, hwndTopmost, uintptr(x), uintptr(y), uintptr(palWidth), uintptr(pm.height), swpShowWindow)
	procShowWindow.Call(hwnd, swShow)
	procSetForegroundWindow.Call(hwnd)
	procInvalidateRect.Call(hwnd, 0, 0)
}

func (pm *PaletteManager) hide(hwnd uintptr) {
	if pm.visible {
		pm.visible = false
		procShowWindow.Call(hwnd, swHide)
	}
}

func (pm *PaletteManager) triggerSelected(hwnd uintptr) {
	if pm.selectedIdx < 0 || pm.selectedIdx >= len(pm.items) {
		return
	}
	item := pm.items[pm.selectedIdx]
	if item.OnTrigger != nil {
		go func() {
			item.OnTrigger()
			pm.Refresh()
		}()
	}
	if !item.IsToggle {
		pm.hide(hwnd)
	}
}

func (pm *PaletteManager) rowAtY(y int32) int {
	rel := y - palHeaderH - 4
	if rel < 0 {
		return -1
	}
	idx := int(rel / palRowH)
	if idx < 0 || idx >= len(pm.items) {
		return -1
	}
	return idx
}

func (pm *PaletteManager) wndProc(hwnd uintptr, umsg uint32, wParam, lParam uintptr) uintptr {
	switch umsg {
	case wmEraseBkgnd:
		return 1

	case wmAppToggle:
		if pm.visible {
			pm.hide(hwnd)
		} else {
			pm.showCentered(hwnd)
		}
		return 0

	case wmAppRefresh:
		if pm.visible {
			procInvalidateRect.Call(hwnd, 0, 0)
		}
		return 0

	case wmActivate:
		if (wParam & 0xFFFF) == waInactive {
			pm.hide(hwnd)
		}
		return 0

	case wmKeyDown:
		switch wParam {
		case vkEscape:
			pm.hide(hwnd)
		case vkUp:
			if pm.selectedIdx > 0 {
				pm.selectedIdx--
				procInvalidateRect.Call(hwnd, 0, 0)
			}
		case vkDown:
			if pm.selectedIdx < len(pm.items)-1 {
				pm.selectedIdx++
				procInvalidateRect.Call(hwnd, 0, 0)
			}
		case vkReturn:
			pm.triggerSelected(hwnd)
		}
		return 0

	case wmMouseMove:
		if !pm.tracking {
			tme := trackMouseEventStruct{
				CbSize:    uint32(unsafe.Sizeof(trackMouseEventStruct{})),
				DwFlags:   tmeLeave,
				HwndTrack: hwnd,
			}
			procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
			pm.tracking = true
		}
		y := int32(int16((lParam >> 16) & 0xFFFF))
		idx := pm.rowAtY(y)
		if idx >= 0 && idx != pm.selectedIdx {
			pm.selectedIdx = idx
			procInvalidateRect.Call(hwnd, 0, 0)
		}
		return 0

	case wmMouseLeave:
		pm.tracking = false
		return 0

	case wmLButtonDown:
		y := int32(int16((lParam >> 16) & 0xFFFF))
		idx := pm.rowAtY(y)
		if idx >= 0 {
			pm.selectedIdx = idx
			pm.triggerSelected(hwnd)
		}
		return 0

	case wmPaint:
		pm.paint(hwnd)
		return 0

	case wmDestroy:
		return 0
	}

	ret, _, _ := procDefWindowProcW.Call(hwnd, uintptr(umsg), wParam, lParam)
	return ret
}

func (pm *PaletteManager) paint(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))

	memDC, _, _ := procCreateCompatibleDC.Call(hdc)
	defer procDeleteDC.Call(memDC)
	bmp, _, _ := procCreateCompatibleBitmap.Call(hdc, uintptr(palWidth), uintptr(pm.height))
	defer procDeleteObject.Call(bmp)
	oldBmp, _, _ := procSelectObject.Call(memDC, bmp)
	defer procSelectObject.Call(memDC, oldBmp)

	// Main modal background (#171921) with crisp phoenix-tinted border (#383d4f)
	drawRoundedRect(memDC, 0, 0, palWidth, pm.height, 16, rgb(23, 25, 33), rgb(56, 61, 79))
	// Header accent bar
	drawRoundedRect(memDC, 1, 1, palWidth-1, palHeaderH, 14, rgb(29, 32, 43), rgb(29, 32, 43))

	procSetBkMode.Call(memDC, transparent)

	// Header title
	procSelectObject.Call(memDC, pm.fontTitle)
	procSetTextColor.Call(memDC, uintptr(rgb(255, 130, 75)))
	drawText(memDC, "FoundPhoenix", rect{Left: 16, Top: 8, Right: 180, Bottom: 28}, dtLeft|dtVCenter|dtSingleLine)

	procSelectObject.Call(memDC, pm.fontSmall)
	procSetTextColor.Call(memDC, uintptr(rgb(148, 158, 180)))
	drawText(memDC, "Быстрые плагины • Alt+P / Esc", rect{Left: 16, Top: 27, Right: palWidth - 16, Bottom: 44}, dtLeft|dtVCenter|dtSingleLine)

	// Items
	y := palHeaderH + 4
	for i, item := range pm.items {
		selected := i == pm.selectedIdx
		if selected {
			drawRoundedRect(memDC, 8, y+1, palWidth-8, y+palRowH-1, 8, rgb(42, 46, 60), rgb(64, 70, 90))
		}

		// Title
		procSelectObject.Call(memDC, pm.fontRow)
		if selected {
			procSetTextColor.Call(memDC, uintptr(rgb(255, 255, 255)))
		} else {
			procSetTextColor.Call(memDC, uintptr(rgb(220, 224, 232)))
		}
		drawText(memDC, item.Title, rect{Left: 18, Top: y + 2, Right: palWidth - 95, Bottom: y + 20}, dtLeft|dtVCenter|dtSingleLine)

		// Subtitle
		procSelectObject.Call(memDC, pm.fontSmall)
		procSetTextColor.Call(memDC, uintptr(rgb(138, 147, 168)))
		drawText(memDC, item.Subtitle, rect{Left: 18, Top: y + 19, Right: palWidth - 95, Bottom: y + palRowH - 2}, dtLeft|dtVCenter|dtSingleLine)

		// Right pill: ON/OFF toggle or action badge
		if item.IsToggle {
			on := item.IsActive != nil && item.IsActive()
			pillCol := rgb(48, 52, 66)
			label := "OFF"
			txtCol := rgb(150, 158, 178)
			if on {
				pillCol = item.ActiveColor
				if pillCol == 0 {
					pillCol = ColorBlurple
				}
				label = "ON"
				txtCol = rgb(255, 255, 255)
			}
			drawRoundedRect(memDC, palWidth-62, y+8, palWidth-16, y+palRowH-8, 10, pillCol, pillCol)
			procSelectObject.Call(memDC, pm.fontSmall)
			procSetTextColor.Call(memDC, uintptr(txtCol))
			drawText(memDC, label, rect{Left: palWidth - 62, Top: y + 8, Right: palWidth - 16, Bottom: y + palRowH - 8}, dtCenter|dtVCenter|dtSingleLine)
		} else if item.HotkeyHint != "" {
			drawRoundedRect(memDC, palWidth-82, y+8, palWidth-16, y+palRowH-8, 8, rgb(36, 39, 50), rgb(55, 60, 76))
			procSelectObject.Call(memDC, pm.fontSmall)
			procSetTextColor.Call(memDC, uintptr(rgb(185, 195, 218)))
			drawText(memDC, item.HotkeyHint, rect{Left: palWidth - 82, Top: y + 8, Right: palWidth - 16, Bottom: y + palRowH - 8}, dtCenter|dtVCenter|dtSingleLine)
		}

		y += palRowH
	}

	// Footer hint
	procSelectObject.Call(memDC, pm.fontSmall)
	procSetTextColor.Call(memDC, uintptr(rgb(118, 126, 148)))
	drawText(memDC, "↑↓ выбор • Enter/клик — переключить • В чате: !help", rect{Left: 14, Top: pm.height - palFooterH, Right: palWidth - 14, Bottom: pm.height - 4}, dtCenter|dtVCenter|dtSingleLine)

	procBitBlt.Call(hdc, 0, 0, uintptr(palWidth), uintptr(pm.height), memDC, 0, 0, srccopy)
}

func drawRoundedRect(hdc uintptr, l, t, r, b, rad int32, fillCol, borderCol uint32) {
	br, _, _ := procCreateSolidBrush.Call(uintptr(fillCol))
	pn, _, _ := procCreatePen.Call(psSolid, 1, uintptr(borderCol))
	ob, _, _ := procSelectObject.Call(hdc, br)
	op, _, _ := procSelectObject.Call(hdc, pn)
	procRoundRect.Call(hdc, uintptr(l), uintptr(t), uintptr(r), uintptr(b), uintptr(rad), uintptr(rad))
	procSelectObject.Call(hdc, ob)
	procSelectObject.Call(hdc, op)
	procDeleteObject.Call(br)
	procDeleteObject.Call(pn)
}

func drawText(hdc uintptr, s string, r rect, flags uintptr) {
	u16, _ := syscall.UTF16FromString(s)
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(&u16[0])), uintptr(len(u16)-1), uintptr(unsafe.Pointer(&r)), flags)
}

var (
	ColorBlurple = rgb(88, 101, 242)
	ColorRed     = rgb(218, 55, 60)
	ColorGreen   = rgb(35, 165, 90)
	ColorPhoenix = rgb(235, 100, 45)
)
