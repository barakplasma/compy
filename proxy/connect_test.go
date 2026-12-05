package proxy

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestExclusions(t *testing.T) {
	p := New("", "")
	p.ConfigureMITM("chatgpt.com, *.openai.com, EXAMPLE.NET.", true)
	for _, host := range []string{"chatgpt.com:443", "api.openai.com", "EXAMPLE.NET.", "a.chatgpt.com"} {
		if !p.excluded(host) { t.Errorf("not excluded: %s", host) }
	}
	for _, host := range []string{"notchatgpt.com", "openai.com.evil.example", "unrelated.com"} {
		if p.excluded(host) { t.Errorf("unexpected exclusion: %s", host) }
	}
}

func TestFallbackCache(t *testing.T) {
	p := New("", "")
	p.rememberFallback("example.com:443")
	if !p.cachedFallback("example.com:443") || p.cachedFallback("example.com:8443") { t.Fatal("incorrect cache lookup") }
	p.fallbackHosts["example.com:443"] = time.Now().Add(-time.Second)
	if p.cachedFallback("example.com:443") { t.Fatal("expired fallback") }
	p.rememberFallback("example.com:443")
	p.ConfigureMITM("", false)
	if p.cachedFallback("example.com:443") { t.Fatal("fallback disabled") }
	if !certificateRejected(fmt.Errorf("remote error: tls: bad certificate")) || certificateRejected(io.EOF) {
		t.Fatal("incorrect classification")
	}
}

func TestConnectWithoutMITM(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "original")
	}))
	defer target.Close()
	p := New("", "")
	server := httptest.NewServer(p)
	defer server.Close()
	proxyURL, _ := url.Parse(server.URL)
	roots := x509.NewCertPool()
	roots.AddCert(target.Certificate())
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL), TLSClientConfig: &tls.Config{RootCAs: roots}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5*time.Second}
	resp, err := client.Get(target.URL)
	if err != nil { t.Fatal(err) }
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || string(b) != "original" { t.Fatalf("body=%q err=%v", b, err) }
	if !resp.TLS.PeerCertificates[0].Equal(target.Certificate()) { t.Fatal("upstream certificate changed") }
	metrics := httptest.NewRecorder()
	p.MetricsHandler().ServeHTTP(metrics, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(metrics.Body.String(), "compy_tunnel_connections_total 1") { t.Fatal(metrics.Body.String()) }
}

func TestConnectAuthentication(t *testing.T) {
	p := New("", "")
	p.SetAuthentication("user", "pass")
	w := httptest.NewRecorder()
	r := httptest.NewRequest("CONNECT", "example.com:443", nil)
	p.ServeHTTP(w, r)
	if w.Code != http.StatusProxyAuthRequired { t.Fatalf("status %d", w.Code) }
}
