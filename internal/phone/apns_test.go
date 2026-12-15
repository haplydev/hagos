package phone

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func apnsSetup(t *testing.T) (APNSConfig, registration) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	c := APNSConfig{Env: "sandbox", BundleID: "dev.hagos.ios", KeyID: "AA11111111", TeamID: "B222222222", PEM: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw}))}
	if err := InstallAPNS(c); err != nil {
		t.Fatal(err)
	}
	return c, registration{
		ID: "01234567-89ab-4cde-8123-456789abcdef", Revision: 1, Env: c.Env, BundleID: c.BundleID,
		Token: "12abcd34", Key: b64(make([]byte, 32)), Events: []string{"blocked", "review"},
	}
}

func TestAPNSCredentials(t *testing.T) {
	c, _ := apnsSetup(t)
	p, err := apnsProvider(c.Env)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*APNSConfig){
		func(c *APNSConfig) { c.PEM = "broken" },
		func(c *APNSConfig) { c.Env = "../../config" },
		func(c *APNSConfig) { c.TeamID = "invalid" },
		func(c *APNSConfig) { c.KeyID = "bad" },
		func(c *APNSConfig) { c.BundleID = "bad\nid" },
	} {
		bad := c
		change(&bad)
		if InstallAPNS(bad) == nil {
			t.Fatal("installed broken keys")
		}
		if got, err := readAPNSConfig(c.Env); err != nil || got != c {
			t.Fatal("damaged previous credentials")
		}
	}
	c.KeyID = "CC33333333"
	if err := InstallAPNS(c); err != nil {
		t.Fatal(err)
	}
	next, err := apnsProvider(c.Env)
	if err != nil || next == p || next.cfg != c {
		t.Fatal("provider did not rotate")
	}
	path, _ := apnsPath(c.Env)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if len(APNSTopics(nil)) != 0 {
		t.Error("offered an insecure key")
	}
	for range 2 {
		if err := DisableAPNS(c.Env); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := apnsProvider(c.Env); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("provider still active")
	}
}

func TestAPNSRegistration(t *testing.T) {
	_, r := apnsSetup(t)
	rm := New(Deps{})
	rm.owner, rm.ownerAt = "me", time.Now()
	key, err := MakePathKey()
	if err != nil {
		t.Fatal(err)
	}
	h := rm.Handler()
	path := "/" + key + "/api/push/apns"
	post := func(handler http.Handler, url, login, ct, origin string, data []byte) int {
		req := httptest.NewRequest(http.MethodPost, url, bytes.NewReader(data))
		req.Host, req.RemoteAddr = "hub.tail.ts.net:8400", "127.0.0.1:5000"
		req.Header.Set("Tailscale-User-Login", login)
		req.Header.Set("Content-Type", ct)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	send := func(data []byte) int { return post(h, path, "me", "application/json", "", data) }
	register := func(r registration, want int) {
		t.Helper()
		data, _ := json.Marshal(r)
		if got := send(data); got != want {
			t.Fatalf("register: got %d want %d", got, want)
		}
	}
	for _, route := range []string{"/api/push/apns", "/api/push/apns/remove"} {
		for _, header := range []struct{ name, value string }{
			{"Sec-Fetch-Site", "same-origin"}, {"Sec-Fetch-Site", ""}, {"Origin", ""},
		} {
			req := httptest.NewRequest(http.MethodPost, "/"+key+route, nil)
			req.Host, req.RemoteAddr = "hub.tail.ts.net:8400", "127.0.0.1:5000"
			req.Header.Set("Tailscale-User-Login", "me")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(header.name, header.value)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("browser POST to %s with %s=%q: got %d", route, header.name, header.value, rec.Code)
			}
		}
	}
	r.Paused = time.Now().Add(time.Hour).UTC()
	data, _ := json.Marshal(r)
	if post(rm.Mux(), "/api/push/apns", "me", "application/json", "", data) == 200 ||
		post(h, "/api/push/apns", "me", "application/json", "", data) != 403 ||
		post(h, path, "other", "application/json", "", data) != 403 ||
		post(h, path, "me", "text/plain", "", data) != 415 ||
		post(h, path, "me", "application/json", "https://hub.tail.ts.net:8400", data) != 403 {
		t.Fatal("registration bypassed phone-only restrictions")
	}
	if send(append(data, []byte("{}")...)) != 400 || send(append(bytes.Repeat([]byte(" "), 9000), data...)) != 400 {
		t.Fatal("invalid body accepted")
	}
	for _, edit := range []func(*registration){
		func(r *registration) { r.ID = "bad" }, func(r *registration) { r.Key = "AA" }, func(r *registration) { r.Token = "../bad" },
		func(r *registration) { r.Revision = 0 }, func(r *registration) { r.Events = nil }, func(r *registration) { r.Events = []string{"new"} },
		func(r *registration) { r.Events = []string{"blocked", "blocked"} },
	} {
		bad := r
		edit(&bad)
		register(bad, 400)
	}
	bad := r
	bad.Env = "production"
	register(bad, 422)
	register(r, 200)
	register(r, 200)
	r.Token = "aabb"
	register(r, 409)
	r.Revision++
	register(r, 200)
	if send(data) != 409 {
		t.Error("accepted stale revision")
	}
	all, err := loadDevices()
	if err != nil {
		t.Fatal(err)
	}
	d := all[r.ID]
	if d.Token != "aabb" || !d.Paused.Equal(r.Paused) || d.accepts("blocked", time.Now()) || !d.accepts("review", r.Paused) || d.accepts("done", r.Paused) {
		t.Fatal("bad pause or filter after rotation")
	}
	r.Revision++
	r.Paused = time.Time{}
	register(r, 200)
	old := r
	r.ID = "11234567-89ab-4cde-8123-456789abcdef"
	register(r, 200)
	register(old, 409)
	remove := func(id string) {
		data, _ := json.Marshal(map[string]string{"id": id})
		if post(h, path+"/remove", "me", "application/json", "", data) != 200 {
			t.Fatal("remove failed")
		}
	}
	remove(r.ID)
	remove(r.ID)
	register(r, 409)
	r.ID = "21234567-89ab-4cde-8123-456789abcdef"
	remove(r.ID)
	register(r, 409)
	file, _ := os.ReadFile(devicesPath())
	if bytes.Contains(file, []byte(r.Token)) || bytes.Contains(file, []byte(r.Key)) {
		t.Error("retired credentials on disk")
	}
	if info, err := os.Stat(devicesPath()); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("insecure state")
	}
}

func TestAPNSConcurrentWrites(t *testing.T) {
	_, base := apnsSetup(t)
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			r := base
			r.ID = fmt.Sprintf("%08x-89ab-4cde-8123-456789abcdef", i)
			r.Token = fmt.Sprintf("%02x", i)
			if err := editDevices(func(all devices) error { return all.register(r, time.Now()) }); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if all, err := loadDevices(); err != nil || len(all) != 12 {
		t.Fatalf("lost registration: %d %v", len(all), err)
	}
	if err := os.WriteFile(devicesPath(), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if editDevices(func(devices) error { return nil }) == nil {
		t.Fatal("overwrote corrupt file")
	}
	if raw, _ := os.ReadFile(devicesPath()); string(raw) != "broken" {
		t.Fatal("lost corrupt file")
	}
}

func openNotice(t *testing.T, raw []byte, d device) notice {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || len(obj) != 4 || obj["v"] != float64(1) || obj["h"] != d.ID {
		t.Fatal("wrong envelope")
	}
	aps := obj["aps"].(map[string]any)
	if aps["mutable-content"] != float64(1) || aps["thread-id"] != d.ID {
		t.Fatal("missing extension fields")
	}
	key, _ := unb64(d.Key)
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	b, err := unb64(obj["e"].(string))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := gcm.Open(nil, b[:12], b[12:], []byte("hagos:1:"+d.ID))
	if err != nil {
		t.Fatal(err)
	}
	var msg notice
	if err := json.Unmarshal(plain, &msg); err != nil {
		t.Fatal(err)
	}
	return msg
}

func TestAPNSEnvelope(t *testing.T) {
	_, r := apnsSetup(t)
	d := device{registration: r}
	msg := notice{"Privat 🔔", strings.Repeat("ø&🦉", 3000), "#a/w1%3Ap3%40work"}
	raw, err := envelope(d, msg)
	if err != nil || len(raw) > 4096 || bytes.Contains(raw, []byte("Privat")) || bytes.Contains(raw, []byte("work")) || bytes.Contains(raw, []byte(r.Token)) {
		t.Fatal("leaked or oversized payload")
	}
	got := openNotice(t, raw, d)
	if got.Title != msg.Title || got.Path != msg.Path || !utf8.ValidString(got.Body) || !strings.HasSuffix(got.Body, "…") {
		t.Fatal("bad truncation")
	}
	msg.Path = strings.Repeat("x", 1600)
	raw, _ = envelope(d, msg)
	if openNotice(t, raw, d).Path != "" {
		t.Fatal("partial path")
	}
	// A real Go envelope, also opened by CryptoKit in the Swift test.
	fixture, err := os.ReadFile("../../ios/HagosTests/push.json")
	if err != nil {
		t.Fatal(err)
	}
	if got := openNotice(t, fixture, d); got != (notice{"Privat 🔔", "Ready", "#a/w1%3Ap3%40work"}) {
		t.Fatal("incompatible envelope")
	}
}

func TestAPNSHTTP2(t *testing.T) {
	c, r := apnsSetup(t)
	for _, env := range []string{"sandbox", "production"} {
		c.Env, r.Env = env, env
		if err := InstallAPNS(c); err != nil {
			t.Fatal(err)
		}
		p, err := apnsProvider(env)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		token, _, err := p.bearer(now)
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.Split(token, ".")
		sig, _ := unb64(parts[2])
		sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if len(sig) != 64 || !ecdsa.Verify(&p.key.PublicKey, sum[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
			t.Fatal("bad JWT signature")
		}
		if retry, _, _ := p.bearer(now.Add(time.Minute)); retry != token {
			t.Fatal("JWT not reused")
		}
		if next, _, _ := p.bearer(now.Add(31 * time.Minute)); next == token {
			t.Fatal("JWT not refreshed")
		}
		d := device{registration: r, Updated: now}
		if err := editDevices(func(all devices) error { all.known[r.ID] = &d; return nil }); err != nil {
			t.Fatal(err)
		}
		checkAPNSResponses(t, p, d, now)
	}
}

func checkAPNSResponses(t *testing.T, p *provider, d device, now time.Time) {
	t.Helper()
	host := "api.push.apple.com"
	if d.Env == "sandbox" {
		host = "api.sandbox.push.apple.com"
	}
	type reply struct {
		code   int
		reason string
		stamp  int64
	}
	responses := make(chan reply, 1)
	requests := make(chan []byte, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || r.Method != "POST" || r.URL.Path != "/3/device/"+d.Token ||
			r.Header.Get("apns-topic") != d.BundleID || r.Header.Get("apns-push-type") != "alert" || !strings.HasPrefix(r.Header.Get("Authorization"), "bearer ") {
			t.Error("bad APNs POST")
		}
		body, _ := io.ReadAll(r.Body)
		requests <- body
		resp := <-responses
		w.WriteHeader(resp.code)
		fmt.Fprintf(w, `{"reason":%q,"timestamp":%d}`, resp.reason, resp.stamp)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	// Route only this provider to the test server. Never contact Apple.
	p.client.Transport = apnsTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != host {
			t.Error("wrong environment")
		}
		r.URL.Host = server.Listener.Addr().String()
		return server.Client().Transport.RoundTrip(r)
	})
	responses <- reply{code: 200}
	NotifyAgent("done", "p1", "skip", "skip")
	NotifyAgent("blocked", "w1:p3@work", "needs input", "message")
	WaitForPushes(3 * time.Second)
	select {
	case raw := <-requests:
		if got := openNotice(t, raw, d); got.Path != "#a/w1%3Ap3%40work" || got.Title != "needs input" {
			t.Fatal("wrong tap destination or filter")
		}
	default:
		t.Fatal("no native alert without Web Push")
	}
	for _, resp := range []reply{{500, "InternalServerError", 0}, {410, "Unregistered", now.Add(-time.Second).UnixMilli()}, {429, "TooManyRequests", 0}, {410, "Unregistered", now.UnixMilli()}} {
		responses <- resp
		err := p.send(d, notice{}, now)
		if (err != nil) != (resp.code == 500) {
			t.Fatalf("HTTP %d: %v", resp.code, err)
		}
		<-requests
		all, err := loadDevices()
		if err != nil {
			t.Fatal(err)
		}
		cur := all[d.ID]
		if cur.Suspended != (resp.stamp == now.UnixMilli()) || resp.code == 429 && cur.accepts("blocked", now) {
			t.Fatal("bad suspension or backoff")
		}
	}
	if err := editDevices(func(all devices) error {
		r := d.registration
		r.Revision++
		r.Token = "ff"
		return all.register(r, now)
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.suspend(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if all, _ := loadDevices(); all[d.ID].Suspended {
		t.Fatal("late failure disabled new token")
	}
}

type apnsTransport func(*http.Request) (*http.Response, error)

func (f apnsTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAPNSHubIdentity(t *testing.T) {
	c, _ := apnsSetup(t)
	rm := New(Deps{})
	discover := func() string {
		t.Helper()
		rec := httptest.NewRecorder()
		rm.handleHub(rec, httptest.NewRequest(http.MethodGet, "/api/hub", nil))
		var info HubInfo
		if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
			t.Fatal(err)
		}
		if !keyRe.MatchString(info.APNSHubID) || info.APNS[c.Env] != c.BundleID || strings.Contains(rec.Body.String(), c.KeyID) {
			t.Fatal("missing identity or leaked signing details")
		}
		return info.APNSHubID
	}
	first := discover()
	c.KeyID = "ABCDEFGHIJ"
	if err := InstallAPNS(c); err != nil {
		t.Fatal(err)
	}
	if first != discover() {
		t.Fatal("signing key rotation changed the hub identity")
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if first == discover() {
		t.Fatal("independent hubs with one signing key shared an identity")
	}
}

func TestAPNSUnreadableDevices(t *testing.T) {
	_, r := apnsSetup(t)
	good := device{registration: r, Updated: time.Now().UTC()}
	future := good
	future.ID = "12345678-1234-1234-1234-123456789abc"
	future.Token = "1234"
	future.Events = []string{"blocked", "done", "review", "other", "future"}
	bad := "22345678-1234-1234-1234-123456789abc"
	raw, err := json.Marshal(map[string]any{r.ID: good, future.ID: future, bad: "bad record"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(devicesPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(devicesPath(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckAPNSDevices(); err == nil || !strings.Contains(err.Error(), "2 unreadable registrations") || strings.Contains(err.Error(), bad) {
		t.Fatalf("wrong diagnostic: %v", err)
	}
	all, err := loadDevices()
	if err != nil || len(all) != 1 || !all[r.ID].accepts("blocked", time.Now()) {
		t.Fatalf("valid device unavailable: %v", err)
	}
	r.Revision++
	r.Paused = time.Now().Add(time.Hour).UTC()
	if err := editDevices(func(all devices) error { return all.register(r, time.Now()) }); err != nil {
		t.Fatal(err)
	}
	if err := editDevices(func(all devices) error { r.ID = future.ID; return all.register(r, time.Now()) }); !errors.Is(err, errStale) {
		t.Fatalf("overwrote unknown registration: %v", err)
	}
	after, err := os.ReadFile(devicesPath())
	if err != nil {
		t.Fatal(err)
	}
	var beforeEntries, afterEntries map[string]json.RawMessage
	if json.Unmarshal(raw, &beforeEntries) != nil || json.Unmarshal(after, &afterEntries) != nil ||
		!bytes.Equal(beforeEntries[bad], afterEntries[bad]) || !bytes.Equal(beforeEntries[future.ID], afterEntries[future.ID]) ||
		bytes.Equal(beforeEntries[good.ID], afterEntries[good.ID]) {
		t.Fatal("failed to isolate unknown records")
	}
	if err := editDevices(func(all devices) error { all.known[future.ID] = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if saved, err := readDevices(); err != nil || saved.known[future.ID] != nil || len(saved.unknown) != 1 {
		t.Fatal("explicit removal of an unknown device failed")
	}
}

func TestAPNSReplacementAfterRollback(t *testing.T) {
	_, r := apnsSetup(t)
	// The newer build added a field. Only the first entry has the exact
	// destination of the replacement registration.
	entries := map[string]any{}
	var ids []string
	for i := range 4 {
		old := r
		old.ID = fmt.Sprintf("%08x-89ab-4cde-8123-456789abcdef", i)
		ids = append(ids, old.ID)
		switch i {
		case 1:
			old.Env = "production"
		case 2:
			old.BundleID += ".other"
		case 3:
			old.Token = "aabb"
		}
		entries[old.ID] = struct {
			device
			Future bool `json:"future"`
		}{device{registration: old, Updated: time.Now()}, true}
	}
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(devicesPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(devicesPath(), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if all, err := loadDevices(); err != nil || len(all) != 0 {
		t.Fatal("sent to a device with unknown settings")
	}
	if err := editDevices(func(all devices) error { return all.register(r, time.Now()) }); err != nil {
		t.Fatal(err)
	}
	all, err := loadDevices()
	if err != nil || len(all) != 2 || all[r.ID] == nil {
		t.Fatalf("wanted the replacement and one retired ID, got %d entries: %v", len(all), err)
	}
	if old, ok := all[ids[0]]; !ok || old != nil {
		t.Fatal("old registration could return on upgrade")
	}
	if err := CheckAPNSDevices(); err == nil || !strings.Contains(err.Error(), "3 unreadable registrations") {
		t.Fatal("lost an unrelated future registration")
	}
}

func TestAPNSBearerWallClock(t *testing.T) {
	c, _ := apnsSetup(t)
	p, err := apnsProvider(c.Env)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	first, _, err := p.bearer(now)
	if err != nil {
		t.Fatal(err)
	}
	if p.issued != now.Round(0) {
		t.Fatal("JWT age still uses the monotonic clock, which can stop during sleep")
	}
	if token, _, err := p.bearer(now.Add(-time.Second)); err != nil || token != first {
		t.Fatal("a concurrent send rotated the token early")
	}
	if token, _, err := p.bearer(now.Add(30 * time.Minute)); err != nil || token == first {
		t.Fatal("did not renew at the wall-clock deadline")
	}
}

func TestAPNSReconnect(t *testing.T) {
	c, _ := apnsSetup(t)
	p, err := apnsProvider(c.Env)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	token, first, err := p.bearer(now)
	if err != nil {
		t.Fatal(err)
	}
	p.reconnect(token, first, false)
	same, second, err := p.bearer(now)
	if err != nil || token != same || first.Transport == second.Transport {
		t.Fatal("provider throttling must replace the connection pool and keep the JWT")
	}
	p.reconnect(token, first, false)
	if _, next, _ := p.bearer(now); second != next {
		t.Fatal("late throttling replaced a newer pool")
	}
	p.reconnect(token, first, true)
	fresh, third, err := p.bearer(now)
	if err != nil || fresh == token || second.Transport == third.Transport {
		t.Fatal("rejected token reused the JWT or its connection pool")
	}
	p.reconnect(token, second, true)
	if current, next, _ := p.bearer(now); current != fresh || next != third {
		t.Fatal("a late rejection invalidated newer credentials")
	}
}

func TestAPNSGoneWithoutTimestamp(t *testing.T) {
	c, r := apnsSetup(t)
	p, err := apnsProvider(c.Env)
	if err != nil {
		t.Fatal(err)
	}
	p.client.Transport = apnsTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusGone, Body: io.NopCloser(strings.NewReader(`{"reason":"Unregistered"}`))}, nil
	})
	now := time.Now()
	sent := device{registration: r, Updated: now}
	for _, revision := range []int64{1, 2} {
		r.Revision = revision
		if err := editDevices(func(all devices) error { return all.register(r, now) }); err != nil {
			t.Fatal(err)
		}
		if err := p.send(sent, notice{}, now); err != nil {
			t.Fatal(err)
		}
		all, err := loadDevices()
		if err != nil || all[r.ID] == nil || all[r.ID].Suspended != (revision == sent.Revision) {
			t.Fatalf("410 without a timestamp should only suspend the sent revision, current revision %d: %v", revision, err)
		}
	}
}

func TestAPNSProviderErrors(t *testing.T) {
	c, r := apnsSetup(t)
	p, err := apnsProvider(c.Env)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	d := device{registration: r, Updated: now}
	if err := editDevices(func(all devices) error { all.known[r.ID] = &d; return nil }); err != nil {
		t.Fatal(err)
	}
	type response struct {
		code   int
		reason string
	}
	var pending []response
	var sent []string
	p.client.Transport = apnsTransport(func(req *http.Request) (*http.Response, error) {
		if len(pending) == 0 {
			t.Fatal("unexpected retry")
		}
		next := pending[0]
		pending = pending[1:]
		sent = append(sent, req.Header.Get("Authorization"))
		body := "{}"
		if next.reason != "" {
			body = fmt.Sprintf(`{"reason":%q}`, next.reason)
		}
		return &http.Response{StatusCode: next.code, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	expired := response{403, "ExpiredProviderToken"}
	pending = []response{expired, {200, ""}}
	old, client, err := p.bearer(now)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.send(d, notice{}, now); err != nil || len(sent) != 2 || sent[0] == sent[1] {
		t.Fatalf("did not refresh expired JWT: %v", err)
	}
	p.reconnect(old, client, true)
	fresh, _, _ := p.bearer(now)
	if sent[1] != "bearer "+fresh {
		t.Error("late rejection invalidated a new JWT")
	}
	pending = []response{{429, "TooManyProviderTokenUpdates"}, {403, "InvalidProviderToken"}}
	for range 2 {
		if p.send(d, notice{}, now) == nil {
			t.Fatal("ignored provider error")
		}
		if all, err := loadDevices(); err != nil || !all[r.ID].accepts("blocked", now) {
			t.Fatal("provider error throttled device")
		}
	}
	if got, _, _ := p.bearer(now); got == fresh {
		t.Fatal("invalid JWT was reused")
	}
	pending = []response{expired, expired}
	if p.send(d, notice{}, now) == nil || len(pending) != 0 {
		t.Fatal("expected a single retry for expiry")
	}
	for _, reason := range []string{"", "unknown-" + r.Token} {
		now = now.Add(2 * time.Minute)
		pending = []response{{429, reason}}
		err := p.send(d, notice{}, now)
		if err == nil || !strings.Contains(err.Error(), "429") || strings.Contains(err.Error(), r.Token) {
			t.Error("expected a 429 diagnostic without the device token or raw response")
		}
		all, err := loadDevices()
		if err != nil || all[r.ID] == nil || !all[r.ID].RetryAfter.Equal(now.Add(time.Minute)) {
			t.Errorf("no one-minute backoff for 429 with reason %q: %v", reason, err)
		}
	}
}
