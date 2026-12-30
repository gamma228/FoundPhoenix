package plugins

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"foundphoenix/internal/commands"
	"foundphoenix/internal/config"
	"foundphoenix/internal/proxy"
	"foundphoenix/internal/store"
)

type Engine struct {
	cfg    *config.Config
	store  *store.Store
	cmds   *commands.Handler
	notify func(title, body string)

	bridgeMu sync.RWMutex
	bridge   proxy.GatewayBridge

	lastVoiceMu sync.Mutex
	lastVoice   map[string]any

	lastPresMu sync.Mutex
	lastPres   map[string]any

	hydrateMu   sync.Mutex
	hydrating   bool
	streamMu    sync.Mutex
	lastViewers map[string]bool
	guiCache    *guiCache
}

func NewEngine(cfg *config.Config, st *store.Store, cmds *commands.Handler, notify func(title, body string)) *Engine {
	e := &Engine{
		cfg:      cfg,
		store:    st,
		cmds:     cmds,
		notify:   notify,
		guiCache: newGUICache(),
	}
	go e.voiceStatsTicker()
	return e
}

func (e *Engine) voiceStatsTicker() {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for now := range t.C {
		if e.cfg.IsEnabled("VoiceStats") {
			e.store.UpdateVoiceSession(now)
		}
	}
}

func (e *Engine) toast(title, body string) {
	if e.notify != nil && e.cfg.Snapshot().NotifyToasts {
		e.notify(title, body)
	}
}

func (e *Engine) OnGatewayConnected(bridge proxy.GatewayBridge, gwURL string) {
	e.bridgeMu.Lock()
	e.bridge = bridge
	e.bridgeMu.Unlock()
	e.store.SetGatewayStatus(true, gwURL)
}

func (e *Engine) OnGatewayDisconnected(bridge proxy.GatewayBridge) {
	e.bridgeMu.Lock()
	if e.bridge != bridge {
		e.bridgeMu.Unlock()
		return
	}
	e.bridge = nil
	e.bridgeMu.Unlock()
	e.store.SetGatewayStatus(false, "")
}

func (e *Engine) SendVoiceState(guildID, channelID string, selfMute, selfDeaf bool) error {
	e.bridgeMu.RLock()
	b := e.bridge
	e.bridgeMu.RUnlock()
	if b == nil || !b.IsConnected() {
		return fmt.Errorf("gateway not connected")
	}
	var chVal any = channelID
	if channelID == "" {
		chVal = nil
	}
	var gVal any = guildID
	if guildID == "" {
		gVal = nil
	}
	payload := map[string]any{
		"op": 4,
		"d": map[string]any{
			"guild_id":   gVal,
			"channel_id": chVal,
			"self_mute":  selfMute,
			"self_deaf":  selfDeaf,
		},
	}
	raw, _ := json.Marshal(payload)
	return b.SendToUpstream(raw)
}

func (e *Engine) ReapplyFakeDeafen() {
	e.bridgeMu.RLock()
	b := e.bridge
	e.bridgeMu.RUnlock()
	if b == nil || !b.IsConnected() {
		if e.cfg.IsEnabled("FakeDeafen") {
			e.toast("FakeDeafen — нет связи с Gateway", "Нажми «Перезапустить Phoenix» в дашборде, чтобы прокси переподключился")
		}
		return
	}

	e.lastVoiceMu.Lock()
	var cp map[string]any
	if e.lastVoice != nil {
		cp = deepCloneMap(e.lastVoice)
	}
	e.lastVoiceMu.Unlock()

	// Fallback if Phoenix resumed session or joined VC before FoundPhoenix restarted
	if cp == nil {
		var gid, cid string
		var sm, sd bool
		e.store.WithRLock(func(st *store.Store) {
			gid = st.ActiveVoiceGuild
			cid = st.ActiveVoiceChan
			if cid == "" && st.SelfID != "" {
				if vs, ok := st.VoiceStates[st.SelfID]; ok && vs.ChannelID != "" {
					gid = vs.GuildID
					cid = vs.ChannelID
					sm = vs.SelfMute
					sd = vs.SelfDeaf
				}
			}
		})
		if cid == "" {
			return // Not currently in a voice channel; will apply automatically upon joining
		}
		var gVal any = gid
		if gid == "" {
			gVal = nil
		}
		cp = map[string]any{
			"guild_id":   gVal,
			"channel_id": cid,
			"self_mute":  sm,
			"self_deaf":  sd,
		}
	}

	// Don't send if we already left voice
	if ch, _ := cp["channel_id"].(string); ch == "" {
		return
	}

	if e.cfg.IsEnabled("FakeDeafen") {
		cp["self_deaf"] = true
		if e.cfg.Snapshot().FakeDeafenAlsoMute {
			cp["self_mute"] = true
		}
	}
	raw, _ := json.Marshal(map[string]any{"op": 4, "d": cp})
	if err := b.SendToUpstream(raw); err != nil {
		log.Printf("[FakeDeafen] send op 4 failed: %v", err)
	}
}

func (e *Engine) ReapplyActivityToggle() {
	e.lastPresMu.Lock()
	if e.lastPres == nil {
		e.lastPresMu.Unlock()
		return
	}
	cp := deepCloneMap(e.lastPres)
	e.lastPresMu.Unlock()

	if e.cfg.IsEnabled("GameActivityToggle") {
		cp["activities"] = []any{}
	}
	raw, _ := json.Marshal(map[string]any{"op": 3, "d": cp})
	e.bridgeMu.RLock()
	b := e.bridge
	e.bridgeMu.RUnlock()
	if b != nil && b.IsConnected() {
		_ = b.SendToUpstream(raw)
	}
}

// DismissFromChat removes persisted deleted messages from disk (and optionally log archive)
// and pushes live MESSAGE_DELETE frames to Phoenix so they vanish from chat immediately.
func (e *Engine) DismissFromChat(messageIDs []string, alsoRemoveFromLogs bool) int {
	removed := e.store.DismissDeletedMessages(messageIDs, alsoRemoveFromLogs)
	e.sendLiveDeletesToPhoenix(removed)
	return len(removed)
}

// ClearChannelDeleted dismisses all persisted deleted messages in a specific channel.
func (e *Engine) ClearChannelDeleted(channelID string, alsoRemoveFromLogs bool) int {
	removed := e.store.ClearChannelPersistedDeleted(channelID, alsoRemoveFromLogs)
	e.sendLiveDeletesToPhoenix(removed)
	return len(removed)
}

func (e *Engine) sendLiveDeletesToPhoenix(removed []store.PersistedDeletedMsg) {
	if len(removed) == 0 {
		return
	}
	e.bridgeMu.RLock()
	b := e.bridge
	e.bridgeMu.RUnlock()
	if b == nil || !b.IsConnected() {
		return
	}
	for _, rec := range removed {
		d := map[string]any{
			"id":         rec.MessageID,
			"channel_id": rec.ChannelID,
		}
		if rec.GuildID != "" {
			d["guild_id"] = rec.GuildID
		}
		frame := map[string]any{
			"op": 0,
			"t":  "MESSAGE_DELETE",
			"s":  nil,
			"d":  d,
		}
		if raw, err := json.Marshal(frame); err == nil {
			_ = b.SendToClient(raw)
		}
	}
}

// AcceptVoiceRejoin connects to the saved last voice channel on user confirmation.
func (e *Engine) AcceptVoiceRejoin() (string, error) {
	var lg, lc, label string
	e.store.WithLock(func(st *store.Store) {
		lg = st.LastVoiceGuildID
		lc = st.LastVoiceChannelID
		label = st.LastVoiceLabel
		st.PendingVoiceRejoin = false
	})
	if lc == "" {
		return "", fmt.Errorf("нет сохранённого голосового канала")
	}
	if err := e.SendVoiceState(lg, lc, false, e.cfg.IsEnabled("FakeDeafen")); err != nil {
		return "", err
	}
	e.store.Broadcast("status", e.store.GetStats())
	if label == "" {
		label = lc
	}
	return label, nil
}

// DismissVoiceRejoin hides the reconnect offer without joining.
func (e *Engine) DismissVoiceRejoin() {
	e.store.WithLock(func(st *store.Store) {
		st.PendingVoiceRejoin = false
	})
	e.store.Broadcast("status", e.store.GetStats())
}

func (e *Engine) JoinRandomVoice(guildID string) (string, error) {
	type candidate struct {
		GuildID   string
		ChannelID string
		Name      string
	}
	var cands []candidate
	e.store.WithRLock(func(st *store.Store) {
		for gid, g := range st.Guilds {
			if guildID != "" && gid != guildID {
				continue
			}
			for cid, ch := range g.Channels {
				if ch.Type == 2 {
					cands = append(cands, candidate{GuildID: gid, ChannelID: cid, Name: g.Name + " / " + ch.Name})
				}
			}
		}
	})
	if len(cands) == 0 {
		return "", fmt.Errorf("голосовые каналы не найдены")
	}
	pick := cands[rand.Intn(len(cands))]
	if err := e.SendVoiceState(pick.GuildID, pick.ChannelID, false, e.cfg.IsEnabled("FakeDeafen")); err != nil {
		return "", err
	}
	return pick.Name, nil
}

// ==================== REST REQUEST HOOKS ====================

var (
	reTrackingParams = map[string]bool{
		"utm_source": true, "utm_medium": true, "utm_campaign": true, "utm_term": true, "utm_content": true,
		"si": true, "fbclid": true, "gclid": true, "yclid": true, "igsh": true, "igshid": true,
		"feature": true, "pp": true, "ref": true, "ref_src": true, "ref_url": true, "s": true,
		"t": false,
		"spm": true, "mc_cid": true, "mc_eid": true, "_hsenc": true, "_hsmi": true,
	}
	reURL         = regexp.MustCompile(`https?://[^\s<>"]+`)
	reMsgEndpoint = regexp.MustCompile(`/api/v\d+/channels/(\d+)/messages$`)
	reTypingEndpt = regexp.MustCompile(`/api/v\d+/channels/\d+/typing$`)
	reSed         = regexp.MustCompile(`^s/([^/]+)/([^/]*)(?:/([gi]*))?$`)
	reTimeIn      = regexp.MustCompile(`@in\((\d+)([smhd])\)`)
	reTimeAt      = regexp.MustCompile(`@(?:at|time)\((\d{1,2}):(\d{2})\)`)
)

func decodeSelfIDFromToken(tok string) string {
	dot := strings.IndexByte(tok, '.')
	if dot <= 0 {
		return ""
	}
	part := tok[:dot]
	raw, err := base64.RawStdEncoding.DecodeString(part)
	if err != nil {
		raw, err = base64.StdEncoding.DecodeString(part)
		if err != nil {
			return ""
		}
	}
	id := strings.TrimSpace(string(raw))
	if len(id) < 15 || len(id) > 22 {
		return ""
	}
	for _, r := range id {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return id
}

func (e *Engine) OnRESTRequest(req *http.Request, body []byte) ([]byte, *http.Response, bool) {
	if auth := req.Header.Get("Authorization"); auth != "" && !strings.HasPrefix(auth, "Bot ") {
		prev := e.store.GetAuthToken()
		e.store.SetAuthToken(auth)
		// Immediately populate SelfID from token even if Gateway resumed without READY!
		var curSelf string
		e.store.WithRLock(func(st *store.Store) { curSelf = st.SelfID })
		if curSelf == "" {
			if decoded := decodeSelfIDFromToken(auth); decoded != "" {
				e.store.WithLock(func(st *store.Store) {
					if st.SelfID == "" {
						st.SelfID = decoded
					}
				})
				e.store.MarkDirty()
			}
		}
		if prev == "" {
			go e.hydrateMissingGuilds()
		}
	}

	path := req.URL.Path

	// 1. AntiTelemetry
	if e.cfg.IsEnabled("AntiTelemetry") {
		lp := strings.ToLower(path)
		if strings.HasSuffix(lp, "/science") ||
			strings.Contains(lp, "/metrics") ||
			strings.Contains(lp, "/sentry") ||
			strings.Contains(lp, "/error-reporting") ||
			strings.Contains(lp, "/track") {
			e.store.IncTelemetryBlocked()
			return nil, syntheticEmpty(http.StatusNoContent), true
		}
	}

	// 2. SilentTyping
	if e.cfg.IsEnabled("SilentTyping") && req.Method == http.MethodPost && reTypingEndpt.MatchString(path) {
		e.store.IncTypingSuppressed()
		return nil, syntheticEmpty(http.StatusNoContent), true
	}

	// 3. Outgoing message hooks
	if req.Method == http.MethodPost && reMsgEndpoint.MatchString(path) && strings.Contains(strings.ToLower(req.Header.Get("Content-Type")), "application/json") && len(body) > 0 {
		m := reMsgEndpoint.FindStringSubmatch(path)
		channelID := m[1]

		var payload map[string]any
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, nil, false
		}
		content, _ := payload["content"].(string)
		nonce := extractNonce(payload)
		trimmed := strings.TrimSpace(content)
		modified := false

		// 3a. SedEnhanced (s/old/new/g)
		if e.cfg.IsEnabled("SedEnhanced") && reSed.MatchString(trimmed) {
			if updated, ok := e.handleSed(channelID, trimmed); ok {
				resp := e.localEmbedResponse(channelID, nonce, "SedEnhanced", "Сообщение отредактировано:\n"+updated, 0x23A55A, "")
				return nil, resp, true
			}
		}

		// 3b. ChatCommands
		prefix := e.cfg.Snapshot().CommandPrefix
		if prefix == "" {
			prefix = "!"
		}
		if strings.HasPrefix(trimmed, prefix) && len(trimmed) > len(prefix) {
			if strings.HasPrefix(trimmed, prefix+"s ") {
				content = strings.TrimPrefix(trimmed, prefix+"s ")
				payload["content"] = content
				flags := int64(0)
				if f, ok := payload["flags"].(float64); ok {
					flags = int64(f)
				}
				payload["flags"] = flags | 4096
				modified = true
			} else if e.cfg.IsEnabled("ChatCommands") || e.cfg.IsEnabled("Translate") {
				newContent, localResp := e.handleChatCommand(channelID, nonce, trimmed, payload)
				if localResp != nil {
					return nil, localResp, true
				}
				if newContent != "" && newContent != content {
					content = newContent
					payload["content"] = content
					modified = true
				}
			}
		}

		// 3c. ClearURLs
		if e.cfg.IsEnabled("ClearURLs") && strings.Contains(content, "http") {
			cleaned, changed := cleanURLsInText(content)
			if changed {
				content = cleaned
				payload["content"] = content
				e.store.IncURLsCleaned()
				modified = true
			}
		}

		// 3d. SendTimestamps
		if e.cfg.IsEnabled("SendTimestamps") && strings.Contains(content, "@") {
			expanded, changed := expandTimestamps(content)
			if changed {
				content = expanded
				payload["content"] = content
				modified = true
			}
		}

		// 3e. SilentMessageToggle
		if e.cfg.IsEnabled("SilentMessageToggle") {
			flags := int64(0)
			if f, ok := payload["flags"].(float64); ok {
				flags = int64(f)
			}
			payload["flags"] = flags | 4096
			modified = true
		}

		if modified {
			out, err := json.Marshal(payload)
			if err == nil {
				return out, nil, false
			}
		}
	}

	return nil, nil, false
}

func (e *Engine) OnRESTResponse(req *http.Request, resp *http.Response, body []byte) []byte {
	if len(body) == 0 || resp.StatusCode >= 400 {
		return nil
	}

	modified := false
	curBody := body

	// 1. Capture REST message history & merge persisted deleted messages / edit histories across restarts!
	if req.Method == http.MethodGet && reMsgEndpoint.MatchString(req.URL.Path) {
		m := reMsgEndpoint.FindStringSubmatch(req.URL.Path)
		channelID := m[1]
		var msgs []map[string]any
		if json.Unmarshal(curBody, &msgs) == nil {
			existingIDs := make(map[string]bool, len(msgs))
			var minID, maxID uint64
			for _, msgMap := range msgs {
				e.cacheMessageMap(msgMap)
				idStr, _ := msgMap["id"].(string)
				existingIDs[idStr] = true
				if idNum, err := strconv.ParseUint(idStr, 10, 64); err == nil {
					if minID == 0 || idNum < minID {
						minID = idNum
					}
					if idNum > maxID {
						maxID = idNum
					}
				}
			}

			if e.cfg.IsEnabled("MessageLoggerEnhanced") && e.cfg.Snapshot().KeepDeletedInChat {
				merged := false

				// Re-apply persisted inline edit histories after restart
				for _, msgMap := range msgs {
					idStr, _ := msgMap["id"].(string)
					if versions := e.store.GetPersistedEdit(idStr); len(versions) > 0 {
						curContent, _ := msgMap["content"].(string)
						if !strings.Contains(curContent, "-# ✏️ ~~") {
							var histLines []string
							for _, h := range versions {
								cleanH := strings.ReplaceAll(strings.TrimSpace(h), "\n", " ")
								if len(cleanH) > 160 {
									cleanH = cleanH[:157] + "..."
								}
								if cleanH != "" {
									histLines = append(histLines, fmt.Sprintf("-# ✏️ ~~%s~~", cleanH))
								}
							}
							if len(histLines) > 0 {
								msgMap["content"] = curContent + "\n" + strings.Join(histLines, "\n")
								merged = true
							}
						}
					}
				}

				// Merge persisted deleted messages back into this channel's history window
				persisted := e.store.GetPersistedDeletedForChannel(channelID)
				if len(persisted) > 0 {
					q := req.URL.Query()
					beforeID, _ := strconv.ParseUint(q.Get("before"), 10, 64)
					afterID, _ := strconv.ParseUint(q.Get("after"), 10, 64)
					isInitialLoad := beforeID == 0 && afterID == 0 && q.Get("around") == ""
					limit := 50
					if lv, err := strconv.Atoi(q.Get("limit")); err == nil && lv > 0 {
						limit = lv
					}
					shortPage := len(msgs) < limit

					for _, rec := range persisted {
						if existingIDs[rec.MessageID] || rec.Payload == nil {
							continue
						}
						idNum, err := strconv.ParseUint(rec.MessageID, 10, 64)
						if err != nil {
							continue
						}
						include := false
						if isInitialLoad {
							if shortPage || minID == 0 || idNum >= minID {
								include = true
							}
						} else if beforeID > 0 {
							if idNum < beforeID && (shortPage || minID == 0 || idNum >= minID) {
								include = true
							}
						} else if afterID > 0 {
							if idNum > afterID && (shortPage || maxID == 0 || idNum <= maxID) {
								include = true
							}
						}
						if include {
							msgs = append(msgs, deepCloneMap(rec.Payload))
							existingIDs[rec.MessageID] = true
							merged = true
						}
					}

					if merged {
						sort.Slice(msgs, func(i, j int) bool {
							si, _ := msgs[i]["id"].(string)
							sj, _ := msgs[j]["id"].(string)
							ni, _ := strconv.ParseUint(si, 10, 64)
							nj, _ := strconv.ParseUint(sj, 10, 64)
							return ni > nj
						})
					}
				}

				if merged {
					if b, err := json.Marshal(msgs); err == nil {
						curBody = b
						modified = true
					}
				}
			}
		}
	}

	// ProfileEnhancer: inject VoiceStats, Streaks, GitHubRepos, IRememberYou, ShowTimeoutDuration into user profiles!
	if e.cfg.IsEnabled("ProfileEnhancer") && strings.Contains(strings.ToLower(req.URL.Path), "/profile") {
		if enh := e.enhanceUserProfileREST(req.URL.Path, curBody); enh != nil {
			curBody = enh
			modified = true
		}
	}

	// Decorate ALL user/member/message/profile REST responses so Phoenix's user cache stays in sync!
	if dec := e.decorateRESTBody(req.URL.Path, curBody); dec != nil {
		curBody = dec
		modified = true
	}

	if e.cfg.IsEnabled("FixImagesQuality") && bytes.Contains(curBody, []byte("media.discordapp.net")) {
		if replaced := fixMediaQualityBytes(curBody); replaced != nil {
			curBody = replaced
			modified = true
		}
	}
	if modified {
		return curBody
	}
	return nil
}

// ==================== GATEWAY SERVER EVENT HOOKS ====================

func (e *Engine) OnGatewayServerEvent(payload []byte) ([]byte, bool, [][]byte) {
	var frame map[string]any
	if err := json.Unmarshal(payload, &frame); err != nil {
		return payload, false, nil
	}

	op, _ := frame["op"].(float64)
	if int(op) != 0 {
		return payload, false, nil
	}
	evName, _ := frame["t"].(string)
	d, _ := frame["d"].(map[string]any)
	if d == nil {
		return payload, false, nil
	}

	if evName == "MESSAGE_CREATE" || evName == "MESSAGE_DELETE" || evName == "MESSAGE_UPDATE" || evName == "STREAM_UPDATE" {
		e.store.AddRawCapture("gateway", evName, string(payload))
	}

	switch evName {
	case "READY":
		e.handleReady(d)
		e.ingestPresencesRecursive(d)
		if e.decorateAnyJSON(d) {
			frame["d"] = d
			if out, err := json.Marshal(frame); err == nil {
				return out, false, nil
			}
		}

	case "READY_SUPPLEMENTAL":
		e.ingestPresencesRecursive(d)
		if e.decorateAnyJSON(d) {
			frame["d"] = d
			if out, err := json.Marshal(frame); err == nil {
				return out, false, nil
			}
		}

	case "GUILD_CREATE":
		e.handleGuildCreate(d)
		e.ingestPresencesRecursive(d)
		if e.decorateAnyJSON(d) {
			frame["d"] = d
			if out, err := json.Marshal(frame); err == nil {
				return out, false, nil
			}
		}

	case "GUILD_MEMBER_LIST_UPDATE", "GUILD_MEMBERS_CHUNK", "GUILD_MEMBER_UPDATE", "GUILD_MEMBER_ADD", "TYPING_START",
		"USER_UPDATE", "RELATIONSHIP_ADD", "RELATIONSHIP_UPDATE", "CHANNEL_CREATE", "CHANNEL_UPDATE", "THREAD_LIST_SYNC", "GUILD_UPDATE":
		if evName == "CHANNEL_CREATE" || evName == "CHANNEL_UPDATE" {
			e.upsertChannelFromMap(d)
		} else if evName == "GUILD_UPDATE" {
			e.handleGuildCreate(d)
		}
		e.ingestPresencesRecursive(d)
		if e.decorateAnyJSON(d) {
			frame["d"] = d
			if out, err := json.Marshal(frame); err == nil {
				return out, false, nil
			}
		}

	case "GUILD_DELETE":
		e.handleGuildDelete(d)

	case "CHANNEL_DELETE":
		e.handleChannelDelete(d)

	case "RELATIONSHIP_REMOVE":
		e.handleRelationshipRemove(d)

	case "PRESENCE_UPDATE":
		e.handlePresenceUpdate(d)
		if e.decorateAnyJSON(d) {
			frame["d"] = d
			if out, err := json.Marshal(frame); err == nil {
				return out, false, nil
			}
		}

	case "VOICE_STATE_UPDATE":
		e.handleVoiceStateUpdate(d)
		vsMod := false
		// FakeDeafen echo guard: when Discord echoes our own self_deaf:true back to Phoenix,
		// restore our real local self_deaf/self_mute in the downstream frame so Phoenix keeps playing audio locally
		// and does not try to undo FakeDeafen!
		if e.cfg.IsEnabled("FakeDeafen") {
			uid, _ := d["user_id"].(string)
			var selfID string
			e.store.WithRLock(func(st *store.Store) { selfID = st.SelfID })
			if uid != "" && uid == selfID {
				realDeaf := false
				realMute := false
				e.lastVoiceMu.Lock()
				if e.lastVoice != nil {
					realDeaf, _ = e.lastVoice["self_deaf"].(bool)
					realMute, _ = e.lastVoice["self_mute"].(bool)
				}
				e.lastVoiceMu.Unlock()
				if curDeaf, _ := d["self_deaf"].(bool); curDeaf != realDeaf {
					d["self_deaf"] = realDeaf
					vsMod = true
				}
				if e.cfg.Snapshot().FakeDeafenAlsoMute {
					if curMute, _ := d["self_mute"].(bool); curMute != realMute {
						d["self_mute"] = realMute
						vsMod = true
					}
				}
			}
		}
		if e.decorateAnyJSON(d) {
			vsMod = true
		}
		if vsMod {
			frame["d"] = d
			if out, err := json.Marshal(frame); err == nil {
				return out, false, nil
			}
		}

	case "STREAM_CREATE", "STREAM_UPDATE":
		e.handleStreamUpdate(d)

	case "STREAM_DELETE":
		e.handleStreamDelete(d)

	case "MESSAGE_CREATE":
		cached := e.handleMessageCreate(d)
		outPayload := payload
		msgChanged := e.enhanceIncomingMessage(d, cached)
		if e.decorateAnyJSON(d) {
			msgChanged = true
		}
		if msgChanged {
			frame["d"] = d
			if out, err := json.Marshal(frame); err == nil {
				outPayload = out
			}
		}
		if e.cfg.IsEnabled("FixImagesQuality") && bytes.Contains(outPayload, []byte("media.discordapp.net")) {
			if mod := fixMediaQualityBytes(outPayload); mod != nil {
				return mod, false, nil
			}
		}
		return outPayload, false, nil

	case "MESSAGE_UPDATE":
		out, drop, extra := e.handleMessageUpdate(frame, d, payload)
		if !drop && e.cfg.IsEnabled("PlatformIndicators") {
			var uf map[string]any
			if json.Unmarshal(out, &uf) == nil {
				if ud, ok := uf["d"].(map[string]any); ok && e.decorateAnyJSON(ud) {
					uf["d"] = ud
					if mod, err := json.Marshal(uf); err == nil {
						out = mod
					}
				}
			}
		}
		return out, drop, extra

	case "MESSAGE_DELETE":
		return e.handleMessageDelete(frame, d, payload)

	case "MESSAGE_DELETE_BULK":
		e.handleMessageDeleteBulk(d)
	}

	return payload, false, nil
}

// ==================== GATEWAY CLIENT EVENT HOOKS ====================

func (e *Engine) OnGatewayClientEvent(payload []byte) ([]byte, bool) {
	var frame map[string]any
	if err := json.Unmarshal(payload, &frame); err != nil {
		return payload, false
	}
	op, _ := frame["op"].(float64)
	d, _ := frame["d"].(map[string]any)
	if d == nil {
		return payload, false
	}

	switch int(op) {
	case 3: // PRESENCE_UPDATE
		e.lastPresMu.Lock()
		e.lastPres = deepCloneMap(d)
		e.lastPresMu.Unlock()

		if status, ok := d["status"].(string); ok {
			e.store.WithLock(func(st *store.Store) { st.SelfStatus = status })
		}

		if e.cfg.IsEnabled("GameActivityToggle") {
			d["activities"] = []any{}
			frame["d"] = d
			if out, err := json.Marshal(frame); err == nil {
				return out, false
			}
		}

	case 4: // VOICE_STATE_UPDATE
		e.lastVoiceMu.Lock()
		e.lastVoice = deepCloneMap(d)
		e.lastVoiceMu.Unlock()

		chID, _ := d["channel_id"].(string)
		gID, _ := d["guild_id"].(string)
		if chID != "" {
			label := e.store.ResolveChannelName(gID, chID)
			e.store.WithLock(func(st *store.Store) {
				st.LastVoiceGuildID = gID
				st.LastVoiceChannelID = chID
				st.LastVoiceLabel = label
				st.PendingVoiceRejoin = false
			})
			e.store.MarkDirty()
		}

		if e.cfg.IsEnabled("FakeDeafen") && chID != "" {
			d["self_deaf"] = true
			if e.cfg.Snapshot().FakeDeafenAlsoMute {
				d["self_mute"] = true
			}
			frame["d"] = d
			if out, err := json.Marshal(frame); err == nil {
				return out, false
			}
		}
	}

	return payload, false
}

// ==================== GATEWAY EVENT HANDLERS ====================

func (e *Engine) handleReady(d map[string]any) {
	if user, ok := d["user"].(map[string]any); ok {
		uid, _ := user["id"].(string)
		uname, _ := user["username"].(string)
		e.store.WithLock(func(st *store.Store) {
			st.SelfID = uid
			st.SelfUsername = uname
		})
	}

	// Build user index from d["users"] (Discord Phoenix v9 normalizes users here instead of nesting them)
	userByID := make(map[string]map[string]any)
	if users, ok := d["users"].([]any); ok {
		for _, item := range users {
			if um, ok := item.(map[string]any); ok {
				if uid, _ := um["id"].(string); uid != "" {
					userByID[uid] = um
					un, _ := um["username"].(string)
					gn, _ := um["global_name"].(string)
					av, _ := um["avatar"].(string)
					go e.store.RememberUser(uid, un, gn, av, "")
				}
			}
		}
	}

	if rels, ok := d["relationships"].([]any); ok {
		e.store.WithLock(func(st *store.Store) {
			for _, item := range rels {
				rm, _ := item.(map[string]any)
				if rm == nil {
					continue
				}
				uid, _ := rm["user_id"].(string)
				if uid == "" {
					uid, _ = rm["id"].(string)
				}
				u, _ := rm["user"].(map[string]any)
				if u == nil {
					u = userByID[uid]
				}
				if u != nil {
					uname, _ := u["username"].(string)
					gname, _ := u["global_name"].(string)
					av, _ := u["avatar"].(string)
					if uname != "" {
						st.Friends[uid] = uname
					}
					go e.store.RememberUser(uid, uname, gname, av, "")
				}
			}
		})
	}

	if privs, ok := d["private_channels"].([]any); ok {
		e.store.WithLock(func(st *store.Store) {
			for _, item := range privs {
				cm, _ := item.(map[string]any)
				if cm == nil {
					continue
				}
				cid, _ := cm["id"].(string)
				name, _ := cm["name"].(string)
				var names []string
				if recs, ok := cm["recipients"].([]any); ok && len(recs) > 0 {
					for _, r := range recs {
						if rm, ok := r.(map[string]any); ok {
							un, _ := rm["username"].(string)
							rid, _ := rm["id"].(string)
							if un != "" {
								names = append(names, un)
							}
							if len(recs) == 1 && rid != "" {
								st.DMRecipients[cid] = rid
							}
						}
					}
				} else if rids, ok := cm["recipient_ids"].([]any); ok && len(rids) > 0 {
					for _, rawID := range rids {
						rid, _ := rawID.(string)
						if rid == "" {
							continue
						}
						if len(rids) == 1 {
							st.DMRecipients[cid] = rid
						}
						if u, ok := userByID[rid]; ok {
							if gn, _ := u["global_name"].(string); gn != "" {
								names = append(names, gn)
							} else if un, _ := u["username"].(string); un != "" {
								names = append(names, un)
							}
						}
					}
				}
				if name == "" && len(names) > 0 {
					name = strings.Join(names, ", ")
				}
				if cid != "" && name != "" {
					st.DMChannels[cid] = name
				}
			}
		})
	}

	if guilds, ok := d["guilds"].([]any); ok {
		for _, g := range guilds {
			if gm, ok := g.(map[string]any); ok {
				e.handleGuildCreate(gm)
			}
		}
	}

	if rsObj, ok := d["read_state"].(map[string]any); ok {
		if entries, ok := rsObj["entries"].([]any); ok {
			e.store.WithLock(func(st *store.Store) {
				for _, en := range entries {
					em, _ := en.(map[string]any)
					if em == nil {
						continue
					}
					cid, _ := em["id"].(string)
					lmid, _ := em["last_message_id"].(string)
					if cid != "" && lmid != "" {
						st.UnreadChans[cid] = lmid
					}
				}
			})
		}
	}

	if e.cfg.IsEnabled("VoiceRejoin") {
		var lg, lc, savedLabel string
		e.store.WithRLock(func(st *store.Store) {
			lg = st.LastVoiceGuildID
			lc = st.LastVoiceChannelID
			savedLabel = st.LastVoiceLabel
		})
		if lc != "" {
			label := e.store.ResolveChannelName(lg, lc)
			if label == lc && savedLabel != "" {
				label = savedLabel
			}
			e.store.WithLock(func(st *store.Store) {
				st.LastVoiceLabel = label
				st.PendingVoiceRejoin = true
			})
			e.toast("VoiceRejoin — переподключиться?", fmt.Sprintf("Последний войс: %s. Подтверди в дашборде, Alt+P или !rejoin", label))
		}
	}

	// Hydrate any partial guilds (data_mode: "partial") via REST so ServerInfo, ShowHiddenChannels & RandomVoice always work!
	go e.hydrateMissingGuilds()

	e.store.Broadcast("ready", e.store.GetStats())
}

func parseChannelInfo(gid string, cm map[string]any) (store.ChannelInfo, bool) {
	cid, _ := cm["id"].(string)
	if cid == "" {
		return store.ChannelInfo{}, false
	}
	if gid == "" {
		gid, _ = cm["guild_id"].(string)
	}
	cname, _ := cm["name"].(string)
	ctype, _ := cm["type"].(float64)
	topic, _ := cm["topic"].(string)
	parent, _ := cm["parent_id"].(string)
	ulim, _ := cm["user_limit"].(float64)
	br, _ := cm["bitrate"].(float64)

	hidden := false
	owCount := 0
	if ows, ok := cm["permission_overwrites"].([]any); ok {
		owCount = len(ows)
		for _, ow := range ows {
			if om, ok := ow.(map[string]any); ok {
				owID, _ := om["id"].(string)
				denyStr, _ := om["deny"].(string)
				if owID == gid && denyStr != "" {
					if denyInt, err := strconv.ParseInt(denyStr, 10, 64); err == nil && (denyInt&1024) != 0 {
						hidden = true
					}
				}
			}
		}
	}

	return store.ChannelInfo{
		ID:                   cid,
		GuildID:              gid,
		Name:                 cname,
		Type:                 int(ctype),
		Topic:                topic,
		ParentID:             parent,
		UserLimit:            int(ulim),
		Bitrate:              int(br),
		Hidden:               hidden,
		PermissionOverwrites: owCount,
	}, true
}

func (e *Engine) upsertChannelFromMap(cm map[string]any) {
	gid, _ := cm["guild_id"].(string)
	if gid == "" {
		return
	}
	ch, ok := parseChannelInfo(gid, cm)
	if !ok {
		return
	}
	e.store.WithLock(func(st *store.Store) {
		g, exists := st.Guilds[gid]
		if !exists {
			g = &store.GuildInfo{ID: gid, Channels: make(map[string]store.ChannelInfo)}
			st.Guilds[gid] = g
		}
		if g.Channels == nil {
			g.Channels = make(map[string]store.ChannelInfo)
		}
		g.Channels[ch.ID] = ch
	})
	e.store.MarkDirty()
}

func (e *Engine) handleGuildCreate(d map[string]any) {
	gid, _ := d["id"].(string)
	if gid == "" {
		return
	}
	props, _ := d["properties"].(map[string]any)
	src := d
	if props != nil {
		src = props
	}
	name, _ := src["name"].(string)
	icon, _ := src["icon"].(string)
	ownerID, _ := src["owner_id"].(string)
	mc, _ := d["member_count"].(float64)
	if mc == 0 {
		mc, _ = src["approximate_member_count"].(float64)
	}
	tier, _ := src["premium_tier"].(float64)
	boosts, _ := src["premium_subscription_count"].(float64)

	parsedChans := make(map[string]store.ChannelInfo)
	if chans, ok := d["channels"].([]any); ok {
		for _, c := range chans {
			if cm, ok := c.(map[string]any); ok {
				if ci, ok2 := parseChannelInfo(gid, cm); ok2 {
					parsedChans[ci.ID] = ci
				}
			}
		}
	}
	if pu, ok := d["partial_updates"].(map[string]any); ok {
		if chans, ok := pu["channels"].([]any); ok {
			for _, c := range chans {
				if cm, ok := c.(map[string]any); ok {
					if ci, ok2 := parseChannelInfo(gid, cm); ok2 {
						parsedChans[ci.ID] = ci
					}
				}
			}
		}
	}

	parsedRoles := make(map[string]store.RoleInfo)
	collectRoles := func(raw any) {
		arr, ok := raw.([]any)
		if !ok {
			return
		}
		for _, r := range arr {
			rm, _ := r.(map[string]any)
			if rm == nil {
				continue
			}
			rid, _ := rm["id"].(string)
			rname, _ := rm["name"].(string)
			rpos, _ := rm["position"].(float64)
			rcol, _ := rm["color"].(float64)
			if rid != "" && rname != "" {
				parsedRoles[rid] = store.RoleInfo{
					ID:       rid,
					Name:     rname,
					Position: int(rpos),
					Color:    int(rcol),
				}
			}
		}
	}
	collectRoles(d["roles"])
	if pu, ok := d["partial_updates"].(map[string]any); ok {
		collectRoles(pu["roles"])
	}

	// Merge into existing GuildInfo so data_mode:"partial" NEVER wipes previously hydrated name/channels/roles!
	e.store.WithLock(func(st *store.Store) {
		g, exists := st.Guilds[gid]
		if !exists {
			g = &store.GuildInfo{ID: gid, Channels: make(map[string]store.ChannelInfo), Roles: make(map[string]store.RoleInfo)}
			st.Guilds[gid] = g
		}
		if g.Channels == nil {
			g.Channels = make(map[string]store.ChannelInfo)
		}
		if g.Roles == nil {
			g.Roles = make(map[string]store.RoleInfo)
		}
		if name != "" {
			g.Name = name
		}
		if icon != "" {
			g.Icon = icon
		}
		if ownerID != "" {
			g.OwnerID = ownerID
		}
		if int(mc) > 0 {
			g.MemberCount = int(mc)
		}
		if int(tier) > 0 {
			g.BoostTier = int(tier)
		}
		if int(boosts) > 0 {
			g.BoostCount = int(boosts)
		}
		for cid, ci := range parsedChans {
			g.Channels[cid] = ci
		}
		for rid, ri := range parsedRoles {
			g.Roles[rid] = ri
		}
	})
	e.store.MarkDirty()

	if vss, ok := d["voice_states"].([]any); ok {
		for _, vs := range vss {
			if vm, ok := vs.(map[string]any); ok {
				vm["guild_id"] = gid
				e.handleVoiceStateUpdate(vm)
			}
		}
	}
}

func (e *Engine) hydrateMissingGuilds() {
	if e.store.GetAuthToken() == "" {
		return
	}
	e.hydrateMu.Lock()
	if e.hydrating {
		e.hydrateMu.Unlock()
		return
	}
	e.hydrating = true
	e.hydrateMu.Unlock()
	defer func() {
		e.hydrateMu.Lock()
		e.hydrating = false
		e.hydrateMu.Unlock()
	}()

	var missing []string
	e.store.WithRLock(func(st *store.Store) {
		for gid, g := range st.Guilds {
			if g.Name == "" || len(g.Channels) == 0 || len(g.Roles) == 0 {
				missing = append(missing, gid)
			}
		}
	})
	if len(missing) == 0 {
		return
	}
	log.Printf("[Hydrate] fetching metadata & channels for %d partial guilds...", len(missing))
	for _, gid := range missing {
		e.hydrateSingleGuild(gid)
		time.Sleep(260 * time.Millisecond) // polite rate-limit pacing
	}
	e.store.SaveAsync()
	e.store.Broadcast("ready", e.store.GetStats())
}

func (e *Engine) hydrateSingleGuild(gid string) *store.GuildInfo {
	if gid == "" || e.store.GetAuthToken() == "" {
		return nil
	}
	if rawG, status, err := e.cmds.DiscordAPI(http.MethodGet, fmt.Sprintf("/guilds/%s?with_counts=true", gid), nil); err == nil && status == 200 {
		var gm map[string]any
		if json.Unmarshal(rawG, &gm) == nil {
			e.handleGuildCreate(gm)
		}
	}
	if rawC, status, err := e.cmds.DiscordAPI(http.MethodGet, fmt.Sprintf("/guilds/%s/channels", gid), nil); err == nil && status == 200 {
		var chans []any
		if json.Unmarshal(rawC, &chans) == nil {
			e.handleGuildCreate(map[string]any{"id": gid, "channels": chans})
		}
	}
	var out *store.GuildInfo
	e.store.WithRLock(func(st *store.Store) {
		if g, ok := st.Guilds[gid]; ok {
			cp := *g
			out = &cp
		}
	})
	return out
}

func (e *Engine) resolveGuildForChannel(channelID string) *store.GuildInfo {
	var found *store.GuildInfo
	e.store.WithRLock(func(st *store.Store) {
		for _, g := range st.Guilds {
			if _, ok := g.Channels[channelID]; ok && g.Name != "" {
				cp := *g
				found = &cp
				break
			}
		}
	})
	if found != nil {
		return found
	}
	// On-demand REST resolution so !serverinfo & !hidden ALWAYS work even on partial guilds!
	rawCh, status, err := e.cmds.DiscordAPI(http.MethodGet, "/channels/"+channelID, nil)
	if err != nil || status != 200 {
		return nil
	}
	var chObj map[string]any
	if json.Unmarshal(rawCh, &chObj) != nil {
		return nil
	}
	gid, _ := chObj["guild_id"].(string)
	if gid == "" {
		return nil
	}
	return e.hydrateSingleGuild(gid)
}

func (e *Engine) handleGuildDelete(d map[string]any) {
	gid, _ := d["id"].(string)
	unavail, _ := d["unavailable"].(bool)
	if unavail || gid == "" {
		return
	}
	var gname string
	e.store.WithLock(func(st *store.Store) {
		if g, ok := st.Guilds[gid]; ok {
			gname = g.Name
			delete(st.Guilds, gid)
		}
	})
	if gname == "" {
		gname = gid
	}
	if e.cfg.IsEnabled("RelationshipNotifier") {
		ev := store.RelationshipEvent{
			ID:         fmt.Sprintf("g_%d", time.Now().UnixNano()),
			Kind:       "guild_removed",
			TargetID:   gid,
			TargetName: gname,
			Details:    "Вы вышли или были кикнуты/забанены с сервера",
			Timestamp:  time.Now(),
		}
		e.store.AddRelationshipEvent(ev)
		e.toast("RelationshipNotifier", "Удалены с сервера: "+gname)
	}
}

func (e *Engine) handleChannelDelete(d map[string]any) {
	cid, _ := d["id"].(string)
	ctype, _ := d["type"].(float64)
	if int(ctype) == 3 && e.cfg.IsEnabled("RelationshipNotifier") {
		name, _ := d["name"].(string)
		if name == "" {
			name = e.store.ResolveChannelName("", cid)
		}
		ev := store.RelationshipEvent{
			ID:         fmt.Sprintf("c_%d", time.Now().UnixNano()),
			Kind:       "group_removed",
			TargetID:   cid,
			TargetName: name,
			Details:    "Удалены из группового чата",
			Timestamp:  time.Now(),
		}
		e.store.AddRelationshipEvent(ev)
		e.toast("RelationshipNotifier", "Удалены из группы: "+name)
	}
}

func (e *Engine) handleRelationshipRemove(d map[string]any) {
	uid, _ := d["id"].(string)
	rtype, _ := d["type"].(float64)
	if uid == "" || int(rtype) != 1 {
		return
	}
	name := e.store.ResolveUserName(uid)
	e.store.WithLock(func(st *store.Store) { delete(st.Friends, uid) })
	if e.cfg.IsEnabled("RelationshipNotifier") {
		ev := store.RelationshipEvent{
			ID:         fmt.Sprintf("f_%d", time.Now().UnixNano()),
			Kind:       "friend_removed",
			TargetID:   uid,
			TargetName: name,
			Details:    "Удалил(а) вас из друзей",
			Timestamp:  time.Now(),
		}
		e.store.AddRelationshipEvent(ev)
		e.toast("RelationshipNotifier", fmt.Sprintf("%s удалил(а) вас из друзей", name))
	}
}

func (e *Engine) handlePresenceUpdate(d map[string]any) {
	u, _ := d["user"].(map[string]any)
	if u == nil {
		return
	}
	uid, _ := u["id"].(string)
	if uid == "" {
		return
	}
	status, _ := d["status"].(string)
	cs := make(map[string]string)
	if csRaw, ok := d["client_status"].(map[string]any); ok {
		for k, v := range csRaw {
			if s, ok := v.(string); ok {
				cs[k] = s
			}
		}
	}
	actName := ""
	if acts, ok := d["activities"].([]any); ok && len(acts) > 0 {
		if a0, ok := acts[0].(map[string]any); ok {
			actName, _ = a0["name"].(string)
		}
	}
	uname := e.store.ResolveUserName(uid)
	if un, ok := u["username"].(string); ok && un != "" {
		uname = un
	}
	e.store.WithLock(func(st *store.Store) {
		st.Presences[uid] = &store.PresenceInfo{
			UserID:       uid,
			Username:     uname,
			Status:       status,
			ClientStatus: cs,
			Activity:     actName,
			UpdatedAt:    time.Now(),
		}
	})
}

func (e *Engine) handleVoiceStateUpdate(d map[string]any) {
	uid, _ := d["user_id"].(string)
	gid, _ := d["guild_id"].(string)
	cid, _ := d["channel_id"].(string)
	if uid == "" {
		return
	}

	sm, _ := d["self_mute"].(bool)
	sd, _ := d["self_deaf"].(bool)
	ss, _ := d["self_stream"].(bool)
	sv, _ := d["self_video"].(bool)

	if mem, ok := d["member"].(map[string]any); ok {
		if u, ok := mem["user"].(map[string]any); ok {
			un, _ := u["username"].(string)
			gn, _ := u["global_name"].(string)
			av, _ := u["avatar"].(string)
			go e.store.RememberUser(uid, un, gn, av, "")
		}
	}

	var prevChan, selfID, gName, cName string
	e.store.WithLock(func(st *store.Store) {
		selfID = st.SelfID
		if prev, ok := st.VoiceStates[uid]; ok {
			prevChan = prev.ChannelID
		}
		if g, ok := st.Guilds[gid]; ok {
			gName = g.Name
			if ch, ok2 := g.Channels[cid]; ok2 {
				cName = ch.Name
			}
		}
		if cid == "" {
			delete(st.VoiceStates, uid)
		} else {
			st.VoiceStates[uid] = &store.VoiceStateInfo{
				UserID: uid, Username: uid, GuildID: gid, GuildName: gName,
				ChannelID: cid, ChannelName: cName,
				SelfMute: sm, SelfDeaf: sd, SelfStream: ss, SelfVideo: sv,
				JoinedAt: time.Now(),
			}
		}

		if uid == selfID {
			if cid == "" {
				st.ActiveVoiceChan = ""
				st.ActiveVoiceGuild = ""
				st.CallStartTime = time.Time{}
			} else if st.ActiveVoiceChan != cid {
				st.ActiveVoiceChan = cid
				st.ActiveVoiceGuild = gid
				if st.CallStartTime.IsZero() {
					st.CallStartTime = time.Now()
				}
			}
		}
	})

	resolvedName := e.store.ResolveUserName(uid)
	e.store.WithLock(func(st *store.Store) {
		if vs, ok := st.VoiceStates[uid]; ok {
			vs.Username = resolvedName
		}
	})

	if e.cfg.IsEnabled("VoiceStats") {
		e.store.UpdateVoiceSession(time.Now())
	}

	cfgSnap := e.cfg.Snapshot()

	if e.cfg.IsEnabled("FollowVoiceUser") && cfgSnap.FollowUserID != "" && uid == cfgSnap.FollowUserID && cid != "" && cid != prevChan {
		go func() {
			if err := e.SendVoiceState(gid, cid, false, e.cfg.IsEnabled("FakeDeafen")); err == nil {
				e.toast("FollowVoiceUser", fmt.Sprintf("Перешёл за %s в #%s", resolvedName, cName))
			}
		}()
	}

	if e.cfg.IsEnabled("WaitForSlot") && cfgSnap.WaitSlotChannelID != "" && prevChan == cfgSnap.WaitSlotChannelID && cid != prevChan {
		var userLimit, currentCount int
		targetGuild := cfgSnap.WaitSlotGuildID
		e.store.WithRLock(func(st *store.Store) {
			for gID, g := range st.Guilds {
				if ch, ok := g.Channels[cfgSnap.WaitSlotChannelID]; ok {
					userLimit = ch.UserLimit
					if targetGuild == "" {
						targetGuild = gID
					}
				}
			}
			for _, vs := range st.VoiceStates {
				if vs.ChannelID == cfgSnap.WaitSlotChannelID {
					currentCount++
				}
			}
		})
		if userLimit == 0 || currentCount < userLimit {
			go func() {
				if err := e.SendVoiceState(targetGuild, cfgSnap.WaitSlotChannelID, false, e.cfg.IsEnabled("FakeDeafen")); err == nil {
					_ = e.cfg.SetPlugin("WaitForSlot", false)
					e.toast("WaitForSlot", "Место освободилось — подключил тебя в канал!")
				}
			}()
		}
	}

	e.store.Broadcast("voice_update", e.store.GetStats())
}

func (e *Engine) handleStreamUpdate(d map[string]any) {
	if !e.cfg.IsEnabled("WhosWatching") {
		return
	}
	sk, _ := d["stream_key"].(string)
	var selfID string
	e.store.WithRLock(func(st *store.Store) { selfID = st.SelfID })
	if selfID != "" && !strings.HasSuffix(sk, ":"+selfID) {
		return
	}

	rawViewers, _ := d["viewer_ids"].([]any)
	curSet := make(map[string]bool, len(rawViewers))
	var viewerNames []string
	var newlyJoined []string

	e.streamMu.Lock()
	if e.lastViewers == nil {
		e.lastViewers = make(map[string]bool)
	}
	for _, v := range rawViewers {
		if id, ok := v.(string); ok {
			curSet[id] = true
			name := e.store.ResolveUserName(id)
			viewerNames = append(viewerNames, name)
			if !e.lastViewers[id] {
				newlyJoined = append(newlyJoined, name)
			}
		}
	}
	e.lastViewers = curSet
	e.streamMu.Unlock()

	e.store.WithLock(func(st *store.Store) {
		st.StreamViewers = viewerNames
	})
	e.store.Broadcast("stream_viewers", viewerNames)

	if len(newlyJoined) > 0 {
		e.toast("WhosWatching", "Подключился к твоему стриму: "+strings.Join(newlyJoined, ", "))
	}
}

func (e *Engine) handleStreamDelete(d map[string]any) {
	sk, _ := d["stream_key"].(string)
	var selfID string
	e.store.WithRLock(func(st *store.Store) { selfID = st.SelfID })
	if selfID != "" && sk != "" && !strings.HasSuffix(sk, ":"+selfID) {
		return
	}
	e.streamMu.Lock()
	e.lastViewers = make(map[string]bool)
	e.streamMu.Unlock()
	e.store.WithLock(func(st *store.Store) { st.StreamViewers = nil })
	e.store.Broadcast("stream_viewers", []string{})
}

func (e *Engine) handleMessageCreate(d map[string]any) *store.CachedMessage {
	msg := e.cacheMessageMap(d)
	if msg == nil {
		return nil
	}

	e.store.WithLock(func(st *store.Store) {
		if msg.AuthorID != st.SelfID {
			st.UnreadChans[msg.ChannelID] = msg.ID
		}
	})

	if e.cfg.IsEnabled("Streaks") && msg.GuildID == "" {
		var recID, recName string
		e.store.WithRLock(func(st *store.Store) {
			recID = st.DMRecipients[msg.ChannelID]
			recName = st.DMChannels[msg.ChannelID]
		})
		if recName == "" {
			recName = msg.AuthorName
		}
		e.store.RecordDMStreak(msg.ChannelID, recID, recName)
	}

	if e.cfg.IsEnabled("BypassStatus") {
		cfgSnap := e.cfg.Snapshot()
		var selfID string
		e.store.WithRLock(func(st *store.Store) { selfID = st.SelfID })
		if msg.AuthorID != selfID {
			matched := false
			for _, u := range cfgSnap.BypassStatusUsers {
				if u == msg.AuthorID {
					matched = true
					break
				}
			}
			for _, c := range cfgSnap.BypassStatusChannels {
				if c == msg.ChannelID {
					matched = true
					break
				}
			}
			if matched {
				preview := msg.Content
				if len(preview) > 120 {
					preview = preview[:117] + "..."
				}
				e.toast("BypassStatus • "+msg.AuthorName, preview)
			}
		}
	}
	return msg
}

// handleMessageUpdate logs edit history AND injects Equicord-style inline old content into Phoenix chat!
func (e *Engine) handleMessageUpdate(frame map[string]any, d map[string]any, raw []byte) ([]byte, bool, [][]byte) {
	id, _ := d["id"].(string)
	newContent, hasContent := d["content"].(string)
	if id == "" || !hasContent {
		return raw, false, nil
	}

	old := e.store.GetMessage(id)
	if old == nil || old.Content == newContent {
		return raw, false, nil
	}

	// Update cache with new clean content & append previous version to history
	prevContent := old.Content
	old.EditHistory = append(old.EditHistory, prevContent)
	if len(old.EditHistory) > 5 {
		old.EditHistory = old.EditHistory[len(old.EditHistory)-5:]
	}
	old.Content = newContent
	if old.RawMap != nil {
		for k, v := range d {
			old.RawMap[k] = v
		}
		old.RawMap["content"] = newContent
	}
	e.store.CacheMessage(old)

	if !e.cfg.IsEnabled("MessageLoggerEnhanced") {
		return raw, false, nil
	}

	e.store.AddLoggedEvent(store.LoggedEvent{
		ID:           fmt.Sprintf("edit_%d", time.Now().UnixNano()),
		Type:         "edit",
		MessageID:    id,
		ChannelID:    old.ChannelID,
		GuildID:      old.GuildID,
		AuthorID:     old.AuthorID,
		AuthorName:   old.AuthorName,
		AuthorAvatar: old.AuthorAvatar,
		OldContent:   prevContent,
		NewContent:   newContent,
		Timestamp:    time.Now(),
	})
	e.store.SavePersistedEdit(id, old.ChannelID, old.EditHistory)

	// Equicord-style inline edit history right inside Phoenix chat!
	if e.cfg.Snapshot().KeepDeletedInChat {
		var histLines []string
		for _, h := range old.EditHistory {
			cleanH := strings.ReplaceAll(strings.TrimSpace(h), "\n", " ")
			if len(cleanH) > 160 {
				cleanH = cleanH[:157] + "..."
			}
			if cleanH != "" {
				histLines = append(histLines, fmt.Sprintf("-# ✏️ ~~%s~~", cleanH))
			}
		}
		if len(histLines) > 0 {
			dCopy := deepCloneMap(d)
			dCopy["content"] = newContent + "\n" + strings.Join(histLines, "\n")
			fCopy := deepCloneMap(frame)
			fCopy["d"] = dCopy
			if out, err := json.Marshal(fCopy); err == nil {
				return out, false, nil
			}
		}
	}

	return raw, false, nil
}

// handleMessageDelete logs deletions AND transforms MESSAGE_DELETE into a schema-complete
// MESSAGE_UPDATE with a red-bordered Embed + strikethrough so Phoenix clearly marks it!
func (e *Engine) handleMessageDelete(frame map[string]any, d map[string]any, raw []byte) ([]byte, bool, [][]byte) {
	if !e.cfg.IsEnabled("MessageLoggerEnhanced") {
		return raw, false, nil
	}
	id, _ := d["id"].(string)
	cid, _ := d["channel_id"].(string)
	gid, _ := d["guild_id"].(string)
	cached := e.store.GetMessage(id)

	evType := "delete"
	oldContent := "(сообщение не было в кэше)"
	authorID, authorName, authorAvatar := "", "Unknown", ""
	var atts []store.Attachment

	if cached != nil {
		oldContent = cached.Content
		authorID = cached.AuthorID
		authorName = cached.AuthorName
		authorAvatar = cached.AuthorAvatar
		atts = cached.Attachments
		if cached.MentionsMe && time.Since(cached.Timestamp) < 15*time.Second {
			evType = "ghost_ping"
			e.toast("Ghost Ping от "+authorName, oldContent)
		}
	}

	e.store.AddLoggedEvent(store.LoggedEvent{
		ID:           fmt.Sprintf("del_%d", time.Now().UnixNano()),
		Type:         evType,
		MessageID:    id,
		ChannelID:    cid,
		GuildID:      gid,
		AuthorID:     authorID,
		AuthorName:   authorName,
		AuthorAvatar: authorAvatar,
		OldContent:   oldContent,
		Attachments:  atts,
		Timestamp:    time.Now(),
	})

	cfgSnap := e.cfg.Snapshot()
	if cfgSnap.KeepDeletedInChat && cached != nil && cached.RawMap != nil {
		// Clone FULL original Discord message object so Phoenix's strict Rust serde accepts it 100%!
		fullMsg := deepCloneMap(cached.RawMap)
		fullMsg["id"] = id
		fullMsg["channel_id"] = cid
		if gid != "" {
			fullMsg["guild_id"] = gid
		}
		nowStr := time.Now().UTC().Format(time.RFC3339Nano)
		fullMsg["edited_timestamp"] = nowStr

		timeTag := time.Now().Format("15:04:05")
		prefix := cfgSnap.DeletedPrefix
		if prefix == "" {
			prefix = "🗑 [УДАЛЕНО]"
		}
		embedColor := 0xF23F43 // Equicord Danger Red
		footerText := fmt.Sprintf("🗑 Удалено в %s • FoundPhoenix MessageLogger", timeTag)
		if evType == "ghost_ping" {
			embedColor = 0xD946EF // Vivid Purple for Ghost Ping
			footerText = fmt.Sprintf("👻 Ghost Ping • Удалено в %s • FoundPhoenix", timeTag)
		}

		// Strikethrough original content + clear subtext marker
		if strings.TrimSpace(cached.Content) != "" {
			fullMsg["content"] = fmt.Sprintf("~~%s~~\n-# %s (%s)", cached.Content, strings.TrimSpace(prefix), timeTag)
		} else {
			fullMsg["content"] = fmt.Sprintf("-# %s (%s)", strings.TrimSpace(prefix), timeTag)
		}

		// Append a native red-bordered Embed so deleted messages pop visually just like Equicord!
		delDesc := cached.Content
		if delDesc == "" {
			delDesc = "*(без текста / только вложения)*"
		}
		if len(cached.Attachments) > 0 {
			var attLinks []string
			for _, a := range cached.Attachments {
				attLinks = append(attLinks, fmt.Sprintf("📎 [%s](%s)", a.Filename, a.URL))
			}
			delDesc += "\n" + strings.Join(attLinks, "\n")
		}
		if len(delDesc) > 3800 {
			delDesc = delDesc[:3797] + "..."
		}

		delEmbed := map[string]any{
			"type":        "rich",
			"color":       embedColor,
			"description": delDesc,
			"footer": map[string]any{
				"text": footerText,
			},
		}

		var embeds []any
		if existing, ok := fullMsg["embeds"].([]any); ok {
			embeds = append(embeds, existing...)
		}
		embeds = append(embeds, delEmbed)
		fullMsg["embeds"] = embeds

		// Persist full deleted message to disk so it survives Discord restarts & PC reboots!
		e.store.SavePersistedDeleted(&store.PersistedDeletedMsg{
			MessageID: id,
			ChannelID: cid,
			GuildID:   gid,
			AuthorID:  authorID,
			DeletedAt: time.Now(),
			Payload:   deepCloneMap(fullMsg),
		})

		updFrame := map[string]any{
			"op": 0,
			"t":  "MESSAGE_UPDATE",
			"s":  frame["s"],
			"d":  fullMsg,
		}
		if out, err := json.Marshal(updFrame); err == nil {
			return out, false, nil
		}
	}

	return raw, false, nil
}

func (e *Engine) handleMessageDeleteBulk(d map[string]any) {
	if !e.cfg.IsEnabled("MessageLoggerEnhanced") {
		return
	}
	cid, _ := d["channel_id"].(string)
	gid, _ := d["guild_id"].(string)
	ids, _ := d["ids"].([]any)
	for _, rawID := range ids {
		id, _ := rawID.(string)
		cached := e.store.GetMessage(id)
		if cached != nil {
			e.store.AddLoggedEvent(store.LoggedEvent{
				ID:           fmt.Sprintf("bdel_%s_%d", id, time.Now().UnixNano()),
				Type:         "bulk_delete",
				MessageID:    id,
				ChannelID:    cid,
				GuildID:      gid,
				AuthorID:     cached.AuthorID,
				AuthorName:   cached.AuthorName,
				AuthorAvatar: cached.AuthorAvatar,
				OldContent:   cached.Content,
				Attachments:  cached.Attachments,
				Timestamp:    time.Now(),
			})
		}
	}
}

func (e *Engine) cacheMessageMap(d map[string]any) *store.CachedMessage {
	id, _ := d["id"].(string)
	cid, _ := d["channel_id"].(string)
	if id == "" || cid == "" {
		return nil
	}
	gid, _ := d["guild_id"].(string)
	content, _ := d["content"].(string)

	var authorID, authorName, authorGlobal, authorAvatar string
	if a, ok := d["author"].(map[string]any); ok {
		authorID, _ = a["id"].(string)
		authorName, _ = a["username"].(string)
		authorGlobal, _ = a["global_name"].(string)
		authorAvatar, _ = a["avatar"].(string)
		if e.cfg.IsEnabled("IRememberYou") {
			gName := ""
			if gid != "" {
				e.store.WithRLock(func(st *store.Store) {
					if g, ok := st.Guilds[gid]; ok {
						gName = g.Name
					}
				})
			}
			go e.store.RememberUser(authorID, authorName, authorGlobal, authorAvatar, gName)
		}
	}

	var atts []store.Attachment
	if rawAtts, ok := d["attachments"].([]any); ok {
		for _, item := range rawAtts {
			am, _ := item.(map[string]any)
			if am == nil {
				continue
			}
			aid, _ := am["id"].(string)
			fn, _ := am["filename"].(string)
			u, _ := am["url"].(string)
			pu, _ := am["proxy_url"].(string)
			ct, _ := am["content_type"].(string)
			sz, _ := am["size"].(float64)
			atts = append(atts, store.Attachment{
				ID: aid, Filename: fn, URL: u, ProxyURL: pu, ContentType: ct, Size: int64(sz),
			})
		}
	}

	var selfID string
	e.store.WithRLock(func(st *store.Store) { selfID = st.SelfID })
	mentionsMe := false
	if selfID != "" {
		if strings.Contains(content, "<@"+selfID+">") || strings.Contains(content, "<@!"+selfID+">") {
			mentionsMe = true
		}
		if ms, ok := d["mentions"].([]any); ok {
			for _, m := range ms {
				if mm, ok := m.(map[string]any); ok {
					if mid, _ := mm["id"].(string); mid == selfID {
						mentionsMe = true
					}
				}
			}
		}
	}

	displayAuthor := authorName
	if authorGlobal != "" {
		displayAuthor = authorGlobal
	}
	rawBytes, _ := json.Marshal(d)
	msg := &store.CachedMessage{
		ID:           id,
		ChannelID:    cid,
		GuildID:      gid,
		AuthorID:     authorID,
		AuthorName:   displayAuthor,
		AuthorAvatar: authorAvatar,
		Content:      content,
		Attachments:  atts,
		Timestamp:    time.Now(),
		MentionsMe:   mentionsMe,
		Raw:          string(rawBytes),
		RawMap:       deepCloneMap(d),
	}
	e.store.CacheMessage(msg)
	return msg
}

func (e *Engine) fetchMessageFromREST(channelID, msgID string) *store.CachedMessage {
	raw, status, err := e.cmds.DiscordAPI(http.MethodGet, fmt.Sprintf("/channels/%s/messages?around=%s&limit=1", channelID, msgID), nil)
	if err != nil || status != 200 {
		return nil
	}
	var msgs []map[string]any
	if json.Unmarshal(raw, &msgs) != nil {
		return nil
	}
	for _, m := range msgs {
		cached := e.cacheMessageMap(m)
		if cached != nil && cached.ID == msgID {
			return cached
		}
	}
	return nil
}

// ==================== CHAT COMMANDS & LOCAL NATIVE EMBEDS ====================

func (e *Engine) handleSed(channelID, expr string) (string, bool) {
	m := reSed.FindStringSubmatch(expr)
	if len(m) < 3 {
		return "", false
	}
	findStr, replStr := m[1], m[2]
	flags := ""
	if len(m) >= 4 {
		flags = m[3]
	}
	last := e.store.GetLastSelfMessage(channelID)
	if last == nil {
		return "", false
	}

	var updated string
	if strings.Contains(flags, "i") {
		re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(findStr))
		if err != nil {
			return "", false
		}
		if strings.Contains(flags, "g") {
			updated = re.ReplaceAllString(last.Content, replStr)
		} else {
			loc := re.FindStringIndex(last.Content)
			if loc == nil {
				return "", false
			}
			updated = last.Content[:loc[0]] + replStr + last.Content[loc[1]:]
		}
	} else {
		if !strings.Contains(last.Content, findStr) {
			return "", false
		}
		if strings.Contains(flags, "g") {
			updated = strings.ReplaceAll(last.Content, findStr, replStr)
		} else {
			updated = strings.Replace(last.Content, findStr, replStr, 1)
		}
	}

	_, status, err := e.cmds.DiscordAPI(http.MethodPatch, fmt.Sprintf("/channels/%s/messages/%s", channelID, last.ID), map[string]any{
		"content": updated,
	})
	if err != nil || status >= 300 {
		log.Printf("[SedEnhanced] patch failed (status=%d): %v", status, err)
		return "", false
	}
	e.store.IncCommandsRun()
	return updated, true
}

func (e *Engine) handleChatCommand(channelID, nonce, trimmed string, payload map[string]any) (string, *http.Response) {
	prefix := e.cfg.Snapshot().CommandPrefix
	body := strings.TrimPrefix(trimmed, prefix)
	parts := strings.SplitN(body, " ", 2)
	cmd := strings.ToLower(parts[0])
	arg := ""
	if len(parts) > 1 {
		arg = strings.TrimSpace(parts[1])
	}

	var refMsg *store.CachedMessage
	if mr, ok := payload["message_reference"].(map[string]any); ok {
		if mid, ok := mr["message_id"].(string); ok {
			refMsg = e.store.GetMessage(mid)
			if refMsg == nil {
				// Fallback to REST so reply commands work on older messages not yet in RAM cache!
				refMsg = e.fetchMessageFromREST(channelID, mid)
			}
		}
	}

	switch cmd {
	case "help":
		e.store.IncCommandsRun()
		desc := strings.Join([]string{
			"`s/старое/новое/g` — отредактировать последнее сообщение (SedEnhanced)",
			"`@in(15m)`, `@at(21:30)`, `@now` — таймстемпы (SendTimestamps)",
			"`!s текст` — тихое сообщение без пуша",
			"`!g запрос` — ссылка поиска Google",
			"`!tr en текст` или реплай `!tr [язык]` — переводчик Translate+",
			"Реплай `!quote` — PNG-цитата в чат | `!petpet` — headpet GIF в чат",
			"Реплай `!dl` — скачать вложения/войсы | `!export` — экспорт в Markdown",
			"Реплай `!zip` — список файлов ZIP | `!ris` — поиск по картинке",
			"Реплай `!icon` — аватар 1024px | `!raw` — JSON сообщения",
			"Реплай `!del` — убрать удалёнку из чата | `!cleardel` — очистить все удалёнки канала",
			"`!serverinfo`, `!hidden` — инфо и скрытые каналы текущего сервера",
			"`!deafen`, `!activity`, `!silent`, `!follow @user`, `!wait #ch`, `!randomvc`, `!readall`",
			"**Хоткей `Alt+P`** — открыть всплывающую Command Palette!",
		}, "\n")
		return "", e.localEmbedResponse(channelID, nonce, "FoundPhoenix • Команды (локально)", desc, 0xFF6B35, "")

	case "g", "google":
		if arg == "" {
			return "", e.localEmbedResponse(channelID, nonce, "GoogleThat", "Использование: `!g твой запрос`", 0x5865F2, "")
		}
		e.store.IncCommandsRun()
		return "https://www.google.com/search?q=" + url.QueryEscape(arg), nil

	case "tr", "translate":
		if !e.cfg.IsEnabled("Translate") {
			return "", nil
		}
		e.store.IncCommandsRun()
		if refMsg != nil && (arg == "" || len(strings.Fields(arg)) == 1) {
			lang := arg
			if lang == "" {
				lang = e.cfg.Snapshot().TranslateTargetLang
			}
			res, err := e.cmds.TranslateText(refMsg.Content, lang)
			if err != nil {
				return "", e.localEmbedResponse(channelID, nonce, "Translate+ Ошибка", err.Error(), 0xF23F43, "")
			}
			desc := fmt.Sprintf("**%s:**\n> %s\n\n**Перевод (%s):**\n%s", refMsg.AuthorName, refMsg.Content, lang, res)
			return "", e.localEmbedResponse(channelID, nonce, "🌐 Translate+", desc, 0x5865F2, "")
		}
		sub := strings.SplitN(arg, " ", 2)
		if len(sub) == 2 {
			res, err := e.cmds.TranslateText(sub[1], sub[0])
			if err == nil && res != "" {
				return res, nil
			}
		}
		return "", e.localEmbedResponse(channelID, nonce, "Translate+", "Исходящий: `!tr en привет`\nВходящий: ответь (Reply) на сообщение и напиши `!tr` или `!tr ru`", 0x5865F2, "")

	case "quote":
		if refMsg == nil {
			return "", e.localEmbedResponse(channelID, nonce, "Quoter", "Ответь (Reply) на сообщение и напиши `!quote`", 0xF0B232, "")
		}
		e.store.IncCommandsRun()
		go func() {
			pngBytes, err := e.cmds.GenerateQuotePNG(refMsg)
			if err != nil {
				e.toast("Quoter Error", err.Error())
				return
			}
			if err := e.cmds.UploadFileToChannel(channelID, "quote.png", "", pngBytes); err != nil {
				e.toast("Quoter Upload Error", err.Error())
			}
		}()
		return "", e.localEmbedResponse(channelID, nonce, "Quoter", "Генерирую и отправляю PNG-цитату...", 0x23A55A, "")

	case "petpet":
		targetID, targetAvatar := "", ""
		if refMsg != nil {
			targetID = refMsg.AuthorID
			targetAvatar = refMsg.AuthorAvatar
		} else if arg != "" {
			cleanID := strings.Trim(arg, "<@!>")
			e.store.WithRLock(func(st *store.Store) {
				if u, ok := st.RememberedUsers[cleanID]; ok {
					targetID = u.ID
					targetAvatar = u.Avatar
				}
			})
		}
		if targetID == "" {
			return "", e.localEmbedResponse(channelID, nonce, "PetPet", "Ответь (Reply) на сообщение или укажи `@юзера` и напиши `!petpet`", 0xF0B232, "")
		}
		e.store.IncCommandsRun()
		go func() {
			gifBytes, err := e.cmds.GeneratePetPetGIF(targetID, targetAvatar)
			if err != nil {
				e.toast("PetPet Error", err.Error())
				return
			}
			if err := e.cmds.UploadFileToChannel(channelID, "petpet.gif", "", gifBytes); err != nil {
				e.toast("PetPet Upload Error", err.Error())
			}
		}()
		return "", e.localEmbedResponse(channelID, nonce, "PetPet", "Генерирую и отправляю headpet GIF...", 0x23A55A, "")

	case "dl", "download":
		if refMsg == nil {
			return "", e.localEmbedResponse(channelID, nonce, "DownloadAllAttachments", "Ответь (Reply) на сообщение с вложениями или войсом и напиши `!dl`", 0xF0B232, "")
		}
		e.store.IncCommandsRun()
		saved, err := e.cmds.DownloadAttachments(refMsg)
		if err != nil {
			return "", e.localEmbedResponse(channelID, nonce, "DownloadAllAttachments", err.Error(), 0xF23F43, "")
		}
		return "", e.localEmbedResponse(channelID, nonce, "📥 Скачано вложений: "+strconv.Itoa(len(saved)), strings.Join(saved, "\n"), 0x23A55A, "")

	case "export":
		if refMsg == nil {
			return "", e.localEmbedResponse(channelID, nonce, "ExportMessages", "Ответь (Reply) на сообщение и напиши `!export`", 0xF0B232, "")
		}
		e.store.IncCommandsRun()
		p, err := e.cmds.ExportMessage(refMsg)
		if err != nil {
			return "", e.localEmbedResponse(channelID, nonce, "ExportMessages", err.Error(), 0xF23F43, "")
		}
		return "", e.localEmbedResponse(channelID, nonce, "📄 ExportMessages", "Сохранено в:\n`"+p+"`", 0x23A55A, "")

	case "zip":
		if refMsg == nil || len(refMsg.Attachments) == 0 {
			return "", e.localEmbedResponse(channelID, nonce, "ZipPreview", "Ответь (Reply) на сообщение с `.zip` вложением", 0xF0B232, "")
		}
		e.store.IncCommandsRun()
		for _, att := range refMsg.Attachments {
			if strings.HasSuffix(strings.ToLower(att.Filename), ".zip") {
				entries, err := e.cmds.PreviewZip(att)
				if err != nil {
					return "", e.localEmbedResponse(channelID, nonce, "ZipPreview Ошибка", err.Error(), 0xF23F43, "")
				}
				return "", e.localEmbedResponse(channelID, nonce, "📦 ZipPreview • "+att.Filename, "```\n"+strings.Join(entries, "\n")+"\n```", 0x5865F2, "")
			}
		}
		return "", e.localEmbedResponse(channelID, nonce, "ZipPreview", "В сообщении нет `.zip` файлов", 0xF0B232, "")

	case "ris":
		if refMsg == nil || len(refMsg.Attachments) == 0 {
			return "", e.localEmbedResponse(channelID, nonce, "ReverseImageSearch", "Ответь (Reply) на сообщение с картинкой", 0xF0B232, "")
		}
		e.store.IncCommandsRun()
		imgURL := refMsg.Attachments[0].URL
		enc := url.QueryEscape(imgURL)
		desc := fmt.Sprintf(
			"• [Google Lens](https://lens.google.com/uploadbyurl?url=%s)\n• [Yandex Images](https://yandex.com/images/search?rpt=imageview&url=%s)\n• [SauceNAO](https://saucenao.com/search.php?url=%s)",
			enc, enc, enc,
		)
		return "", e.localEmbedResponse(channelID, nonce, "🔍 ReverseImageSearch", desc, 0x5865F2, imgURL)

	case "icon":
		if refMsg == nil {
			return "", e.localEmbedResponse(channelID, nonce, "ViewIcons", "Ответь (Reply) на сообщение и напиши `!icon`", 0xF0B232, "")
		}
		e.store.IncCommandsRun()
		av := fmt.Sprintf("https://cdn.discordapp.com/avatars/%s/%s.png?size=1024", refMsg.AuthorID, refMsg.AuthorAvatar)
		return "", e.localEmbedResponse(channelID, nonce, "🖼 ViewIcons • "+refMsg.AuthorName, "[Открыть оригинал 1024px]("+av+")", 0x5865F2, av)

	case "raw":
		if refMsg == nil {
			return "", e.localEmbedResponse(channelID, nonce, "ViewRaw", "Ответь (Reply) на сообщение и напиши `!raw`", 0xF0B232, "")
		}
		e.store.IncCommandsRun()
		pretty := refMsg.Raw
		var buf bytes.Buffer
		if json.Indent(&buf, []byte(refMsg.Raw), "", "  ") == nil {
			pretty = buf.String()
		}
		if len(pretty) > 1800 {
			pretty = pretty[:1797] + "..."
		}
		return "", e.localEmbedResponse(channelID, nonce, "ViewRaw • "+refMsg.ID, "```json\n"+pretty+"\n```", 0x5865F2, "")

	case "serverinfo", "hidden":
		e.store.IncCommandsRun()
		guild := e.resolveGuildForChannel(channelID)
		if guild == nil {
			return "", e.localEmbedResponse(channelID, nonce, "ServerInfo", "Команда работает в каналах сервера (не в ЛС). Если это сервер — проверь подключение прокси.", 0xF0B232, "")
		}
		var hiddenList []string
		voiceCount := 0
		textCount := 0
		for _, ch := range guild.Channels {
			if ch.Type == 2 || ch.Type == 13 {
				voiceCount++
			} else if ch.Type == 0 || ch.Type == 5 || ch.Type == 15 {
				textCount++
			}
			if ch.Hidden {
				icon := "#"
				if ch.Type == 2 || ch.Type == 13 {
					icon = "🔊 "
				}
				hiddenList = append(hiddenList, fmt.Sprintf("🔒 `%s%s` (`%s`)", icon, ch.Name, ch.ID))
			}
		}
		sort.Strings(hiddenList)
		if cmd == "hidden" {
			desc := "Скрытых/ограниченных каналов не найдено."
			if len(hiddenList) > 0 {
				if len(hiddenList) > 25 {
					hiddenList = append(hiddenList[:25], fmt.Sprintf("...и ещё %d", len(hiddenList)-25))
				}
				desc = strings.Join(hiddenList, "\n")
			}
			return "", e.localEmbedResponse(channelID, nonce, "🔒 ShowHiddenChannels • "+guild.Name, desc, 0xFF6B35, "")
		}
		iconURL := ""
		if guild.Icon != "" {
			ext := "png"
			if strings.HasPrefix(guild.Icon, "a_") {
				ext = "gif"
			}
			iconURL = fmt.Sprintf("https://cdn.discordapp.com/icons/%s/%s.%s?size=256", guild.ID, guild.Icon, ext)
		}
		desc := fmt.Sprintf(
			"**ID:** `%s`\n**Владелец:** <@%s>\n**Участников:** %d\n**Бусты:** Уровень %d (%d)\n**Каналов:** %d (текстовых: %d, голосовых: %d, скрытых: %d)",
			guild.ID, guild.OwnerID, guild.MemberCount, guild.BoostTier, guild.BoostCount, len(guild.Channels), textCount, voiceCount, len(hiddenList),
		)
		return "", e.localEmbedResponse(channelID, nonce, "📊 ServerInfo • "+guild.Name, desc, 0x5865F2, iconURL)

	case "deafen":
		e.store.IncCommandsRun()
		nv, _ := e.cfg.TogglePlugin("FakeDeafen")
		e.ReapplyFakeDeafen()
		return "", e.localEmbedResponse(channelID, nonce, "FakeDeafen", statusText(nv), boolColor(nv, 0xF23F43), "")

	case "activity":
		e.store.IncCommandsRun()
		nv, _ := e.cfg.TogglePlugin("GameActivityToggle")
		e.ReapplyActivityToggle()
		return "", e.localEmbedResponse(channelID, nonce, "GameActivityToggle", "Скрытие активности: "+statusText(nv), boolColor(nv, 0x5865F2), "")

	case "silent":
		e.store.IncCommandsRun()
		nv, _ := e.cfg.TogglePlugin("SilentMessageToggle")
		return "", e.localEmbedResponse(channelID, nonce, "SilentMessageToggle", "Тихие сообщения: "+statusText(nv), boolColor(nv, 0x5865F2), "")

	case "follow":
		e.store.IncCommandsRun()
		uid := strings.Trim(arg, "<@!>")
		if uid == "" && refMsg != nil {
			uid = refMsg.AuthorID
		}
		if uid == "" {
			_ = e.cfg.SetPlugin("FollowVoiceUser", false)
			return "", e.localEmbedResponse(channelID, nonce, "FollowVoiceUser", "Отключено", 0x80848E, "")
		}
		_ = e.cfg.Update(func(c *config.Config) {
			c.FollowUserID = uid
			c.Plugins["FollowVoiceUser"] = true
		})
		return "", e.localEmbedResponse(channelID, nonce, "FollowVoiceUser", "Следую за <@"+uid+">", 0x23A55A, "")

	case "wait":
		e.store.IncCommandsRun()
		cid := strings.Trim(arg, "<#>")
		if cid == "" {
			_ = e.cfg.SetPlugin("WaitForSlot", false)
			return "", e.localEmbedResponse(channelID, nonce, "WaitForSlot", "Отключено", 0x80848E, "")
		}
		_ = e.cfg.Update(func(c *config.Config) {
			c.WaitSlotChannelID = cid
			c.Plugins["WaitForSlot"] = true
		})
		return "", e.localEmbedResponse(channelID, nonce, "WaitForSlot", "Жду свободный слот в <#"+cid+">", 0x23A55A, "")

	case "randomvc":
		e.store.IncCommandsRun()
		name, err := e.JoinRandomVoice("")
		if err != nil {
			return "", e.localEmbedResponse(channelID, nonce, "RandomVoice", err.Error(), 0xF23F43, "")
		}
		return "", e.localEmbedResponse(channelID, nonce, "RandomVoice", "Подключён к **"+name+"**", 0x23A55A, "")

	case "rejoin":
		e.store.IncCommandsRun()
		label, err := e.AcceptVoiceRejoin()
		if err != nil {
			return "", e.localEmbedResponse(channelID, nonce, "VoiceRejoin", err.Error(), 0xF23F43, "")
		}
		return "", e.localEmbedResponse(channelID, nonce, "🔊 VoiceRejoin", "Переподключён к **"+label+"**", 0x23A55A, "")

	case "readall":
		e.store.IncCommandsRun()
		n, err := e.cmds.ReadAllNotifications()
		if err != nil {
			return "", e.localEmbedResponse(channelID, nonce, "ReadAllNotifications", err.Error(), 0xF23F43, "")
		}
		return "", e.localEmbedResponse(channelID, nonce, "ReadAllNotifications", fmt.Sprintf("Отмечено прочитанными: **%d**", n), 0x23A55A, "")

	case "del", "dismiss":
		var targetID string
		if mr, ok := payload["message_reference"].(map[string]any); ok {
			targetID, _ = mr["message_id"].(string)
		}
		if targetID == "" && arg != "" {
			targetID = strings.TrimSpace(arg)
		}
		if targetID == "" {
			return "", e.localEmbedResponse(channelID, nonce, "MessageLogger", "Ответь (Reply) на удалённое сообщение и напиши `!del`, чтобы убрать его из чата.", 0xF0B232, "")
		}
		e.store.IncCommandsRun()
		alsoLogs := strings.Contains(strings.ToLower(arg), "all") || strings.Contains(strings.ToLower(arg), "forever")
		n := e.DismissFromChat([]string{targetID}, alsoLogs)
		if n == 0 {
			return "", e.localEmbedResponse(channelID, nonce, "MessageLogger", "Эта запись не найдена среди сохранённых удалёнок.", 0xF0B232, "")
		}
		return "", e.localEmbedResponse(channelID, nonce, "🧹 Удалёнка убрана", "Сообщение удалено из кэша чата (больше не появится после перезапуска).", 0x23A55A, "")

	case "cleardel", "clearlogs":
		e.store.IncCommandsRun()
		alsoLogs := strings.Contains(strings.ToLower(arg), "all")
		n := e.ClearChannelDeleted(channelID, alsoLogs)
		return "", e.localEmbedResponse(channelID, nonce, "🧹 Очистка удалёнок канала", fmt.Sprintf("Убрано удалённых сообщений из этого канала: **%d**", n), 0x23A55A, "")
	}

	return "", nil
}

// localEmbedResponse returns a 200 OK schema-complete Discord Message JSON matching Phoenix's nonce
// so local command outputs render cleanly as native embeds right inside Phoenix chat (visible only to you!).
func (e *Engine) localEmbedResponse(channelID, nonce, title, desc string, color int, imageURL string) *http.Response {
	var selfID, selfName string
	e.store.WithRLock(func(st *store.Store) {
		selfID = st.SelfID
		selfName = st.SelfUsername
	})
	if selfID == "" {
		selfID = "100000000000000001"
	}
	if selfName == "" {
		selfName = "FoundPhoenix"
	}

	embed := map[string]any{
		"type":        "rich",
		"title":       title,
		"description": desc,
		"color":       color,
		"footer": map[string]any{
			"text": "Локальное сообщение FoundPhoenix • Видно только тебе",
		},
	}
	if imageURL != "" {
		embed["image"] = map[string]any{"url": imageURL}
	}

	// Generate valid Discord snowflake for current time
	ms := time.Now().UnixMilli() - 1420070400000
	if ms < 0 {
		ms = 1
	}
	fakeID := strconv.FormatInt((ms<<22)|int64(rand.Intn(4096)), 10)

	msg := map[string]any{
		"id":               fakeID,
		"type":             0,
		"content":          "",
		"channel_id":       channelID,
		"timestamp":        time.Now().UTC().Format(time.RFC3339Nano),
		"edited_timestamp": nil,
		"tts":              false,
		"mention_everyone": false,
		"mentions":         []any{},
		"mention_roles":    []any{},
		"attachments":      []any{},
		"embeds":           []any{embed},
		"pinned":           false,
		"flags":            64, // EPHEMERAL visual hint
		"author": map[string]any{
			"id":            selfID,
			"username":      "FoundPhoenix",
			"global_name":   "FoundPhoenix",
			"discriminator": "0",
			"avatar":        nil,
			"bot":           true,
			"public_flags":  0,
		},
	}
	if nonce != "" {
		msg["nonce"] = nonce
	}

	b, _ := json.Marshal(msg)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(b)),
	}
}

func extractNonce(payload map[string]any) string {
	switch v := payload["nonce"].(type) {
	case string:
		return v
	case float64:
		return strconv.FormatInt(int64(v), 10)
	}
	return ""
}

func statusText(on bool) string {
	if on {
		return "**ВКЛЮЧЕНО**"
	}
	return "**ВЫКЛЮЧЕНО**"
}

func boolColor(on bool, activeColor int) int {
	if on {
		return activeColor
	}
	return 0x80848E
}

func cleanURLsInText(text string) (string, bool) {
	changed := false
	out := reURL.ReplaceAllStringFunc(text, func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil || u.RawQuery == "" {
			return raw
		}
		q := u.Query()
		mod := false
		for k := range q {
			lk := strings.ToLower(k)
			if strip, exists := reTrackingParams[lk]; (exists && strip) || strings.HasPrefix(lk, "utm_") {
				q.Del(k)
				mod = true
			}
		}
		if !mod {
			return raw
		}
		u.RawQuery = q.Encode()
		changed = true
		return u.String()
	})
	return out, changed
}

func expandTimestamps(text string) (string, bool) {
	changed := false
	now := time.Now()
	if strings.Contains(text, "@now") {
		text = strings.ReplaceAll(text, "@now", fmt.Sprintf("<t:%d:R>", now.Unix()))
		changed = true
	}
	text = reTimeIn.ReplaceAllStringFunc(text, func(m string) string {
		sub := reTimeIn.FindStringSubmatch(m)
		val, _ := strconv.Atoi(sub[1])
		var dur time.Duration
		switch sub[2] {
		case "s":
			dur = time.Duration(val) * time.Second
		case "m":
			dur = time.Duration(val) * time.Minute
		case "h":
			dur = time.Duration(val) * time.Hour
		case "d":
			dur = time.Duration(val) * 24 * time.Hour
		}
		changed = true
		return fmt.Sprintf("<t:%d:R>", now.Add(dur).Unix())
	})
	text = reTimeAt.ReplaceAllStringFunc(text, func(m string) string {
		sub := reTimeAt.FindStringSubmatch(m)
		hr, _ := strconv.Atoi(sub[1])
		mn, _ := strconv.Atoi(sub[2])
		target := time.Date(now.Year(), now.Month(), now.Day(), hr, mn, 0, 0, now.Location())
		if target.Before(now) {
			target = target.Add(24 * time.Hour)
		}
		changed = true
		return fmt.Sprintf("<t:%d:t>", target.Unix())
	})
	return text, changed
}

var reMediaProxy = regexp.MustCompile(`https://media\.discordapp\.net/attachments/([^"\\\s?]+)\?[^"\\\s]*`)

func fixMediaQualityBytes(body []byte) []byte {
	changed := false
	out := reMediaProxy.ReplaceAllFunc(body, func(match []byte) []byte {
		u, err := url.Parse(string(match))
		if err != nil {
			return match
		}
		q := u.Query()
		mod := false
		for _, k := range []string{"width", "height", "format", "quality"} {
			if q.Has(k) {
				q.Del(k)
				mod = true
			}
		}
		if !mod {
			return match
		}
		u.Host = "cdn.discordapp.com"
		u.RawQuery = q.Encode()
		changed = true
		return []byte(u.String())
	})
	if !changed {
		return nil
	}
	return out
}

func syntheticEmpty(status int) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(nil)),
	}
}

func deepCloneMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	b, err := json.Marshal(src)
	if err != nil {
		dst := make(map[string]any, len(src))
		for k, v := range src {
			dst[k] = v
		}
		return dst
	}
	var dst map[string]any
	if err := json.Unmarshal(b, &dst); err != nil {
		return src
	}
	return dst
}
