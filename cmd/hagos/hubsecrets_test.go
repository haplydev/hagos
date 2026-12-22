package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/haplydev/hagos/internal/fleet"
)

func secretsHome(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir()) // the rc file that loads them
	// takeHubSecrets sets them in this process; put them back after.
	for _, k := range []string{"LINEAR_API_KEY", "SENTRY_AUTH_TOKEN", "OPENAI_API_KEY", "MY_OWN_KEY"} {
		t.Setenv(k, "")
	}
}

func take(t *testing.T, from string, tokens map[string]string) {
	t.Helper()
	if _, err := takeHubSecrets(from, tokens); err != nil {
		t.Fatal(err)
	}
}

func wantSecrets(t *testing.T, want map[string]string) {
	t.Helper()
	got := readSecrets()
	if len(got) != len(want) {
		t.Fatalf("secrets = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("secrets = %v, want %v", got, want)
		}
	}
}

// A machine that moves to another account keeps none of the tokens of the
// one before, and an invite without tokens takes the hub's tokens away.
// Tokens put on the machine another way stay.
func TestHubSecretsFollowTheGrant(t *testing.T) {
	secretsHome(t)
	if err := storeSecrets(map[string]string{"MY_OWN_KEY": "mine"}); err != nil {
		t.Fatal(err)
	}
	take(t, "join:hub", map[string]string{"LINEAR_API_KEY": "lin-personal", "SENTRY_AUTH_TOKEN": "sentry-personal"})
	wantSecrets(t, map[string]string{"MY_OWN_KEY": "mine", "LINEAR_API_KEY": "lin-personal", "SENTRY_AUTH_TOKEN": "sentry-personal"})

	// Another account, with other keys.
	take(t, "join:hub", map[string]string{"OPENAI_API_KEY": "openai-work"})
	wantSecrets(t, map[string]string{"MY_OWN_KEY": "mine", "OPENAI_API_KEY": "openai-work"})
	if os.Getenv("LINEAR_API_KEY") != "" || os.Getenv("OPENAI_API_KEY") != "openai-work" {
		t.Errorf("environment: LINEAR_API_KEY=%q OPENAI_API_KEY=%q", os.Getenv("LINEAR_API_KEY"), os.Getenv("OPENAI_API_KEY"))
	}

	// An invite without tokens.
	take(t, "join:hub", nil)
	wantSecrets(t, map[string]string{"MY_OWN_KEY": "mine"})
	if _, err := os.Stat(hubSecretsPath()); !os.IsNotExist(err) {
		t.Errorf("the hub gives nothing, but %s is there: %v", hubSecretsPath(), err)
	}
}

// A token changed on the machine since the hub put it is not the hub's
// any more; another hub's tokens are not this one's to take.
func TestHubSecretsLeaveOthers(t *testing.T) {
	secretsHome(t)
	take(t, "join:a", map[string]string{"LINEAR_API_KEY": "lin-a", "OPENAI_API_KEY": "openai-a"})
	take(t, "sync:b", map[string]string{"SENTRY_AUTH_TOKEN": "sentry-b"})
	cur := readSecrets()
	cur["LINEAR_API_KEY"] = "changed here"
	if err := storeSecrets(cur); err != nil {
		t.Fatal(err)
	}
	take(t, "join:a", nil)
	wantSecrets(t, map[string]string{"LINEAR_API_KEY": "changed here", "SENTRY_AUTH_TOKEN": "sentry-b"})
	take(t, "sync:b", nil)
	wantSecrets(t, map[string]string{"LINEAR_API_KEY": "changed here"})
}

// The tokens cannot be written: the next time still removes what the hub
// gave before.
func TestHubSecretsRetryAfterFailure(t *testing.T) {
	secretsHome(t)
	take(t, "join:hub", map[string]string{"LINEAR_API_KEY": "lin-personal"})
	block := secretsPath() + ".new"
	if err := os.Mkdir(block, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(block+"/x", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := takeHubSecrets("join:hub", map[string]string{"OPENAI_API_KEY": "openai-work"}); err == nil {
		t.Fatal("stored the tokens through a directory")
	}
	if err := os.RemoveAll(block); err != nil {
		t.Fatal(err)
	}
	take(t, "join:hub", map[string]string{"OPENAI_API_KEY": "openai-work"})
	wantSecrets(t, map[string]string{"OPENAI_API_KEY": "openai-work"})
	take(t, "join:hub", nil)
	wantSecrets(t, map[string]string{})
}

// A token the hub changed, where the change was not stored: the old value
// is still the hub's, and goes when the hub stops giving it.
func TestHubSecretsChangeNotStored(t *testing.T) {
	secretsHome(t)
	take(t, "join:hub", map[string]string{"LINEAR_API_KEY": "lin-old"})
	block := secretsPath() + ".new"
	if err := os.MkdirAll(block+"/x", 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := takeHubSecrets("join:hub", map[string]string{"LINEAR_API_KEY": "lin-new"}); err == nil {
		t.Fatal("stored the tokens through a directory")
	}
	_ = os.RemoveAll(block)
	wantSecrets(t, map[string]string{"LINEAR_API_KEY": "lin-old"})
	take(t, "join:hub", nil)
	wantSecrets(t, map[string]string{})
}

// A record of the hub's tokens that cannot be read stops the change: the
// tokens it gave before would stay for good.
func TestHubSecretsBadRecord(t *testing.T) {
	secretsHome(t)
	take(t, "join:hub", map[string]string{"LINEAR_API_KEY": "lin"})
	if err := os.WriteFile(hubSecretsPath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := takeHubSecrets("join:hub", nil); err == nil {
		t.Fatal("took the tokens without knowing which the hub gave")
	}
	wantSecrets(t, map[string]string{"LINEAR_API_KEY": "lin"})
}

// A hub that could not read its tokens (a locked keychain) says so, and the
// member keeps the ones it has: an empty set there is not "none".
func TestSetupTokensUnknownKeepsThem(t *testing.T) {
	secretsHome(t)
	hub := fleet.Hub{ID: "hub", Name: "hub"}
	if _, err := applySetup(context.Background(), hub, fleet.Setup{Tokens: map[string]string{"LINEAR_API_KEY": "lin"}}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := applySetup(context.Background(), hub, fleet.Setup{TokensUnknown: true}, false); err != nil {
		t.Fatal(err)
	}
	wantSecrets(t, map[string]string{"LINEAR_API_KEY": "lin"})

	// A setup that says none, with no doubt, takes them away.
	if _, err := applySetup(context.Background(), hub, fleet.Setup{}, false); err != nil {
		t.Fatal(err)
	}
	wantSecrets(t, map[string]string{})
}

// Off macOS, a tokens file that cannot be read is an error, so members do
// not take it for "no tokens" and lose theirs.
func TestLoadTokensFileUnreadable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work.env")
	if got, err := loadTokensFile("work", path); err != nil || len(got) != 0 {
		t.Fatalf("missing file: %v %v", got, err)
	}
	if err := os.WriteFile(path, []byte("GH_TOKEN=x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := loadTokensFile("work", path); err != nil || got["GH_TOKEN"] != "x" {
		t.Fatalf("file: %v %v", got, err)
	}
	if os.Getuid() == 0 {
		t.Skip("root reads any file")
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if got, err := loadTokensFile("work", path); err == nil {
		t.Fatalf("unreadable file read as %v", got)
	}
}
