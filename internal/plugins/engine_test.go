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
		Content:    "Native Rust Discord client with custom plugins!",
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
