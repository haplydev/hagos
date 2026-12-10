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
	"maps"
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
	srv.TLS = rt.TLSConfig(ca)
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

func TestCertsOnlyForKnownNames(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ca, err := LoadOrCreateCA()
	if err != nil {
		t.Fatal(err)
	}
	rt := NewStaticRouter(map[string]Route{
		"eng-1.myapp.local": {Host: "eng-1.myapp.local", Name: "eng-1", Port: 1},
		"myapp.local":       {Host: "myapp.local", Repo: "myapp", Index: true},
	}, nil)
	get := rt.TLSConfig(ca).GetCertificate
	for _, name := range []string{"eng-1.myapp.local", "other.myapp.local", "MYAPP.local."} {
		if _, err := get(&tls.ClientHelloInfo{ServerName: name}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(ca.leafs) != 1 {
		t.Fatalf("leafs = %d, want 1", len(ca.leafs))
	}
	for _, name := range []string{"x.unknown.local", "unknown.local", "", "example.com"} {
		if _, err := get(&tls.ClientHelloInfo{ServerName: name}); err == nil {
			t.Errorf("made a certificate for %q", name)
		}
	}
	if len(ca.leafs) != 1 {
		t.Errorf("refused names changed the cache: %d leafs", len(ca.leafs))
	}
}

func TestCertCacheBounded(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ca, err := LoadOrCreateCA()
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxLeafs + 10 {
		if _, err := ca.CertFor(fmt.Sprintf("x.repo%d.local", i)); err != nil {
			t.Fatal(err)
		}
	}
	if len(ca.leafs) > maxLeafs {
		t.Errorf("leafs = %d, more than %d", len(ca.leafs), maxLeafs)
	}
	// The oldest go, also when all were made in one second (a
	// certificate's times have no finer grain).
	for i := range maxLeafs + 10 {
		if _, ok := ca.leafs[fmt.Sprintf("repo%d", i)]; ok != (i >= 10) {
			t.Errorf("repo%d kept = %v, want %v", i, ok, i >= 10)
		}
	}
	// A certificate that is renewed replaces itself, not another one.
	before := maps.Clone(ca.leafs)
	renew := fmt.Sprintf("repo%d", maxLeafs)
	ca.leafs[renew].Leaf.NotAfter = time.Now()
	if _, err := ca.CertFor("x." + renew + ".local"); err != nil {
		t.Fatal(err)
	}
	for repo := range before {
		if _, ok := ca.leafs[repo]; !ok {
			t.Errorf("renewing %s dropped %s", renew, repo)
		}
	}
	if ca.leafs[renew] == before[renew] {
		t.Error("not renewed")
	}
}

// remoteConn is a connection that seems to come from another machine.
type remoteConn struct {
	net.Conn
	addr net.Addr
}

func (c remoteConn) RemoteAddr() net.Addr { return c.addr }

type fakeListener struct {
	net.Listener
	conns chan net.Conn
}

func (l fakeListener) Accept() (net.Conn, error) {
	c, ok := <-l.conns
	if !ok {
		return nil, net.ErrClosed
	}
	return c, nil
}

func TestLocalOnlyDropsOtherMachines(t *testing.T) {
	remote, remotePeer := net.Pipe()
	local, localPeer := net.Pipe()
	defer remotePeer.Close()
	defer localPeer.Close()
	conns := make(chan net.Conn, 2)
	conns <- remoteConn{remote, &net.TCPAddr{IP: net.ParseIP("100.64.0.7"), Port: 5000}}
	conns <- remoteConn{local, &net.TCPAddr{IP: net.ParseIP("::1"), Port: 5001}}
	close(conns)
	l := localOnly{fakeListener{conns: conns}}
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if c.RemoteAddr().String() != "[::1]:5001" {
		t.Errorf("accepted %s", c.RemoteAddr())
	}
	// The other machine's connection was closed, not served.
	if _, err := remotePeer.Write([]byte("x")); err == nil {
		t.Error("the connection from another machine is still open")
	}
	if _, err := l.Accept(); err == nil {
		t.Error("Accept after the end did not fail")
	}
}
