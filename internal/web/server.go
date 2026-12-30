package web

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"

	"foundphoenix/internal/certs"
	"foundphoenix/internal/commands"
	"foundphoenix/internal/config"
	"foundphoenix/internal/plugins"
	"foundphoenix/internal/rpc"
	"foundphoenix/internal/store"
	"foundphoenix/internal/winapi"
)

//go:embed static/*
var staticFS embed.FS

type Server struct {
	addr            string
	cfg             *config.Config
	store           *store.Store
	ca              *certs.Manager
	engine          *plugins.Engine
	cmds            *commands.Handler
	rpcCli          *rpc.Client
	pacMgr          *winapi.PACChainManager
	onOverlayUpdate func()
}

func NewServer(addr string, cfg *config.Config, st *store.Store, ca *certs.Manager, eng *plugins.Engine, cmds *commands.Handler, rpcCli *rpc.Client, pacMgr *winapi.PACChainManager, onOverlayUpdate func()) *Server {
	return &Server{
		addr:            addr,
		cfg:             cfg,
		store:           st,
		ca:              ca,
		engine:          eng,
		cmds:            cmds,
		rpcCli:          rpcCli,
		pacMgr:          pacMgr,
		onOverlayUpdate: onOverlayUpdate,
	}
}

func (s *Server) Start() error {
	mux := http.NewServeMux()

	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return err
	}
	mux.Handle("/", http.FileServer(http.FS(sub)))

	mux.HandleFunc("/proxy.pac", s.handleProxyPAC)
	mux.HandleFunc("/api/state", s.handleState)
	mux.HandleFunc("/api/events", s.handleSSE)
	mux.HandleFunc("/api/plugins/toggle", s.handleTogglePlugin)
	mux.HandleFunc("/api/settings", s.handleSettings)
	mux.HandleFunc("/api/actions/read-all", s.handleReadAll)
	mux.HandleFunc("/api/actions/random-vc", s.handleRandomVC)
	mux.HandleFunc("/api/actions/join-vc", s.handleJoinVC)
	mux.HandleFunc("/api/actions/install-ca", s.handleInstallCA)
	mux.HandleFunc("/api/actions/uninstall-ca", s.handleUninstallCA)
	mux.HandleFunc("/api/actions/launch-phoenix", s.handleLaunchPhoenix)
	mux.HandleFunc("/api/actions/chain-pac", s.handleChainPAC)
	mux.HandleFunc("/api/actions/restore-pac", s.handleRestorePAC)
	mux.HandleFunc("/api/actions/clear-logs", s.handleClearLogs)
	mux.HandleFunc("/api/actions/reset-overlay", s.handleResetOverlay)
	mux.HandleFunc("/api/logger/dismiss", s.handleLoggerDismiss)
	mux.HandleFunc("/api/logger/clear-channel", s.handleLoggerClearChannel)
	mux.HandleFunc("/api/actions/voice-rejoin", s.handleVoiceRejoin)
	mux.HandleFunc("/api/actions/voice-rejoin-dismiss", s.handleVoiceRejoinDismiss)

	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return err
	}
	log.Printf("[Dashboard] http://%s", s.addr)
	go func() {
		if err := http.Serve(ln, mux); err != nil {
			log.Printf("[Dashboard] server error: %v", err)
		}
	}()
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handleProxyPAC(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig")
	w.Header().Set("Cache-Control", "no-store, max-age=0")
	if s.pacMgr == nil {
		snap := s.cfg.Snapshot()
		_, _ = w.Write([]byte(winapi.BuildChainedPACScript(snap.ProxyPort, "", "")))
		return
	}
	_, _ = w.Write([]byte(s.pacMgr.ServePACScript()))
}

func (s *Server) handleChainPAC(w http.ResponseWriter, r *http.Request) {
	if s.pacMgr == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "PAC manager unavailable"})
		return
	}
	if err := s.pacMgr.ForceChain(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sysproxy": s.pacMgr.Status()})
}

func (s *Server) handleRestorePAC(w http.ResponseWriter, r *http.Request) {
	if s.pacMgr == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "PAC manager unavailable"})
		return
	}
	if err := s.pacMgr.Restore(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sysproxy": s.pacMgr.Status()})
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	snap := s.cfg.Snapshot()
	dash := s.store.GetSnapshotForDashboard()
	var sysProxy winapi.PACChainStatus
	if s.pacMgr != nil {
		sysProxy = s.pacMgr.Status()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"config":          snap,
		"catalog":         config.Catalog(),
		"ca_installed":    s.ca.IsInstalledInWindowsStore(),
		"ca_cert_path":    s.ca.CertPath(),
		"phoenix_running": winapi.IsPhoenixRunning(snap.PhoenixExePath),
		"sysproxy":        sysProxy,
		"dashboard":       dash,
	})
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := s.store.Subscribe()
	defer s.store.Unsubscribe(ch)

	_, _ = fmt.Fprintf(w, "event: connected\ndata: {}\n\n")
	flusher.Flush()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-ch:
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
			flusher.Flush()
		}
	}
}

func (s *Server) handleTogglePlugin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID      string `json:"id"`
		Enabled bool   `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.cfg.SetPlugin(req.ID, req.Enabled); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	switch req.ID {
	case "FakeDeafen":
		s.engine.ReapplyFakeDeafen()
	case "GameActivityToggle":
		s.engine.ReapplyActivityToggle()
	case "CustomRPC":
		go s.rpcCli.SyncNow()
	}
	if s.onOverlayUpdate != nil {
		s.onOverlayUpdate()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": req.ID, "enabled": req.Enabled})
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var incoming config.ConfigData
	if err := json.NewDecoder(r.Body).Decode(&incoming); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	err := s.cfg.Update(func(c *config.Config) {
		if incoming.PhoenixExePath != "" {
			c.PhoenixExePath = incoming.PhoenixExePath
		}
		if incoming.CommandPrefix != "" {
			c.CommandPrefix = incoming.CommandPrefix
		}
		c.KeepDeletedInChat = incoming.KeepDeletedInChat
		if incoming.DeletedPrefix != "" {
			c.DeletedPrefix = incoming.DeletedPrefix
		}
		c.FakeDeafenAlsoMute = incoming.FakeDeafenAlsoMute
		c.BypassStatusUsers = incoming.BypassStatusUsers
		c.BypassStatusChannels = incoming.BypassStatusChannels
		if incoming.TranslateTargetLang != "" {
			c.TranslateTargetLang = incoming.TranslateTargetLang
		}
		c.FollowUserID = incoming.FollowUserID
		c.WaitSlotChannelID = incoming.WaitSlotChannelID
		c.WaitSlotGuildID = incoming.WaitSlotGuildID
		c.NotifyToasts = incoming.NotifyToasts
		c.CustomRPC = incoming.CustomRPC
		c.MusicRPC = incoming.MusicRPC
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	go s.rpcCli.SyncNow()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleReadAll(w http.ResponseWriter, r *http.Request) {
	n, err := s.cmds.ReadAllNotifications()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "acked": n})
}

func (s *Server) handleRandomVC(w http.ResponseWriter, r *http.Request) {
	var req struct {
		GuildID string `json:"guild_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	name, err := s.engine.JoinRandomVoice(req.GuildID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "channel": name})
}

func (s *Server) handleJoinVC(w http.ResponseWriter, r *http.Request) {
	var req struct {
		GuildID   string `json:"guild_id"`
		ChannelID string `json:"channel_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := s.engine.SendVoiceState(req.GuildID, req.ChannelID, false, s.cfg.IsEnabled("FakeDeafen")); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleInstallCA(w http.ResponseWriter, r *http.Request) {
	if err := s.ca.InstallInWindowsStore(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "installed": s.ca.IsInstalledInWindowsStore()})
}

func (s *Server) handleUninstallCA(w http.ResponseWriter, r *http.Request) {
	if err := s.ca.UninstallFromWindowsStore(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "installed": s.ca.IsInstalledInWindowsStore()})
}

func (s *Server) handleLaunchPhoenix(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Restart bool `json:"restart"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	snap := s.cfg.Snapshot()
	if s.pacMgr != nil {
		if _, err := s.pacMgr.SyncIfNeeded(); err != nil {
			log.Printf("[SysProxy] SyncIfNeeded before launch failed: %v", err)
		}
	}
	log.Printf("[Launcher] Launching Phoenix (restart=%v): %s", req.Restart, snap.PhoenixExePath)
	if err := winapi.LaunchPhoenix(snap.PhoenixExePath, snap.ProxyPort, s.ca.BundlePath(), req.Restart); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleClearLogs(w http.ResponseWriter, r *http.Request) {
	var allIDs []string
	s.store.WithRLock(func(st *store.Store) {
		for id := range st.PersistedDeleted {
			allIDs = append(allIDs, id)
		}
	})
	if len(allIDs) > 0 {
		s.engine.DismissFromChat(allIDs, true)
	}
	s.store.WithLock(func(st *store.Store) {
		st.LoggedEvents = nil
		st.PersistedDeleted = make(map[string]*store.PersistedDeletedMsg)
		st.PersistedEdits = make(map[string]*store.PersistedEditHistory)
	})
	s.store.Save()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleLoggerDismiss(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		IDs        []string `json:"ids"`
		RemoveLogs bool     `json:"remove_logs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	n := s.engine.DismissFromChat(req.IDs, req.RemoveLogs)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dismissed": n})
}

func (s *Server) handleLoggerClearChannel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ChannelID  string `json:"channel_id"`
		RemoveLogs bool   `json:"remove_logs"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	n := s.engine.ClearChannelDeleted(req.ChannelID, req.RemoveLogs)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "dismissed": n})
}

func (s *Server) handleVoiceRejoin(w http.ResponseWriter, r *http.Request) {
	label, err := s.engine.AcceptVoiceRejoin()
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "channel": label})
}

func (s *Server) handleVoiceRejoinDismiss(w http.ResponseWriter, r *http.Request) {
	s.engine.DismissVoiceRejoin()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleResetOverlay(w http.ResponseWriter, r *http.Request) {
	_ = s.cfg.Update(func(c *config.Config) {
		c.OverlayTitlebarX = 155
		c.OverlayTitlebarY = 5
		c.OverlayExpanded = false
	})
	if s.onOverlayUpdate != nil {
		s.onOverlayUpdate()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
