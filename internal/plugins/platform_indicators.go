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

func (e *Engine) getUserPlatformBadge(userID string) string {
	if userID == "" {
		return ""
	}
	var selfID string
	var cs map[string]string
	e.store.WithRLock(func(st *store.Store) {
		selfID = st.SelfID
		if p, ok := st.Presences[userID]; ok && p.Status != "offline" && p.Status != "" {
			cs = p.ClientStatus
		}
	})
	if userID == selfID {
		return ""
	}
	return formatClientStatusBadge(cs)
}

func stripTrailingBadges(s string) string {
	suffixes := []string{"🖥️", "📱", "🌐", "🎮", " "}
	for {
		changed := false
		for _, suf := range suffixes {
			if strings.HasSuffix(s, suf) {
				s = strings.TrimSuffix(s, suf)
				changed = true
			}
		}
		if !changed {
			return s
		}
	}
}

func appendBadgeToDisplay(cur, fallback, badge string) string {
	if badge == "" {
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
	return base + " " + badge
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

// ingestPresencesRecursive extracts any presence / merged_presences objects from a Gateway payload
// BEFORE we decorate user/member display names so badges are immediately up-to-date.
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
	// Handle GUILD_MEMBER_LIST_UPDATE embedded presences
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
// Discord User object (global_name) and Guild Member object (nick) with the user's live platform badge.
// This guarantees Phoenix's internal user/member caches NEVER overwrite decorated names back to plain text!
func (e *Engine) decorateAnyJSON(v any) bool {
	return e.decorateAnyJSONCtx(v, "")
}

func (e *Engine) decorateAnyJSONCtx(v any, ctxUserID string) bool {
	if !e.cfg.IsEnabled("PlatformIndicators") || v == nil {
		return false
	}
	changed := false
	switch node := v.(type) {
	case map[string]any:
		// Propagate user ID from sibling author/user/user_id to member/guild_member children
		localCtxID := ctxUserID
		if u, ok := node["user"].(map[string]any); ok {
			if id, ok2 := u["id"].(string); ok2 && id != "" {
				localCtxID = id
			}
		} else if a, ok := node["author"].(map[string]any); ok {
			if id, ok2 := a["id"].(string); ok2 && id != "" {
				localCtxID = id
			}
		} else if uid, ok := node["user_id"].(string); ok && uid != "" {
			localCtxID = uid
		}

		// 1. Check if this map is a Discord User object (has string "id" + string "username")
		if id, okID := node["id"].(string); okID && id != "" {
			if uname, okU := node["username"].(string); okU && uname != "" {
				if badge := e.getUserPlatformBadge(id); badge != "" {
					gname, _ := node["global_name"].(string)
					newName := appendBadgeToDisplay(gname, uname, badge)
					if newName != "" && newName != gname {
						node["global_name"] = newName
						changed = true
					}
				}
			}
		}

		// 2. Check if this map is a Discord Member object (has "nick" or "roles")
		_, hasRoles := node["roles"]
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
				uid = localCtxID
			}
			if uid != "" {
				if badge := e.getUserPlatformBadge(uid); badge != "" {
					if nickStr != "" {
						newNick := appendBadgeToDisplay(nickStr, "", badge)
						if newNick != nickStr {
							node["nick"] = newNick
							changed = true
						}
					} else if uMap != nil {
						gname, _ := uMap["global_name"].(string)
						uname, _ := uMap["username"].(string)
						newG := appendBadgeToDisplay(gname, uname, badge)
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
			childCtx := ""
			if k == "member" || k == "guild_member" {
				childCtx = localCtxID
			}
			if e.decorateAnyJSONCtx(child, childCtx) {
				changed = true
			}
		}

	case []any:
		for _, elem := range node {
			if e.decorateAnyJSONCtx(elem, "") {
				changed = true
			}
		}
	}
	return changed
}

// decorateRESTBody applies PlatformIndicators badges to REST responses that populate Phoenix's
// user/member/profile/message/relationship caches so icons stay permanently without flickering away.
func (e *Engine) decorateRESTBody(path string, body []byte) []byte {
	if !e.cfg.IsEnabled("PlatformIndicators") || len(body) == 0 {
		return nil
	}
	// Only inspect user/member/message/channel/relationship/search JSON endpoints
	lp := strings.ToLower(path)
	if !strings.Contains(lp, "/messages") &&
		!strings.Contains(lp, "/users/") &&
		!strings.Contains(lp, "/members") &&
		!strings.Contains(lp, "/relationships") &&
		!strings.Contains(lp, "/channels") {
		return nil
	}
	// Never mutate /users/@me (own profile settings)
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
