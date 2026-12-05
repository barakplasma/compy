package proxy

import (
	"crypto/tls"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509/pkix"
	"math/big"
	"net"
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

func TestMITMExclusionAndRetry(t *testing.T) {
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "original")
	}))
	defer target.Close()
	roots := x509.NewCertPool()
	roots.AddCert(target.Certificate())
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil { t.Fatal(err) }
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName:"test MITM"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil { t.Fatal(err) }
	ca, err := x509.ParseCertificate(der)
	if err != nil { t.Fatal(err) }
	for _, mode := range []string{"exclude", "retry", "probe"} {
		t.Run(mode, func(t *testing.T) {
			p := New("", "")
			p.ml = newMitmListener(&certFaker{ca: ca, key: key}, &tls.Config{RootCAs: roots})
			if mode == "exclude" { p.ConfigureMITM("127.0.0.1",true) }
			if mode == "probe" { p.ml.config = &tls.Config{RootCAs:x509.NewCertPool()} }
			server := httptest.NewServer(p)
			defer server.Close()
			proxyURL, _ := url.Parse(server.URL)
			transport := &http.Transport{Proxy:http.ProxyURL(proxyURL), TLSClientConfig:&tls.Config{RootCAs:roots}}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport:transport, Timeout:5*time.Second}
			if mode == "retry" {
				if resp, err := client.Get(target.URL); err == nil {
					resp.Body.Close()
					t.Fatal("untrusted MITM certificate accepted")
				}
				authority := target.Listener.Addr().String()
				deadline := time.Now().Add(time.Second)
				for !p.cachedFallback(authority) && time.Now().Before(deadline) { time.Sleep(10*time.Millisecond) }
				if !p.cachedFallback(authority) { t.Fatal("client rejection was not cached") }
			}
			resp, err := client.Get(target.URL)
			if err != nil { t.Fatal(err) }
			defer resp.Body.Close()
			if !resp.TLS.PeerCertificates[0].Equal(target.Certificate()) { t.Fatal("origin certificate not preserved") }
			b, err := io.ReadAll(resp.Body)
			if err != nil || string(b) != "original" { t.Fatalf("body=%q err=%v",b,err) }
		})
	}
}

func TestHTTP2ConnectTunnel(t *testing.T) {
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil { t.Fatal(err) }
	defer target.Close()
	go func() {
		c, err := target.Accept()
		if err != nil { return }
		defer c.Close()
		_, _ = io.Copy(c,c)
	}()
	p := New("", "")
	server := httptest.NewUnstartedServer(p)
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	client.Timeout = 5*time.Second
	reader, writer := io.Pipe()
	defer writer.Close()
	req, err := http.NewRequest("CONNECT", server.URL, reader)
	if err != nil { t.Fatal(err) }
	req.Host = target.Addr().String()
	resp, err := client.Do(req)
	if err != nil { t.Fatal(err) }
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.ProtoMajor != 2 { t.Fatalf("status=%s protocol=%s",resp.Status,resp.Proto) }
	if _, err := writer.Write([]byte("hello")); err != nil { t.Fatal(err) }
	b := make([]byte,5)
	if _,err := io.ReadFull(resp.Body,b); err != nil || string(b)!="hello" { t.Fatalf("echo=%q err=%v",b,err) }
	writer.Close()
}
