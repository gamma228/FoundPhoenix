package proxy

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"foundphoenix/internal/certs"
)

type Server struct {
	addr      string
	ca        *certs.Manager
	hooks     Hooks
	transport *http.Transport
	listener  net.Listener
}

func NewServer(addr string, ca *certs.Manager, hooks Hooks) *Server {
	tr := &http.Transport{
		Proxy: nil, // Never loop back into ourselves!
		DialContext: (&net.Dialer{
			Timeout:   20 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		DisableCompression:    true,
	}
	return &Server{
		addr:      addr,
		ca:        ca,
		hooks:     hooks,
		transport: tr,
	}
}

func (p *Server) Start() error {
	ln, err := net.Listen("tcp", p.addr)
	if err != nil {
		return err
	}
	p.listener = ln
	log.Printf("[Proxy] listening on %s", p.addr)

	srv := &http.Server{
		Handler: http.HandlerFunc(p.handleHTTP),
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !strings.Contains(err.Error(), "closed") {
			log.Printf("[Proxy] serve error: %v", err)
		}
	}()
	return nil
}

func (p *Server) Close() error {
	if p.listener != nil {
		return p.listener.Close()
	}
	return nil
}

func shouldIntercept(hostPort string) bool {
	host := hostPort
	if h, _, err := net.SplitHostPort(hostPort); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSpace(host))

	if host == "discord.com" ||
		host == "canary.discord.com" ||
		host == "ptb.discord.com" ||
		strings.HasSuffix(host, ".discord.com") ||
		host == "gateway.discord.gg" ||
		strings.HasSuffix(host, ".discord.gg") {
		return true
	}
	return false
}

func (p *Server) handleHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	// Plain HTTP proxy request
	host := r.Host
	if host == "" {
		host = r.URL.Host
	}
	p.handleREST(w, r, host)
}

func (p *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijacking not supported", http.StatusInternalServerError)
		return
	}
	clientConn, _, err := hijacker.Hijack()
	if err != nil {
		return
	}

	target := r.Host
	if !strings.Contains(target, ":") {
		target += ":443"
	}

	if !shouldIntercept(target) {
		// Direct zero-copy TCP tunnel passthrough for voice/media/CDN/non-Discord hosts
		upConn, err := net.DialTimeout("tcp", target, 15*time.Second)
		if err != nil {
			_, _ = clientConn.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
			_ = clientConn.Close()
			return
		}
		_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() {
			defer clientConn.Close()
			defer upConn.Close()
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); _, _ = io.Copy(upConn, clientConn) }()
			go func() { defer wg.Done(); _, _ = io.Copy(clientConn, upConn) }()
			wg.Wait()
		}()
		return
	}

	// Selective MITM for Discord REST API & Gateway
	_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))

	go p.serveMITM(clientConn, target)
}

func (p *Server) serveMITM(rawConn net.Conn, targetHost string) {
	hostOnly := targetHost
	if h, _, err := net.SplitHostPort(targetHost); err == nil {
		hostOnly = h
	}

	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			name := hello.ServerName
			if name == "" {
				name = hostOnly
			}
			return p.ca.GetCertificate(name)
		},
	}

	tlsConn := tls.Server(rawConn, tlsCfg)
	if err := tlsConn.Handshake(); err != nil {
		_ = tlsConn.Close()
		return
	}

	// Use a single-connection HTTP/1.1 server so gorilla/websocket upgrades & keep-alive REST both work seamlessly!
	ln := newSingleConnListener(tlsConn)
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
				p.handleWebSocket(w, r, targetHost)
				return
			}
			p.handleREST(w, r, targetHost)
		}),
	}
	_ = srv.Serve(ln)
}

type notifyCloseConn struct {
	net.Conn
	onClose func()
}

func (c *notifyCloseConn) Close() error {
	err := c.Conn.Close()
	c.onClose()
	return err
}

// singleConnListener hands one already-accepted net.Conn to http.Server.Serve and exits when that conn closes.
type singleConnListener struct {
	conn   net.Conn
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newSingleConnListener(c net.Conn) *singleConnListener {
	l := &singleConnListener{
		ch:     make(chan net.Conn, 1),
		closed: make(chan struct{}),
	}
	wrapped := &notifyCloseConn{
		Conn:    c,
		onClose: func() { _ = l.Close() },
	}
	l.conn = wrapped
	l.ch <- wrapped
	return l
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, io.EOF
	}
}

func (l *singleConnListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *singleConnListener) Addr() net.Addr {
	return l.conn.LocalAddr()
}

// Unused import guard
var _ = bufio.NewReader
var _ = fmt.Sprintf
