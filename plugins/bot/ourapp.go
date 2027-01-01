package main

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/haplydev/hagos/internal/ourapp"
)

// cleanThread tells whether an agent may read the asks' issue or PR: none
// of our own Apps wrote or changed anything there, but for the fixed answers
// and the ones this machine gave. Else it is as unclean.
func (r *round) cleanThread(ctx context.Context, asks []ask) (bool, error) {
	ownerName, n, _ := strings.Cut(asks[0].Issue, "#")
	owner, name, _ := strings.Cut(ownerName, "/")
	number, err := strconv.Atoi(n)
	if err != nil {
		return false, err
	}

	var must []string
	for _, a := range asks {
		if a.Text != "" {
			must = append(must, a.Node)
		}
	}
	url, err := ourapp.Thread(ctx, r.bot.graphql, ourapp.SaidFile(stateDir()), owner, name, number, must...)
	if missing, ok := errors.AsType[ourapp.Missing](err); ok {
		return false, r.gone(ctx, asks, func(a ask) bool { return a.Text != "" && slices.Contains(missing, a.Node) })
	}
	if err != nil || url != "" {
		return false, r.unclean(ctx, asks, url, err)
	}
	return true, nil
}

// cleanAsks tells whether the agent there already may get the asks' texts.
func (r *round) cleanAsks(ctx context.Context, asks []ask) (bool, error) {
	missing := map[string]bool{}
	for _, a := range asks {
		if a.Text == "" {
			continue
		}
		changed, err := ourapp.Text(ctx, r.bot.graphql, a.Node)
		switch {
		case err != nil && isGone(err):
			missing[a.Node] = true
		case err != nil || changed:
			return false, r.unclean(ctx, asks, a.URL, err)
		}
	}
	if len(missing) > 0 {
		return false, r.gone(ctx, asks, func(a ask) bool { return a.Text != "" && missing[a.Node] })
	}
	return true, nil
}

func isGone(err error) bool { return errors.Is(err, ourapp.ErrGone) || permanent(err) }

const goneText = "The text is gone from GitHub, or I may not read it any more."

// gone takes the asks whose text is gone off the list. The others stay, and
// the next round looks at them as if the gone ones were never there.
func (r *round) gone(ctx context.Context, asks []ask, isMissing func(ask) bool) error {
	var missing []ask
	for _, a := range asks {
		if isMissing(a) {
			missing = append(missing, a)
		}
	}
	if n := len(asks) - len(missing); n > 0 {
		r.logf("%s: %d more asked there; the next round takes them", asks[0].Issue, n)
	}
	return r.refuse(ctx, missing, false, goneText)
}

// unclean takes the asks off the list, as one of our own Apps wrote or
// changed the text at url, or as the text is gone (err). It tells you, not
// GitHub: it is an answer to someone else's question, or should never
// happen. When GitHub does not say, the asks wait.
func (r *round) unclean(ctx context.Context, asks []ask, url string, err error) error {
	switch {
	case err == nil:
		return r.refuse(ctx, asks, false, "The GitHub App of Hagos wrote or changed "+url+", and this machine did not ask it to. So no agent gets it. Read it on GitHub, and start the work yourself if all is right.")
	case isGone(err):
		return r.refuse(ctx, asks, false, goneText)
	default:
		return r.wait(asks, "who wrote the text: "+err.Error())
	}
}
