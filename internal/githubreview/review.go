// Package githubreview posts a review as a separate GitHub identity.
// Each caller decides which PRs it may approve.
package githubreview

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Lock serializes the final check and the write across the phone and
// Ripple on this hub. Lock the shared plugins directory, not a file per PR.
func Lock(plugins string) (*os.File, error) {
	if err := os.MkdirAll(plugins, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.Open(plugins)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		dir.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("another approval is in progress on this hub, try again in a moment")
		}
		return nil, err
	}
	return dir, nil
}

// GH runs gh as the active user when token is empty. A token is passed
// only in the child's environment, never on the command line.
type GH func(ctx context.Context, token string, args ...string) (string, error)

// UserToken checks both identities. gh can use an environment token
// instead of the selected login.
func (gh GH) UserToken(ctx context.Context, login string) (string, error) {
	who := []string{"api", "user", "--hostname", "github.com", "--jq", ".login"}
	active, err := gh(ctx, "", who...)
	if err != nil || strings.TrimSpace(active) == "" {
		return "", errors.New("cannot identify the active gh login on github.com")
	}
	if strings.EqualFold(strings.TrimSpace(active), login) {
		return "", fmt.Errorf("the reviewer must differ from the active gh login (%s)", login)
	}

	out, err := gh(ctx, "", "auth", "token", "--hostname", "github.com", "--user", login)
	token := strings.TrimSpace(out)
	if err != nil || token == "" {
		return "", fmt.Errorf("cannot get a gh token for %s", login)
	}
	actual, err := gh(ctx, token, who...)
	if err != nil || !strings.EqualFold(strings.TrimSpace(actual), login) {
		return "", fmt.Errorf("cannot verify the gh token belongs to %s", login)
	}
	return token, nil
}

// Approve pins the review to the inspected commit. A concurrent push can
// still change the PR, so callers check its head again after the POST.
func (gh GH) Approve(ctx context.Context, token, repo string, number int, head string) error {
	if token == "" {
		return errors.New("no reviewer token")
	}
	_, err := gh(ctx, token, "api", "--hostname", "github.com", "--method", "POST",
		"repos/"+repo+"/pulls/"+strconv.Itoa(number)+"/reviews", "-f", "event=APPROVE", "-f", "commit_id="+head)
	if err != nil {
		return errors.New(strings.ReplaceAll(err.Error(), token, "[redacted]"))
	}
	return nil
}
