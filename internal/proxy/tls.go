package proxy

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

	"github.com/haplydev/hagos/internal/config"
)

// HTTPS for the local names. Hagos keeps its own certificate authority
// in ~/.local/state/hagos/ca, made the first time it is needed. It is
// name-constrained to .local: browsers reject anything it signs for another
// domain, so trusting it (hagos watch --trust) cannot be abused for real
// sites even if the key leaked. Leaf certificates are made in memory per repo
// (*.camino.local + camino.local) the first time a name is asked for.

func caDir() string        { return filepath.Join(config.StateDir(), "ca") }
func caCertPath() string   { return filepath.Join(caDir(), "ca.pem") }
func caKeyPath() string    { return filepath.Join(caDir(), "ca-key.pem") }
func caCommonName() string { return "Hagos local CA (" + whoAmI() + ")" }

// oldCACommonName is the CA's name from before the rename (agentctl). A CA
// made then keeps that name, so untrust removes both.
func oldCACommonName() string { return "agentctl local CA (" + whoAmI() + ")" }

func whoAmI() string {
	name := os.Getenv("USER")
	if u, err := user.Current(); err == nil {
		name = u.Username
	}
	host, _ := os.Hostname()
	return name + "@" + strings.TrimSuffix(host, ".local")
}

// LocalCA signs short-lived .local leaf certificates for the HTTPS reverse proxy.
type LocalCA struct {
	Cert *x509.Certificate
	key  *ecdsa.PrivateKey
	der  []byte

	mu    sync.Mutex
	leafs map[string]*tls.Certificate // by repo label
}

// LoadOrCreateCA reads the CA, making it first when there is none.
func LoadOrCreateCA() (*LocalCA, error) {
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
		return nil, errors.New("the CA files in " + config.Tilde(caDir()) + " are damaged; remove the folder to make a new CA")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, err
	}
	key, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return nil, err
	}
	return &LocalCA{Cert: cert, key: key, der: cb.Bytes, leafs: map[string]*tls.Certificate{}}, nil
}

func createCA() error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: caCommonName(), Organization: []string{"Hagos"}},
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

// maxLeafs bounds the certificates kept in memory, one per repo.
const maxLeafs = 64

// repoLabel is the repo part of a local name: camino for
// eng-1.camino.local and camino.local.
func repoLabel(name string) (string, error) {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if !strings.HasSuffix(name, ".local") {
		return "", fmt.Errorf("Hagos only serves .local names, not %q", name)
	}
	labels := strings.Split(strings.TrimSuffix(name, ".local"), ".")
	return labels[len(labels)-1], nil
}

// CertFor returns the certificate for a name like eng-1.camino.local: one
// certificate per repo covering *.camino.local and camino.local.
func (ca *LocalCA) CertFor(name string) (*tls.Certificate, error) {
	repo, err := repoLabel(name)
	if err != nil {
		return nil, err
	}
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if c, ok := ca.leafs[repo]; ok && time.Now().Before(c.Leaf.NotAfter.Add(-24*time.Hour)) {
		return c, nil
	}
	if len(ca.leafs) >= maxLeafs {
		ca.dropOldest()
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: repo + ".local", Organization: []string{"Hagos"}},
		DNSNames:     []string{repo + ".local", "*." + repo + ".local"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(0, 0, 397), // within browsers' 398-day limit
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Cert, &key.PublicKey, ca.key)
	if err != nil {
		return nil, err
	}
	leaf, _ := x509.ParseCertificate(der)
	c := &tls.Certificate{Certificate: [][]byte{der, ca.der}, PrivateKey: key, Leaf: leaf}
	ca.leafs[repo] = c
	return c, nil
}

// dropOldest forgets the oldest certificate. ca.mu is held.
func (ca *LocalCA) dropOldest() {
	oldest := ""
	for repo, c := range ca.leafs {
		if oldest == "" || c.Leaf.NotBefore.Before(ca.leafs[oldest].Leaf.NotBefore) {
			oldest = repo
		}
	}
	delete(ca.leafs, oldest)
}

// TLSConfig returns a tls.Config serving dynamically signed .local
// certificates for the names known (nil: every .local name).
func (ca *LocalCA) TLSConfig(known func(name string) bool) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if known != nil && !known(hello.ServerName) {
				return nil, fmt.Errorf("no app called %q", hello.ServerName)
			}
			return ca.CertFor(hello.ServerName)
		},
	}
}

// CABundlePath returns the path to the combined system roots + local CA PEM bundle.
func CABundlePath() string { return filepath.Join(caDir(), "bundle.pem") }

// WriteCABundle writes macOS's root certificates plus Hagos' CA to one
// file, for tools that do not read the keychain and whose setting replaces
// their list instead of adding to it (Python's requests/HTTPie, OpenSSL).
func WriteCABundle() error {
	roots, err := exec.Command("security", "find-certificate", "-a", "-p",
		"/System/Library/Keychains/SystemRootCertificates.keychain").Output()
	if err != nil || len(roots) == 0 {
		return fmt.Errorf("could not read the macOS root certificates: %v", err)
	}
	ca, err := os.ReadFile(caCertPath())
	if err != nil {
		return err
	}
	return os.WriteFile(CABundlePath(), append(append(roots, '\n'), ca...), 0o644)
}

// EnsureCABundle updates the CA bundle and returns its path.
func EnsureCABundle() (string, error) {
	if err := WriteCABundle(); err != nil {
		return "", err
	}
	return CABundlePath(), nil
}

// ShellTrustLines are the exports that make command line tools trust the CA.
func ShellTrustLines() string {
	return fmt.Sprintf(`export NODE_EXTRA_CA_CERTS=%s  # Node adds this CA to its own list
export REQUESTS_CA_BUNDLE=%s    # Python requests, HTTPie
export SSL_CERT_FILE=%s         # OpenSSL-based tools, Python's ssl`,
		config.Tilde(caCertPath()), config.Tilde(CABundlePath()), config.Tilde(CABundlePath()))
}

// TrustCA adds the CA to the login keychain as trusted for TLS. macOS asks
// for your password.
func TrustCA() error {
	if _, err := LoadOrCreateCA(); err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	keychain := filepath.Join(home, "Library", "Keychains", "login.keychain-db")
	fmt.Println("Adding Hagos' local CA to your login keychain. macOS asks for your password.")
	cmd := exec.Command("security", "add-trusted-cert", "-r", "trustRoot", "-p", "ssl", "-k", keychain, caCertPath())
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("could not trust the CA: %w", err)
	}
	fmt.Println("Trusted. Safari and Chrome now accept https://<name>.<repo>.local.")
	if n := firefoxUseKeychain(true); n > 0 {
		fmt.Printf("Firefox (%d profile(s)) now trusts what the macOS keychain trusts. Restart Firefox.\n", n)
	}
	if err := WriteCABundle(); err == nil {
		fmt.Printf("\nmacOS curl already uses the keychain. For Node, Python (requests, HTTPie) and OpenSSL tools, add to your shell profile:\n\n%s\n", ShellTrustLines())
	}
	return nil
}

const firefoxPref = `user_pref("security.enterprise_roots.enabled", true); // added by Hagos: trust the macOS keychain`

// oldFirefoxPref is firefoxPref as written before the rename (agentctl).
const oldFirefoxPref = `user_pref("security.enterprise_roots.enabled", true); // added by agentctl: trust the macOS keychain`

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

func firefoxUseKeychain(on bool) int {
	n := 0
	for _, dir := range firefoxProfiles() {
		path := filepath.Join(dir, "user.js")
		data, _ := os.ReadFile(path)
		text := string(data)
		has := strings.Contains(text, firefoxPref) || strings.Contains(text, oldFirefoxPref)
		switch {
		case on && !has:
			if text != "" && !strings.HasSuffix(text, "\n") {
				text += "\n"
			}
			if os.WriteFile(path, []byte(text+firefoxPref+"\n"), 0o644) == nil {
				n++
			}
		case !on && has:
			if os.WriteFile(path, []byte(strings.NewReplacer(firefoxPref+"\n", "", oldFirefoxPref+"\n", "").Replace(text)), 0o644) == nil {
				n++
			}
		case on && has:
			n++
		}
	}
	return n
}

// FirefoxMissingKeychain lists Firefox profiles that do not trust the keychain.
func FirefoxMissingKeychain() []string {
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

// UntrustCA removes Hagos' local CA from the macOS login keychain.
func UntrustCA() error {
	cmd := exec.Command("security", "remove-trusted-cert", caCertPath())
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	_ = cmd.Run()
	_ = exec.Command("security", "delete-certificate", "-c", caCommonName()).Run()
	_ = exec.Command("security", "delete-certificate", "-c", oldCACommonName()).Run()
	firefoxUseKeychain(false)
	fmt.Println("Removed Hagos' local CA from your keychain. The CA files stay in", config.Tilde(caDir()))
	return nil
}

// CATrusted tells whether macOS trusts a certificate the CA makes.
func CATrusted() bool {
	ca, err := LoadOrCreateCA()
	if err != nil {
		return false
	}
	c, err := ca.CertFor("hagos-check.local")
	if err != nil {
		return false
	}
	f, err := os.CreateTemp("", "hagos-leaf-*.pem")
	if err != nil {
		return false
	}
	defer os.Remove(f.Name())
	_ = pem.Encode(f, &pem.Block{Type: "CERTIFICATE", Bytes: c.Certificate[0]})
	f.Close()
	return exec.Command("security", "verify-cert", "-c", f.Name(), "-p", "ssl", "-s", "x.hagos-check.local", "-q").Run() == nil
}
