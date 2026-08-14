package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

type testCertificateAuthority struct {
	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
}

func newTestCertificateAuthority(t *testing.T, name string) testCertificateAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return testCertificateAuthority{certificate: certificate, key: key}
}

func (ca testCertificateAuthority) issue(t *testing.T, name string, server bool) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	usage := []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		ExtKeyUsage:  usage,
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	if server {
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		template.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.certificate, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}

func writeTestPEM(t *testing.T, directory, name string, contents []byte) string {
	t.Helper()
	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMTLSListenerRequiresTrustedClientCertificate(t *testing.T) {
	directory := t.TempDir()
	serverCA := newTestCertificateAuthority(t, "server-ca")
	clientCA := newTestCertificateAuthority(t, "client-ca")
	untrustedCA := newTestCertificateAuthority(t, "untrusted-ca")
	serverCert, serverKey := serverCA.issue(t, "compy", true)
	clientCert, clientKey := clientCA.issue(t, "pixel", false)
	untrustedCert, untrustedKey := untrustedCA.issue(t, "stranger", false)

	serverCertPath := writeTestPEM(t, directory, "server.crt", serverCert)
	serverKeyPath := writeTestPEM(t, directory, "server.key", serverKey)
	clientCAPath := writeTestPEM(t, directory, "client-ca.crt",
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: clientCA.certificate.Raw}))

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()

	command := exec.Command("go", "run", ".", "-host", address, "-cert", serverCertPath,
		"-key", serverKeyPath, "-client-ca", clientCAPath, "-jpeg=0", "-gif=false", "-png=false")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if command.Process != nil {
			_ = command.Process.Kill()
			_, _ = command.Process.Wait()
		}
	})

	deadline := time.Now().Add(10 * time.Second)
	for {
		connection, dialErr := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if dialErr == nil {
			connection.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Compy did not start: %v", dialErr)
		}
		time.Sleep(50 * time.Millisecond)
	}

	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverCA.certificate.Raw}))
	trusted, err := tls.X509KeyPair(clientCert, clientKey)
	if err != nil {
		t.Fatal(err)
	}
	untrusted, err := tls.X509KeyPair(untrustedCert, untrustedKey)
	if err != nil {
		t.Fatal(err)
	}
	proxyURL := &url.URL{Scheme: "https", Host: address}
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()

	request := func(certificate *tls.Certificate) error {
		config := &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		if certificate != nil {
			config.Certificates = []tls.Certificate{*certificate}
		}
		client := &http.Client{Transport: &http.Transport{
			Proxy:           http.ProxyURL(proxyURL),
			TLSClientConfig: config,
		}}
		response, requestErr := client.Get(target.URL)
		if requestErr == nil {
			response.Body.Close()
			if response.StatusCode != http.StatusNoContent {
				t.Fatalf("unexpected status: %s", response.Status)
			}
		}
		return requestErr
	}

	if err := request(&trusted); err != nil {
		t.Fatalf("trusted client certificate was rejected: %v", err)
	}
	if err := request(nil); err == nil {
		t.Fatal("client without a certificate was accepted")
	}
	if err := request(&untrusted); err == nil {
		t.Fatal("client with an untrusted certificate was accepted")
	}
}
