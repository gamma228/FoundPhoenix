package plugins

import (
	"encoding/json"
	"strings"
	"time"

	"foundphoenix/internal/store"
)

// formatClientStatusBadge turns Discord's client_status map into compact Twemoji icons
// rendered natively by Discord Phoenix right next to usernames.
func formatClientStatusBadge(cs map[string]string) string {
	if len(cs) == 0 {
		return ""
	}
	var sb strings.Builder
	if _, ok := cs["desktop"]; ok {
		sb.WriteString("🖥️")
	}
	if _, ok := cs["mobile"]; ok {
		sb.WriteString("📱")
	}
	if _, ok := cs["web"]; ok {
		sb.WriteString("🌐")
	}
	if _, ok := cs["embedded"]; ok {
		sb.WriteString("🎮")
	}
	return sb.String()
}

func (e *Engine) getUserStatusBadges(userID string) string {
	if userID == "" {
		return ""
	}
	wantPlat := e.cfg.IsEnabled("PlatformIndicators")
	wantVoice := e.cfg.IsEnabled("UserVoiceShow")
	if !wantPlat && !wantVoice {
		return ""
	}
	var selfID string
	var cs map[string]string
	var inVoice, streaming bool
	e.store.WithRLock(func(st *store.Store) {
		selfID = st.SelfID
		if wantPlat {
			if p, ok := st.Presences[userID]; ok && p.Status != "offline" && p.Status != "" {
				cs = p.ClientStatus
			}
		}
		if wantVoice {
			if vs, ok := st.VoiceStates[userID]; ok && vs.ChannelID != "" {
				inVoice = true
				streaming = vs.SelfStream
			}
		}
	})
	if userID == selfID {
		return ""
	}
	var sb strings.Builder
	if wantPlat {
		sb.WriteString(formatClientStatusBadge(cs))
	}
	if inVoice {
		if streaming {
			sb.WriteString("📺")
		} else {
			sb.WriteString("🔊")
		}
	}
	return sb.String()
}

func (e *Engine) getHighestRoleTag(guildID string, roleIDs []any) string {
	if !e.cfg.IsEnabled("ShowRolesInChat") || guildID == "" || len(roleIDs) == 0 {
		return ""
	}
	var bestName string
	bestPos := -1
	e.store.WithRLock(func(st *store.Store) {
		g, ok := st.Guilds[guildID]
		if !ok || len(g.Roles) == 0 {
			return
		}
		for _, r := range roleIDs {
			rid, _ := r.(string)
			if rid == "" || rid == guildID {
				continue
			}
			if ri, exists := g.Roles[rid]; exists && ri.Name != "" && ri.Name != "@everyone" {
				if ri.Position > bestPos {
					bestPos = ri.Position
					bestName = ri.Name
				}
			}
		}
	})
	if bestName == "" {
		return ""
	}
	runes := []rune(strings.TrimSpace(bestName))
	if len(runes) > 14 {
		bestName = string(runes[:13]) + "…"
	}
	return "[" + bestName + "]"
}

func stripTrailingBadges(s string) string {
	suffixes := []string{"🖥️", "📱", "🌐", "🎮", "🔊", "📺", " "}
	for {
		changed := false
		for _, suf := range suffixes {
			if strings.HasSuffix(s, suf) {
				s = strings.TrimSuffix(s, suf)
				changed = true
			}
		}
		// Strip previously appended " [Role]" tag if present at end
		if strings.HasSuffix(s, "]") {
			if idx := strings.LastIndex(s, " ["); idx > 0 {
				tag := s[idx+2 : len(s)-1]
				if len([]rune(tag)) <= 15 && !strings.Contains(tag, "[") {
					s = s[:idx]
					changed = true
				}
			}
		}
		if !changed {
			return s
		}
	}
}

func appendDecorations(cur, fallback, roleTag, badge string) string {
	if roleTag == "" && badge == "" {
		return cur
	}
	base := cur
	if base == "" {
		base = fallback
	}
	if base == "" {
		return cur
	}
	base = stripTrailingBadges(base)
	var parts []string
	parts = append(parts, base)
	if roleTag != "" {
		parts = append(parts, roleTag)
	}
	if badge != "" {
		parts = append(parts, badge)
	}
	return strings.Join(parts, " ")
}

func (e *Engine) recordPresenceMap(p map[string]any) {
	if p == nil {
		return
	}
	uid, _ := p["user_id"].(string)
	var uname string
	if u, ok := p["user"].(map[string]any); ok {
		if uid == "" {
			uid, _ = u["id"].(string)
		}
		uname, _ = u["username"].(string)
	}
	if uid == "" {
		return
	}
	status, _ := p["status"].(string)
	cs := make(map[string]string)
	if csRaw, ok := p["client_status"].(map[string]any); ok {
		for k, v := range csRaw {
			if s, ok := v.(string); ok {
				cs[k] = s
			}
		}
	}
	actName := ""
	if acts, ok := p["activities"].([]any); ok && len(acts) > 0 {
		if a0, ok := acts[0].(map[string]any); ok {
			actName, _ = a0["name"].(string)
		}
	}
	if uname == "" {
		uname = e.store.ResolveUserName(uid)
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

func (e *Engine) ingestPresencesRecursive(d map[string]any) {
	if d == nil {
		return
	}
	if mp, ok := d["merged_presences"].(map[string]any); ok {
		if friends, ok := mp["friends"].([]any); ok {
			for _, f := range friends {
				if fm, ok := f.(map[string]any); ok {
					e.recordPresenceMap(fm)
				}
			}
		}
		if gLists, ok := mp["guilds"].([]any); ok {
			for _, gl := range gLists {
				if arr, ok := gl.([]any); ok {
					for _, p := range arr {
						if pm, ok := p.(map[string]any); ok {
							e.recordPresenceMap(pm)
						}
					}
				}
			}
		}
	}
	if pres, ok := d["presences"].([]any); ok {
		for _, p := range pres {
			if pm, ok := p.(map[string]any); ok {
				e.recordPresenceMap(pm)
			}
		}
	}
	if ops, ok := d["ops"].([]any); ok {
		for _, rawOp := range ops {
			op, _ := rawOp.(map[string]any)
			if op == nil {
				continue
			}
			if items, ok := op["items"].([]any); ok {
				for _, it := range items {
					if im, ok := it.(map[string]any); ok {
						if mem, ok := im["member"].(map[string]any); ok {
							e.recordEmbeddedMemberPresence(mem)
						}
					}
				}
			}
			if item, ok := op["item"].(map[string]any); ok {
				if mem, ok := item["member"].(map[string]any); ok {
					e.recordEmbeddedMemberPresence(mem)
				}
			}
		}
	}
}

func (e *Engine) recordEmbeddedMemberPresence(mem map[string]any) {
	if pres, ok := mem["presence"].(map[string]any); ok {
		if u, ok2 := mem["user"].(map[string]any); ok2 {
			if _, hasU := pres["user"]; !hasU {
				pres["user"] = u
			}
		}
		e.recordPresenceMap(pres)
	}
}

// decorateAnyJSON walks ANY Gateway payload or REST JSON response and decorates every
// Discord User object (global_name) and Guild Member object (nick) with live PlatformIndicators,
// UserVoiceShow (🔊/📺), and ShowRolesInChat ([Role]) badges!
func (e *Engine) decorateAnyJSON(v any) bool {
	return e.decorateAnyJSONCtx(v, "", "")
}

func (e *Engine) decorateAnyJSONCtx(v any, ctxUserID, ctxGuildID string) bool {
	if (!e.cfg.IsEnabled("PlatformIndicators") && !e.cfg.IsEnabled("UserVoiceShow") && !e.cfg.IsEnabled("ShowRolesInChat")) || v == nil {
		return false
	}
	changed := false
	switch node := v.(type) {
	case map[string]any:
		localCtxUID := ctxUserID
		localCtxGID := ctxGuildID
		if gid, ok := node["guild_id"].(string); ok && gid != "" {
			localCtxGID = gid
		}
		if u, ok := node["user"].(map[string]any); ok {
			if id, ok2 := u["id"].(string); ok2 && id != "" {
				localCtxUID = id
			}
		} else if a, ok := node["author"].(map[string]any); ok {
			if id, ok2 := a["id"].(string); ok2 && id != "" {
				localCtxUID = id
			}
		} else if uid, ok := node["user_id"].(string); ok && uid != "" {
			localCtxUID = uid
		}

		// 1. Discord User object
		if id, okID := node["id"].(string); okID && id != "" {
			if uname, okU := node["username"].(string); okU && uname != "" {
				if badge := e.getUserStatusBadges(id); badge != "" {
					gname, _ := node["global_name"].(string)
					newName := appendDecorations(gname, uname, "", badge)
					if newName != "" && newName != gname {
						node["global_name"] = newName
						changed = true
					}
				}
			}
		}

		// 2. Discord Member object (guild_member / member)
		roleIDs, hasRoles := node["roles"].([]any)
		nickStr, hasNickKey := node["nick"].(string)
		if hasRoles || hasNickKey {
			uid, _ := node["user_id"].(string)
			var uMap map[string]any
			if u, ok := node["user"].(map[string]any); ok {
				uMap = u
				if uid == "" {
					uid, _ = u["id"].(string)
				}
			}
			if uid == "" {
				uid = localCtxUID
			}
			var selfID string
			e.store.WithRLock(func(st *store.Store) { selfID = st.SelfID })
			if uid != "" && uid != selfID {
				badge := e.getUserStatusBadges(uid)
				roleTag := e.getHighestRoleTag(localCtxGID, roleIDs)
				if badge != "" || roleTag != "" {
					if nickStr != "" {
						newNick := appendDecorations(nickStr, "", roleTag, badge)
						if newNick != nickStr {
							node["nick"] = newNick
							changed = true
						}
					} else if roleTag != "" {
						// When user has no custom server nick, display highest role right next to their display name!
						var baseName string
						if uMap != nil {
							baseName, _ = uMap["global_name"].(string)
							if baseName == "" {
								baseName, _ = uMap["username"].(string)
							}
						} else {
							baseName = e.store.ResolveUserName(uid)
							if idx := strings.Index(baseName, " (@"); idx > 0 {
								baseName = baseName[:idx]
							}
						}
						if baseName != "" && baseName != uid {
							node["nick"] = appendDecorations(baseName, "", roleTag, badge)
							changed = true
						}
					} else if uMap != nil && badge != "" {
						gname, _ := uMap["global_name"].(string)
						uname, _ := uMap["username"].(string)
						newG := appendDecorations(gname, uname, "", badge)
						if newG != "" && newG != gname {
							uMap["global_name"] = newG
							changed = true
						}
					}
				}
			}
		}

		// 3. Recurse into children
		for k, child := range node {
			if k == "embeds" || k == "attachments" || k == "reactions" || k == "permission_overwrites" || k == "emojis" || k == "stickers" || k == "roles" {
				continue
			}
			childUID := ""
			if k == "member" || k == "guild_member" {
				childUID = localCtxUID
			}
			if e.decorateAnyJSONCtx(child, childUID, localCtxGID) {
				changed = true
			}
		}

	case []any:
		for _, elem := range node {
			if e.decorateAnyJSONCtx(elem, "", ctxGuildID) {
				changed = true
			}
		}
	}
	return changed
}

func (e *Engine) decorateRESTBody(path string, body []byte) []byte {
	if (!e.cfg.IsEnabled("PlatformIndicators") && !e.cfg.IsEnabled("UserVoiceShow") && !e.cfg.IsEnabled("ShowRolesInChat")) || len(body) == 0 {
		return nil
	}
	lp := strings.ToLower(path)
	if !strings.Contains(lp, "/messages") &&
		!strings.Contains(lp, "/users/") &&
		!strings.Contains(lp, "/members") &&
		!strings.Contains(lp, "/relationships") &&
		!strings.Contains(lp, "/channels") {
		return nil
	}
	if strings.HasSuffix(lp, "/users/@me") || strings.Contains(lp, "/users/@me/settings") {
		return nil
	}

	var parsed any
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil
	}
	if !e.decorateAnyJSON(parsed) {
		return nil
	}
	out, err := json.Marshal(parsed)
	if err != nil {
		return nil
	}
	return out
}
