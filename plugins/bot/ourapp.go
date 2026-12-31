package main

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/haplydev/hagos/internal/ourapp"
)

// cleanThread tells whether an agent may read the asks' issue or PR: none
// of our own Apps wrote or changed anything there. Else it is as unclean.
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
	url, err := ourapp.Thread(ctx, r.bot.graphql, owner, name, number, must...)
	if err != nil || url != "" {
		return false, r.unclean(ctx, asks, url, err)
	}
	return true, nil
}

// cleanAsks tells whether the agent there already may get the asks' texts.
func (r *round) cleanAsks(ctx context.Context, asks []ask) (bool, error) {
	for _, a := range asks {
		if a.Text == "" {
			continue
		}
		changed, err := ourapp.Text(ctx, r.bot.graphql, a.Node)
		if err != nil || changed {
			return false, r.unclean(ctx, asks, a.URL, err)
		}
	}
	return true, nil
}

// unclean takes the asks off the list, as one of our own Apps wrote or
// changed the text at url, or as the text is gone (err). It tells you, not
// GitHub: this should never happen. When GitHub does not say, the asks wait.
func (r *round) unclean(ctx context.Context, asks []ask, url string, err error) error {
	switch {
	case err == nil:
		return r.refuse(ctx, asks, false, "The GitHub App of Hagos wrote or changed "+url+", which it never should. So no agent gets it. Read it on GitHub, and start the work yourself if all is right.")
	case errors.Is(err, ourapp.ErrGone) || permanent(err):
		return r.refuse(ctx, asks, false, "The text is gone from GitHub, or I may not read it any more.")
	default:
		return r.wait(asks, "who wrote the text: "+err.Error())
	}
}
