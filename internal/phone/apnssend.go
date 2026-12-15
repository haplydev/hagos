package phone

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// Apple sees a generic fallback and an opaque registration ID. Only the
// notification extension and app have the key for the text and destination.
type notice struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Path  string `json:"path,omitempty"`
}

func envelope(d device, msg notice) ([]byte, error) {
	key, err := unb64(d.Key)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	if len(msg.Path) > 1500 {
		msg.Path = ""
	}
	msg.Title = config.Truncate(msg.Title, 256)
	msg.Body = config.Truncate(msg.Body, 3000)
	for {
		plain, _ := json.Marshal(msg)
		sealed := gcm.Seal(nil, nil, plain, []byte("hagos:1:"+d.ID))
		out, _ := json.Marshal(map[string]any{
			"aps": map[string]any{
				"alert":     map[string]string{"title": "Hagos", "body": "Open to see"},
				"thread-id": d.ID, "mutable-content": 1, "sound": "default",
			},
			"v": 1, "h": d.ID, "e": b64(sealed),
		})
		if len(out) <= 4096 {
			return out, nil
		}
		switch {
		case len(msg.Body) > 64:
			msg.Body = config.Truncate(msg.Body, len([]rune(msg.Body))/2+1)
		case msg.Path != "":
			msg.Path = ""
		default:
			msg = notice{Title: "Hagos", Body: "Open to see"}
		}
	}
}

type provider struct {
	cfg    APNSConfig
	key    *ecdsa.PrivateKey
	client *http.Client
	mu     sync.Mutex
	jwt    string
	issued time.Time
}

var providers = struct {
	sync.Mutex
	m map[string]*provider
}{m: make(map[string]*provider)}

// Reuse connections only within one environment and signing key. Reload
// the small credential file between sends so rotation needs no restart.
func apnsProvider(env string) (*provider, error) {
	providers.Lock()
	defer providers.Unlock()
	cfg, err := readAPNSConfig(env)
	if old := providers.m[env]; old != nil {
		if err == nil && old.cfg == cfg {
			return old, nil
		}
		old.mu.Lock()
		old.client.CloseIdleConnections()
		old.mu.Unlock()
		delete(providers.m, env)
	}
	if err != nil {
		return nil, err
	}
	key, err := cfg.signingKey()
	if err != nil {
		return nil, err
	}
	protocols := new(http.Protocols)
	protocols.SetHTTP2(true)
	client := &http.Client{
		Transport:     &http.Transport{Protocols: protocols, IdleConnTimeout: 90 * time.Second},
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	p := &provider{cfg: cfg, key: key, client: client}
	providers.m[env] = p
	return p, nil
}

// Capture the token and its connection pool together. In-flight requests
// can finish on the old pool after a provider error.
func (p *provider) bearer(now time.Time) (string, *http.Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Simultaneous deliveries can enter this lock in the opposite order
	// from their timestamps. Never rotate back for a slightly older send.
	if p.jwt != "" && now.Sub(p.issued) < 30*time.Minute {
		return p.jwt, p.client, nil
	}
	header, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": p.cfg.KeyID})
	claims, _ := json.Marshal(map[string]any{"iss": p.cfg.TeamID, "iat": now.Unix()})
	signed := b64(header) + "." + b64(claims)
	sum := sha256.Sum256([]byte(signed))
	r, s, err := ecdsa.Sign(rand.Reader, p.key, sum[:])
	if err != nil {
		return "", nil, err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	p.jwt = signed + "." + b64(sig)
	// APNs checks wall-clock time. The monotonic clock can stop during
	// sleep, so strip it before measuring the age of this JWT.
	p.issued = now.Round(0)
	return p.jwt, p.client, nil
}

// Closing only idle connections would allow a busy HTTP/2 connection
// to pick up a new token too soon. Ignore late failures from older sends.
func (p *provider) reconnect(token string, client *http.Client, rejected bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.jwt != token || (!rejected && p.client != client) {
		return
	}
	if rejected {
		p.jwt = ""
		client = p.client
	}
	client.CloseIdleConnections()
	if transport, ok := client.Transport.(*http.Transport); ok {
		next := *client
		next.Transport = transport.Clone()
		p.client = &next
	}
}

func (p *provider) send(d device, msg notice, now time.Time) error {
	if p.cfg.BundleID != d.BundleID || p.cfg.Env != d.Env {
		return errors.New("check the APNs environment and bundle ID on the hub")
	}
	data, err := envelope(d, msg)
	if err != nil {
		return err
	}
	return p.post(d, data, now, true)
}

func (p *provider) post(d device, data []byte, now time.Time, retryExpired bool) error {
	bearer, client, err := p.bearer(now)
	if err != nil {
		return err
	}
	host := "api.push.apple.com"
	if d.Env == "sandbox" {
		host = "api.sandbox.push.apple.com"
	}
	req, err := http.NewRequest(http.MethodPost, "https://"+host+"/3/device/"+d.Token, bytes.NewReader(data))
	if err != nil {
		return errors.New("invalid APNs request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("apns-topic", d.BundleID)
	req.Header.Set("apns-push-type", "alert")
	req.Header.Set("apns-expiration", strconv.FormatInt(now.Add(5*time.Minute).Unix(), 10))
	req.Header.Set("Authorization", "bearer "+bearer)
	resp, err := client.Do(req)
	// A url.Error contains the device token. Never log it.
	if err != nil {
		return errors.New("could not reach Apple, check the hub's connection")
	}
	var failure struct {
		Reason    string
		Timestamp *int64
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&failure)
	resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusOK:
		return nil
	case resp.StatusCode == http.StatusForbidden && (failure.Reason == "ExpiredProviderToken" || failure.Reason == "InvalidProviderToken"):
		p.reconnect(bearer, client, true)
		if failure.Reason == "ExpiredProviderToken" && retryExpired {
			return p.post(d, data, now, false)
		}
		return errors.New("Apple rejected the APNs provider token, check the signing key and the hub clock")
	case resp.StatusCode == http.StatusTooManyRequests && failure.Reason == "TooManyProviderTokenUpdates":
		// Keep the token. A fresh connection can use it without changing
		// the provider identity of the previous connection.
		p.reconnect(bearer, client, false)
		return errors.New("Apple rate-limited provider token changes")
	case resp.StatusCode == http.StatusTooManyRequests:
		// Keep the per-device backoff for unrecognized responses, but
		// report the anomaly without logging the raw response.
		if err := d.suspend(now.Add(time.Minute)); err != nil {
			return err
		}
		if failure.Reason != "TooManyRequests" {
			return errors.New("Apple returned HTTP 429 without a recognized rate-limit reason")
		}
		return nil
	case resp.StatusCode == http.StatusGone:
		// An older invalidation predates this registration. Without a
		// timestamp, suspend still checks the exact token and revision.
		if failure.Timestamp != nil && *failure.Timestamp < d.Updated.UnixMilli() {
			return nil
		}
		return d.suspend(time.Time{})
	case failure.Reason == "BadDeviceToken" || failure.Reason == "DeviceTokenNotForTopic":
		if err := d.suspend(time.Time{}); err != nil {
			return err
		}
		return errors.New("device suspended, check the build's environment and bundle ID and reopen Hagos")
	default:
		return fmt.Errorf("Apple returned HTTP %d, check APNs credentials and connectivity", resp.StatusCode)
	}
}

// Ignore late failures for an old token, registration or settings revision.
func (d device) suspend(until time.Time) error {
	return editDevices(func(all devices) error {
		cur := all.known[d.ID]
		if cur != nil && cur.Revision == d.Revision && cur.Token == d.Token && cur.BundleID == d.BundleID && cur.Env == d.Env {
			if until.IsZero() {
				cur.Suspended = true
			} else {
				cur.RetryAfter = until
			}
		}
		return nil
	})
}

func (d *device) accepts(event string, now time.Time) bool {
	return d != nil && !d.Suspended && !d.Paused.After(now) && !d.RetryAfter.After(now) && slices.Contains(d.Events, event)
}

var activePushes = make(chan struct{}, 8)

func notifyAPNS(event string, msg notice) {
	all, err := loadDevices()
	if err != nil {
		fmt.Fprintln(os.Stderr, "APNs:", err)
		return
	}
	now := time.Now()
	for _, d := range all {
		if !d.accepts(event, now) {
			continue
		}
		pushes.Go(func() {
			select {
			case activePushes <- struct{}{}:
				defer func() { <-activePushes }()
			case <-time.After(10 * time.Second):
				fmt.Fprintln(os.Stderr, "APNs: timed out waiting to send")
				return
			}
			p, err := apnsProvider(d.Env)
			if err == nil {
				err = p.send(*d, msg, now)
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				fmt.Fprintln(os.Stderr, "APNs:", err)
			}
		})
	}
}
