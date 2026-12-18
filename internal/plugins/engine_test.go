package plugins

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"foundphoenix/internal/commands"
	"foundphoenix/internal/config"
	"foundphoenix/internal/store"
)

func setupTestEngine(t *testing.T) (*Engine, *config.Config, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Default(dir + "/cfg.json")
	st := store.New(dir)
	t.Cleanup(func() { st.Close() })
	st.WithLock(func(s *store.Store) {
		s.SelfID = "111"
		s.SelfUsername = "tester"
	})
	cmds := commands.New(st, dir, nil)
	eng := NewEngine(cfg, st, cmds, nil)
	return eng, cfg, st
}

func TestAntiTelemetryAndSilentTyping(t *testing.T) {
	eng, _, _ := setupTestEngine(t)

	req := httptest.NewRequest(http.MethodPost, "https://discord.com/api/v9/science", strings.NewReader(`{"events":[]}`))
	_, resp, block := eng.OnRESTRequest(req, []byte(`{"events":[]}`))
	if !block || resp == nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected AntiTelemetry to block /science with 204, got block=%v resp=%v", block, resp)
	}

	req2 := httptest.NewRequest(http.MethodPost, "https://discord.com/api/v9/channels/999/typing", nil)
	_, resp2, block2 := eng.OnRESTRequest(req2, nil)
	if !block2 || resp2 == nil || resp2.StatusCode != http.StatusNoContent {
		t.Fatalf("expected SilentTyping to block /typing with 204")
	}
}

func TestClearURLsTimestampsAndSilentMsg(t *testing.T) {
	eng, cfg, _ := setupTestEngine(t)
	_ = cfg.SetPlugin("SilentMessageToggle", true)

	body := []byte(`{"content":"Check https://youtu.be/abc?si=track123&t=42&utm_source=x @in(10m)"}`)
	req := httptest.NewRequest(http.MethodPost, "https://discord.com/api/v9/channels/555/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	mod, _, block := eng.OnRESTRequest(req, body)
	if block || mod == nil {
		t.Fatalf("expected modified non-blocked message, got block=%v mod=%s", block, string(mod))
	}
	var parsed map[string]any
	if err := json.Unmarshal(mod, &parsed); err != nil {
		t.Fatal(err)
	}
	content := parsed["content"].(string)
	if strings.Contains(content, "utm_source") || strings.Contains(content, "si=") {
		t.Fatalf("tracking params not stripped: %s", content)
	}
	if !strings.Contains(content, "t=42") {
		t.Fatalf("YouTube timestamp t=42 should be preserved: %s", content)
	}
	if !strings.Contains(content, "<t:") || !strings.Contains(content, ":R>") {
		t.Fatalf("@in(10m) not expanded to Discord timestamp: %s", content)
	}
	if int64(parsed["flags"].(float64))&4096 == 0 {
		t.Fatalf("expected SUPPRESS_NOTIFICATIONS flag 4096")
	}
}

func TestMessageLoggerDeleteAndGhostPing(t *testing.T) {
	eng, _, st := setupTestEngine(t)

	createEvt := []byte(`{"op":0,"t":"MESSAGE_CREATE","s":10,"d":{"id":"m1","channel_id":"c1","guild_id":"g1","type":0,"timestamp":"2026-12-18T12:00:00Z","content":"hey <@111>","author":{"id":"222","username":"alice","discriminator":"0"},"attachments":[],"embeds":[],"mentions":[{"id":"111"}]}}`)
	eng.OnGatewayServerEvent(createEvt)

	// Test inline edit history first
	editEvt := []byte(`{"op":0,"t":"MESSAGE_UPDATE","s":11,"d":{"id":"m1","channel_id":"c1","guild_id":"g1","content":"hey edited <@111>"}}`)
	outEdit, dropEdit, _ := eng.OnGatewayServerEvent(editEvt)
	if dropEdit {
		t.Fatalf("expected non-dropped MESSAGE_UPDATE")
	}
	var ef map[string]any
	if err := json.Unmarshal(outEdit, &ef); err != nil {
		t.Fatal(err)
	}
	ed := ef["d"].(map[string]any)
	if !strings.Contains(ed["content"].(string), "~~hey <@111>~~") {
		t.Fatalf("expected inline edit history in MESSAGE_UPDATE, got %v", ed["content"])
	}

	delEvt := []byte(`{"op":0,"t":"MESSAGE_DELETE","s":12,"d":{"id":"m1","channel_id":"c1","guild_id":"g1"}}`)
	out, drop, _ := eng.OnGatewayServerEvent(delEvt)
	if drop {
		t.Fatalf("expected transformed MESSAGE_UPDATE, not drop")
	}
	var f map[string]any
	if err := json.Unmarshal(out, &f); err != nil {
		t.Fatal(err)
	}
	if f["t"] != "MESSAGE_UPDATE" {
		t.Fatalf("expected KeepDeletedInChat to rewrite MESSAGE_DELETE into MESSAGE_UPDATE, got %v", f["t"])
	}
	d := f["d"].(map[string]any)
	if d["author"] == nil || d["edited_timestamp"] == nil {
		t.Fatalf("expected full schema (author + edited_timestamp) for Phoenix serde, got %v", d)
	}
	if !strings.Contains(d["content"].(string), "~~hey edited <@111>~~") {
		t.Fatalf("expected strikethrough deleted content, got %v", d["content"])
	}
	embeds, _ := d["embeds"].([]any)
	if len(embeds) == 0 {
		t.Fatalf("expected red/purple deleted embed attached")
	}

	snap := st.GetSnapshotForDashboard()
	logs := snap["logged_events"].([]store.LoggedEvent)
	if len(logs) != 2 || logs[0].Type != "ghost_ping" || logs[1].Type != "edit" {
		t.Fatalf("expected ghost_ping + edit logged events, got %+v", logs)
	}
}

func TestLocalNativeEmbedChatCommand(t *testing.T) {
	eng, _, _ := setupTestEngine(t)

	body := []byte(`{"content":"!help","nonce":"987654321"}`)
	req := httptest.NewRequest(http.MethodPost, "https://discord.com/api/v9/channels/555/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")

	_, resp, block := eng.OnRESTRequest(req, body)
	if !block || resp == nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK local embed response for !help, got block=%v resp=%v", block, resp)
	}
	var msg map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&msg); err != nil {
		t.Fatal(err)
	}
	if msg["nonce"] != "987654321" {
		t.Fatalf("expected matching nonce, got %v", msg["nonce"])
	}
	embeds, _ := msg["embeds"].([]any)
	if len(embeds) != 1 {
		t.Fatalf("expected 1 rich embed in local command response, got %v", msg)
	}
}

func TestPersistentDeletedSurvivesRestartAndDismiss(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default(dir + "/cfg.json")
	st := store.New(dir)
	t.Cleanup(func() { st.Close() })
	st.WithLock(func(s *store.Store) { s.SelfID = "111" })
	eng := NewEngine(cfg, st, commands.New(st, dir, nil), nil)

	// 1. Receive a message and delete it (using realistic numeric Discord channel & message snowflakes)
	createEvt := []byte(`{"op":0,"t":"MESSAGE_CREATE","s":1,"d":{"id":"200000000000000002","channel_id":"770000000000000001","guild_id":"990000000000000001","type":0,"timestamp":"2026-12-18T12:00:00Z","content":"secret deleted msg","author":{"id":"222","username":"bob","discriminator":"0"},"attachments":[],"embeds":[],"mentions":[]}}`)
	eng.OnGatewayServerEvent(createEvt)
	delEvt := []byte(`{"op":0,"t":"MESSAGE_DELETE","s":2,"d":{"id":"200000000000000002","channel_id":"770000000000000001","guild_id":"990000000000000001"}}`)
	eng.OnGatewayServerEvent(delEvt)
	st.Close()

	// 2. Simulate full Discord & PC reboot by creating fresh Store & Engine from the same directory
	st2 := store.New(dir)
	t.Cleanup(func() { st2.Close() })
	eng2 := NewEngine(cfg, st2, commands.New(st2, dir, nil), nil)

	// Phoenix fetches GET /api/v9/channels/770000000000000001/messages after reboot (server only returns surviving messages 1 & 3)
	serverRespBody := []byte(`[
		{"id":"200000000000000003","channel_id":"770000000000000001","content":"after","author":{"id":"222","username":"bob"}},
		{"id":"200000000000000001","channel_id":"770000000000000001","content":"before","author":{"id":"222","username":"bob"}}
	]`)
	req := httptest.NewRequest(http.MethodGet, "https://discord.com/api/v9/channels/770000000000000001/messages?limit=50", nil)
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}}

	mergedBody := eng2.OnRESTResponse(req, resp, serverRespBody)
	if mergedBody == nil {
		t.Fatalf("expected persisted deleted message to be merged into GET /messages after restart")
	}
	var merged []map[string]any
	if err := json.Unmarshal(mergedBody, &merged); err != nil {
		t.Fatal(err)
	}
	if len(merged) != 3 {
		t.Fatalf("expected 3 messages (after, deleted, before), got %d", len(merged))
	}
	if merged[0]["id"] != "200000000000000003" || merged[1]["id"] != "200000000000000002" || merged[2]["id"] != "200000000000000001" {
		t.Fatalf("wrong chronological order after merge: %v, %v, %v", merged[0]["id"], merged[1]["id"], merged[2]["id"])
	}

	// 3. Dismiss the deleted message from chat (keeping archive)
	n := eng2.DismissFromChat([]string{"200000000000000002"}, false)
	if n != 1 {
		t.Fatalf("expected 1 dismissed, got %d", n)
	}
	mergedAfterDismiss := eng2.OnRESTResponse(req, resp, serverRespBody)
	if mergedAfterDismiss != nil {
		t.Fatalf("dismissed deleted message should no longer be injected into chat")
	}
	if len(st2.LoggedEvents) != 1 || st2.LoggedEvents[0].PersistedInChat {
		t.Fatalf("expected log record kept in archive with PersistedInChat=false, got %+v", st2.LoggedEvents)
	}
}

func TestPlatformIndicatorsBadges(t *testing.T) {
	eng, _, _ := setupTestEngine(t)

	// 1. Member list update with embedded presence (desktop + mobile)
	mlu := []byte(`{"op":0,"t":"GUILD_MEMBER_LIST_UPDATE","s":5,"d":{"ops":[{"op":"SYNC","items":[{"member":{"nick":"Alex","user":{"id":"333","username":"alex","global_name":"Alex"},"presence":{"status":"online","client_status":{"desktop":"online","mobile":"online"}}}}]}]}}`)
	outMLU, drop, _ := eng.OnGatewayServerEvent(mlu)
	if drop || !strings.Contains(string(outMLU), "Alex 🖥️📱") {
		t.Fatalf("expected member list nick decorated with 🖥️📱, got %s", string(outMLU))
	}

	// 2. Subsequent MESSAGE_CREATE from that user should also carry 🖥️📱 without duplicating
	msg := []byte(`{"op":0,"t":"MESSAGE_CREATE","s":6,"d":{"id":"100","channel_id":"200","content":"hi","author":{"id":"333","username":"alex","global_name":"Alex"}}}`)
	outMsg, drop2, _ := eng.OnGatewayServerEvent(msg)
	if drop2 || !strings.Contains(string(outMsg), "Alex 🖥️📱") {
		t.Fatalf("expected MESSAGE_CREATE author global_name decorated with 🖥️📱, got %s", string(outMsg))
	}

	// 3. REST /users/333/profile must ALSO stay decorated so Phoenix never overwrites it back to plain "Alex"
	profReq := httptest.NewRequest(http.MethodGet, "https://discord.com/api/v9/users/333/profile", nil)
	profResp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}}
	profBody := []byte(`{"user":{"id":"333","username":"alex","global_name":"Alex"},"guild_member":{"nick":"Alex","roles":[]}}`)
	outProf := eng.OnRESTResponse(profReq, profResp, profBody)
	if outProf == nil || !strings.Contains(string(outProf), `"global_name":"Alex 🖥️📱"`) || !strings.Contains(string(outProf), `"nick":"Alex 🖥️📱"`) {
		t.Fatalf("expected REST profile response decorated too, got %s", string(outProf))
	}
}

func TestFakeDeafenAndActivityToggle(t *testing.T) {
	eng, cfg, _ := setupTestEngine(t)
	_ = cfg.SetPlugin("FakeDeafen", true)
	_ = cfg.SetPlugin("GameActivityToggle", true)

	vs := []byte(`{"op":4,"d":{"guild_id":"g1","channel_id":"vc1","self_mute":false,"self_deaf":false}}`)
	outVS, drop := eng.OnGatewayClientEvent(vs)
	if drop || !strings.Contains(string(outVS), `"self_deaf":true`) {
		t.Fatalf("expected FakeDeafen to set self_deaf:true, got %s", string(outVS))
	}

	pr := []byte(`{"op":3,"d":{"status":"online","activities":[{"name":"Cyberpunk 2077"}]}}`)
	outPR, drop2 := eng.OnGatewayClientEvent(pr)
	if drop2 || strings.Contains(string(outPR), "Cyberpunk") {
		t.Fatalf("expected GameActivityToggle to clear activities, got %s", string(outPR))
	}
}

func TestQuoteAndPetPetGenerators(t *testing.T) {
	dir := t.TempDir()
	st := store.New(dir)
	h := commands.New(st, dir, nil)

	pngBytes, err := h.GenerateQuotePNG(&store.CachedMessage{
		ID:         "1",
		AuthorName: "FoundPhoenix",
		Content:    "Привет мир! Native Rust Discord client with Cyrillic quotes!",
		Timestamp:  time.Now(),
	})
	if err != nil || len(pngBytes) < 500 || !bytes.HasPrefix(pngBytes, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatalf("invalid Quote PNG generated: err=%v len=%d", err, len(pngBytes))
	}

	gifBytes, err := h.GeneratePetPetGIF("", "")
	if err != nil || len(gifBytes) < 500 || !bytes.HasPrefix(gifBytes, []byte("GIF89a")) {
		t.Fatalf("invalid PetPet GIF generated: err=%v len=%d", err, len(gifBytes))
	}
}

type fakeBridge struct{ connected bool }

func (f *fakeBridge) SendToUpstream(p []byte) error { return nil }
func (f *fakeBridge) SendToClient(p []byte) error   { return nil }
func (f *fakeBridge) IsConnected() bool             { return f.connected }

func TestAuditFixesPartialGuildsReadyUsersAndReconnectRace(t *testing.T) {
	eng, _, st := setupTestEngine(t)

	// 1. Reconnect race: old bridge closing MUST NOT wipe newer bridge
	b1 := &fakeBridge{connected: true}
	b2 := &fakeBridge{connected: true}
	eng.OnGatewayConnected(b1, "wss://gw1")
	eng.OnGatewayConnected(b2, "wss://gw2")
	eng.OnGatewayDisconnected(b1)
	if !st.GetStats()["gateway_connected"].(bool) {
		t.Fatalf("stale bridge disconnect wiped active gateway_connected state")
	}

	// 2. Partial guild MUST NOT overwrite hydrated guild name & channels
	eng.handleGuildCreate(map[string]any{
		"id": "g100", "name": "My Server", "owner_id": "u1", "member_count": float64(50),
		"channels": []any{map[string]any{"id": "ch1", "name": "general", "type": float64(0)}},
	})
	eng.handleGuildCreate(map[string]any{
		"id": "g100", "data_mode": "partial", "member_count": float64(55),
	})
	st.WithRLock(func(s *store.Store) {
		g := s.Guilds["g100"]
		if g == nil || g.Name != "My Server" || len(g.Channels) != 1 || g.MemberCount != 55 {
			t.Fatalf("partial guild overwrote hydrated data: %+v", g)
		}
	})

	// 3. READY normalized users[] + recipient_ids + relationships
	ready := []byte(`{"op":0,"t":"READY","s":1,"d":{"user":{"id":"111","username":"me"},"users":[{"id":"555","username":"kate","global_name":"Kate"}],"relationships":[{"id":"555","user_id":"555","type":1}],"private_channels":[{"id":"dm1","type":1,"recipient_ids":["555"]}]}}`)
	eng.OnGatewayServerEvent(ready)
	st.WithRLock(func(s *store.Store) {
		if s.Friends["555"] != "kate" {
			t.Fatalf("expected Friends[555]=kate from normalized READY users[], got %v", s.Friends)
		}
		if s.DMChannels["dm1"] != "Kate" {
			t.Fatalf("expected DMChannels[dm1]=Kate from recipient_ids, got %v", s.DMChannels)
		}
	})

	// 4. WhosWatching ignores other people's STREAM_DELETE
	eng.OnGatewayServerEvent([]byte(`{"op":0,"t":"STREAM_UPDATE","s":2,"d":{"stream_key":"guild:g1:c1:111","viewer_ids":["555"]}}`))
	eng.OnGatewayServerEvent([]byte(`{"op":0,"t":"STREAM_DELETE","s":3,"d":{"stream_key":"guild:g1:c1:999"}}`))
	if len(st.GetStats()["stream_viewers"].([]string)) != 1 {
		t.Fatalf("other user's STREAM_DELETE wiped our stream viewers!")
	}
}
