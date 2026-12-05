package proxy

import (
	"context"
	"crypto/tls"
	"time"
	"net"
)

type mitmListener struct {
	c      chan net.Conn
	cf     *certFaker
	config *tls.Config
}

func newMitmListener(cf *certFaker, config *tls.Config) *mitmListener {
	return &mitmListener{
		c:      make(chan net.Conn),
		cf:     cf,
		config: config,
	}
}

func (l *mitmListener) Accept() (net.Conn, error) {
	return <-l.c, nil
}

func (l *mitmListener) Close() error {
	return nil
}

func (l *mitmListener) Addr() net.Addr {
	return nil
}

func (l *mitmListener) prepare(ctx context.Context, host string) (*tls.Certificate, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	dialer := &tls.Dialer{Config: l.config}
	conn, err := dialer.DialContext(ctx, "tcp", host)
	if err != nil { return nil, err }
	defer conn.Close()
	return l.cf.FakeCert(conn.(*tls.Conn).ConnectionState().PeerCertificates[0])
}
