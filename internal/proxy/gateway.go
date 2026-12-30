package proxy

import (
	"bytes"
	"compress/zlib"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/klauspost/compress/zstd"
)

var wsUpgrader = websocket.Upgrader{
	CheckOrigin:     func(r *http.Request) bool { return true },
	ReadBufferSize:  64 * 1024,
	WriteBufferSize: 64 * 1024,
}

type gatewaySession struct {
	clientConn   *websocket.Conn
	upstreamConn *websocket.Conn

	clientMu   sync.Mutex
	upstreamMu sync.Mutex

	compressMode string // "", "zlib-stream", "zstd-stream"
	zlibBuf      bytes.Buffer
	zlibWriter   *zlib.Writer
	zstdBuf      bytes.Buffer
	zstdWriter   *zstd.Encoder

	connected bool
	connMu    sync.RWMutex
}

func newGatewaySession(client, upstream *websocket.Conn, compressMode string) (*gatewaySession, error) {
	gs := &gatewaySession{
		clientConn:   client,
		upstreamConn: upstream,
		compressMode: compressMode,
		connected:    true,
	}
	switch compressMode {
	case "zlib-stream":
		gs.zlibWriter = zlib.NewWriter(&gs.zlibBuf)
	case "zstd-stream":
		zw, err := zstd.NewWriter(&gs.zstdBuf, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
		if err != nil {
			return nil, err
		}
		gs.zstdWriter = zw
	}
	return gs, nil
}

func (g *gatewaySession) IsConnected() bool {
	g.connMu.RLock()
	defer g.connMu.RUnlock()
	return g.connected
}

func (g *gatewaySession) markDisconnected() {
	g.connMu.Lock()
	g.connected = false
	g.connMu.Unlock()
	if g.zstdWriter != nil {
		_ = g.zstdWriter.Close()
	}
	if g.zlibWriter != nil {
		_ = g.zlibWriter.Close()
	}
}

func (g *gatewaySession) SendToUpstream(payload []byte) error {
	g.upstreamMu.Lock()
	defer g.upstreamMu.Unlock()
	return g.upstreamConn.WriteMessage(websocket.TextMessage, payload)
}

func (g *gatewaySession) SendToClient(payload []byte) error {
	g.clientMu.Lock()
	defer g.clientMu.Unlock()

	switch g.compressMode {
	case "zlib-stream":
		g.zlibBuf.Reset()
		if _, err := g.zlibWriter.Write(payload); err != nil {
			return err
		}
		if err := g.zlibWriter.Flush(); err != nil {
			return err
		}
		out := make([]byte, g.zlibBuf.Len())
		copy(out, g.zlibBuf.Bytes())
		return g.clientConn.WriteMessage(websocket.BinaryMessage, out)

	case "zstd-stream":
		g.zstdBuf.Reset()
		if _, err := g.zstdWriter.Write(payload); err != nil {
			return err
		}
		if err := g.zstdWriter.Flush(); err != nil {
			return err
		}
		out := make([]byte, g.zstdBuf.Len())
		copy(out, g.zstdBuf.Bytes())
		return g.clientConn.WriteMessage(websocket.BinaryMessage, out)

	default:
		return g.clientConn.WriteMessage(websocket.TextMessage, payload)
	}
}

func (p *Server) handleWebSocket(w http.ResponseWriter, r *http.Request, targetHost string) {
	q := r.URL.Query()
	encoding := strings.ToLower(q.Get("encoding"))
	compressMode := strings.ToLower(q.Get("compress"))

	// Build upstream URL. For JSON encoding, request uncompressed JSON from Discord
	// so we never hit decompression errors, and re-compress cleanly downstream for Phoenix.
	upQuery := url.Values{}
	for k, vals := range q {
		for _, v := range vals {
			upQuery.Add(k, v)
		}
	}
	passthrough := encoding == "etf"
	if !passthrough {
		upQuery.Del("compress")
	}

	upstreamURL := url.URL{
		Scheme:   "wss",
		Host:     targetHost,
		Path:     r.URL.Path,
		RawQuery: upQuery.Encode(),
	}

	// Copy safe headers for upstream WebSocket dial
	upHeader := http.Header{}
	for _, k := range []string{"User-Agent", "Origin", "Accept-Language"} {
		if v := r.Header.Get(k); v != "" {
			upHeader.Set(k, v)
		}
	}

	dialer := websocket.Dialer{
		TLSClientConfig:  &tls.Config{MinVersion: tls.VersionTLS12},
		HandshakeTimeout: 15 * time.Second,
		ReadBufferSize:   64 * 1024,
		WriteBufferSize:  64 * 1024,
	}

	upstreamConn, upResp, err := dialer.Dial(upstreamURL.String(), upHeader)
	if err != nil {
		status := http.StatusBadGateway
		if upResp != nil {
			status = upResp.StatusCode
		}
		log.Printf("[Gateway] upstream dial %s failed: %v", upstreamURL.String(), err)
		http.Error(w, fmt.Sprintf("gateway upstream error: %v", err), status)
		return
	}
	defer upstreamConn.Close()

	clientConn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[Gateway] client upgrade failed: %v", err)
		return
	}
	defer clientConn.Close()

	log.Printf("[Gateway] connected %s (encoding=%q compress=%q passthrough=%v)", targetHost, encoding, compressMode, passthrough)

	// Pure binary passthrough fallback if ETF is ever used
	if passthrough {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for {
				mt, data, err := upstreamConn.ReadMessage()
				if err != nil {
					_ = clientConn.Close()
					return
				}
				if err := clientConn.WriteMessage(mt, data); err != nil {
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			for {
				mt, data, err := clientConn.ReadMessage()
				if err != nil {
					_ = upstreamConn.Close()
					return
				}
				if err := upstreamConn.WriteMessage(mt, data); err != nil {
					return
				}
			}
		}()
		wg.Wait()
		return
	}

	isMainGateway := strings.Contains(strings.ToLower(targetHost), "gateway") && !strings.Contains(strings.ToLower(targetHost), "remote-auth")
	session, err := newGatewaySession(clientConn, upstreamConn, compressMode)
	if err != nil {
		log.Printf("[Gateway] session init failed: %v", err)
		return
	}
	defer func() {
		session.markDisconnected()
		if isMainGateway && p.hooks != nil {
			p.hooks.OnGatewayDisconnected(session)
		}
	}()

	if isMainGateway && p.hooks != nil {
		p.hooks.OnGatewayConnected(session, upstreamURL.String())
	}

	var wg sync.WaitGroup
	wg.Add(2)

	// Discord -> Phoenix
	go func() {
		defer wg.Done()
		for {
			mt, data, err := upstreamConn.ReadMessage()
			if err != nil {
				if !websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) && err != io.EOF {
					log.Printf("[Gateway] upstream read closed: %v", err)
				}
				_ = clientConn.Close()
				return
			}
			if mt != websocket.TextMessage && mt != websocket.BinaryMessage {
				continue
			}

			if isMainGateway && p.hooks != nil {
				out, drop, extra := p.hooks.OnGatewayServerEvent(data)
				if !drop && len(out) > 0 {
					if err := session.SendToClient(out); err != nil {
						return
					}
				}
				for _, ev := range extra {
					if len(ev) > 0 {
						_ = session.SendToClient(ev)
					}
				}
			} else {
				if err := session.SendToClient(data); err != nil {
					return
				}
			}
		}
	}()

	// Phoenix -> Discord
	go func() {
		defer wg.Done()
		for {
			mt, data, err := clientConn.ReadMessage()
			if err != nil {
				_ = upstreamConn.Close()
				return
			}
			if mt != websocket.TextMessage && mt != websocket.BinaryMessage {
				continue
			}
			if isMainGateway && p.hooks != nil {
				out, drop := p.hooks.OnGatewayClientEvent(data)
				if drop || len(out) == 0 {
					continue
				}
				data = out
			}
			if err := session.SendToUpstream(data); err != nil {
				return
			}
		}
	}()

	wg.Wait()
	log.Printf("[Gateway] disconnected %s", targetHost)
}
