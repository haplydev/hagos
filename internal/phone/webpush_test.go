package phone

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/store"
	"github.com/haplydev/hagos/internal/testgit"
	"github.com/haplydev/hagos/internal/testshard"
)

// TestMain keeps the tests away from this Mac's state, so a test that
// notifies never pushes to a real phone.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "hagos-phone-test-state-*")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_STATE_HOME", dir)
	store.Fast()
	doneGit := testgit.Fast("")
	code := testshard.RunPart(m)
	closeChrome()
	doneGit()
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestWaitForPushesDeadline(t *testing.T) {
	release := make(chan struct{})
	pushes.Go(func() { <-release })
	finished := WaitForPushes(time.Millisecond)
	close(release)
	if !WaitForPushes(3*time.Second) || finished {
		t.Fatal("expected a timeout followed by completion")
	}
}

// TestWebPushRoundTrip decrypts a message the way the phone's browser does.
func TestWebPushRoundTrip(t *testing.T) {
	ua, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	var s Sub
	s.Endpoint = "https://push.example/x"
	s.Keys.P256dh, s.Keys.Auth = b64(ua.PublicKey().Bytes()), b64(auth)

	msg := []byte(`{"title":"eng-123 needs your input","body":"myapp · claude"}`)
	body, err := encryptWebPush(s, msg)
	if err != nil {
		t.Fatal(err)
	}
	salt, rs, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if rs != 4096 || idlen != 65 {
		t.Fatalf("header: rs %d idlen %d", rs, idlen)
	}
	asKey := body[21 : 21+idlen]
	asPub, err := ecdh.P256().NewPublicKey(asKey)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := ua.ECDH(asPub)
	if err != nil {
		t.Fatal(err)
	}
	cek, nonce, err := webPushKeys(shared, auth, salt, ua.PublicKey().Bytes(), asKey)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, body[21+idlen:], nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := append(append([]byte{}, msg...), 2); string(plain) != string(want) {
		t.Errorf("got %q", plain)
	}
}

// TestWebPushFollowsNoRedirect: an endpoint that answers with a redirect
// must not make this machine send a request to where it points.
func TestWebPushFollowsNoRedirect(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		var reached atomic.Bool
		inner := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Store(true) }))
		endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, inner.URL+"/admin", status)
		}))
		old := webPushClient.Transport
		webPushClient.Transport = endpoint.Client().Transport
		t.Cleanup(func() { webPushClient.Transport = old })

		ua, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		var s Sub
		s.Endpoint = endpoint.URL + "/x"
		s.Keys.P256dh, s.Keys.Auth = b64(ua.PublicKey().Bytes()), b64(make([]byte, 16))

		gone, err := sendWebPush(s, []byte(`{"title":"x"}`), k)
		endpoint.Close()
		inner.Close()

		if reached.Load() {
			t.Errorf("%d: the redirect was followed", status)
		}
		// Not gone: only 404 and 410 remove a subscription.
		if gone || err == nil || !strings.Contains(err.Error(), "answered") {
			t.Errorf("%d: gone %v, err %v; want a failure that keeps the subscription", status, gone, err)
		}
	}
}

// TestWebPushKeysRFC checks the key derivation against RFC 8291 appendix A.
func TestWebPushKeysRFC(t *testing.T) {
	d := func(s string) []byte {
		b, err := unb64(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	cek, nonce, err := webPushKeys(
		d("kyrL1jIIOHEzg3sM2ZWRHDRB62YACZhhSlknJ672kSs"), // shared secret
		d("BTBZMqHH6r4Tts7J_aSIgg"),                      // auth
		d("DGv6ra1nlYgDCS1FRnbzlw"),                      // salt
		d("BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"),
		d("BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8"))
	if err != nil {
		t.Fatal(err)
	}
	if b64(cek) != "oIhVW04MRdy2XN9CiKLxTg" || b64(nonce) != "4h_95klXJ5E_qnoN" {
		t.Errorf("cek %s nonce %s", b64(cek), b64(nonce))
	}
}

func TestVapidJWT(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	k, err := VAPIDKey()
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := VAPIDKey(); !again.Equal(k) {
		t.Error("VAPIDKey made a new key instead of reading the saved one")
	}
	jwt, err := vapidJWT(k, "https://web.push.apple.com", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt %q", jwt)
	}
	raw, _ := unb64(parts[1])
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil || claims["aud"] != "https://web.push.apple.com" || claims["sub"] == "" {
		t.Errorf("claims %s", raw)
	}
	sig, _ := unb64(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(&k.PublicKey, sum[:], r, s) {
		t.Error("the signature does not verify")
	}
	if pub, _ := unb64(VAPIDPublic(k)); len(pub) != 65 || pub[0] != 4 {
		t.Errorf("public key %x", pub)
	}
}

func TestWebSubs(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var a, b Sub
	a.Endpoint, b.Endpoint = "https://push.example/a", "https://push.example/b"
	_, _ = AddSub(a)
	_, _ = AddSub(b)
	_, _ = AddSub(a) // a phone subscribing again replaces its old one
	if subs := LoadSubs(); len(subs) != 2 {
		t.Fatalf("subs = %v", subs)
	}

	// A pause stays when the phone subscribes again, until it is over.
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := PauseSub(a.Endpoint, until); err != nil {
		t.Fatal(err)
	}
	if s, _ := AddSub(a); !s.Paused.Equal(until) {
		t.Errorf("paused = %v after subscribing again", s.Paused)
	}
	_ = PauseSub(a.Endpoint, time.Now().Add(-time.Minute))
	if s, _ := AddSub(a); !s.Paused.IsZero() {
		t.Errorf("paused = %v after the pause is over", s.Paused)
	}
	if PauseSub("https://push.example/c", until) == nil {
		t.Error("paused a phone that is not subscribed")
	}
	RemoveSub(a.Endpoint)
	if subs := LoadSubs(); len(subs) != 1 || subs[0].Endpoint != b.Endpoint {
		t.Errorf("subs = %v", subs)
	}
}
