package rpc

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"foundphoenix/internal/config"
)

// Client manages Discord local IPC (\\.\pipe\discord-ipc-0..9) for CustomRPC & MusicRichPresence.
type Client struct {
	cfg *config.Config

	mu         sync.Mutex
	pipe       *os.File
	connected  bool
	appID      string
	startEpoch int64
	stopCh     chan struct{}
	httpClient *http.Client
}

func New(cfg *config.Config) *Client {
	return &Client{
		cfg:        cfg,
		startEpoch: time.Now().Unix(),
		stopCh:     make(chan struct{}),
		httpClient: &http.Client{
			Timeout:   10 * time.Second,
			Transport: &http.Transport{Proxy: nil},
		},
	}
}

func (c *Client) Start() {
	go c.loop()
}

func (c *Client) Stop() {
	close(c.stopCh)
	c.disconnect()
}

func (c *Client) loop() {
	tick := time.NewTicker(12 * time.Second)
	defer tick.Stop()

	// Initial attempt after short delay
	time.Sleep(3 * time.Second)
	c.SyncNow()

	for {
		select {
		case <-c.stopCh:
			return
		case <-tick.C:
			c.SyncNow()
		}
	}
}

func (c *Client) SyncNow() {
	snap := c.cfg.Snapshot()
	if !snap.Plugins["CustomRPC"] {
		c.disconnect()
		return
	}

	// Priority 1: MusicRichPresence if enabled and currently playing a track
	if snap.MusicRPC.Enabled && snap.MusicRPC.Username != "" {
		if track, artist, album, ok := c.fetchNowPlaying(snap.MusicRPC); ok {
			appID := snap.CustomRPC.ApplicationID
			if appID == "" || appID == "123456789012345678" {
				appID = "1054951789318909972" // generic music RPC ID
			}
			act := map[string]any{
				"type":    2, // Listening
				"details": track,
				"state":   "by " + artist,
			}
			if album != "" {
				act["assets"] = map[string]any{
					"large_text": album,
				}
			}
			_ = c.setActivity(appID, act)
			return
		}
	}

	// Priority 2: CustomRPC
	if snap.CustomRPC.Enabled && snap.CustomRPC.ApplicationID != "" {
		act := map[string]any{
			"type":    snap.CustomRPC.ActivityType,
			"details": snap.CustomRPC.Details,
			"state":   snap.CustomRPC.State,
		}
		if snap.CustomRPC.ShowTimestamp {
			act["timestamps"] = map[string]any{"start": c.startEpoch}
		}
		assets := map[string]any{}
		if snap.CustomRPC.LargeImageKey != "" {
			assets["large_image"] = snap.CustomRPC.LargeImageKey
		}
		if snap.CustomRPC.LargeImageText != "" {
			assets["large_text"] = snap.CustomRPC.LargeImageText
		}
		if snap.CustomRPC.SmallImageKey != "" {
			assets["small_image"] = snap.CustomRPC.SmallImageKey
		}
		if snap.CustomRPC.SmallImageText != "" {
			assets["small_text"] = snap.CustomRPC.SmallImageText
		}
		if len(assets) > 0 {
			act["assets"] = assets
		}
		var buttons []map[string]string
		if snap.CustomRPC.Button1Label != "" && snap.CustomRPC.Button1URL != "" {
			buttons = append(buttons, map[string]string{"label": snap.CustomRPC.Button1Label, "url": snap.CustomRPC.Button1URL})
		}
		if snap.CustomRPC.Button2Label != "" && snap.CustomRPC.Button2URL != "" {
			buttons = append(buttons, map[string]string{"label": snap.CustomRPC.Button2Label, "url": snap.CustomRPC.Button2URL})
		}
		if len(buttons) > 0 {
			act["buttons"] = buttons
		}
		_ = c.setActivity(snap.CustomRPC.ApplicationID, act)
		return
	}

	c.disconnect()
}

func (c *Client) connect(appID string) error {
	if c.connected && c.appID == appID && c.pipe != nil {
		return nil
	}
	c.disconnectLocked()

	var f *os.File
	var err error
	for i := 0; i < 10; i++ {
		pipePath := fmt.Sprintf(`\\.\pipe\discord-ipc-%d`, i)
		f, err = os.OpenFile(pipePath, os.O_RDWR, 0)
		if err == nil {
			break
		}
	}
	if f == nil {
		return fmt.Errorf("discord IPC pipe not found")
	}

	// Opcode 0: Handshake
	if err := writeIPCFrame(f, 0, map[string]any{
		"v":         1,
		"client_id": appID,
	}); err != nil {
		_ = f.Close()
		return err
	}
	// Read handshake ack
	_, _, err = readIPCFrame(f)
	if err != nil {
		_ = f.Close()
		return err
	}

	c.pipe = f
	c.appID = appID
	c.connected = true
	log.Printf("[RPC] connected to Discord IPC (appID=%s)", appID)
	return nil
}

func (c *Client) disconnect() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.disconnectLocked()
}

func (c *Client) disconnectLocked() {
	if c.pipe != nil {
		_ = c.pipe.Close()
		c.pipe = nil
	}
	c.connected = false
	c.appID = ""
}

func (c *Client) setActivity(appID string, activity map[string]any) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.connect(appID); err != nil {
		return err
	}
	payload := map[string]any{
		"cmd":   "SET_ACTIVITY",
		"nonce": fmt.Sprintf("%d", time.Now().UnixNano()),
		"args": map[string]any{
			"pid":      os.Getpid(),
			"activity": activity,
		},
	}
	if err := writeIPCFrame(c.pipe, 1, payload); err != nil {
		c.disconnectLocked()
		return err
	}
	_, _, err := readIPCFrame(c.pipe)
	if err != nil {
		c.disconnectLocked()
		return err
	}
	return nil
}

func writeIPCFrame(w io.Writer, opcode uint32, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var hdr bytes.Buffer
	_ = binary.Write(&hdr, binary.LittleEndian, opcode)
	_ = binary.Write(&hdr, binary.LittleEndian, uint32(len(data)))
	hdr.Write(data)
	_, err = w.Write(hdr.Bytes())
	return err
}

func readIPCFrame(r io.Reader) (uint32, []byte, error) {
	var hdr [8]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	op := binary.LittleEndian.Uint32(hdr[0:4])
	ln := binary.LittleEndian.Uint32(hdr[4:8])
	if ln > 1024*1024 {
		return 0, nil, fmt.Errorf("ipc frame too large: %d", ln)
	}
	buf := make([]byte, ln)
	if _, err := io.ReadFull(r, buf); err != nil {
		return 0, nil, err
	}
	return op, buf, nil
}

func (c *Client) fetchNowPlaying(mcfg config.MusicRPCConfig) (track, artist, album string, ok bool) {
	switch mcfg.Provider {
	case "listenbrainz":
		u := fmt.Sprintf("https://api.listenbrainz.org/1/user/%s/playing-now", url.PathEscape(mcfg.Username))
		resp, err := c.httpClient.Get(u)
		if err != nil {
			return "", "", "", false
		}
		defer resp.Body.Close()
		var parsed struct {
			Payload struct {
				Listens []struct {
					TrackMetadata struct {
						TrackName   string `json:"track_name"`
						ArtistName  string `json:"artist_name"`
						ReleaseName string `json:"release_name"`
					} `json:"track_metadata"`
				} `json:"listens"`
			} `json:"payload"`
		}
		if json.NewDecoder(resp.Body).Decode(&parsed) == nil && len(parsed.Payload.Listens) > 0 {
			tm := parsed.Payload.Listens[0].TrackMetadata
			if tm.TrackName != "" {
				return tm.TrackName, tm.ArtistName, tm.ReleaseName, true
			}
		}

	case "lastfm":
		if mcfg.LastFMAPIKey == "" {
			return "", "", "", false
		}
		u := fmt.Sprintf("https://ws.audioscrobbler.com/2.0/?method=user.getrecenttracks&user=%s&api_key=%s&format=json&limit=1",
			url.QueryEscape(mcfg.Username), url.QueryEscape(mcfg.LastFMAPIKey))
		resp, err := c.httpClient.Get(u)
		if err != nil {
			return "", "", "", false
		}
		defer resp.Body.Close()
		var parsed struct {
			RecentTracks struct {
				Track []struct {
					Name   string `json:"name"`
					Artist struct {
						Text string `json:"#text"`
					} `json:"artist"`
					Album struct {
						Text string `json:"#text"`
					} `json:"album"`
					Attr struct {
						NowPlaying string `json:"nowplaying"`
					} `json:"@attr"`
				} `json:"track"`
			} `json:"recenttracks"`
		}
		if json.NewDecoder(resp.Body).Decode(&parsed) == nil && len(parsed.RecentTracks.Track) > 0 {
			t0 := parsed.RecentTracks.Track[0]
			if t0.Attr.NowPlaying == "true" {
				return t0.Name, t0.Artist.Text, t0.Album.Text, true
			}
		}
	}
	return "", "", "", false
}
