package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type Attachment struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	URL         string `json:"url"`
	ProxyURL    string `json:"proxy_url"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

type CachedMessage struct {
	ID           string         `json:"id"`
	ChannelID    string         `json:"channel_id"`
	GuildID      string         `json:"guild_id"`
	AuthorID     string         `json:"author_id"`
	AuthorName   string         `json:"author_name"`
	AuthorAvatar string         `json:"author_avatar"`
	Content      string         `json:"content"`
	EditHistory  []string       `json:"edit_history,omitempty"`
	Attachments  []Attachment   `json:"attachments,omitempty"`
	Timestamp    time.Time      `json:"timestamp"`
	MentionsMe   bool           `json:"mentions_me,omitempty"`
	Raw          string         `json:"-"`
	RawMap       map[string]any `json:"-"`
}

type LoggedEvent struct {
	ID              string       `json:"id"`
	Type            string       `json:"type"` // "delete", "edit", "ghost_ping", "bulk_delete"
	MessageID       string       `json:"message_id"`
	ChannelID       string       `json:"channel_id"`
	ChannelName     string       `json:"channel_name"`
	GuildID         string       `json:"guild_id"`
	GuildName       string       `json:"guild_name"`
	AuthorID        string       `json:"author_id"`
	AuthorName      string       `json:"author_name"`
	AuthorAvatar    string       `json:"author_avatar"`
	OldContent      string       `json:"old_content"`
	NewContent      string       `json:"new_content,omitempty"`
	Attachments     []Attachment `json:"attachments,omitempty"`
	PersistedInChat bool         `json:"persisted_in_chat,omitempty"`
	Timestamp       time.Time    `json:"timestamp"`
}

// PersistedDeletedMsg holds the full Discord Message JSON object of a deleted message
// so FoundPhoenix can re-inject it into GET /channels/{id}/messages even after Discord/PC restarts.
type PersistedDeletedMsg struct {
	MessageID string         `json:"message_id"`
	ChannelID string         `json:"channel_id"`
	GuildID   string         `json:"guild_id"`
	AuthorID  string         `json:"author_id"`
	DeletedAt time.Time      `json:"deleted_at"`
	Payload   map[string]any `json:"payload"`
}

// PersistedEditHistory keeps edit chains across restarts so inline edit history persists too.
type PersistedEditHistory struct {
	MessageID string   `json:"message_id"`
	ChannelID string   `json:"channel_id"`
	Versions  []string `json:"versions"`
}

type RelationshipEvent struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"` // "friend_removed", "guild_removed", "group_removed"
	TargetID   string    `json:"target_id"`
	TargetName string    `json:"target_name"`
	Details    string    `json:"details"`
	Timestamp  time.Time `json:"timestamp"`
}

type RememberedUser struct {
	ID          string    `json:"id"`
	Username    string    `json:"username"`
	GlobalName  string    `json:"global_name"`
	Avatar      string    `json:"avatar"`
	FirstSeen   time.Time `json:"first_seen"`
	LastSeen    time.Time `json:"last_seen"`
	SeenGuilds  []string  `json:"seen_guilds,omitempty"`
	Note        string    `json:"note,omitempty"`
}

type StreakRecord struct {
	ChannelID     string `json:"channel_id"`
	UserID        string `json:"user_id"`
	Username      string `json:"username"`
	CurrentStreak int    `json:"current_streak"`
	BestStreak    int    `json:"best_streak"`
	LastDay       string `json:"last_day"` // YYYY-MM-DD
}

type VoiceStatRecord struct {
	UserID       string    `json:"user_id"`
	Username     string    `json:"username"`
	TotalSeconds int64     `json:"total_seconds"`
	Sessions     int       `json:"sessions"`
	LastTogether time.Time `json:"last_together"`
}

type ChannelInfo struct {
	ID                   string `json:"id"`
	GuildID              string `json:"guild_id"`
	Name                 string `json:"name"`
	Type                 int    `json:"type"`
	Topic                string `json:"topic,omitempty"`
	ParentID             string `json:"parent_id,omitempty"`
	UserLimit            int    `json:"user_limit,omitempty"`
	Bitrate              int    `json:"bitrate,omitempty"`
	Hidden               bool   `json:"hidden"`
	PermissionOverwrites int    `json:"permission_overwrites"`
}

type RoleInfo struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Position int    `json:"position"`
	Color    int    `json:"color"`
}

type GuildInfo struct {
	ID          string                 `json:"id"`
	Name        string                 `json:"name"`
	Icon        string                 `json:"icon"`
	OwnerID     string                 `json:"owner_id"`
	MemberCount int                    `json:"member_count"`
	BoostTier   int                    `json:"boost_tier"`
	BoostCount  int                    `json:"boost_count"`
	Channels    map[string]ChannelInfo `json:"channels"`
	Roles       map[string]RoleInfo    `json:"roles,omitempty"`
}

type PresenceInfo struct {
	UserID       string            `json:"user_id"`
	Username     string            `json:"username"`
	Status       string            `json:"status"`
	ClientStatus map[string]string `json:"client_status"` // desktop, mobile, web
	Activity     string            `json:"activity,omitempty"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

type VoiceStateInfo struct {
	UserID      string    `json:"user_id"`
	Username    string    `json:"username"`
	GuildID     string    `json:"guild_id"`
	GuildName   string    `json:"guild_name"`
	ChannelID   string    `json:"channel_id"`
	ChannelName string    `json:"channel_name"`
	SelfMute    bool      `json:"self_mute"`
	SelfDeaf    bool      `json:"self_deaf"`
	SelfStream  bool      `json:"self_stream"`
	SelfVideo   bool      `json:"self_video"`
	JoinedAt    time.Time `json:"joined_at"`
}

type RawCapture struct {
	ID        string    `json:"id"`
	Source    string    `json:"source"` // "gateway" or "rest"
	Label     string    `json:"label"`
	Payload   string    `json:"payload"`
	Timestamp time.Time `json:"timestamp"`
}

type SSEEvent struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

type persistedState struct {
	SelfID             string                           `json:"self_id,omitempty"`
	SelfUsername       string                           `json:"self_username,omitempty"`
	LoggedEvents       []LoggedEvent                    `json:"logged_events"`
	PersistedDeleted   map[string]*PersistedDeletedMsg  `json:"persisted_deleted"`
	PersistedEdits     map[string]*PersistedEditHistory `json:"persisted_edits"`
	Guilds             map[string]*GuildInfo            `json:"guilds,omitempty"`
	DMChannels         map[string]string                `json:"dm_channels,omitempty"`
	RelationshipEvents []RelationshipEvent              `json:"relationship_events"`
	RememberedUsers    map[string]*RememberedUser       `json:"remembered_users"`
	Streaks            map[string]*StreakRecord         `json:"streaks"`
	VoiceStats         map[string]*VoiceStatRecord      `json:"voice_stats"`
	LastVoiceGuildID   string                           `json:"last_voice_guild_id"`
	LastVoiceChannelID string                           `json:"last_voice_channel_id"`
	LastVoiceLabel     string                           `json:"last_voice_label,omitempty"`
}

type Store struct {
	mu      sync.RWMutex
	dataDir string

	// In-memory auth token (NEVER written to disk)
	authToken string

	// Current logged-in user
	SelfID       string
	SelfUsername string
	SelfStatus   string

	// Runtime Gateway state
	GatewayConnected bool
	GatewayURL       string
	ProxyActive      bool
	BlockedTelemetry int64
	CleanedURLs      int64
	SuppressedTyping int64
	CommandsRun      int64

	Messages      map[string]*CachedMessage   // msgID -> message
	LastSelfMsg   map[string]string           // channelID -> last own msgID (for SedEnhanced)
	Guilds        map[string]*GuildInfo       // guildID -> guild
	DMChannels    map[string]string           // channelID -> recipient label
	DMRecipients  map[string]string           // channelID -> recipient userID
	Friends       map[string]string           // userID -> username
	Presences     map[string]*PresenceInfo    // userID -> presence
	VoiceStates   map[string]*VoiceStateInfo  // userID -> voice state
	StreamViewers []string                    // userIDs watching our stream
	UnreadChans   map[string]string           // channelID -> lastMessageID
	RawCaptures   []RawCapture

	// Active call tracking
	CallStartTime    time.Time
	ActiveVoiceGuild string
	ActiveVoiceChan  string
	VoiceSessionWith map[string]time.Time // userID -> joined together at

	// Persisted collections
	LoggedEvents       []LoggedEvent
	PersistedDeleted   map[string]*PersistedDeletedMsg  // msgID -> full deleted message
	PersistedEdits     map[string]*PersistedEditHistory // msgID -> previous content versions
	RelationshipEvents []RelationshipEvent
	RememberedUsers    map[string]*RememberedUser
	Streaks            map[string]*StreakRecord
	VoiceStats         map[string]*VoiceStatRecord
	LastVoiceGuildID   string
	LastVoiceChannelID string
	LastVoiceLabel     string
	PendingVoiceRejoin bool

	// SSE subscribers
	subMu sync.Mutex
	subs  map[chan SSEEvent]struct{}

	saveMu sync.Mutex
	saveCh chan struct{}
	stopCh chan struct{}
	dirty  bool
}

func New(dataDir string) *Store {
	_ = os.MkdirAll(dataDir, 0755)
	s := &Store{
		dataDir:          dataDir,
		Messages:         make(map[string]*CachedMessage),
		LastSelfMsg:      make(map[string]string),
		Guilds:           make(map[string]*GuildInfo),
		DMChannels:       make(map[string]string),
		DMRecipients:     make(map[string]string),
		Friends:          make(map[string]string),
		Presences:        make(map[string]*PresenceInfo),
		VoiceStates:      make(map[string]*VoiceStateInfo),
		UnreadChans:      make(map[string]string),
		VoiceSessionWith: make(map[string]time.Time),
		PersistedDeleted: make(map[string]*PersistedDeletedMsg),
		PersistedEdits:   make(map[string]*PersistedEditHistory),
		RememberedUsers:  make(map[string]*RememberedUser),
		Streaks:          make(map[string]*StreakRecord),
		VoiceStats:       make(map[string]*VoiceStatRecord),
		subs:             make(map[chan SSEEvent]struct{}),
		saveCh:           make(chan struct{}, 1),
		stopCh:           make(chan struct{}),
	}
	s.load()
	go s.autoSaveLoop()
	return s
}

func (s *Store) dbPath() string {
	return filepath.Join(s.dataDir, "foundphoenix_db.json")
}

func (s *Store) load() {
	data, err := os.ReadFile(s.dbPath())
	if err != nil {
		return
	}
	var ps persistedState
	if err := json.Unmarshal(data, &ps); err != nil {
		return
	}
	if ps.SelfID != "" {
		s.SelfID = ps.SelfID
	}
	if ps.SelfUsername != "" {
		s.SelfUsername = ps.SelfUsername
	}
	s.LoggedEvents = ps.LoggedEvents
	if ps.PersistedDeleted != nil {
		s.PersistedDeleted = ps.PersistedDeleted
	}
	if ps.PersistedEdits != nil {
		s.PersistedEdits = ps.PersistedEdits
	}
	if ps.Guilds != nil {
		s.Guilds = ps.Guilds
	}
	if ps.DMChannels != nil {
		s.DMChannels = ps.DMChannels
	}
	s.RelationshipEvents = ps.RelationshipEvents
	if ps.RememberedUsers != nil {
		s.RememberedUsers = ps.RememberedUsers
	}
	if ps.Streaks != nil {
		s.Streaks = ps.Streaks
	}
	if ps.VoiceStats != nil {
		s.VoiceStats = ps.VoiceStats
	}
	s.LastVoiceGuildID = ps.LastVoiceGuildID
	s.LastVoiceChannelID = ps.LastVoiceChannelID
	s.LastVoiceLabel = ps.LastVoiceLabel
	// Sync PersistedInChat flags on loaded logged events
	for i := range s.LoggedEvents {
		_, exists := s.PersistedDeleted[s.LoggedEvents[i].MessageID]
		s.LoggedEvents[i].PersistedInChat = exists
	}
}

func (s *Store) Save() {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()

	s.mu.RLock()
	ps := persistedState{
		SelfID:             s.SelfID,
		SelfUsername:       s.SelfUsername,
		LoggedEvents:       s.LoggedEvents,
		PersistedDeleted:   s.PersistedDeleted,
		PersistedEdits:     s.PersistedEdits,
		Guilds:             s.Guilds,
		DMChannels:         s.DMChannels,
		RelationshipEvents: s.RelationshipEvents,
		RememberedUsers:    s.RememberedUsers,
		Streaks:            s.Streaks,
		VoiceStats:         s.VoiceStats,
		LastVoiceGuildID:   s.LastVoiceGuildID,
		LastVoiceChannelID: s.LastVoiceChannelID,
		LastVoiceLabel:     s.LastVoiceLabel,
	}
	s.mu.RUnlock()

	data, err := json.MarshalIndent(ps, "", "  ")
	if err != nil {
		return
	}
	tmp := s.dbPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err == nil {
		_ = os.Rename(tmp, s.dbPath())
	}
}

func (s *Store) SaveAsync() {
	select {
	case s.saveCh <- struct{}{}:
	default:
	}
}

func (s *Store) Close() {
	select {
	case <-s.stopCh:
	default:
		close(s.stopCh)
	}
	s.Save()
}

func (s *Store) autoSaveLoop() {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-s.saveCh:
			s.mu.Lock()
			s.dirty = false
			s.mu.Unlock()
			s.Save()
		case <-t.C:
			s.mu.Lock()
			d := s.dirty
			s.dirty = false
			s.mu.Unlock()
			if d {
				s.Save()
			}
		}
	}
}

func (s *Store) Subscribe() chan SSEEvent {
	ch := make(chan SSEEvent, 64)
	s.subMu.Lock()
	s.subs[ch] = struct{}{}
	s.subMu.Unlock()
	return ch
}

func (s *Store) Unsubscribe(ch chan SSEEvent) {
	s.subMu.Lock()
	delete(s.subs, ch)
	s.subMu.Unlock()
	close(ch)
}

func (s *Store) Broadcast(evType string, data any) {
	ev := SSEEvent{Type: evType, Data: data}
	s.subMu.Lock()
	for ch := range s.subs {
		select {
		case ch <- ev:
		default:
		}
	}
	s.subMu.Unlock()
}

func (s *Store) SetAuthToken(tok string) {
	if tok == "" {
		return
	}
	s.mu.Lock()
	s.authToken = tok
	s.mu.Unlock()
}

func (s *Store) GetAuthToken() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.authToken
}

func (s *Store) WithLock(fn func(st *Store)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s)
}

func (s *Store) WithRLock(fn func(st *Store)) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	fn(s)
}

func (s *Store) MarkDirty() {
	s.mu.Lock()
	s.dirty = true
	s.mu.Unlock()
}

func (s *Store) SetGatewayStatus(connected bool, url string) {
	s.mu.Lock()
	s.GatewayConnected = connected
	if url != "" {
		s.GatewayURL = url
	}
	s.mu.Unlock()
	s.Broadcast("status", s.GetStats())
}

func (s *Store) IncTelemetryBlocked() {
	s.mu.Lock()
	s.BlockedTelemetry++
	s.mu.Unlock()
}

func (s *Store) IncURLsCleaned() {
	s.mu.Lock()
	s.CleanedURLs++
	s.mu.Unlock()
}

func (s *Store) IncTypingSuppressed() {
	s.mu.Lock()
	s.SuppressedTyping++
	s.mu.Unlock()
}

func (s *Store) IncCommandsRun() {
	s.mu.Lock()
	s.CommandsRun++
	s.mu.Unlock()
}

func (s *Store) CacheMessage(msg *CachedMessage) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.Messages) > 8000 {
		// Evict oldest ~1000 entries
		count := 0
		for k := range s.Messages {
			delete(s.Messages, k)
			count++
			if count >= 1000 {
				break
			}
		}
	}
	s.Messages[msg.ID] = msg
	if msg.AuthorID != "" && msg.AuthorID == s.SelfID {
		s.LastSelfMsg[msg.ChannelID] = msg.ID
	}
}

func (s *Store) GetMessage(id string) *CachedMessage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if m, ok := s.Messages[id]; ok {
		cp := *m
		return &cp
	}
	return nil
}

func (s *Store) GetLastSelfMessage(channelID string) *CachedMessage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if id, ok := s.LastSelfMsg[channelID]; ok {
		if m, ok2 := s.Messages[id]; ok2 {
			cp := *m
			return &cp
		}
	}
	return nil
}

func (s *Store) AddLoggedEvent(ev LoggedEvent) {
	s.mu.Lock()
	if ev.ChannelName == "" {
		ev.ChannelName = s.resolveChannelNameLocked(ev.GuildID, ev.ChannelID)
	}
	if ev.GuildName == "" && ev.GuildID != "" {
		if g, ok := s.Guilds[ev.GuildID]; ok {
			ev.GuildName = g.Name
		}
	}
	if _, ok := s.PersistedDeleted[ev.MessageID]; ok {
		ev.PersistedInChat = true
	}
	s.LoggedEvents = append([]LoggedEvent{ev}, s.LoggedEvents...)
	if len(s.LoggedEvents) > 5000 {
		s.LoggedEvents = s.LoggedEvents[:5000]
	}
	s.dirty = true
	s.mu.Unlock()
	s.SaveAsync()
	s.Broadcast("message_log", ev)
}

func (s *Store) SavePersistedDeleted(rec *PersistedDeletedMsg) {
	if rec == nil || rec.MessageID == "" || rec.ChannelID == "" {
		return
	}
	s.mu.Lock()
	if len(s.PersistedDeleted) > 2500 {
		// Evict oldest persisted deleted message
		var oldestID string
		var oldestT time.Time
		for id, v := range s.PersistedDeleted {
			if oldestID == "" || v.DeletedAt.Before(oldestT) {
				oldestID = id
				oldestT = v.DeletedAt
			}
		}
		if oldestID != "" {
			delete(s.PersistedDeleted, oldestID)
		}
	}
	s.PersistedDeleted[rec.MessageID] = rec
	for i := range s.LoggedEvents {
		if s.LoggedEvents[i].MessageID == rec.MessageID {
			s.LoggedEvents[i].PersistedInChat = true
		}
	}
	s.dirty = true
	s.mu.Unlock()
	s.SaveAsync()
}

func (s *Store) SavePersistedEdit(msgID, channelID string, versions []string) {
	if msgID == "" || len(versions) == 0 {
		return
	}
	cp := append([]string(nil), versions...)
	s.mu.Lock()
	s.PersistedEdits[msgID] = &PersistedEditHistory{
		MessageID: msgID,
		ChannelID: channelID,
		Versions:  cp,
	}
	s.dirty = true
	s.mu.Unlock()
	s.SaveAsync()
}

func (s *Store) GetPersistedEdit(msgID string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if e, ok := s.PersistedEdits[msgID]; ok {
		return append([]string(nil), e.Versions...)
	}
	return nil
}

func (s *Store) GetPersistedDeletedForChannel(channelID string) []*PersistedDeletedMsg {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*PersistedDeletedMsg
	for _, rec := range s.PersistedDeleted {
		if rec.ChannelID == channelID {
			out = append(out, rec)
		}
	}
	return out
}

// DismissDeletedMessages removes deleted messages from persistent chat restoration (and optionally from log history).
// Returns the dismissed (channelID, guildID, messageID) tuples so the caller can also live-delete them from Phoenix.
func (s *Store) DismissDeletedMessages(messageIDs []string, alsoRemoveFromLogs bool) []PersistedDeletedMsg {
	idSet := make(map[string]bool, len(messageIDs))
	for _, id := range messageIDs {
		if id != "" {
			idSet[id] = true
		}
	}
	var removed []PersistedDeletedMsg
	s.mu.Lock()
	for id := range idSet {
		if rec, ok := s.PersistedDeleted[id]; ok {
			removed = append(removed, *rec)
			delete(s.PersistedDeleted, id)
		}
	}
	if alsoRemoveFromLogs {
		kept := s.LoggedEvents[:0]
		for _, ev := range s.LoggedEvents {
			if !idSet[ev.MessageID] && !idSet[ev.ID] {
				kept = append(kept, ev)
			}
		}
		s.LoggedEvents = kept
	} else {
		for i := range s.LoggedEvents {
			if idSet[s.LoggedEvents[i].MessageID] {
				s.LoggedEvents[i].PersistedInChat = false
			}
		}
	}
	s.dirty = true
	s.mu.Unlock()
	s.SaveAsync()
	s.Broadcast("message_log_update", map[string]any{"removed": len(removed)})
	return removed
}

func (s *Store) ClearChannelPersistedDeleted(channelID string, alsoRemoveLogs bool) []PersistedDeletedMsg {
	var ids []string
	s.mu.RLock()
	for id, rec := range s.PersistedDeleted {
		if rec.ChannelID == channelID {
			ids = append(ids, id)
		}
	}
	if alsoRemoveLogs {
		for _, ev := range s.LoggedEvents {
			if ev.ChannelID == channelID {
				ids = append(ids, ev.ID)
			}
		}
	}
	s.mu.RUnlock()
	return s.DismissDeletedMessages(ids, alsoRemoveLogs)
}

func (s *Store) AddRelationshipEvent(ev RelationshipEvent) {
	s.mu.Lock()
	s.RelationshipEvents = append([]RelationshipEvent{ev}, s.RelationshipEvents...)
	if len(s.RelationshipEvents) > 500 {
		s.RelationshipEvents = s.RelationshipEvents[:500]
	}
	s.dirty = true
	s.mu.Unlock()
	s.Broadcast("relationship", ev)
}

func (s *Store) RememberUser(id, username, globalName, avatar, guildName string) {
	if id == "" || username == "" {
		return
	}
	s.mu.Lock()
	now := time.Now()
	u, ok := s.RememberedUsers[id]
	if !ok {
		u = &RememberedUser{
			ID:        id,
			FirstSeen: now,
		}
		s.RememberedUsers[id] = u
	}
	u.Username = username
	if globalName != "" {
		u.GlobalName = globalName
	}
	if avatar != "" {
		u.Avatar = avatar
	}
	u.LastSeen = now
	if guildName != "" {
		found := false
		for _, g := range u.SeenGuilds {
			if g == guildName {
				found = true
				break
			}
		}
		if !found {
			u.SeenGuilds = append(u.SeenGuilds, guildName)
		}
	}
	s.dirty = true
	s.mu.Unlock()
}

func (s *Store) RecordDMStreak(channelID, userID, username string) {
	if channelID == "" {
		return
	}
	today := time.Now().Format("2006-01-02")
	yesterday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	s.mu.Lock()
	rec, ok := s.Streaks[channelID]
	if !ok {
		rec = &StreakRecord{
			ChannelID:     channelID,
			UserID:        userID,
			Username:      username,
			CurrentStreak: 1,
			BestStreak:    1,
			LastDay:       today,
		}
		s.Streaks[channelID] = rec
		s.dirty = true
	} else {
		if username != "" {
			rec.Username = username
		}
		if userID != "" {
			rec.UserID = userID
		}
		if rec.LastDay != today {
			if rec.LastDay == yesterday {
				rec.CurrentStreak++
			} else {
				rec.CurrentStreak = 1
			}
			if rec.CurrentStreak > rec.BestStreak {
				rec.BestStreak = rec.CurrentStreak
			}
			rec.LastDay = today
			s.dirty = true
		}
	}
	s.mu.Unlock()
}

func (s *Store) AddRawCapture(source, label, payload string) {
	if len(payload) > 16000 {
		payload = payload[:16000] + "... (truncated)"
	}
	rc := RawCapture{
		ID:        time.Now().Format("150405.000"),
		Source:    source,
		Label:     label,
		Payload:   payload,
		Timestamp: time.Now(),
	}
	s.mu.Lock()
	s.RawCaptures = append([]RawCapture{rc}, s.RawCaptures...)
	if len(s.RawCaptures) > 80 {
		s.RawCaptures = s.RawCaptures[:80]
	}
	s.mu.Unlock()
}

func (s *Store) resolveChannelNameLocked(guildID, channelID string) string {
	if guildID != "" {
		if g, ok := s.Guilds[guildID]; ok {
			if ch, ok2 := g.Channels[channelID]; ok2 {
				return "#" + ch.Name
			}
		}
	}
	if dm, ok := s.DMChannels[channelID]; ok {
		return "DM: " + dm
	}
	return channelID
}

func (s *Store) ResolveChannelName(guildID, channelID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.resolveChannelNameLocked(guildID, channelID)
}

func (s *Store) ResolveUserName(userID string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if u, ok := s.RememberedUsers[userID]; ok {
		if u.GlobalName != "" {
			return u.GlobalName + " (@" + u.Username + ")"
		}
		return u.Username
	}
	if name, ok := s.Friends[userID]; ok {
		return name
	}
	return userID
}

func (s *Store) UpdateVoiceSession(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Flush active voice stats if we're in a voice channel
	if s.ActiveVoiceChan == "" {
		// Close any active sessions
		for uid, started := range s.VoiceSessionWith {
			dur := int64(now.Sub(started).Seconds())
			if dur > 0 {
				s.addVoiceSecondsLocked(uid, dur, true)
			}
			delete(s.VoiceSessionWith, uid)
		}
		return
	}

	inSame := make(map[string]bool)
	for uid, vs := range s.VoiceStates {
		if uid == s.SelfID {
			continue
		}
		if vs.ChannelID == s.ActiveVoiceChan {
			inSame[uid] = true
			if _, ok := s.VoiceSessionWith[uid]; !ok {
				s.VoiceSessionWith[uid] = now
			}
		}
	}
	for uid, started := range s.VoiceSessionWith {
		if !inSame[uid] {
			dur := int64(now.Sub(started).Seconds())
			if dur > 0 {
				s.addVoiceSecondsLocked(uid, dur, true)
			}
			delete(s.VoiceSessionWith, uid)
		}
	}
}

func (s *Store) addVoiceSecondsLocked(uid string, sec int64, incSession bool) {
	rec, ok := s.VoiceStats[uid]
	if !ok {
		name := uid
		if u, ok2 := s.RememberedUsers[uid]; ok2 {
			name = u.Username
		}
		rec = &VoiceStatRecord{UserID: uid, Username: name}
		s.VoiceStats[uid] = rec
	}
	rec.TotalSeconds += sec
	if incSession {
		rec.Sessions++
	}
	rec.LastTogether = time.Now()
	s.dirty = true
}

func (s *Store) GetStats() map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var callSec int64
	if !s.CallStartTime.IsZero() && s.ActiveVoiceChan != "" {
		callSec = int64(time.Since(s.CallStartTime).Seconds())
	}
	return map[string]any{
		"self_id":           s.SelfID,
		"self_username":     s.SelfUsername,
		"gateway_connected": s.GatewayConnected,
		"proxy_active":      s.ProxyActive,
		"blocked_telemetry": s.BlockedTelemetry,
		"cleaned_urls":      s.CleanedURLs,
		"suppressed_typing": s.SuppressedTyping,
		"commands_run":      s.CommandsRun,
		"logged_events":     len(s.LoggedEvents),
		"persisted_deleted": len(s.PersistedDeleted),
		"remembered_users":  len(s.RememberedUsers),
		"guilds_count":      len(s.Guilds),
		"active_voice_chan":    s.ActiveVoiceChan,
		"call_seconds":         callSec,
		"stream_viewers":       s.StreamViewers,
		"unread_count":         len(s.UnreadChans),
		"pending_voice_rejoin": s.PendingVoiceRejoin,
		"last_voice_label":     s.LastVoiceLabel,
		"last_voice_chan":      s.LastVoiceChannelID,
		"last_voice_guild":     s.LastVoiceGuildID,
	}
}

func (s *Store) GetSnapshotForDashboard() map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()

	users := make([]*RememberedUser, 0, len(s.RememberedUsers))
	for _, u := range s.RememberedUsers {
		users = append(users, u)
	}
	sort.Slice(users, func(i, j int) bool { return users[i].LastSeen.After(users[j].LastSeen) })
	if len(users) > 300 {
		users = users[:300]
	}

	streaks := make([]*StreakRecord, 0, len(s.Streaks))
	for _, st := range s.Streaks {
		streaks = append(streaks, st)
	}
	sort.Slice(streaks, func(i, j int) bool { return streaks[i].CurrentStreak > streaks[j].CurrentStreak })

	vstats := make([]*VoiceStatRecord, 0, len(s.VoiceStats))
	for _, vs := range s.VoiceStats {
		vstats = append(vstats, vs)
	}
	sort.Slice(vstats, func(i, j int) bool { return vstats[i].TotalSeconds > vstats[j].TotalSeconds })

	presences := make([]*PresenceInfo, 0, len(s.Presences))
	for _, p := range s.Presences {
		if p.Status != "offline" && p.Status != "" {
			presences = append(presences, p)
		}
	}
	sort.Slice(presences, func(i, j int) bool { return strings.ToLower(presences[i].Username) < strings.ToLower(presences[j].Username) })

	vstates := make([]*VoiceStateInfo, 0, len(s.VoiceStates))
	for _, vs := range s.VoiceStates {
		vstates = append(vstates, vs)
	}

	guilds := make([]*GuildInfo, 0, len(s.Guilds))
	for _, g := range s.Guilds {
		guilds = append(guilds, g)
	}
	sort.Slice(guilds, func(i, j int) bool { return strings.ToLower(guilds[i].Name) < strings.ToLower(guilds[j].Name) })

	return map[string]any{
		"stats":          s.getStatsLocked(),
		"logged_events":  s.LoggedEvents,
		"relationships":  s.RelationshipEvents,
		"remembered":     users,
		"streaks":        streaks,
		"voice_stats":    vstats,
		"presences":      presences,
		"voice_states":   vstates,
		"guilds":         guilds,
		"raw_captures":   s.RawCaptures,
		"stream_viewers": s.StreamViewers,
	}
}

func (s *Store) getStatsLocked() map[string]any {
	var callSec int64
	if !s.CallStartTime.IsZero() && s.ActiveVoiceChan != "" {
		callSec = int64(time.Since(s.CallStartTime).Seconds())
	}
	return map[string]any{
		"self_id":           s.SelfID,
		"self_username":     s.SelfUsername,
		"gateway_connected": s.GatewayConnected,
		"proxy_active":      s.ProxyActive,
		"blocked_telemetry": s.BlockedTelemetry,
		"cleaned_urls":      s.CleanedURLs,
		"suppressed_typing": s.SuppressedTyping,
		"commands_run":      s.CommandsRun,
		"logged_events":     len(s.LoggedEvents),
		"persisted_deleted": len(s.PersistedDeleted),
		"remembered_users":  len(s.RememberedUsers),
		"guilds_count":      len(s.Guilds),
		"active_voice_chan":    s.ActiveVoiceChan,
		"call_seconds":         callSec,
		"stream_viewers":       s.StreamViewers,
		"unread_count":         len(s.UnreadChans),
		"pending_voice_rejoin": s.PendingVoiceRejoin,
		"last_voice_label":     s.LastVoiceLabel,
		"last_voice_chan":      s.LastVoiceChannelID,
		"last_voice_guild":     s.LastVoiceGuildID,
	}
}
