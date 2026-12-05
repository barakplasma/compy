package proxy

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"time"
)

type certFaker struct {
	ca  *x509.Certificate
	key crypto.PrivateKey
}

func newCertFaker(caPath, keyPath string) (*certFaker, error) {
	certs, err := tls.LoadX509KeyPair(caPath, keyPath)
	if err != nil { return nil, err }
	ca, err := x509.ParseCertificate(certs.Certificate[0])
	if err != nil { return nil, err }
	return &certFaker{ca: ca, key: certs.PrivateKey}, nil
}

func (cf *certFaker) FakeCert(original *x509.Certificate) (*tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil { return nil, err }
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil { return nil, err }
	if serial.Sign() == 0 { serial.SetInt64(1) }
	notBefore, notAfter := original.NotBefore, original.NotAfter
	if cf.ca.NotBefore.After(notBefore) { notBefore = cf.ca.NotBefore }
	if cf.ca.NotAfter.Before(notAfter) { notAfter = cf.ca.NotAfter }
	if limit := time.Now().Add(24*time.Hour); limit.Before(notAfter) { notAfter = limit }
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject: original.Subject,
		DNSNames: original.DNSNames,
		IPAddresses: original.IPAddresses,
		NotBefore: notBefore,
		NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, cf.ca, &key.PublicKey, cf.key)
	if err != nil { return nil, err }
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}
