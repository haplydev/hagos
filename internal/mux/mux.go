package mux

import (
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// Mux is the terminal multiplexer Hagos runs agents in: workspaces (one
// per worktree), tabs in them, and agents in the tabs. Herdr is the default.
// Rex is a proof of concept, picked with backend = "rex" in the config or
// HAGOS_BACKEND=rex. Plain runs agents as plain processes with no terminal
// multiplexer, picked with backend = "plain" or HAGOS_BACKEND=plain.
type Mux interface {
	// Name is "herdr", "rex", or "plain".
	Name() string
	// Here is the workspace Hagos itself runs in, or "" outside the mux.
	Here() string
	// PaneHere is the pane Hagos itself runs in, as Agent.PaneID names
	// it, or "" outside the mux.
	PaneHere() string
	// Installed is nil when the backend's program is there, else an error
	// that says where to get it.
	Installed() error

	WorktreeOpen(repo, path, label string) (*Opened, error)
	WorkspaceCreate(cwd, label string) (*Opened, error)
	WorkspaceClose(workspaceID string) error
	Workspaces() ([]Workspace, error)

	TabCreate(workspaceID, cwd, label string, env map[string]string) (*Opened, error)
	Tabs(workspaceID string) ([]Tab, error)
	TabRename(tabID, label string) error
	TabClose(tabID string) error
	Focus(workspaceID, tabID string) error

	PaneRun(paneID, command string) error
	PaneCwd(pane string) (string, error)
	// ReadScreen reads a pane. history asks for the lines above the screen
	// too, ansi keeps the colors.
	ReadScreen(pane string, history, ansi bool) ([]byte, error)
	SendKeys(pane string, keys ...string) error

	Agents() ([]Agent, error)
	AgentStart(name, kind, paneID string, agentArgs []string) (blocked bool, err error)
	AgentWait(target string, timeout time.Duration, until ...string) (Agent, error)
	AgentPrompt(target, text string) error
}

// BackendEnv is the environment variable that selects the mux backend.
const BackendEnv = "HAGOS_BACKEND"

// New gives the backend to use: HAGOS_BACKEND wins over the config.
func New(backend, session string) Mux {
	if b := config.Getenv(BackendEnv); b != "" {
		backend = b
	}
	return Backend(backend, session)
}

// Backend gives the backend with that name. Anything but "rex" or "plain" is Herdr.
func Backend(backend, session string) Mux {
	switch backend {
	case "rex":
		return Rex{}
	case "plain":
		return Plain{}
	default:
		return Herdr{Session: session}
	}
}

// Look is what the mux has open at one moment.
type Look struct {
	Agents     []Agent
	Workspaces []Workspace
	Tabs       []Tab
}

// SeenTeller is a backend that tells a reply you have seen from one you
// have not: done turns idle when you look at the agent. Herdr does; Rex
// keeps done until the next prompt.
type SeenTeller interface {
	TellsSeen() bool
}

// Attacher is a backend you see by running a program in a terminal.
// AttachHint says how, or "" when Hagos already runs in it.
type Attacher interface {
	AttachHint() string
}

// Looker reads a whole Look in one call. Herdr, Plain and Rex do; a backend
// that cannot is asked for agents, workspaces and tabs one at a time.
type Looker interface {
	Look() (Look, error)
}
