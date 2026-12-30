package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

type CustomRPCConfig struct {
	Enabled        bool   `json:"enabled"`
	ApplicationID  string `json:"application_id"`
	Name           string `json:"name"`
	Details        string `json:"details"`
	State          string `json:"state"`
	LargeImageKey  string `json:"large_image_key"`
	LargeImageText string `json:"large_image_text"`
	SmallImageKey  string `json:"small_image_key"`
	SmallImageText string `json:"small_image_text"`
	Button1Label   string `json:"button1_label"`
	Button1URL     string `json:"button1_url"`
	Button2Label   string `json:"button2_label"`
	Button2URL     string `json:"button2_url"`
	ShowTimestamp  bool   `json:"show_timestamp"`
	ActivityType   int    `json:"activity_type"` // 0=Playing, 2=Listening, 3=Watching, 5=Competing
}

type MusicRPCConfig struct {
	Enabled         bool   `json:"enabled"`
	Provider        string `json:"provider"` // "lastfm" or "listenbrainz"
	Username        string `json:"username"`
	LastFMAPIKey    string `json:"lastfm_api_key"`
	ShowSongAsName  bool   `json:"show_song_as_name"`
	PollIntervalSec int    `json:"poll_interval_sec"`
}

type ConfigData struct {
	PhoenixExePath string `json:"phoenix_exe_path"`
	ProxyPort      int    `json:"proxy_port"`
	DashboardPort  int    `json:"dashboard_port"`
	AutoLaunch     bool   `json:"auto_launch"`
	AutoOpenUI     bool   `json:"auto_open_ui"`
	CommandPrefix  string `json:"command_prefix"`

	// Plugin enable toggles
	Plugins map[string]bool `json:"plugins"`

	// Per-plugin settings
	KeepDeletedInChat     bool     `json:"keep_deleted_in_chat"`
	DeletedPrefix         string   `json:"deleted_prefix"`
	FakeDeafenAlsoMute    bool     `json:"fake_deafen_also_mute"`
	BypassStatusUsers     []string `json:"bypass_status_users"`
	BypassStatusChannels  []string `json:"bypass_status_channels"`
	TranslateTargetLang   string   `json:"translate_target_lang"`
	AutoTranslateIncoming bool     `json:"auto_translate_incoming"`
	FollowUserID          string   `json:"follow_user_id"`
	WaitSlotChannelID     string   `json:"wait_slot_channel_id"`
	WaitSlotGuildID       string   `json:"wait_slot_guild_id"`
	NotifyToasts          bool     `json:"notify_toasts"`

	// In-window titlebar strip offsets (distance from Phoenix top-right corner)
	OverlayTitlebarX int  `json:"overlay_titlebar_x"`
	OverlayTitlebarY int  `json:"overlay_titlebar_y"`
	OverlayExpanded  bool `json:"overlay_expanded"`

	CustomRPC CustomRPCConfig `json:"custom_rpc"`
	MusicRPC  MusicRPCConfig  `json:"music_rpc"`
}

type Config struct {
	mu sync.RWMutex
	ConfigData
	path string
}

type PluginMeta struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Category    string `json:"category"`
	Description string `json:"description"`
	HowItWorks  string `json:"how_it_works"`
	Hotkey      string `json:"hotkey,omitempty"`
}

func Catalog() []PluginMeta {
	return []PluginMeta{
		{ID: "AntiTelemetry", Name: "AntiTelemetry", Category: "Privacy", Description: "Блокирует аналитику, /science, метрики и отправку краш-репортов Discord.", HowItWorks: "REST Proxy"},
		{ID: "SilentTyping", Name: "SilentTyping", Category: "Privacy", Description: "Скрывает индикатор «печатает...» от всех собеседников.", HowItWorks: "REST Proxy"},
		{ID: "SilentMessageToggle", Name: "SilentMessageToggle", Category: "Privacy", Description: "Отправка тихих сообщений (без пуша и звука у получателя). Также работает префикс !s.", HowItWorks: "REST Proxy + Hotkey", Hotkey: "Ctrl+Shift+S"},
		{ID: "ClearURLs", Name: "ClearURLs", Category: "Privacy", Description: "Автоматически вырезает UTM/реферальные/трекинг-параметры из ссылок при отправке.", HowItWorks: "REST Proxy"},
		{ID: "GameActivityToggle", Name: "GameActivityToggle", Category: "Privacy", Description: "Мгновенно скрывает твою игровую/пользовательскую активность в статусе.", HowItWorks: "Gateway + Hotkey", Hotkey: "Ctrl+Shift+A"},
		{ID: "FakeDeafen", Name: "FakeDeafen", Category: "Voice", Description: "Отправляет серверу статус «звук выключен», пока ты продолжаешь всех слышать.", HowItWorks: "Gateway + Hotkey", Hotkey: "Ctrl+Shift+D"},
		{ID: "MessageLoggerEnhanced", Name: "MessageLoggerEnhanced", Category: "Messages", Description: "Логирует удалённые сообщения, историю редактирований и ghost-пинги. Может оставлять удалённые прямо в чате.", HowItWorks: "Gateway + Local DB"},
		{ID: "SedEnhanced", Name: "SedEnhanced", Category: "Messages", Description: "Отправь s/старое/новое/g чтобы мгновенно отредактировать своё последнее сообщение.", HowItWorks: "REST Proxy"},
		{ID: "SendTimestamps", Name: "SendTimestamps", Category: "Messages", Description: "Преобразует @in(15m), @in(2h), @at(21:30), @now в нативные таймстемпы Discord.", HowItWorks: "REST Proxy"},
		{ID: "Translate", Name: "Translate+", Category: "Messages", Description: "Перевод сообщений через !tr en текст (исходящие) или реплаем !tr (входящие).", HowItWorks: "REST + Google Translate"},
		{ID: "AutoTranslate", Name: "AutoTranslate (В чате)", Category: "Messages", Description: "Автоматически переводит иностранные входящие сообщения прямо под их текстом в чате Phoenix (локально).", HowItWorks: "Gateway In-Chat UI"},
		{ID: "MessageLinkEmbeds", Name: "MessageLinkEmbeds", Category: "Messages", Description: "Показывает нативный Embed-превью с текстом и автором под ссылками на сообщения Discord прямо в чате.", HowItWorks: "Gateway In-Chat UI"},
		{ID: "ZipPreviewAuto", Name: "ZipPreview (В чате)", Category: "Media", Description: "Автоматически прикрепляет список файлов внутри .zip вложений прямо под сообщением в чате.", HowItWorks: "Gateway In-Chat UI"},
		{ID: "BetterInvites", Name: "BetterInvites", Category: "Discovery", Description: "Показывает срок истечения, пригласившего и онлайн/участников прямо под ссылками-инвайтами в чате.", HowItWorks: "Gateway In-Chat UI"},
		{ID: "MessageLatency", Name: "MessageLatency", Category: "Messages", Description: "Добавляет пометку ⏱ задержки доставки прямо в сообщение, если оно шло дольше 2.5 сек.", HowItWorks: "Gateway In-Chat UI"},
		{ID: "ProfileEnhancer", Name: "ProfileEnhancer (Bio Card)", Category: "Social", Description: "Встраивает прямо в карточку профиля юзера в Phoenix: VoiceStats, Streaks, GitHubRepos, дату знакомства и ShowTimeoutDuration.", HowItWorks: "REST Profile UI"},
		{ID: "ShowRolesInChat", Name: "ShowRolesInChat", Category: "Discovery", Description: "Показывает тег высшей роли [Role] прямо рядом с никами участников на серверах.", HowItWorks: "Gateway + REST UI"},
		{ID: "FixImagesQuality", Name: "FixImagesQuality", Category: "Media", Description: "Подменяет сжатые превью media.discordapp.net на оригинальное качество.", HowItWorks: "REST + Gateway"},
		{ID: "SearchFix", Name: "SearchFix", Category: "Utility", Description: "Автоматически повторяет запросы поиска при временных ошибках 202/5xx.", HowItWorks: "REST Proxy"},
		{ID: "RelationshipNotifier", Name: "RelationshipNotifier", Category: "Social", Description: "Показывает Windows-уведомление, когда тебя удалили из друзей, группы или сервера.", HowItWorks: "Gateway + Toast"},
		{ID: "IRememberYou", Name: "IRememberYou", Category: "Social", Description: "Сохраняет локальный справочник всех людей и серверов, с которыми ты пересекался.", HowItWorks: "Gateway + Local DB"},
		{ID: "BypassStatus", Name: "BypassStatus", Category: "Social", Description: "Показывает уведомления от выбранных юзеров/каналов даже в режиме «Не беспокоить».", HowItWorks: "Gateway + Toast"},
		{ID: "Streaks", Name: "Streaks", Category: "Social", Description: "Считает серии ежедневного общения в ЛС (DM streaks) и показывает их в дашборде.", HowItWorks: "Gateway + Local DB"},
		{ID: "ReadAllNotifications", Name: "ReadAllNotifications", Category: "Utility", Description: "Отмечает все непрочитанные каналы на всех серверах прочитанными одной кнопкой/хоткеем.", HowItWorks: "REST + Hotkey", Hotkey: "Ctrl+Shift+R"},
		{ID: "ShowHiddenChannels", Name: "ShowHiddenChannels", Category: "Discovery", Description: "Отображает в дашборде скрытые каналы серверов (имя, тема, тип, лимиты) из данных гильдии.", HowItWorks: "Gateway + Dashboard"},
		{ID: "ServerInfo", Name: "ServerInfo", Category: "Discovery", Description: "Полная сводка по серверам: участники, бусты, каналы, роли, фичи.", HowItWorks: "Gateway + Dashboard"},
		{ID: "PlatformIndicators", Name: "PlatformIndicators", Category: "Discovery", Description: "Показывает значки устройства (🖥️ ПК / 📱 Телефон / 🌐 Веб / 🎮 Консоль) прямо рядом с именами юзеров в чате, ЛС и списке участников Phoenix.", HowItWorks: "Gateway + REST UI Badges"},
		{ID: "UserVoiceShow", Name: "UserVoiceShow", Category: "Voice", Description: "Показывает в реальном времени, кто из пользователей сейчас сидит в каком войс-канале.", HowItWorks: "Gateway + Dashboard"},
		{ID: "WhosWatching", Name: "WhosWatching", Category: "Voice", Description: "Показывает в реальном времени и шлёт уведомление, кто подключился к просмотру твоего стрима.", HowItWorks: "Gateway + Toast"},
		{ID: "FollowVoiceUser", Name: "FollowVoiceUser", Category: "Voice", Description: "Автоматически переходит за выбранным другом, когда он меняет голосовой канал.", HowItWorks: "Gateway Injection"},
		{ID: "WaitForSlot", Name: "WaitForSlot", Category: "Voice", Description: "Ждёт освобождения места в переполненном войс-канале и мгновенно заходит.", HowItWorks: "Gateway Injection"},
		{ID: "VoiceRejoin", Name: "VoiceRejoin", Category: "Voice", Description: "После перезапуска Phoenix предлагает вернуться в последний голосовой канал (в дашборде, Alt+P или !rejoin) вместо автозахода.", HowItWorks: "Gateway Prompt"},
		{ID: "VoiceStats", Name: "VoiceStats & CallTimer", Category: "Voice", Description: "Таймер текущего звонка и статистика, сколько часов ты провёл в войсе с каждым другом.", HowItWorks: "Gateway + Local DB"},
		{ID: "RandomVoice", Name: "RandomVoice", Category: "Voice", Description: "Заход в случайный голосовой канал кнопкой в дашборде или командой !randomvc.", HowItWorks: "Gateway Injection"},
		{ID: "ChatCommands", Name: "ChatCommands Pack", Category: "Utility", Description: "Чат-команды: !g, !quote, !petpet, !dl (вложения и войсы), !export, !zip, !ris, !icon, !raw.", HowItWorks: "REST Interceptor"},
		{ID: "CustomRPC", Name: "CustomRPC & MusicRPC", Category: "Presence", Description: "Кастомный Rich Presence и интеграция Last.fm / ListenBrainz через локальный IPC.", HowItWorks: "Discord IPC + Gateway"},
		{ID: "OverlayButtons", Name: "Command Palette (Alt+P)", Category: "System", Description: "Всплывающее меню быстрых тумблеров и действий по хоткею Alt+P (или Ctrl+Shift+K). Ничего не перекрывает в обычном режиме.", HowItWorks: "Win32 Popup Palette", Hotkey: "Alt+P"},
		{ID: "NoF1", Name: "NoF1", Category: "System", Description: "Отключает случайное открытие справки по F1, когда активно окно Phoenix.", HowItWorks: "Win32 Keyboard Hook"},
	}
}

func detectDefaultPhoenixPath() string {
	exeDir := ""
	if ex, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(ex)
	}
	home, _ := os.UserHomeDir()
	localAppData := os.Getenv("LOCALAPPDATA")
	candidates := []string{
		filepath.Join(exeDir, "DiscordDevelopment.exe"),
		filepath.Join(exeDir, "Phoenix", "DiscordDevelopment.exe"),
		"DiscordDevelopment.exe",
		filepath.Join(localAppData, "DiscordPhoenix", "DiscordDevelopment.exe"),
		filepath.Join(localAppData, "DiscordDevelopment", "DiscordDevelopment.exe"),
		filepath.Join(home, "Desktop", "Phoenix", "DiscordDevelopment.exe"),
	}
	for _, p := range candidates {
		if p != "" {
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p
			}
		}
	}
	return ""
}

func Default(path string) *Config {
	plugins := make(map[string]bool)
	for _, p := range Catalog() {
		// Enable safe, passive, and core plugins by default; keep active toggles off until user flips them
		switch p.ID {
		case "FakeDeafen", "GameActivityToggle", "SilentMessageToggle", "FollowVoiceUser", "WaitForSlot", "VoiceRejoin":
			plugins[p.ID] = false
		default:
			plugins[p.ID] = true
		}
	}

	return &Config{
		ConfigData: ConfigData{
			PhoenixExePath:       detectDefaultPhoenixPath(),
			ProxyPort:            48921,
			DashboardPort:        48922,
			AutoLaunch:           true,
			AutoOpenUI:           true,
			CommandPrefix:        "!",
			Plugins:              plugins,
			KeepDeletedInChat:    true,
			DeletedPrefix:        "🗑 [удалено] ",
			FakeDeafenAlsoMute:   false,
			BypassStatusUsers:    []string{},
			BypassStatusChannels: []string{},
			TranslateTargetLang:  "ru",
			NotifyToasts:         true,
			OverlayTitlebarX:     155,
			OverlayTitlebarY:     5,
			OverlayExpanded:      false,
			CustomRPC: CustomRPCConfig{
				Enabled:       false,
				ApplicationID: "123456789012345678",
				Name:          "FoundPhoenix",
				Details:       "Native Rust Discord + Plugins",
				State:         "Powered by FoundPhoenix",
				ShowTimestamp: true,
				ActivityType:  0,
			},
			MusicRPC: MusicRPCConfig{
				Enabled:         false,
				Provider:        "lastfm",
				ShowSongAsName:  true,
				PollIntervalSec: 15,
			},
		},
		path: path,
	}
}

func Load(path string) (*Config, error) {
	cfg := Default(path)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			_ = cfg.Save()
			return cfg, nil
		}
		return cfg, err
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		return cfg, err
	}
	cfg.path = path
	if cfg.Plugins == nil {
		cfg.Plugins = make(map[string]bool)
	}
	for _, p := range Catalog() {
		if _, ok := cfg.Plugins[p.ID]; !ok {
			switch p.ID {
			case "OverlayButtons", "AutoTranslate", "MessageLinkEmbeds", "ZipPreviewAuto", "BetterInvites", "MessageLatency", "ProfileEnhancer", "ShowRolesInChat":
				cfg.Plugins[p.ID] = true
			default:
				cfg.Plugins[p.ID] = false
			}
		}
	}
	if cfg.CommandPrefix == "" {
		cfg.CommandPrefix = "!"
	}
	if cfg.ProxyPort == 0 {
		cfg.ProxyPort = 48921
	}
	if cfg.DashboardPort == 0 {
		cfg.DashboardPort = 48922
	}
	if cfg.OverlayTitlebarX == 0 && cfg.OverlayTitlebarY == 0 {
		cfg.OverlayTitlebarX = 155
		cfg.OverlayTitlebarY = 5
	}
	return cfg, nil
}

func (c *Config) Save() error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if err := os.MkdirAll(filepath.Dir(c.path), 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c.ConfigData, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(c.path, data, 0644)
}

func (c *Config) IsEnabled(id string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Plugins[id]
}

func (c *Config) SetPlugin(id string, enabled bool) error {
	c.mu.Lock()
	c.Plugins[id] = enabled
	c.mu.Unlock()
	return c.Save()
}

func (c *Config) TogglePlugin(id string) (bool, error) {
	c.mu.Lock()
	nv := !c.Plugins[id]
	c.Plugins[id] = nv
	c.mu.Unlock()
	return nv, c.Save()
}

func (c *Config) Snapshot() ConfigData {
	c.mu.RLock()
	defer c.mu.RUnlock()
	cp := c.ConfigData
	cp.Plugins = make(map[string]bool, len(c.Plugins))
	for k, v := range c.Plugins {
		cp.Plugins[k] = v
	}
	cp.BypassStatusUsers = append([]string(nil), c.BypassStatusUsers...)
	cp.BypassStatusChannels = append([]string(nil), c.BypassStatusChannels...)
	return cp
}

func (c *Config) Update(fn func(cfg *Config)) error {
	c.mu.Lock()
	fn(c)
	c.mu.Unlock()
	return c.Save()
}
