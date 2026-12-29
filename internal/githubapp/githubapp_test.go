package githubapp

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKey(t *testing.T) {
	cfg := Config{ID: 17, Slug: "my-app", KeyFile: filepath.Join(t.TempDir(), "key.pem")}
	if _, err := New(cfg); err == nil {
		t.Fatal("accepted a missing key")
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"RSA PRIVATE KEY": x509.MarshalPKCS1PrivateKey(key), "PRIVATE KEY": pkcs8} {
		if err := os.WriteFile(cfg.KeyFile, pem.EncodeToMemory(&pem.Block{Type: name, Bytes: data}), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := New(cfg); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	link := cfg
	link.KeyFile += ".link"
	if err := os.Symlink(cfg.KeyFile, link.KeyFile); err != nil {
		t.Fatal(err)
	}
	if _, err := New(link); err == nil {
		t.Error("followed key symlink")
	}

	if err := os.Chmod(cfg.KeyFile, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := New(cfg); err == nil || !strings.Contains(err.Error(), "0600") {
		t.Errorf("group-readable key: %v", err)
	}
	if err := os.Chmod(cfg.KeyFile, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.KeyFile, []byte("private-data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(cfg); err == nil || strings.Contains(err.Error(), "private-data") {
		t.Errorf("bad key: %v", err)
	}
}

const installation = `{"id":42,"app_id":17,"app_slug":"my-app","account":{"login":"team"},"permissions":{"contents":"write","pull_requests":"write"}}`
const tokenResponse = `{"token":"secret","expires_at":"2099-01-01T00:00:00Z","permissions":{"metadata":"read","pull_requests":"write"},"repositories":[{"full_name":"team/api"}]}`

func TestInstallationToken(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /app", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":17,"slug":"my-app"}`)
	})
	mux.HandleFunc("GET /repos/team/api/installation", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, installation)
	})
	mux.HandleFunc("POST /app/installations/42/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"permissions":{"pull_requests":"write"},"repositories":["api"]}` {
			t.Errorf("request grants too much or wrong repo: %s", body)
		}
		w.WriteHeader(201)
		io.WriteString(w, tokenResponse)
	})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		parts := strings.Split(token, ".")
		if !ok || len(parts) != 3 {
			t.Error("missing bearer JWT")
			w.WriteHeader(401)
			return
		}
		decode := base64.RawURLEncoding.DecodeString
		header, _ := decode(parts[0])
		payload, _ := decode(parts[1])
		sig, _ := decode(parts[2])
		digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		var claims struct{ Iss, Iat, Exp int64 }
		now := time.Now().Unix()
		if !strings.Contains(string(header), `"alg":"RS256"`) || json.Unmarshal(payload, &claims) != nil ||
			claims.Iss != 17 || claims.Iat > now || claims.Exp <= now || claims.Exp-claims.Iat > 600 ||
			rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], sig) != nil {
			t.Error("invalid App JWT")
		}
		mux.ServeHTTP(w, r)
	}))
	defer s.Close()
	c := &Client{app: Config{ID: 17, Slug: "my-app"}, key: key, url: s.URL}

	if err := c.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	token, err := c.Token(t.Context(), "team/api", map[string]string{"pull_requests": "write"})
	if err != nil || token != "secret" {
		t.Fatalf("installation token: %v", err)
	}
	if _, err := c.Token(t.Context(), "other/api", map[string]string{"pull_requests": "write"}); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("uninstalled repository: %v", err)
	}
}

func TestRejectBadGrant(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, inst, token string }{
		{"another App", strings.Replace(installation, "17", "18", 1), ""},
		{"wrong slug", strings.Replace(installation, "my-app", "other", 1), ""},
		{"other account", strings.Replace(installation, "team", "other", 1), ""},
		{"suspended", strings.Replace(installation, `"id"`, `"suspended_at":"2026-01-01T00:00:00Z","id"`, 1), ""},
		{"read only", strings.ReplaceAll(installation, "write", "read"), ""},
		{"unscoped", installation, `{"token":"secret","expires_at":"2099-01-01T00:00:00Z"}`},
		{"another repo", installation, strings.Replace(tokenResponse, "team/api", "other/api", 1)},
		{"extra permissions", installation, strings.Replace(tokenResponse, "metadata", "contents", 1)},
		{"wrong permissions", installation, strings.Replace(tokenResponse, "write", "read", 1)},
		{"expired", installation, strings.Replace(tokenResponse, "2099", "2001", 1)},
		{"malformed", installation, `{"token":"secret","expires_at":"secret"}`},
		{"forbidden", installation, "secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					io.WriteString(w, tc.inst)
					return
				}
				if tc.token == "" {
					t.Error("tried to mint a token")
				}
				if tc.name == "forbidden" {
					w.WriteHeader(403)
				}
				fmt.Fprint(w, tc.token)
			}))
			defer s.Close()
			c := &Client{app: Config{ID: 17, Slug: "my-app"}, key: key, url: s.URL}

			token, err := c.Token(t.Context(), "team/api", map[string]string{"pull_requests": "write"})
			if token != "" || err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("bad installation or token accepted or leaked: %v", err)
			}
		})
	}
}
