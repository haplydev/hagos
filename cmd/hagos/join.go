package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
)

// Machines that join by themselves: `hagos machine invite` on the hub,
// `hagos node join` on the machine. See internal/fleet/members.go and
// docs/fleet-scale-plan.md.

const inviteUsage = `usage:
  hagos machine invite [--group G] [--account A [--tokens]] [--max-agents N] [--max-working N]
                          [--max-load N] [--repos a,b] [--uses N|any] [--ttl 1h] [--forget 10m]
                                              let machines join by themselves; --tokens
                                              gives them the account's tokens
  hagos machine invite list                the invites that still count
  hagos machine invite revoke <id|all>`

const joinUsage = `usage:
  hagos node join <hub> [token] [--name NAME] [--tunnel] [--no-watch]
                                              join the hub that made the invite; the token can
                                              also come from HAGOS_JOIN_TOKEN, or stdin with -.
                                              --tunnel keeps an outbound connection open for
                                              machines the hub cannot reach inbound (or without Tailscale).
  hagos node leave                         take this machine out again`

// longDuration reads 90s, 10m, 2h and also 7d.
func longDuration(s string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(days)
		if err != nil || n < 0 || n > 3650 {
			return 0, fmt.Errorf("%q is not a time (10m, 2h, 7d)", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%q is not a time (10m, 2h, 7d)", s)
	}
	return d, nil
}

type inviteOptions struct {
	invite fleet.Invite
	ttl    time.Duration
}

func parseInviteArgs(args []string) (inviteOptions, error) {
	o := inviteOptions{invite: fleet.Invite{Uses: 1}, ttl: time.Hour}
	for i := 0; i < len(args); i++ {
		k, v, hasV := strings.Cut(args[i], "=")
		switch k {
		case "--tokens":
			o.invite.Tokens = true
			continue
		case "--group", "--account", "--max-agents", "--max-working", "--max-load", "--repos", "--uses", "--ttl", "--forget":
		default:
			return o, errors.New(inviteUsage)
		}
		if !hasV {
			if i+1 >= len(args) {
				return o, fmt.Errorf("%s needs a value", k)
			}
			i++
			v = args[i]
		}
		count := func(min int) (int, error) {
			n, err := strconv.Atoi(v)
			if err != nil || n < min || n > 1_000_000 {
				return 0, fmt.Errorf("%s %s: not a number from %d up", k, v, min)
			}
			return n, nil
		}
		var err error
		switch k {
		case "--group":
			if v == "any" || v == "local" || v == "all" {
				return o, fmt.Errorf("a group cannot be called %q", v)
			}
			o.invite.Group = v
		case "--account":
			o.invite.Account = v
		case "--max-agents":
			o.invite.MaxAgents, err = count(0)
		case "--max-working":
			o.invite.MaxWorking, err = count(0)
		case "--max-load":
			var load float64
			if load, err = strconv.ParseFloat(v, 64); err == nil {
				err = config.CheckMaxLoad(load)
			}
			if err != nil {
				return o, fmt.Errorf("--max-load: %w", err)
			}
			o.invite.MaxLoad = &load
		case "--repos":
			o.invite.Repos = slices.DeleteFunc(strings.Split(v, ","), func(s string) bool { return strings.TrimSpace(s) == "" })
		case "--uses":
			if v == "any" {
				o.invite.Uses = -1
			} else {
				o.invite.Uses, err = count(1)
			}
		case "--ttl":
			if o.ttl, err = longDuration(v); err == nil && o.ttl < time.Minute {
				err = errors.New("--ttl: at least a minute")
			}
		case "--forget":
			var d time.Duration
			if d, err = longDuration(v); err == nil && d != 0 && d < 2*time.Minute {
				err = errors.New("--forget: at least 2m (the watch service looks once a minute), or 0 for never")
			}
			o.invite.Forget = int(d / time.Second)
		}
		if err != nil {
			return o, err
		}
	}
	if o.invite.Tokens && o.invite.Account == "" {
		return o, errors.New("--tokens gives the tokens of an account: add --account")
	}
	return o, nil
}

func usesText(n int) string {
	switch n {
	case -1:
		return "any number of machines"
	case 1:
		return "1 machine"
	}
	return fmt.Sprintf("%d machines", n)
}

func forgetText(seconds int) string {
	if seconds <= 0 {
		return "never"
	}
	d := (time.Duration(seconds) * time.Second).String() // 10m0s, 1h0m0s
	if strings.HasSuffix(d, "m0s") {
		d = strings.TrimSuffix(d, "0s")
	}
	if strings.HasSuffix(d, "h0m") {
		d = strings.TrimSuffix(d, "0m")
	}
	return "after " + d + " away"
}

func (a *app) machineInvite(args []string) error {
	if len(args) > 0 && (args[0] == "list" || args[0] == "ls") {
		return inviteList()
	}
	if len(args) > 0 && args[0] == "revoke" {
		if len(args) != 2 {
			return errors.New(inviteUsage)
		}
		n, err := fleet.RevokeInvites(args[1])
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("no invite called %q (see hagos machine invite list)", args[1])
		}
		fmt.Printf("Revoked %d invite(s). Machines that already joined stay: hagos machine remove <name>\n", n)
		return nil
	}
	o, err := parseInviteArgs(args)
	if err != nil {
		return err
	}
	// --on <name> means the machine when there is one called that, so a
	// group of that name could never be picked.
	for _, m := range fleet.Machines(a.cfg) {
		if o.invite.Group != "" && m.Is(o.invite.Group) {
			return fmt.Errorf("--group %s: a machine is called that; pick another name for the group", o.invite.Group)
		}
	}
	// Machines join over the tailnet, or over api_listen when configured.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	ip, err := fleet.TailnetIP(ctx)
	cancel()
	addr := ""
	if err == nil {
		addr = fmt.Sprintf("%s:%d", ip, fleet.APIPort)
	} else if a.cfg.APIListen != "" {
		addr = a.cfg.APIListen
		if h, p, splitErr := net.SplitHostPort(addr); splitErr == nil && (h == "" || h == "0.0.0.0" || h == "::") {
			addr = "https://<your-hub-host>:" + p
		}
	} else {
		return fmt.Errorf("machines join over your tailnet, and Tailscale does not answer here: %w (or set api_listen in config.toml)", err)
	}
	if o.invite.Tokens {
		tokens, err := loadTokens(o.invite.Account)
		if err != nil {
			return err
		}
		if len(tokens) == 0 {
			return fmt.Errorf("--tokens: no tokens stored for account %q. Store them with: hagos machine tokens %s", o.invite.Account, o.invite.Account)
		}
	}
	token, in, err := fleet.NewInvite(o.invite, o.ttl)
	if err != nil {
		return err
	}
	fmt.Printf("Invite %s: %s, until %s. A machine that joined is forgotten %s.\n", in.ID, usesText(in.Uses),
		in.Expires.Format("2006-01-02 15:04"), forgetText(in.Forget))
	if in.Tokens {
		fmt.Printf("Machines that join get the tokens of %s, and new ones when they change here.\n", in.Account)
	}
	fmt.Printf("\nOn the machine (on your tailnet, as the user agents run as). It installs Herdr,\nClaude Code and Hagos when they are missing, then joins:\n\n  %s\n", fleet.InstallLine(addr, token))
	fmt.Printf("\nOr, where Hagos is there already:\n\n  hagos node join %s %s\n\n", addr, token)
	fmt.Println("The token is shown only now. Take it back with: hagos machine invite revoke " + in.ID)
	if !watchServiceRunning() {
		fmt.Println("! The watch service does not run here, and it is what lets machines in: hagos watch --install")
	}
	return nil
}

func inviteList() error {
	list := fleet.Invites()
	if len(list) == 0 {
		fmt.Println("No invites. Make one with: hagos machine invite")
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tGROUP\tACCOUNT\tTOKENS\tUSES LEFT\tUNTIL\tFORGET")
	for _, in := range list {
		uses := strconv.Itoa(in.Uses)
		if in.Uses < 0 {
			uses = "any"
		}
		tokens := "-"
		if in.Tokens {
			tokens = "yes"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", in.ID, config.OrDash(in.Group), config.OrDash(in.Account), tokens, uses,
			in.Expires.Format("2006-01-02 15:04"), forgetText(in.Forget))
	}
	return tw.Flush()
}

// takenNames are the names a machine that joins here cannot have, from the
// config as it is now.
func (a *app) takenNames() []string {
	return fleet.TakenNames(a.freshConfig())
}

// freshConfig is the global config as it is now. The watch service runs for
// days, and a.cfg is the one it started with: a machine or repo added since
// must count. While the config does not load (half edited), it is a.cfg.
func (a *app) freshConfig() config.Config {
	if fresh, err := config.Load(&git.Repo{}); err == nil {
		return fresh
	}
	return a.cfg
}

type joinOptions struct {
	hub, token, name string
	noWatch          bool
	tunnel           bool
}

func parseJoinArgs(args []string) (joinOptions, error) {
	var o joinOptions
	var rest []string
	for i := 0; i < len(args); i++ {
		k, v, hasV := strings.Cut(args[i], "=")
		switch {
		case k == "--name":
			if !hasV {
				if i+1 >= len(args) {
					return o, errors.New("--name needs a value")
				}
				i++
				v = args[i]
			}
			if o.name = fleet.MemberName(v); o.name == "" {
				return o, fmt.Errorf("--name %q: use letters, digits and -", v)
			}
		case args[i] == "--no-watch":
			o.noWatch = true
		case args[i] == "--tunnel":
			o.tunnel = true
		case strings.HasPrefix(args[i], "--"):
			return o, errors.New(joinUsage)
		default:
			rest = append(rest, args[i])
		}
	}
	if len(rest) < 1 || len(rest) > 2 {
		return o, errors.New(joinUsage)
	}
	o.hub = rest[0]
	switch {
	case len(rest) == 2 && rest[1] == "-":
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		o.token = strings.TrimSpace(line)
	case len(rest) == 2:
		o.token = rest[1]
	default:
		o.token = strings.TrimSpace(config.Getenv("HAGOS_JOIN_TOKEN"))
	}
	if o.token == "" {
		return o, errors.New("no token: give it after the hub, in HAGOS_JOIN_TOKEN, or on stdin with -")
	}
	return o, nil
}

// nodeJoin makes this machine a member of the hub at args[0]. It is safe
// to run on every boot: a machine that is a member already keeps its name.
func nodeJoin(args []string) error {
	o, err := parseJoinArgs(args)
	if err != nil {
		return err
	}
	login := os.Getenv("USER")
	if u, err := user.Current(); err == nil && u.Username != "" {
		login = u.Username
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ans, hub, err := fleet.JoinHub(ctx, o.hub, fleet.JoinRequest{
		Token: o.token, Name: config.FirstNonEmpty(o.name, fleet.LocalName()), User: login, Version: version, Tunnel: o.tunnel,
	})
	if err != nil {
		return err
	}
	// What the hub needs here to use this machine: its name, and the hub
	// among those the node API answers. Without them the hub would list a
	// machine it cannot use, so take the membership back.
	keep := func() error {
		if err := os.MkdirAll(config.ConfigHome(), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(fleet.MachineNameFile(), []byte(ans.Name+"\n"), 0o644); err != nil {
			return err
		}
		hub.Forget = ans.Forget
		return fleet.AddHub(hub)
	}
	if err := keep(); err != nil {
		if lerr := fleet.LeaveHubWithToken(ctx, hub.Addr, hub.Token); lerr != nil {
			return fmt.Errorf("joined %s as %s, but could not keep that here: %w\nIt still lists this machine: run hagos machine remove %s there", hub.Name, ans.Name, err, ans.Name)
		}
		return fmt.Errorf("could not keep the membership here, so it was taken back: %w\nThat used the invite once; make a new one on the hub if it was for one machine", err)
	}
	fmt.Printf("Joined %s as %s. It forgets this machine %s.\n", hub.Name, ans.Name, forgetText(ans.Forget))
	// The setup: the hub's config, your git identity, the tokens when the
	// invite carried them, and its build of Hagos. A hub from before
	// step 2 has none; the machine then needs them from elsewhere.
	sctx, scancel := context.WithTimeout(context.Background(), 5*time.Minute) // a build to fetch
	defer scancel()
	if s, err := fleet.FetchSetupWithToken(sctx, hub.Addr, hub.Token, runtime.GOOS, runtime.GOARCH); err != nil {
		fmt.Printf("! no setup from %s: %v\n  It needs the config and tokens another way (hagos machine sync on the hub).\n", hub.Name, err)
	} else if _, err := applySetup(sctx, hub, s, true); err != nil {
		fmt.Printf("! the setup from %s: %v\n", hub.Name, err)
	} else if len(s.Tokens) > 0 {
		fmt.Printf("Took the config and tokens (%s) of %s.\n", strings.Join(config.SortedKeys(s.Tokens), ", "), hub.Name)
	} else {
		fmt.Printf("Took the config of %s.\n", hub.Name)
	}
	migrateOnNode()
	if o.noWatch {
		fmt.Println("The watch service is what the hub talks to. Start it (again) now: hagos watch")
		return nil
	}
	if err := installWatch(); err != nil {
		return fmt.Errorf("joined, but the watch service did not start: %w\nThe hub talks to it. Start it yourself (hagos watch), or join with --no-watch where there is no service manager", err)
	}
	return nil
}

// nodeLeave takes this machine out of the hubs it joined.
func nodeLeave() error {
	var joined []fleet.Hub
	for _, h := range fleet.LoadHubs() {
		if h.Addr != "" {
			joined = append(joined, h)
		}
	}
	if len(joined) == 0 {
		fmt.Println("This machine has not joined a hub.")
		return nil
	}
	// Its work to origin first: the machine is likely to be deleted next.
	if wipWanted() {
		n, failed := pushWipAll(true)
		if n > 0 {
			fmt.Printf("Pushed the work of %d worktree(s) to origin; hagos resume on the hub starts it again.\n", n)
		}
		for _, f := range failed {
			fmt.Printf("! not pushed: %s\n", f)
		}
	}
	failed := 0
	for _, h := range joined {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := fleet.LeaveHubWithToken(ctx, h.Addr, h.Token)
		cancel()
		if err != nil {
			fmt.Printf("! %s: %v\n", h.Name, err)
			failed++
			continue
		}
		if err := fleet.RemoveHub(h.ID); err != nil {
			fmt.Printf("! %s: left, but it is still in %s: %v\n", h.Name, config.Tilde(fleet.HubsPath()), err)
			failed++
			continue
		}
		if _, err := takeHubSecrets("join:"+h.ID, nil); err != nil {
			fmt.Printf("! %s: left, but its tokens are still here (%s): %v\n", h.Name, config.Tilde(secretsPath()), err)
		}
		fmt.Printf("Left %s.\n", h.Name)
	}
	if failed > 0 {
		return fmt.Errorf("%d hub(s) not left: run it again, or on the hub: hagos machine remove %s", failed, fleet.LocalName())
	}
	return nil
}
