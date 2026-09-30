package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// HTTPS for the local names. agentctl keeps its own certificate authority
// in ~/.local/state/agentctl/ca, made the first time it is needed. It is
// name-constrained to .local: browsers reject anything it signs for another
// domain, so trusting it (agentctl watch --trust) cannot be abused for real
// sites even if the key leaked. Leaf certificates are made in memory per repo
// (*.camino.local + camino.local) the first time a name is asked for.

func caDir() string        { return filepath.Join(stateDir(), "ca") }
func caCertPath() string   { return filepath.Join(caDir(), "ca.pem") }
func caKeyPath() string    { return filepath.Join(caDir(), "ca-key.pem") }
func caCommonName() string { return "agentctl local CA (" + whoAmI() + ")" }

func whoAmI() string {
	name := os.Getenv("USER")
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	host, _ := os.Hostname()
	return name + "@" + strings.TrimSuffix(host, ".local")
}

type localCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	der  []byte

	mu    sync.Mutex
	leafs map[string]*tls.Certificate // by repo label
}

// loadOrCreateCA reads the CA, making it first when there is none.
func loadOrCreateCA() (*localCA, error) {
	certPEM, err1 := os.ReadFile(caCertPath())
	keyPEM, err2 := os.ReadFile(caKeyPath())
	if err1 != nil || err2 != nil {
		if err := createCA(); err != nil {
			return nil, err
		}
		if certPEM, err1 = os.ReadFile(caCertPath()); err1 != nil {
			return nil, err1
		}
		if keyPEM, err2 = os.ReadFile(caKeyPath()); err2 != nil {
			return nil, err2
		}
	}
	cb, _ := pem.Decode(certPEM)
	kb, _ := pem.Decode(keyPEM)
	if cb == nil || kb == nil {
		return nil, errors.New("the CA files in " + tilde(caDir()) + " are damaged; remove the folder to make a new CA")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, err
	}
	key, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return nil, err
	}
	return &localCA{cert: cert, key: key, der: cb.Bytes, leafs: map[string]*tls.Certificate{}}, nil
}

func createCA() error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: caCommonName(), Organization: []string{"agentctl"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
		// Only .local names; a certificate for anything else fails to verify.
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         []string{"local"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(caDir(), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(caKeyPath(), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return err
	}
	return os.WriteFile(caCertPath(), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
}

// certFor returns the certificate for a name like eng-1.camino.local: one
// certificate per repo covering *.camino.local and camino.local.
func (ca *localCA) certFor(name string) (*tls.Certificate, error) {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if !strings.HasSuffix(name, ".local") {
		return nil, fmt.Errorf("agentctl only serves .local names, not %q", name)
	}
	labels := strings.Split(strings.TrimSuffix(name, ".local"), ".")
	repo := labels[len(labels)-1]
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if c, ok := ca.leafs[repo]; ok && time.Now().Before(c.Leaf.NotAfter.Add(-24*time.Hour)) {
		return c, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: repo + ".local", Organization: []string{"agentctl"}},
		DNSNames:     []string{repo + ".local", "*." + repo + ".local"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(0, 0, 397), // within browsers' 398-day limit
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return nil, err
	}
	leaf, _ := x509.ParseCertificate(der)
	c := &tls.Certificate{Certificate: [][]byte{der, ca.der}, PrivateKey: key, Leaf: leaf}
	ca.leafs[repo] = c
	return c, nil
}

func (ca *localCA) tlsConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			return ca.certFor(hello.ServerName)
		},
	}
}

func caBundlePath() string { return filepath.Join(caDir(), "bundle.pem") }

// writeCABundle writes macOS's root certificates plus agentctl's CA to one
// file, for tools that do not read the keychain and whose setting replaces
// their list instead of adding to it (Python's requests/HTTPie, OpenSSL).
func writeCABundle() error {
	roots, err := exec.Command("security", "find-certificate", "-a", "-p",
		"/System/Library/Keychains/SystemRootCertificates.keychain").Output()
	if err != nil || len(roots) == 0 {
		return fmt.Errorf("could not read the macOS root certificates: %v", err)
	}
	ca, err := os.ReadFile(caCertPath())
	if err != nil {
		return err
	}
	return os.WriteFile(caBundlePath(), append(append(roots, '\n'), ca...), 0o644)
}

// shellTrustLines are the exports that make command line tools trust the CA.
func shellTrustLines() string {
	return fmt.Sprintf(`export NODE_EXTRA_CA_CERTS=%s  # Node adds this CA to its own list
export REQUESTS_CA_BUNDLE=%s    # Python requests, HTTPie
export SSL_CERT_FILE=%s         # OpenSSL-based tools, Python's ssl`,
		tilde(caCertPath()), tilde(caBundlePath()), tilde(caBundlePath()))
}

// trustCA adds the CA to the login keychain as trusted for TLS. macOS asks
// for your password.
func trustCA() error {
	if _, err := loadOrCreateCA(); err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	keychain := filepath.Join(home, "Library", "Keychains", "login.keychain-db")
	fmt.Println("Adding agentctl's local CA to your login keychain. macOS asks for your password.")
	cmd := exec.Command("security", "add-trusted-cert", "-r", "trustRoot", "-p", "ssl", "-k", keychain, caCertPath())
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("could not trust the CA: %w", err)
	}
	fmt.Println("Trusted. Safari and Chrome now accept https://<name>.<repo>.local.")
	if n := firefoxUseKeychain(true); n > 0 {
		fmt.Printf("Firefox (%d profile(s)) now trusts what the macOS keychain trusts. Restart Firefox.\n", n)
	}
	if err := writeCABundle(); err == nil {
		fmt.Printf("\nmacOS curl already uses the keychain. For Node, Python (requests, HTTPie) and OpenSSL tools, add to your shell profile:\n\n%s\n", shellTrustLines())
	}
	return nil
}

const firefoxPref = `user_pref("security.enterprise_roots.enabled", true); // added by agentctl: trust the macOS keychain`

func firefoxProfiles() []string {
	home, _ := os.UserHomeDir()
	dirs, _ := filepath.Glob(filepath.Join(home, "Library", "Application Support", "Firefox", "Profiles", "*"))
	var out []string
	for _, d := range dirs {
		if info, err := os.Stat(d); err == nil && info.IsDir() {
			out = append(out, d)
		}
	}
	return out
}

// firefoxUseKeychain makes Firefox trust the macOS keychain's certificate
// authorities (on) or takes agentctl's setting out again (off), via each
// profile's user.js. Firefox has its own store otherwise.
func firefoxUseKeychain(on bool) int {
	n := 0
	for _, dir := range firefoxProfiles() {
		path := filepath.Join(dir, "user.js")
		data, _ := os.ReadFile(path)
		text := string(data)
		has := strings.Contains(text, firefoxPref)
		switch {
		case on && !has:
			if text != "" && !strings.HasSuffix(text, "\n") {
				text += "\n"
			}
			if os.WriteFile(path, []byte(text+firefoxPref+"\n"), 0o644) == nil {
				n++
			}
		case !on && has:
			if os.WriteFile(path, []byte(strings.ReplaceAll(text, firefoxPref+"\n", "")), 0o644) == nil {
				n++
			}
		case on && has:
			n++
		}
	}
	return n
}

// firefoxMissingKeychain lists Firefox profiles that do not trust the keychain.
func firefoxMissingKeychain() []string {
	var missing []string
	for _, dir := range firefoxProfiles() {
		user, _ := os.ReadFile(filepath.Join(dir, "user.js"))
		prefs, _ := os.ReadFile(filepath.Join(dir, "prefs.js"))
		if !strings.Contains(string(user)+string(prefs), `"security.enterprise_roots.enabled", true`) {
			missing = append(missing, filepath.Base(dir))
		}
	}
	return missing
}

func untrustCA() error {
	cmd := exec.Command("security", "remove-trusted-cert", caCertPath())
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	_ = cmd.Run()
	_ = exec.Command("security", "delete-certificate", "-c", caCommonName()).Run()
	firefoxUseKeychain(false)
	fmt.Println("Removed agentctl's local CA from your keychain. The CA files stay in", tilde(caDir()))
	return nil
}

// caTrusted tells whether macOS trusts a certificate the CA makes.
func caTrusted() bool {
	ca, err := loadOrCreateCA()
	if err != nil {
		return false
	}
	c, err := ca.certFor("agentctl-check.local")
	if err != nil {
		return false
	}
	f, err := os.CreateTemp("", "agentctl-leaf-*.pem")
	if err != nil {
		return false
	}
	defer os.Remove(f.Name())
	_ = pem.Encode(f, &pem.Block{Type: "CERTIFICATE", Bytes: c.Certificate[0]})
	f.Close()
	return exec.Command("security", "verify-cert", "-c", f.Name(), "-p", "ssl", "-s", "x.agentctl-check.local", "-q").Run() == nil
}
