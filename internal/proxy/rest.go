package proxy

import (
	"bytes"
	"compress/gzip"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (p *Server) handleREST(w http.ResponseWriter, r *http.Request, targetHost string) {
	// Read request body for inspection/modification
	var reqBody []byte
	if r.Body != nil {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "failed reading body", http.StatusBadRequest)
			return
		}
		reqBody = b
		_ = r.Body.Close()
	}

	// Build target URL
	upURL := *r.URL
	upURL.Scheme = "https"
	upURL.Host = targetHost

	// Clone request for hooks
	hookReq := r.Clone(r.Context())
	hookReq.URL = &upURL
	hookReq.Host = targetHost

	if p.hooks != nil {
		modBody, synthResp, block := p.hooks.OnRESTRequest(hookReq, reqBody)
		if block {
			if synthResp != nil {
				writeSyntheticResponse(w, synthResp)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if modBody != nil {
			reqBody = modBody
		}
	}

	// Build upstream HTTP request
	doRequest := func() (*http.Response, error) {
		upReq, err := http.NewRequestWithContext(r.Context(), r.Method, upURL.String(), bytes.NewReader(reqBody))
		if err != nil {
			return nil, err
		}
		copyHeaders(upReq.Header, r.Header)
		// Request gzip or plain (avoid brotli/zstd on REST so we can easily inspect JSON when needed)
		if strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip") {
			upReq.Header.Set("Accept-Encoding", "gzip")
		} else {
			upReq.Header.Del("Accept-Encoding")
		}
		upReq.ContentLength = int64(len(reqBody))
		if len(reqBody) > 0 {
			upReq.Header.Set("Content-Length", strconv.Itoa(len(reqBody)))
		}
		return p.transport.RoundTrip(upReq)
	}

	resp, err := doRequest()
	if err != nil {
		log.Printf("[REST] %s %s failed: %v", r.Method, upURL.String(), err)
		http.Error(w, "upstream error", http.StatusBadGateway)
		return
	}

	// SearchFix: retry transient 202 / 502 / 503 on search endpoints
	if strings.Contains(upURL.Path, "/messages/search") && (resp.StatusCode == 202 || resp.StatusCode == 502 || resp.StatusCode == 503) {
		_ = resp.Body.Close()
		for attempt := 0; attempt < 2; attempt++ {
			time.Sleep(800 * time.Millisecond)
			if r2, err2 := doRequest(); err2 == nil {
				resp = r2
				if resp.StatusCode == 200 {
					break
				}
				if attempt < 1 {
					_ = resp.Body.Close()
				}
			}
		}
	}
	defer resp.Body.Close()

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	isJSON := strings.Contains(ct, "application/json")

	if !isJSON || p.hooks == nil {
		copyHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return
	}

	// Decompress gzip if upstream sent gzip so plugins can inspect JSON cleanly
	var rawBody []byte
	isGzip := strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip")
	if isGzip {
		gr, gerr := gzip.NewReader(resp.Body)
		if gerr == nil {
			rawBody, _ = io.ReadAll(gr)
			_ = gr.Close()
		} else {
			rawBody, _ = io.ReadAll(resp.Body)
			isGzip = false
		}
	} else {
		rawBody, _ = io.ReadAll(resp.Body)
	}

	modRespBody := p.hooks.OnRESTResponse(hookReq, resp, rawBody)
	if modRespBody != nil {
		rawBody = modRespBody
	}

	copyHeaders(w.Header(), resp.Header)
	w.Header().Del("Content-Encoding")
	w.Header().Del("Transfer-Encoding")
	w.Header().Set("Content-Length", strconv.Itoa(len(rawBody)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(rawBody)
}

func writeSyntheticResponse(w http.ResponseWriter, resp *http.Response) {
	defer func() {
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
	}()
	copyHeaders(w.Header(), resp.Header)
	var body []byte
	if resp.Body != nil {
		body, _ = io.ReadAll(resp.Body)
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

var hopByHop = map[string]bool{
	"Connection":          true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Te":                  true,
	"Trailers":            true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
}

func copyHeaders(dst, src http.Header) {
	for k, vals := range src {
		if hopByHop[http.CanonicalHeaderKey(k)] {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}
