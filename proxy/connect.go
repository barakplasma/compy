package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

const fallbackTTL = 15 * time.Minute
const maxFallbackHosts = 1024

// ConfigureMITM sets policy before the proxy starts. Entries match a host and
// its subdomains (not arbitrary suffixes). Empty entries are ignored.
func (p *Proxy) ConfigureMITM(exclusions string, automaticFallback bool) {
	p.autoFallback = automaticFallback
	p.mitmExclusions = nil
	for _, entry := range strings.Split(exclusions, ",") {
		entry = strings.TrimPrefix(strings.TrimSpace(entry), "*.")
		entry = strings.TrimPrefix(entry, ".")
		if host := normalizeHost(entry); host != "" {
			p.mitmExclusions = append(p.mitmExclusions, host)
		}
	}
}

func normalizeHost(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
}

func (p *Proxy) excluded(host string) bool {
	host = normalizeHost(host)
	for _, pattern := range p.mitmExclusions {
		if host == pattern || strings.HasSuffix(host, "."+pattern) {
			return true
		}
	}
	return false
}

func (p *Proxy) cachedFallback(authority string) bool {
	if !p.autoFallback {
		return false
	}
	p.fallbackMu.Lock()
	defer p.fallbackMu.Unlock()
	until, found := p.fallbackHosts[authority]
	if found && time.Now().Before(until) {
		return true
	}
	delete(p.fallbackHosts, authority)
	return false
}

func (p *Proxy) rememberFallback(authority string) {
	p.fallbackMu.Lock()
	defer p.fallbackMu.Unlock()
	now := time.Now()
	for key, until := range p.fallbackHosts {
		if !now.Before(until) {
			delete(p.fallbackHosts, key)
		}
	}
	if len(p.fallbackHosts) >= maxFallbackHosts {
		var oldest string
		var expiry time.Time
		for key, until := range p.fallbackHosts {
			if oldest == "" || until.Before(expiry) {
				oldest, expiry = key, until
			}
		}
		delete(p.fallbackHosts, oldest)
	}
	p.fallbackHosts[authority] = now.Add(fallbackTTL)
	atomic.AddUint64(&p.fallbackEvents, 1)
}

// A remote certificate alert is evidence of a client rejecting interception.
// EOF, timeouts and generic handshake failures are deliberately not cached.
func certificateRejected(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "remote error: tls:") &&
		(strings.Contains(msg, "bad certificate") ||
		 strings.Contains(msg, "unknown certificate") ||
		 strings.Contains(msg, "unknown certificate authority") ||
		 strings.Contains(msg, "certificate unknown") ||
		 strings.Contains(msg, "unsupported certificate"))
}

func (p *Proxy) handleConnect(w http.ResponseWriter, r *http.Request) error {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil || host == "" || port == "" {
		http.Error(w, "CONNECT requires host:port", http.StatusBadRequest)
		return fmt.Errorf("invalid CONNECT authority")
	}
	authority := net.JoinHostPort(normalizeHost(host), port)
	tunnel := p.ml == nil || p.excluded(host) || p.cachedFallback(authority)
	var cert *tls.Certificate
	if !tunnel {
		cert, err = p.ml.prepare(r.Context(), authority)
		if err != nil {
			if !p.autoFallback {
				http.Error(w, "upstream TLS probe failed", http.StatusBadGateway)
				return err
			}
			// No client TLS bytes have been exchanged yet. The original
			// client can validate the upstream certificate itself.
			tunnel = true
			atomic.AddUint64(&p.fallbackEvents, 1)
		}
	}
	var upstream net.Conn
	if tunnel {
		upstream, err = (&net.Dialer{Timeout: 10 * time.Second}).DialContext(r.Context(), "tcp", authority)
		if err != nil {
			http.Error(w, "upstream connection failed", http.StatusBadGateway)
			return err
		}
	}
	conn, streaming, err := acceptConnect(w, r)
	if err != nil {
		if upstream != nil { upstream.Close() }
		return err
	}
	if tunnel {
		atomic.AddUint64(&p.tunnelConnections, 1)
		relay(conn, upstream)
		return nil
	}
	atomic.AddUint64(&p.mitmConnections, 1)
	secured := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12})
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	timer := time.AfterFunc(15*time.Second, func() { _ = conn.Close() })
	err = secured.HandshakeContext(ctx)
	timer.Stop()
	if err != nil {
		conn.Close()
		if p.autoFallback && certificateRejected(err) {
			p.rememberFallback(authority)
		}
		return err
	}
	// The HTTP server now owns the connection. For HTTP/2, keep the
	// outer CONNECT handler alive until the inner connection closes.
	p.ml.c <- secured
	if streaming {
		<-conn.(*mitmConn).closed
	}
	return nil
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}
func (c *bufferedConn) Read(b []byte) (int, error) { return c.reader.Read(b) }
func (c *bufferedConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok { return cw.CloseWrite() }
	return c.Close()
}

func acceptConnect(w http.ResponseWriter, r *http.Request) (net.Conn, bool, error) {
	if h, ok := w.(http.Hijacker); ok {
		c, rw, err := h.Hijack()
		if err != nil { return nil, false, err }
		if _, err = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err == nil {
			err = rw.Flush()
		}
		if err != nil { c.Close(); return nil, false, err }
		return &bufferedConn{Conn: c, reader: rw.Reader}, false, nil
	}
	fw, ok := w.(FlushWriter)
	if !ok {
		http.Error(w, "CONNECT unsupported", http.StatusNotImplemented)
		return nil, false, fmt.Errorf("CONNECT response cannot flush")
	}
	w.WriteHeader(http.StatusOK)
	fw.Flush()
	return newMitmConn(fw, r.Body, r.RemoteAddr), true, nil
}

func relay(client, upstream net.Conn) {
	defer client.Close()
	defer upstream.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(upstream, client)
		if cw, ok := upstream.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		} else { _ = upstream.Close() }
	}()
	_, _ = io.Copy(client, upstream)
	_ = client.Close()
	_ = upstream.Close()
	<-done
}
