//go:build windows

package main

import (
	_ "embed"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"fyne.io/systray"
	webview2 "github.com/jchv/go-webview2"
	"golang.org/x/sys/windows/registry"
)

// The native Windows experience: a tray icon owned by the background agent, and
// a real app window (WebView2, built into Windows 10/11) run as "beam.exe window".

//go:embed installer/beam.ico
var beamICO []byte

var (
	user32                  = syscall.NewLazyDLL("user32.dll")
	procFindWindowW         = user32.NewProc("FindWindowW")
	procShowWindow          = user32.NewProc("ShowWindow")
	procIsIconic            = user32.NewProc("IsIconic")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
	procLoadImageW          = user32.NewProc("LoadImageW")
	procSendMessageW        = user32.NewProc("SendMessageW")
	procPostMessageW        = user32.NewProc("PostMessageW")
	procGetDpiForSystem     = user32.NewProc("GetDpiForSystem")
	procSetDpiAwarenessCtx  = user32.NewProc("SetProcessDpiAwarenessContext")
	shell32                 = syscall.NewLazyDLL("shell32.dll")
	procSetAppID            = shell32.NewProc("SetCurrentProcessExplicitAppUserModelID")
)

// The title bar shows the installed version. findBeamWindow looks for this exact title.
const windowTitle = "Beam " + version

func findBeamWindow() uintptr {
	cls, _ := syscall.UTF16PtrFromString("webview")
	title, _ := syscall.UTF16PtrFromString(windowTitle)
	h, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(title)))
	return h
}

func bringToFront(hwnd uintptr) {
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		procShowWindow.Call(hwnd, 9) // SW_RESTORE
	} else {
		procShowWindow.Call(hwnd, 5) // SW_SHOW
	}
	procSetForegroundWindow.Call(hwnd)
}

// openUI shows the Beam window, starting it if needed.
func openUI() {
	if os.Getenv("BEAM_NO_WINDOW") != "" {
		openURL(uiURL())
		return
	}
	if h := findBeamWindow(); h != 0 {
		bringToFront(h)
		return
	}
	c := exec.Command(selfPath(), "window")
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x00000008 | 0x00000200} // DETACHED_PROCESS | NEW_PROCESS_GROUP
	if err := c.Start(); err != nil {
		openURL(uiURL())
		return
	}
	c.Process.Release()
}

func closeUI() {
	if h := findBeamWindow(); h != 0 {
		procPostMessageW.Call(h, 0x0010, 0, 0) // WM_CLOSE
	}
}

func lightTheme() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("AppsUseLightTheme")
	return err == nil && v == 1
}

// iconFile returns a .ico path for the window: beam.ico next to the exe, or a copy of the embedded one.
func iconFile() string {
	p := filepath.Join(filepath.Dir(selfPath()), "beam.ico")
	if exists(p) {
		return p
	}
	p = filepath.Join(homeDir(), "beam.ico")
	if !exists(p) {
		os.MkdirAll(homeDir(), 0700)
		os.WriteFile(p, beamICO, 0644)
	}
	return p
}

func setWindowIcon(hwnd uintptr, dpi uint) {
	path, _ := syscall.UTF16PtrFromString(iconFile())
	for _, v := range []struct {
		which uintptr
		size  uint
	}{{1, 32}, {0, 16}} { // ICON_BIG, ICON_SMALL
		sz := uintptr(v.size * dpi / 96)
		h, _, _ := procLoadImageW.Call(0, uintptr(unsafe.Pointer(path)), 1 /*IMAGE_ICON*/, sz, sz, 0x10 /*LR_LOADFROMFILE*/)
		if h != 0 {
			procSendMessageW.Call(hwnd, 0x0080 /*WM_SETICON*/, v.which, h)
		}
	}
}

// runWindow runs the native window until it is closed.
func runWindow() error {
	if h := findBeamWindow(); h != 0 {
		bringToFront(h)
		return nil
	}
	runtime.LockOSThread()
	if procSetDpiAwarenessCtx.Find() == nil {
		procSetDpiAwarenessCtx.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
	}
	dpi := uint(96)
	if procGetDpiForSystem.Find() == nil {
		if d, _, _ := procGetDpiForSystem.Call(); d > 0 {
			dpi = uint(d)
		}
	}
	if id, err := syscall.UTF16PtrFromString("Beam.App"); err == nil {
		procSetAppID.Call(uintptr(unsafe.Pointer(id)))
	}
	if lightTheme() {
		os.Setenv("WEBVIEW2_DEFAULT_BACKGROUND_COLOR", "FFF4F5F8")
	} else {
		os.Setenv("WEBVIEW2_DEFAULT_BACKGROUND_COLOR", "FF0D0F14")
	}
	scale := func(v uint) uint { return v * dpi / 96 }
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		AutoFocus: true,
		DataPath:  filepath.Join(os.Getenv("LOCALAPPDATA"), "Beam", "WebView2"),
		WindowOptions: webview2.WindowOptions{
			Title: windowTitle, Width: scale(1000), Height: scale(760), Center: true,
		},
	})
	if w == nil {
		// WebView2 runtime missing (very old Windows 10): use the browser instead.
		log.Printf("window: WebView2 is not available, opening the browser")
		openURL(uiURL())
		return nil
	}
	defer w.Destroy()
	setWindowIcon(uintptr(w.Window()), dpi)
	w.SetSize(int(scale(560)), int(scale(460)), webview2.HintMin)
	w.Navigate(uiURL())
	w.Run()
	return nil
}

// ---- tray icon (runs inside the agent) ----

func (a *Agent) trayStatus() (string, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	online, pending := 0, 0
	for _, p := range a.peers {
		if p.Paired && p.online() {
			online++
		}
	}
	for _, pi := range a.pairIn {
		if pi.State == "pending" {
			pending++
		}
	}
	switch {
	case pending > 0:
		return "Pairing request waiting", pending
	case online == 1:
		return "1 computer online", 0
	case online > 1:
		return fmt.Sprintf("%d computers online", online), 0
	}
	return "No other computer online", 0
}

func runTray(a *Agent) {
	runtime.LockOSThread()
	systray.Run(func() {
		systray.SetIcon(beamICO)
		systray.SetTooltip(windowTitle)
		systray.SetOnTapped(openUI)
		mOpen := systray.AddMenuItem("Open Beam", "Show the Beam window")
		mRecv := systray.AddMenuItem("Received files", "Open the folder with files you received")
		mClip := systray.AddMenuItem("Send clipboard text", "Send the text or link you copied to your other computer")
		systray.AddSeparator()
		mStatus := systray.AddMenuItem("Starting…", "")
		mStatus.Disable()
		mVer := systray.AddMenuItem("Version "+version, "")
		mVer.Disable()
		systray.AddSeparator()
		mQuit := systray.AddMenuItem("Quit Beam", "Stop Beam until you log in again")
		go func() {
			tk := time.NewTicker(2 * time.Second)
			defer tk.Stop()
			last := ""
			for {
				if s, _ := a.trayStatus(); s != last {
					last = s
					mStatus.SetTitle(s)
					systray.SetTooltip(windowTitle + ": " + s)
				}
				select {
				case <-mOpen.ClickedCh:
					openUI()
				case <-mClip.ClickedCh:
					go a.sendClipboard()
				case <-mRecv.ClickedCh:
					d := a.downloadDir()
					os.MkdirAll(d, 0755)
					openFolder(d)
				case <-mQuit.ClickedCh:
					closeUI()
					a.quitOnce.Do(func() { close(a.quit) })
					systray.Quit()
					return
				case <-a.quit:
					systray.Quit()
					return
				case <-tk.C:
				}
			}
		}()
	}, nil)
}

// ---- platform hooks ----

func platformStart(a *Agent) {
	if os.Getenv("BEAM_NO_INTEGRATION") != "" {
		return
	}
	go runTray(a)
	go a.firewallWatch()
}

func (a *Agent) onPairRequest() {
	if os.Getenv("BEAM_NO_INTEGRATION") == "" {
		openUI()
	}
}
