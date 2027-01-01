package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/voice"
)

func TestPhoneVoice(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_HERDR_SESSION", "")
	for _, args := range [][]string{{"phone", "voice"}, {"phone", "voice", "key"}, {"phone", "voice", "--help"}} {
		if o, err := parseArgs(args); err != nil || !slices.Equal(o.args, args) {
			t.Errorf("parseArgs(%v) = %v, %v", args, o.args, err)
		}
	}
	for _, args := range [][]string{{"on"}, {"key", "sk-1"}, {"off", "now"}} {
		if phoneVoice(args) == nil {
			t.Errorf("accepted %v", args)
		}
	}

	if err := phoneVoice(nil); !errors.Is(err, voice.ErrNoKey) {
		t.Errorf("no key: %v", err)
	}
	if err := voice.SaveKey(voice.OpenAI, "sk-1"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := phoneVoice([]string{"off"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(voice.KeyFile(voice.OpenAI)); err == nil {
		t.Error("off left the key")
	}
}

// okVoice is a voice that works.
type okVoice struct{ voice.Provider }

func (okVoice) Check(context.Context) error { return nil }

// A brain that does not answer shows before you call.
func TestCheckVoice(t *testing.T) {
	code := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("asked for %s", r.URL.Path)
		}
		w.WriteHeader(code)
		_, _ = io.WriteString(w, `{"error":{"message":"still loading"}}`)
	}))
	defer srv.Close()
	voice.Providers["test"] = func(config.VoiceConfig) (voice.Provider, error) { return okVoice{}, nil }
	defer delete(voice.Providers, "test")

	cfg := config.VoiceConfig{Provider: "test", Brain: "qwen", BrainURL: srv.URL + "/v1"}
	if err := checkVoice(cfg); err != nil {
		t.Error(err)
	}
	code = http.StatusServiceUnavailable
	if err := checkVoice(cfg); err == nil || !strings.Contains(err.Error(), "qwen") || !strings.Contains(err.Error(), "still loading") {
		t.Errorf("a brain that is not ready: %v", err)
	}
}
