package fleet

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Join brings the setup: the install script for anyone who may reach the
// port, a build for a valid invite or a member, the setup for a member,
// and tokens only for a member whose invite carried them (#165).
func TestJoinSetup(t *testing.T) {
	membersHome(t)
	build := filepath.Join(t.TempDir(), "hagos-linux-amd64")
	if err := os.WriteFile(build, []byte("the build"), 0o755); err != nil {
		t.Fatal(err)
	}
	sum, _ := FileSHA256(build)
	who := "nNEW"
	s := NewAPIServer(APIDeps{Setup: SetupDeps{
		Setup: func(m Member) (Setup, error) {
			return Setup{Config: "x = 1\n", Tokens: map[string]string{"LINEAR_API_KEY": "k"}}, nil
		},
		Binary: func(goos, goarch string) (string, string, error) {
			if goos != "linux" {
				return "", "", errors.New("no build for " + goos)
			}
			return build, "20991231.2359-abc", nil
		},
	}})
	s.hubs = func() []Hub { return nil }
	s.whois = func(context.Context, string) (Caller, error) {
		return Caller{NodeID: who, Node: who + ".tail.ts.net"}, nil
	}
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	ctx := context.Background()
	get := func(path, token string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}

	// The install script: no token, no protocol header (curl).
	if resp, body := get(installPath, ""); resp.StatusCode != 200 || !strings.Contains(body, addr) || !strings.Contains(body, "node join") {
		t.Fatalf("install script: %d %s", resp.StatusCode, body)
	}

	// A build: only with an invite that counts.
	withTokens := mustInvite(t, Invite{Account: "personal", Tokens: true, Uses: 1}, time.Hour)
	plain := mustInvite(t, Invite{Account: "personal", Uses: 1}, time.Hour)
	if resp, _ := get(binaryPath+"?os=linux&arch=amd64", ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a build for no invite: %d", resp.StatusCode)
	}
	if resp, _ := get(binaryPath+"?os=linux&arch=amd64", "wrong"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a build for a wrong invite: %d", resp.StatusCode)
	}
	resp, body := get(binaryPath+"?os=linux&arch=amd64", withTokens)
	if resp.StatusCode != 200 || body != "the build" || resp.Header.Get(SHA256Header) != sum {
		t.Fatalf("the build: %d %q %s", resp.StatusCode, body, resp.Header.Get(SHA256Header))
	}
	if resp, _ := get(binaryPath+"?os=plan9&arch=amd64", withTokens); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a build for plan9: %d", resp.StatusCode)
	}

	// The setup: only for a member.
	if _, err := FetchSetup(ctx, addr, "linux", "amd64"); err == nil {
		t.Fatal("a setup for a machine that has not joined")
	}
	if _, err := Join(Caller{NodeID: "nNEW"}, "100.64.0.5", JoinRequest{Token: withTokens, Name: "box", User: "dev"}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	setup, err := FetchSetup(ctx, addr, "linux", "amd64")
	if err != nil || setup.Config != "x = 1\n" || setup.Tokens["LINEAR_API_KEY"] != "k" || setup.SHA256 != sum || setup.Version != "20991231.2359-abc" {
		t.Fatalf("setup = %+v, %v", setup, err)
	}
	// Without the protocol header too: a member with an older protocol
	// must still learn of the new build.
	if resp, body := get(setupPath+"?os=linux&arch=amd64", ""); resp.StatusCode != 200 || !strings.Contains(body, sum) {
		t.Fatalf("setup without a protocol header: %d %s", resp.StatusCode, body)
	}
	if setup, err := FetchSetup(ctx, addr, "darwin", "arm64"); err != nil || setup.SHA256 != "" {
		t.Fatalf("setup for a platform with no build = %+v, %v", setup, err)
	}

	// The invite is used up, but a member gets builds.
	if resp, _ := get(binaryPath+"?os=linux&arch=amd64", ""); resp.StatusCode != 200 {
		t.Fatalf("a build for a member: %d", resp.StatusCode)
	}
	dst := filepath.Join(t.TempDir(), "hagos")
	if err := FetchBinary(ctx, addr, "linux", "amd64", "0000", dst); err == nil {
		t.Fatal("took a build with another sha256")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("a bad build left %s: %v", dst, err)
	}
	if err := FetchBinary(ctx, addr, "linux", "amd64", sum, dst); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(dst); string(data) != "the build" {
		t.Fatalf("build = %q", data)
	}

	// A hub that could not read its tokens says so to a member with them.
	s.setup.Setup = func(m Member) (Setup, error) {
		return Setup{Config: "x = 1\n", TokensUnknown: true}, nil
	}
	if setup, err := FetchSetup(ctx, addr, "linux", "amd64"); err != nil || !setup.TokensUnknown {
		t.Fatalf("setup with unknown tokens = %+v, %v", setup, err)
	}

	// A member from an invite without --tokens gets no tokens, and is not
	// told to keep the ones it has.
	who = "nPLAIN"
	s.callers = map[string]callerCache{} // both come from 127.0.0.1 here
	if _, err := Join(Caller{NodeID: "nPLAIN"}, "100.64.0.6", JoinRequest{Token: plain, Name: "box", User: "dev"}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if setup, err := FetchSetup(ctx, addr, "linux", "amd64"); err != nil || setup.Tokens != nil || setup.TokensUnknown || setup.Config == "" {
		t.Fatalf("setup without --tokens = %+v, %v", setup, err)
	}
}

// The install script is shell that parses, and the hub's address in it is
// quoted.
func TestInstallScriptParses(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	script := InstallScript("100.64.0.1:8401")
	cmd := exec.Command(sh, "-n")
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sh -n: %v: %s", err, out)
	}
	if !strings.Contains(script, "hub='100.64.0.1:8401'") || !strings.Contains(script, `main "$@"`) {
		t.Fatalf("script:\n%s", script)
	}
	if line := InstallLine("100.64.0.1:8401", "tok"); line != "curl -fsS http://100.64.0.1:8401/v1/join/install | HAGOS_JOIN_TOKEN=tok sh" {
		t.Fatalf("install line = %s", line)
	}
}
