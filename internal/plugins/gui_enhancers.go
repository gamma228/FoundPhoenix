package plugins

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"foundphoenix/internal/store"
)

var (
	reDiscordMsgLink = regexp.MustCompile(`https?://(?:(?:canary|ptb)\.)?discord(?:app)?\.com/channels/(\d+|@me)/(\d+)/(\d+)`)
	reDiscordInvite  = regexp.MustCompile(`(?i)(?:https?://)?(?:discord\.gg|discord\.com/invite|discordapp\.com/invite)/([a-zA-Z0-9-]{2,32})`)
	reProfilePath    = regexp.MustCompile(`/api/v\d+/users/(\d+)/profile`)
	reStripNoise     = regexp.MustCompile(`https?://\S+|<a?:[a-zA-Z0-9_]+:\d+>|<[@#][!&]?\d+>`)
)

type cacheEntry struct {
	val any
	exp time.Time
}

type guiCache struct {
	mu   sync.RWMutex
	data map[string]cacheEntry
}

func newGUICache() *guiCache {
	return &guiCache{data: make(map[string]cacheEntry)}
}

func (c *guiCache) get(k string) (any, bool) {
	c.mu.RLock()
	e, ok := c.data[k]
	c.mu.RUnlock()
	if !ok || time.Now().After(e.exp) {
		return nil, false
	}
	return e.val, true
}

func (c *guiCache) set(k string, v any, ttl time.Duration) {
	c.mu.Lock()
	if len(c.data) > 1000 {
		now := time.Now()
		for dk, de := range c.data {
			if now.After(de.exp) {
				delete(c.data, dk)
			}
		}
		if len(c.data) > 1000 {
			c.data = make(map[string]cacheEntry)
		}
	}
	c.data[k] = cacheEntry{val: v, exp: time.Now().Add(ttl)}
	c.mu.Unlock()
}

// ==================== 1. PROFILE ENHANCER (VoiceStats + Streaks + GitHubRepos + IRememberYou + ShowTimeoutDuration) ====================

func (e *Engine) enhanceUserProfileREST(path string, body []byte) []byte {
	if !e.cfg.IsEnabled("ProfileEnhancer") || len(body) == 0 {
		return nil
	}
	m := reProfilePath.FindStringSubmatch(path)
	if len(m) < 2 {
		return nil
	}
	uid := m[1]
	var selfID string
	e.store.WithRLock(func(st *store.Store) { selfID = st.SelfID })
	if uid == "" || uid == selfID {
		return nil
	}

	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil
	}

	var lines []string

	// a) ShowTimeoutDuration (from guild_member.communication_disabled_until)
	if gm, ok := parsed["guild_member"].(map[string]any); ok && gm != nil {
		if untilStr, ok := gm["communication_disabled_until"].(string); ok && untilStr != "" {
			if t, err := time.Parse(time.RFC3339, untilStr); err == nil && t.After(time.Now()) {
				lines = append(lines, fmt.Sprintf("-# 🔇 Мут истекает: <t:%d:R>", t.Unix()))
			}
		}
	}

	// b) VoiceStats + Streaks + IRememberYou + Live Voice Channel
	e.store.WithRLock(func(st *store.Store) {
		if vs, ok := st.VoiceStates[uid]; ok && vs.ChannelID != "" {
			loc := vs.ChannelName
			if loc == "" {
				loc = vs.ChannelID
			}
			if vs.GuildName != "" {
				loc = vs.GuildName + " / #" + loc
			}
			icon := "🔊"
			if vs.SelfStream {
				icon = "📺"
			}
			lines = append(lines, fmt.Sprintf("-# %s Сейчас в войсе: **%s**", icon, loc))
		}
		if stat, ok := st.VoiceStats[uid]; ok && stat.TotalSeconds > 0 {
			lines = append(lines, fmt.Sprintf("-# 🎙 В войсе вместе: **%s** (%d сессий)", formatDurationRU(stat.TotalSeconds), stat.Sessions))
		}
		for _, sr := range st.Streaks {
			if sr.UserID == uid && sr.CurrentStreak > 0 {
				lines = append(lines, fmt.Sprintf("-# 🔥 Серия в ЛС: **%d дн.** (рекорд: %d)", sr.CurrentStreak, sr.BestStreak))
				break
			}
		}
		if rem, ok := st.RememberedUsers[uid]; ok && !rem.FirstSeen.IsZero() {
			lines = append(lines, fmt.Sprintf("-# 🗓 В базе с: %s", rem.FirstSeen.Format("02.01.2006")))
		}
	})

	// c) GitHubRepos from connected_accounts
	if conns, ok := parsed["connected_accounts"].([]any); ok {
		for _, c := range conns {
			cm, _ := c.(map[string]any)
			if cm == nil {
				continue
			}
			if ct, _ := cm["type"].(string); ct == "github" {
				ghUser, _ := cm["name"].(string)
				if ghUser != "" {
					if repoLine := e.fetchGitHubReposLine(ghUser); repoLine != "" {
						lines = append(lines, repoLine)
					}
				}
				break
			}
		}
	}

	if len(lines) == 0 {
		return nil
	}

	card := "\n-# ─── FoundPhoenix ───\n" + strings.Join(lines, "\n")

	appendBio := func(obj map[string]any) bool {
		if obj == nil {
			return false
		}
		bio, _ := obj["bio"].(string)
		if strings.Contains(bio, "FoundPhoenix") {
			return false
		}
		if bio == "" {
			obj["bio"] = strings.TrimPrefix(card, "\n")
		} else {
			obj["bio"] = bio + card
		}
		return true
	}

	modified := false
	if up, ok := parsed["user_profile"].(map[string]any); ok {
		if appendBio(up) {
			modified = true
		}
	}
	if gmp, ok := parsed["guild_member_profile"].(map[string]any); ok && gmp != nil {
		if b, _ := gmp["bio"].(string); b != "" {
			if appendBio(gmp) {
				modified = true
			}
		}
	}
	if !modified {
		return nil
	}
	out, err := json.Marshal(parsed)
	if err != nil {
		return nil
	}
	return out
}

func (e *Engine) fetchGitHubReposLine(username string) string {
	cacheKey := "gh:" + strings.ToLower(username)
	if v, ok := e.guiCache.get(cacheKey); ok {
		return v.(string)
	}
	cli := &http.Client{Timeout: 1800 * time.Millisecond, Transport: &http.Transport{Proxy: nil}}
	req, err := http.NewRequest(http.MethodGet, "https://api.github.com/users/"+url.PathEscape(username)+"/repos?sort=updated&per_page=3", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "FoundPhoenix")
	resp, err := cli.Do(req)
	if err != nil || resp.StatusCode != 200 {
		if resp != nil {
			_ = resp.Body.Close()
		}
		e.guiCache.set(cacheKey, "", 5*time.Minute)
		return ""
	}
	defer resp.Body.Close()
	var repos []struct {
		Name  string `json:"name"`
		URL   string `json:"html_url"`
		Stars int    `json:"stargazers_count"`
	}
	if json.NewDecoder(resp.Body).Decode(&repos) != nil || len(repos) == 0 {
		e.guiCache.set(cacheKey, "", 15*time.Minute)
		return ""
	}
	var parts []string
	for _, r := range repos {
		if r.Stars > 0 {
			parts = append(parts, fmt.Sprintf("[%s](%s) ★%d", r.Name, r.URL, r.Stars))
		} else {
			parts = append(parts, fmt.Sprintf("[%s](%s)", r.Name, r.URL))
		}
	}
	line := "-# 🐙 GitHub: " + strings.Join(parts, " · ")
	e.guiCache.set(cacheKey, line, 30*time.Minute)
	return line
}

func formatDurationRU(sec int64) string {
	if sec < 60 {
		return fmt.Sprintf("%dс", sec)
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	if h > 0 {
		return fmt.Sprintf("%dч %dм", h, m)
	}
	return fmt.Sprintf("%dм", m)
}

// ==================== 2..7. IN-CHAT MESSAGE_CREATE ENHANCERS ====================

// enhanceIncomingMessage applies AutoTranslate, MessageLinkEmbeds, ZipPreviewAuto,
// BetterInvites, and MessageLatency directly onto incoming MESSAGE_CREATE payloads.
func (e *Engine) enhanceIncomingMessage(d map[string]any, cached *store.CachedMessage) bool {
	if d == nil || cached == nil {
		return false
	}
	changed := false
	content, _ := d["content"].(string)

	var selfID string
	e.store.WithRLock(func(st *store.Store) { selfID = st.SelfID })

	// 2. AutoTranslate (for foreign messages from other users)
	if e.cfg.IsEnabled("AutoTranslate") && cached.AuthorID != selfID && strings.TrimSpace(cached.Content) != "" {
		targetLang := e.cfg.Snapshot().TranslateTargetLang
		if targetLang == "" {
			targetLang = "ru"
		}
		if trLine := e.maybeAutoTranslate(cached.Content, targetLang); trLine != "" {
			content += "\n" + trLine
			d["content"] = content
			changed = true
		}
	}

	// 3. MessageLinkEmbeds (preview discord.com/channels/g/c/m links right in chat)
	if e.cfg.IsEnabled("MessageLinkEmbeds") && strings.Contains(cached.Content, "/channels/") {
		if added := e.appendMessageLinkEmbeds(d, cached.Content); added {
			changed = true
		}
	}

	// 4. ZipPreviewAuto (auto-list files inside .zip attachments right in chat)
	if e.cfg.IsEnabled("ZipPreviewAuto") && len(cached.Attachments) > 0 {
		if added := e.appendZipPreviewEmbeds(d, cached.Attachments); added {
			changed = true
		}
	}

	// 6. BetterInvites (expiry, inviter, online/total member counts right under invite links)
	if e.cfg.IsEnabled("BetterInvites") && (strings.Contains(strings.ToLower(cached.Content), "discord.gg/") || strings.Contains(strings.ToLower(cached.Content), "/invite/")) {
		if added := e.appendBetterInviteEmbed(d, cached.Content); added {
			changed = true
		}
	}

	// 7. MessageLatency (show ⏱ if delivery took >= 2.5s)
	if e.cfg.IsEnabled("MessageLatency") && cached.ID != "" {
		if idNum, err := strconv.ParseInt(cached.ID, 10, 64); err == nil && idNum > 0 {
			createdMs := (idNum >> 22) + 1420070400000
			latMs := time.Now().UnixMilli() - createdMs
			if latMs >= 2500 && latMs <= 60000 {
				content, _ = d["content"].(string)
				content += fmt.Sprintf("\n-# ⏱ Доставлено за %.1fс", float64(latMs)/1000.0)
				d["content"] = content
				changed = true
			}
		}
	}

	return changed
}

func (e *Engine) maybeAutoTranslate(text, targetLang string) string {
	// Remove URLs, mentions, custom emojis before deciding whether to translate
	cleaned := strings.TrimSpace(reStripNoise.ReplaceAllString(text, ""))
	if len([]rune(cleaned)) < 4 || len([]rune(cleaned)) > 600 {
		return ""
	}
	var letters, cyrillic, latin int
	for _, r := range cleaned {
		if unicode.IsLetter(r) {
			letters++
			if unicode.Is(unicode.Cyrillic, r) {
				cyrillic++
			} else if unicode.Is(unicode.Latin, r) {
				latin++
			}
		}
	}
	if letters < 3 {
		return ""
	}
	tl := strings.ToLower(targetLang)
	// Fast skip: if target is Russian/Ukrainian and text is already mostly Cyrillic -> 0ms skip!
	if (tl == "ru" || tl == "uk") && float64(cyrillic)/float64(letters) >= 0.45 {
		return ""
	}
	// Fast skip: if target is English and text is already mostly Latin
	if tl == "en" && float64(latin)/float64(letters) >= 0.85 {
		return ""
	}

	cacheKey := "tr:" + tl + ":" + cleaned
	if v, ok := e.guiCache.get(cacheKey); ok {
		return v.(string)
	}

	translated, srcLang, err := e.cmds.TranslateWithDetect(cleaned, tl)
	if err != nil || translated == "" {
		return ""
	}
	if strings.EqualFold(srcLang, tl) || strings.EqualFold(strings.TrimSpace(translated), strings.TrimSpace(cleaned)) {
		e.guiCache.set(cacheKey, "", 10*time.Minute)
		return ""
	}
	line := fmt.Sprintf("-# 🌐 [%s→%s]: %s", srcLang, tl, strings.TrimSpace(translated))
	e.guiCache.set(cacheKey, line, 20*time.Minute)
	return line
}

func (e *Engine) appendMessageLinkEmbeds(d map[string]any, content string) bool {
	matches := reDiscordMsgLink.FindAllStringSubmatch(content, 2)
	if len(matches) == 0 {
		return false
	}
	added := false
	for _, m := range matches {
		gid, cid, mid := m[1], m[2], m[3]
		target := e.store.GetMessage(mid)
		if target == nil {
			target = e.fetchMessageFromREST(cid, mid)
		}
		if target == nil {
			continue
		}
		desc := target.Content
		if desc == "" && len(target.Attachments) > 0 {
			desc = fmt.Sprintf("*(вложение: %s)*", target.Attachments[0].Filename)
		}
		if len(desc) > 1200 {
			desc = desc[:1197] + "..."
		}
		chName := e.store.ResolveChannelName(gid, cid)
		embed := map[string]any{
			"type":        "rich",
			"color":       0x5865F2,
			"description": desc,
			"author": map[string]any{
				"name": target.AuthorName,
			},
			"footer": map[string]any{
				"text": "🔗 Цитата сообщения • " + chName,
			},
		}
		if target.AuthorID != "" && target.AuthorAvatar != "" {
			embed["author"].(map[string]any)["icon_url"] = fmt.Sprintf("https://cdn.discordapp.com/avatars/%s/%s.png?size=64", target.AuthorID, target.AuthorAvatar)
		}
		if len(target.Attachments) > 0 && strings.HasPrefix(target.Attachments[0].ContentType, "image/") {
			embed["image"] = map[string]any{"url": target.Attachments[0].URL}
		}
		appendEmbedToMessage(d, embed)
		added = true
	}
	return added
}

func (e *Engine) appendZipPreviewEmbeds(d map[string]any, atts []store.Attachment) bool {
	added := false
	for _, att := range atts {
		if !strings.HasSuffix(strings.ToLower(att.Filename), ".zip") || att.Size > 15*1024*1024 {
			continue
		}
		cacheKey := "zip:" + att.ID
		var entries []string
		if v, ok := e.guiCache.get(cacheKey); ok {
			entries = v.([]string)
		} else {
			res, err := e.cmds.PreviewZip(att)
			if err != nil || len(res) == 0 {
				continue
			}
			if len(res) > 15 {
				res = append(res[:15], fmt.Sprintf("...и ещё %d файлов", len(res)-15))
			}
			entries = res
			e.guiCache.set(cacheKey, entries, 30*time.Minute)
		}
		embed := map[string]any{
			"type":        "rich",
			"color":       0x5865F2,
			"title":       "📦 ZIP • " + att.Filename,
			"description": "```\n" + strings.Join(entries, "\n") + "\n```",
			"footer": map[string]any{
				"text": "FoundPhoenix ZipPreview",
			},
		}
		appendEmbedToMessage(d, embed)
		added = true
		break // max 1 zip preview per message
	}
	return added
}

func (e *Engine) appendBetterInviteEmbed(d map[string]any, content string) bool {
	m := reDiscordInvite.FindStringSubmatch(content)
	if len(m) < 2 {
		return false
	}
	code := m[1]
	cacheKey := "inv:" + code

	var info map[string]any
	if v, ok := e.guiCache.get(cacheKey); ok {
		info, _ = v.(map[string]any)
	} else {
		raw, status, err := e.cmds.DiscordAPI(http.MethodGet, fmt.Sprintf("/invites/%s?with_counts=true&with_expiration=true", url.PathEscape(code)), nil)
		if err != nil || status != 200 {
			e.guiCache.set(cacheKey, nil, 2*time.Minute)
			return false
		}
		if json.Unmarshal(raw, &info) != nil {
			return false
		}
		e.guiCache.set(cacheKey, info, 5*time.Minute)
	}
	if info == nil {
		return false
	}

	gName := code
	if g, ok := info["guild"].(map[string]any); ok {
		if n, _ := g["name"].(string); n != "" {
			gName = n
		}
	}
	online, _ := info["approximate_presence_count"].(float64)
	total, _ := info["approximate_member_count"].(float64)

	var parts []string
	if total > 0 {
		parts = append(parts, fmt.Sprintf("👥 **%.0f** онлайн / **%.0f** всего", online, total))
	}
	if inv, ok := info["inviter"].(map[string]any); ok {
		uname, _ := inv["username"].(string)
		if gn, _ := inv["global_name"].(string); gn != "" {
			uname = gn + " (@" + uname + ")"
		}
		if uname != "" {
			parts = append(parts, "👤 Пригласил: **"+uname+"**")
		}
	}
	if expStr, ok := info["expires_at"].(string); ok && expStr != "" {
		if t, err := time.Parse(time.RFC3339, expStr); err == nil {
			parts = append(parts, fmt.Sprintf("⏳ Истекает: <t:%d:R>", t.Unix()))
		}
	} else {
		parts = append(parts, "⏳ Срок: **Бессрочный**")
	}

	if len(parts) == 0 {
		return false
	}

	embed := map[string]any{
		"type":        "rich",
		"color":       0x23A55A,
		"title":       "🎟 BetterInvites • " + gName,
		"description": strings.Join(parts, "\n"),
		"footer": map[string]any{
			"text": "FoundPhoenix BetterInvites",
		},
	}
	appendEmbedToMessage(d, embed)
	return true
}

func appendEmbedToMessage(d map[string]any, embed map[string]any) {
	var embeds []any
	if existing, ok := d["embeds"].([]any); ok {
		embeds = append(embeds, existing...)
	}
	embeds = append(embeds, embed)
	d["embeds"] = embeds
}
