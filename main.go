package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"foundphoenix/internal/certs"
	"foundphoenix/internal/commands"
	"foundphoenix/internal/config"
	"foundphoenix/internal/plugins"
	"foundphoenix/internal/proxy"
	"foundphoenix/internal/rpc"
	"foundphoenix/internal/store"
	"foundphoenix/internal/web"
	"foundphoenix/internal/winapi"
)

func main() {
	winapi.EnablePerMonitorDPI()

	noLaunch := flag.Bool("no-launch", false, "Start FoundPhoenix without launching Discord Phoenix")
	noBrowser := flag.Bool("no-browser", false, "Do not automatically open the dashboard in browser")
	installCA := flag.Bool("install-ca", false, "Install FoundPhoenix Root CA into Windows CurrentUser store and exit")
	uninstallCA := flag.Bool("uninstall-ca", false, "Uninstall FoundPhoenix Root CA from Windows CurrentUser store and exit")
	restorePAC := flag.Bool("restore-pac", false, "Restore original Windows AutoConfigURL PAC setting and exit")
	phoenixPath := flag.String("phoenix-path", "", "Override path to DiscordDevelopment.exe")
	flag.Parse()

	exeDir := "."
	if ex, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(ex)
	}
	dataDir := filepath.Join(exeDir, "data")
	_ = os.MkdirAll(dataDir, 0755)
	if lf, err := os.OpenFile(filepath.Join(dataDir, "foundphoenix.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644); err == nil {
		log.SetOutput(io.MultiWriter(os.Stdout, lf))
	}
	cfgPath := filepath.Join(dataDir, "foundphoenix_config.json")

	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Printf("Failed to load config: %v", err)
		time.Sleep(5 * time.Second)
		os.Exit(1)
	}
	if *phoenixPath != "" {
		_ = cfg.Update(func(c *config.Config) { c.PhoenixExePath = *phoenixPath })
	}

	// Single-instance check: if FoundPhoenix is already running, just open the dashboard instead of crashing!
	if !*installCA && !*uninstallCA && !*restorePAC {
		snapCheck := cfg.Snapshot()
		existingURL := fmt.Sprintf("http://127.0.0.1:%d", snapCheck.DashboardPort)
		cli := &http.Client{Timeout: 800 * time.Millisecond, Transport: &http.Transport{Proxy: nil}}
		if resp, err := cli.Get(existingURL + "/api/state"); err == nil {
			_ = resp.Body.Close()
			fmt.Printf("FoundPhoenix уже запущен! Открываю дашборд: %s\n", existingURL)
			if !*noBrowser {
				winapi.OpenURL(existingURL)
			}
			time.Sleep(2 * time.Second)
			return
		}
	}

	ca, err := certs.NewManager(dataDir)
	if err != nil {
		log.Fatalf("Failed to initialize CA manager: %v", err)
	}

	if *installCA {
		if err := ca.InstallInWindowsStore(); err != nil {
			log.Fatalf("CA install failed: %v", err)
		}
		fmt.Println("FoundPhoenix Root CA installed successfully.")
		return
	}
	if *uninstallCA {
		if err := ca.UninstallFromWindowsStore(); err != nil {
			log.Fatalf("CA uninstall failed: %v", err)
		}
		fmt.Println("FoundPhoenix Root CA removed successfully.")
		return
	}

	snap := cfg.Snapshot()
	pacMgr := winapi.NewPACChainManager(dataDir, snap.ProxyPort, snap.DashboardPort)
	if *restorePAC {
		if err := pacMgr.Restore(); err != nil {
			log.Fatalf("Restore PAC failed: %v", err)
		}
		fmt.Println("Original Windows PAC setting restored successfully.")
		return
	}

	st := store.New(dataDir)
	dashURL := fmt.Sprintf("http://127.0.0.1:%d", snap.DashboardPort)

	var winMgr *winapi.Manager
	var paletteMgr *winapi.PaletteManager
	var engine *plugins.Engine
	var cmds *commands.Handler
	var rpcCli *rpc.Client

	notify := func(title, body string) {
		log.Printf("[Toast] %s: %s", title, body)
		if winMgr != nil {
			winMgr.ShowToast(title, body)
		}
	}

	cmds = commands.New(st, dataDir, notify)
	engine = plugins.NewEngine(cfg, st, cmds, notify)
	rpcCli = rpc.New(cfg)

	refreshUI := func() {
		if paletteMgr != nil {
			paletteMgr.Refresh()
		}
		st.Broadcast("config", cfg.Snapshot())
	}

	paletteMgr = winapi.NewPaletteManager([]winapi.PaletteItem{
		{
			ID: "FakeDeafen", Title: "FakeDeafen", Subtitle: "Показать мут/дефен серверу, но слышать всех",
			ActiveColor: winapi.ColorRed, IsToggle: true,
			IsActive: func() bool { return cfg.IsEnabled("FakeDeafen") },
			OnTrigger: func() {
				nv, _ := cfg.TogglePlugin("FakeDeafen")
				engine.ReapplyFakeDeafen()
				notify("FakeDeafen", fmt.Sprintf("Теперь: %v", nv))
				refreshUI()
			},
		},
		{
			ID: "SilentMessageToggle", Title: "SilentMessageToggle", Subtitle: "Отправлять все сообщения без пуш-уведомлений",
			ActiveColor: winapi.ColorBlurple, IsToggle: true,
			IsActive: func() bool { return cfg.IsEnabled("SilentMessageToggle") },
			OnTrigger: func() {
				nv, _ := cfg.TogglePlugin("SilentMessageToggle")
				notify("SilentMessageToggle", fmt.Sprintf("Тихие сообщения: %v", nv))
				refreshUI()
			},
		},
		{
			ID: "GameActivityToggle", Title: "GameActivityToggle", Subtitle: "Скрыть текущую игровую/Spotify активность",
			ActiveColor: winapi.ColorBlurple, IsToggle: true,
			IsActive: func() bool { return cfg.IsEnabled("GameActivityToggle") },
			OnTrigger: func() {
				nv, _ := cfg.TogglePlugin("GameActivityToggle")
				engine.ReapplyActivityToggle()
				notify("GameActivityToggle", fmt.Sprintf("Скрытие активности: %v", nv))
				refreshUI()
			},
		},
		{
			ID: "SilentTyping", Title: "SilentTyping", Subtitle: "Скрывать индикатор «печатает...»",
			ActiveColor: winapi.ColorGreen, IsToggle: true,
			IsActive: func() bool { return cfg.IsEnabled("SilentTyping") },
			OnTrigger: func() {
				nv, _ := cfg.TogglePlugin("SilentTyping")
				notify("SilentTyping", fmt.Sprintf("Скрытие набора: %v", nv))
				refreshUI()
			},
		},
		{
			ID: "MessageLoggerEnhanced", Title: "MessageLoggerEnhanced", Subtitle: "Красные удалённые сообщения и история правок в чате",
			ActiveColor: winapi.ColorRed, IsToggle: true,
			IsActive: func() bool { return cfg.IsEnabled("MessageLoggerEnhanced") },
			OnTrigger: func() {
				_, _ = cfg.TogglePlugin("MessageLoggerEnhanced")
				refreshUI()
			},
		},
		{
			ID: "AutoTranslate", Title: "AutoTranslate (В чате)", Subtitle: "Автоперевод иностранных сообщений прямо в чате",
			ActiveColor: winapi.ColorBlurple, IsToggle: true,
			IsActive: func() bool { return cfg.IsEnabled("AutoTranslate") },
			OnTrigger: func() {
				nv, _ := cfg.TogglePlugin("AutoTranslate")
				notify("AutoTranslate", fmt.Sprintf("Автоперевод в чате: %v", nv))
				refreshUI()
			},
		},
		{
			ID: "ClearURLs", Title: "ClearURLs", Subtitle: "Автоочистка UTM/трекеров из ссылок",
			ActiveColor: winapi.ColorGreen, IsToggle: true,
			IsActive: func() bool { return cfg.IsEnabled("ClearURLs") },
			OnTrigger: func() {
				_, _ = cfg.TogglePlugin("ClearURLs")
				refreshUI()
			},
		},
		{
			ID: "AntiTelemetry", Title: "AntiTelemetry", Subtitle: "Блокировка /science, метрик и аналитики Discord",
			ActiveColor: winapi.ColorGreen, IsToggle: true,
			IsActive: func() bool { return cfg.IsEnabled("AntiTelemetry") },
			OnTrigger: func() {
				_, _ = cfg.TogglePlugin("AntiTelemetry")
				refreshUI()
			},
		},
		{
			ID: "ReadAll", Title: "Прочитать все уведомления", Subtitle: "Снять непрочитанные со всех серверов",
			HotkeyHint: "Ctrl+Shift+R", IsToggle: false,
			OnTrigger: func() { _, _ = cmds.ReadAllNotifications() },
		},
		{
			ID: "VoiceRejoin", Title: "Вернуться в последний войс", Subtitle: "Переподключиться к прошлому голосовому каналу",
			HotkeyHint: "!rejoin", IsToggle: false,
			OnTrigger: func() {
				label, err := engine.AcceptVoiceRejoin()
				if err != nil {
					notify("VoiceRejoin", err.Error())
				} else {
					notify("VoiceRejoin", "Переподключён к "+label)
				}
			},
		},
		{
			ID: "RandomVC", Title: "RandomVoice", Subtitle: "Зайти в случайный голосовой канал",
			HotkeyHint: "!randomvc", IsToggle: false,
			OnTrigger: func() {
				name, err := engine.JoinRandomVoice("")
				if err != nil {
					notify("RandomVoice", err.Error())
				} else {
					notify("RandomVoice", "Зашёл в "+name)
				}
			},
		},
		{
			ID: "OpenDash", Title: "Открыть FoundPhoenix Dashboard", Subtitle: "Все 31 плагин, логи, серверы, VoiceStats и RPC",
			HotkeyHint: "Ctrl+Shift+P", IsToggle: false,
			OnTrigger: func() { winapi.OpenURL(dashURL) },
		},
	})
	paletteMgr.Start()

	winMgr = winapi.NewManager(
		func() bool { return cfg.IsEnabled("NoF1") },
		func(id int) {
			switch id {
			case winapi.HotkeyCommandPalette, winapi.HotkeyPaletteAlt:
				if cfg.IsEnabled("OverlayButtons") {
					paletteMgr.Toggle()
				}
			case winapi.HotkeyFakeDeafen:
				nv, _ := cfg.TogglePlugin("FakeDeafen")
				engine.ReapplyFakeDeafen()
				notify("FakeDeafen", fmt.Sprintf("Теперь: %v", nv))
				refreshUI()
			case winapi.HotkeyActivity:
				nv, _ := cfg.TogglePlugin("GameActivityToggle")
				engine.ReapplyActivityToggle()
				notify("GameActivityToggle", fmt.Sprintf("Скрытие активности: %v", nv))
				refreshUI()
			case winapi.HotkeySilentMessage:
				nv, _ := cfg.TogglePlugin("SilentMessageToggle")
				notify("SilentMessageToggle", fmt.Sprintf("Тихие сообщения: %v", nv))
				refreshUI()
			case winapi.HotkeyReadAll:
				_, _ = cmds.ReadAllNotifications()
			case winapi.HotkeyOpenDashboard:
				winapi.OpenURL(dashURL)
			}
		},
	)
	winMgr.StartMessageLoop()

	// Start selective HTTPS/WSS proxy
	proxyAddr := fmt.Sprintf("127.0.0.1:%d", snap.ProxyPort)
	proxySrv := proxy.NewServer(proxyAddr, ca, engine)
	if err := proxySrv.Start(); err != nil {
		log.Printf("Proxy failed to start on %s: %v", proxyAddr, err)
		time.Sleep(6 * time.Second)
		os.Exit(1)
	}
	st.WithLock(func(s *store.Store) { s.ProxyActive = true })

	// Start RPC manager
	rpcCli.Start()

	// Start Dashboard web server (also serves /proxy.pac for Windows PAC chaining)
	dashAddr := fmt.Sprintf("127.0.0.1:%d", snap.DashboardPort)
	webSrv := web.NewServer(dashAddr, cfg, st, ca, engine, cmds, rpcCli, pacMgr, paletteMgr.Refresh)
	if err := webSrv.Start(); err != nil {
		log.Fatalf("Dashboard failed to start on %s: %v", dashAddr, err)
	}

	// If Windows has an external AutoConfigURL (e.g. Nebula / VPN split-tunnel PAC),
	// Phoenix's WinHTTP resolver overrides HTTPS_PROXY and goes DIRECT.
	// Transparently chain it via FoundPhoenix's /proxy.pac while keeping the original PAC intact for all other domains.
	if chained, err := pacMgr.SyncIfNeeded(); err != nil {
		log.Printf("[SysProxy] Warning: failed to chain Windows PAC: %v", err)
	} else if chained {
		log.Printf("[SysProxy] Windows PAC chaining active (original PAC preserved for all non-Discord sites)")
	}

	cleanup := func() {
		log.Println("[FoundPhoenix] Shutting down and saving state...")
		if err := pacMgr.Restore(); err != nil {
			log.Printf("[SysProxy] Warning: failed to restore Windows PAC: %v", err)
		}
		rpcCli.Stop()
		_ = proxySrv.Close()
		st.Save()
	}
	winapi.RegisterConsoleCloseHandler(cleanup)

	fmt.Println("===================================================")
	fmt.Println("  FoundPhoenix — Custom Mod Suite for Discord Phoenix")
	fmt.Printf("  Proxy:     http://%s\n", proxyAddr)
	fmt.Printf("  Dashboard: %s\n", dashURL)
	fmt.Println("  Hotkeys:   Alt+P / Ctrl+Shift+K (Command Palette)")
	fmt.Println("             Ctrl+Shift+D (FakeDeafen)")
	fmt.Println("             Ctrl+Shift+A (Hide Activity)")
	fmt.Println("             Ctrl+Shift+S (Silent Messages)")
	fmt.Println("             Ctrl+Shift+R (ReadAll)")
	fmt.Println("             Ctrl+Shift+P (Open Dashboard)")
	fmt.Println("===================================================")

	if !ca.IsInstalledInWindowsStore() {
		log.Println("[CA] FoundPhoenix Root CA is not yet in CurrentUser\\Root. Click 'Установить CA' in the Dashboard (or run with --install-ca).")
	}

	if !*noBrowser && snap.AutoOpenUI {
		winapi.OpenURL(dashURL)
	}

	if !*noLaunch && snap.AutoLaunch && ca.IsInstalledInWindowsStore() {
		log.Printf("[Launcher] Launching Phoenix via FoundPhoenix proxy: %s", snap.PhoenixExePath)
		if err := winapi.LaunchPhoenix(snap.PhoenixExePath, snap.ProxyPort, ca.BundlePath(), false); err != nil {
			log.Printf("[Launcher] Could not auto-launch Phoenix: %v", err)
		}
	}

	// Graceful shutdown
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	<-sigCh

	cleanup()
}
