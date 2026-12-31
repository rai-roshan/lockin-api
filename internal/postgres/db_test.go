package postgres

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// authority returns a CA certificate, and a server certificate for host that it signed.
func authority(t *testing.T, host string) (caPEM string, server tls.Certificate) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	must(err)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	must(err)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, DNSNames: []string{host}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	must(err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})), tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestVerifyServer(t *testing.T) {
	trusted, right := authority(t, "localhost")
	other, _ := authority(t, "localhost")

	// connect starts TLS the way PostgreSQL does and reports the client's error.
	connect := func(certificate tls.Certificate, ca string) string {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		go func() {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
			io.ReadFull(conn, make([]byte, 8)) // SSLRequest
			io.WriteString(conn, "S")
			tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{certificate}}).Handshake()
		}()
		config, err := pgxpool.ParseConfig(fmt.Sprintf("postgres://u:p@localhost:%d/d?sslmode=require", listener.Addr().(*net.TCPAddr).Port))
		if err != nil {
			t.Fatal(err)
		}
		if err := VerifyServer(config, ca); err != nil {
			t.Fatal(err)
		}
		db, err := pgxpool.NewWithConfig(context.Background(), config)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return db.Ping(ctx).Error()
	}
	// The test server hangs up after the handshake, so the trusted case fails too, but not on TLS.
	if message := connect(right, trusted); strings.Contains(message, "certificate") {
		t.Errorf("trusted server: %s", message)
	}
	if message := connect(right, other); !strings.Contains(message, "unknown authority") {
		t.Errorf("another CA: %s", message)
	}
	wrongCA, wrong := authority(t, "elsewhere")
	if message := connect(wrong, wrongCA); !strings.Contains(message, "not localhost") {
		t.Errorf("another name: %s", message)
	}

	config, _ := pgxpool.ParseConfig("postgres://localhost/d")
	if VerifyServer(config, "not a certificate") == nil {
		t.Error("accepted a CA without a certificate")
	}
}
