package proxy

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLocalCA(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ca, err := LoadOrCreateCA()
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(caKeyPath()); info.Mode().Perm() != 0o600 {
		t.Errorf("CA key mode = %v", info.Mode().Perm())
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.Cert)
	for _, name := range []string{"eng-1.camino.local", "main.camino.local", "camino.local"} {
		c, err := ca.CertFor(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: pool}); err != nil {
			t.Errorf("%s does not verify: %v", name, err)
		}
	}
	if _, err := ca.CertFor("example.com"); err == nil {
		t.Error("made a certificate for a non-.local name")
	}
	// Even a certificate the CA signs for another domain must not verify.
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(9), DNSNames: []string{"google.com"},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	forged, _ := x509.ParseCertificate(der)
	if _, err := forged.Verify(x509.VerifyOptions{DNSName: "google.com", Roots: pool}); err == nil {
		t.Error("the CA's name constraint did not stop a google.com certificate")
	}
	// Loading again gives the same CA.
	again, err := LoadOrCreateCA()
	if err != nil || !again.Cert.Equal(ca.Cert) {
		t.Errorf("CA not reused: %v", err)
	}
}

func TestHTTPSProxy(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ca, err := LoadOrCreateCA()
	if err != nil {
		t.Fatal(err)
	}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s", r.Host, r.Header.Get("X-Forwarded-Proto"))
	}))
	defer app.Close()
	port, _ := strconv.Atoi(app.URL[strings.LastIndex(app.URL, ":")+1:])
	rt := NewStaticRouter(map[string]Route{
		"eng-1.myapp.local": {Host: "eng-1.myapp.local", Name: "eng-1", Port: port},
	}, nil)
	srv := httptest.NewUnstartedServer(rt)
	srv.TLS = ca.TLSConfig()
	srv.StartTLS()
	defer srv.Close()

	pool := x509.NewCertPool()
	pool.AddCert(ca.Cert)
	addr := srv.Listener.Addr().String()
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "eng-1.myapp.local"},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}
	resp, err := client.Get("https://eng-1.myapp.local/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "eng-1.myapp.local https" {
		t.Errorf("proxied over https: %q", body)
	}
}
