package plugins

import (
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

func (e *Engine) decorateUserObject(u map[string]any) bool {
	if u == nil {
		return false
	}
	uid, _ := u["id"].(string)
	badge := e.getUserPlatformBadge(uid)
	if badge == "" {
		return false
	}
	gname, _ := u["global_name"].(string)
	uname, _ := u["username"].(string)
	newName := appendBadgeToDisplay(gname, uname, badge)
	if newName != "" && newName != gname {
		u["global_name"] = newName
		return true
	}
	return false
}

func (e *Engine) decorateMemberObject(mem map[string]any) bool {
	if mem == nil {
		return false
	}
	// If presence is embedded right on the member (GUILD_MEMBER_LIST_UPDATE!), record it first!
	if pres, ok := mem["presence"].(map[string]any); ok {
		if u, ok2 := mem["user"].(map[string]any); ok2 {
			if _, hasU := pres["user"]; !hasU {
				pres["user"] = u
			}
		}
		e.recordPresenceMap(pres)
	}

	u, _ := mem["user"].(map[string]any)
	uid := ""
	uname := ""
	gname := ""
	if u != nil {
		uid, _ = u["id"].(string)
		uname, _ = u["username"].(string)
		gname, _ = u["global_name"].(string)
	}
	badge := e.getUserPlatformBadge(uid)
	if badge == "" {
		return false
	}

	changed := false
	nick, _ := mem["nick"].(string)
	if nick != "" {
		newNick := appendBadgeToDisplay(nick, "", badge)
		if newNick != nick {
			mem["nick"] = newNick
			changed = true
		}
	} else if u != nil {
		newG := appendBadgeToDisplay(gname, uname, badge)
		if newG != "" && newG != gname {
			u["global_name"] = newG
			changed = true
		}
	}
	return changed
}

func (e *Engine) decorateMessagePlatform(msg map[string]any) bool {
	if msg == nil || !e.cfg.IsEnabled("PlatformIndicators") {
		return false
	}
	author, _ := msg["author"].(map[string]any)
	if author == nil {
		return false
	}
	uid, _ := author["id"].(string)
	badge := e.getUserPlatformBadge(uid)
	if badge == "" {
		return false
	}

	changed := false
	if mem, ok := msg["member"].(map[string]any); ok && mem != nil {
		if nick, _ := mem["nick"].(string); nick != "" {
			newNick := appendBadgeToDisplay(nick, "", badge)
			if newNick != nick {
				mem["nick"] = newNick
				changed = true
			}
			return changed
		}
	}
	if e.decorateUserObject(author) {
		changed = true
	}
	return changed
}

// ingestReadyPresences parses Discord's merged_presences (friends + guilds) in READY
// and optionally decorates user display names in READY for DM & friend lists.
func (e *Engine) ingestAndDecorateReady(d map[string]any) bool {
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

	if !e.cfg.IsEnabled("PlatformIndicators") {
		return false
	}

	changed := false
	if users, ok := d["users"].([]any); ok {
		for _, u := range users {
			if um, ok := u.(map[string]any); ok && e.decorateUserObject(um) {
				changed = true
			}
		}
	}
	if privs, ok := d["private_channels"].([]any); ok {
		for _, ch := range privs {
			if cm, ok := ch.(map[string]any); ok {
				if recs, ok := cm["recipients"].([]any); ok {
					for _, r := range recs {
						if rm, ok := r.(map[string]any); ok && e.decorateUserObject(rm) {
							changed = true
						}
					}
				}
			}
		}
	}
	if rels, ok := d["relationships"].([]any); ok {
		for _, r := range rels {
			if rm, ok := r.(map[string]any); ok {
				if u, ok := rm["user"].(map[string]any); ok && e.decorateUserObject(u) {
					changed = true
				}
			}
		}
	}
	return changed
}

// decorateMemberListUpdate adds live platform icons next to every online user in Discord Phoenix's server member list!
func (e *Engine) decorateMemberListUpdate(d map[string]any) bool {
	if !e.cfg.IsEnabled("PlatformIndicators") {
		return false
	}
	ops, ok := d["ops"].([]any)
	if !ok {
		return false
	}
	changed := false
	for _, rawOp := range ops {
		op, _ := rawOp.(map[string]any)
		if op == nil {
			continue
		}
		if items, ok := op["items"].([]any); ok {
			for _, it := range items {
				if im, ok := it.(map[string]any); ok {
					if mem, ok := im["member"].(map[string]any); ok && e.decorateMemberObject(mem) {
						changed = true
					}
				}
			}
		}
		if item, ok := op["item"].(map[string]any); ok {
			if mem, ok := item["member"].(map[string]any); ok && e.decorateMemberObject(mem) {
				changed = true
			}
		}
	}
	return changed
}

// decorateGuildMembersChunk handles GUILD_MEMBERS_CHUNK events.
func (e *Engine) decorateGuildMembersChunk(d map[string]any) bool {
	if pres, ok := d["presences"].([]any); ok {
		for _, p := range pres {
			if pm, ok := p.(map[string]any); ok {
				e.recordPresenceMap(pm)
			}
		}
	}
	if !e.cfg.IsEnabled("PlatformIndicators") {
		return false
	}
	changed := false
	if mems, ok := d["members"].([]any); ok {
		for _, m := range mems {
			if mm, ok := m.(map[string]any); ok && e.decorateMemberObject(mm) {
				changed = true
			}
		}
	}
	return changed
}
