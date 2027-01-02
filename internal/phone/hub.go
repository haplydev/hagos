package phone

import (
	"encoding/json"
	"net/http"
	"strings"
	"unicode"
)

// GET /api/hub tells the iOS app (ios/, docs/ios-app-plan.md) that this
// address is a Hagos hub, and what to call it. The app asks before it adds
// a hub, and each time it opens one: beside the page it saved last time,
// which it replaces when the version here is another.

// HubInfo is the answer of GET /api/hub.
type HubInfo struct {
	App     string `json:"app"`     // always "hagos"
	Name    string `json:"name"`    // a name to suggest; "" means use the host
	Version string `json:"version"` // for diagnostics only
	// The app ignores features it does not know.
	Features  []string          `json:"features"`
	APNS      map[string]string `json:"apns,omitempty"`
	APNSHubID string            `json:"apnsHubID,omitempty"`
}

// maxHubName is how long a hub's name may be, in characters.
const maxHubName = 40

// hubRoutes adds the routes only the phone (through tailscale serve) gets,
// not the node API, which serves Mux under /v1/phone/ to other hubs.
func (rm *Server) hubRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/hub", rm.handleHub)
	m.HandleFunc("GET /api/agents/{pane}/approve", rm.handleApprove)
	m.HandleFunc("POST /api/agents/{pane}/approve", rm.handleApprove)
	m.HandleFunc("GET /api/config", rm.handleConfig)
	m.HandleFunc("POST /api/config", rm.handleConfig)
	if rm.deps.Plugins != nil {
		m.HandleFunc("GET /api/config/plugins", rm.handlePluginConfig)
		m.HandleFunc("POST /api/config/plugins/{plugin}", rm.handlePluginConfig)
	}
	if rm.deps.ChangeQueue != nil {
		m.HandleFunc("POST /api/queue/{id}/{action}", rm.handleQueueChange)
	}
	m.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		rm.handleState(w, r, true)
	})
	if rm.deps.RepoChoices != nil {
		m.HandleFunc("POST /api/route", rm.handleRoute)
	}
	rm.callRoutes(m)
	m.HandleFunc("POST /api/push/apns", registerDevice)
	m.HandleFunc("POST /api/push/apns/remove", removeDevice)
}

func (rm *Server) handleHub(w http.ResponseWriter, r *http.Request) {
	name := ""
	if rm.deps.Name != nil {
		name = hubName(rm.deps.Name())
	}
	w.Header().Set("Content-Type", "application/json")
	info := HubInfo{App: "hagos", Name: name, Version: rm.deps.Version, Features: []string{}, APNS: APNSTopics(nil)}
	if len(info.APNS) > 0 {
		// Different tailnet addresses can serve the same hub. This public
		// identifier outlives signing key rotation and changes to Serve.
		if id, err := keyFile("apns-hub-id").make(); err == nil {
			info.APNSHubID = id
			info.Features = append(info.Features, "apns-v1")
		}
	}
	_ = json.NewEncoder(w).Encode(info)
}

// hubName is s as one line of plain text of at most maxHubName characters:
// spaces and line breaks become one space, and control and format
// characters (which could reorder text) go.
func hubName(s string) string {
	var b strings.Builder
	n := 0
	space := false
	for _, c := range strings.TrimSpace(s) {
		if unicode.IsSpace(c) {
			space = true
			continue
		}
		if c == unicode.ReplacementChar || unicode.Is(unicode.Cc, c) || unicode.Is(unicode.Cf, c) {
			continue
		}
		if n >= maxHubName {
			break
		}
		if space && n > 0 {
			if n+1 >= maxHubName {
				break
			}
			b.WriteRune(' ')
			n++
		}
		space = false
		b.WriteRune(c)
		n++
	}
	return b.String()
}

// RepoChoices is a preview. The caller confirms a repo with /api/start.
type RepoChoices struct {
	Repos  []string `json:"repos"`
	Repo   string   `json:"repo"`
	Reason string   `json:"reason"`
}

func (rm *Server) handleRoute(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Text string `json:"text"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "send a short task as JSON", http.StatusBadRequest)
		return
	}

	choices, err := rm.deps.RepoChoices(body.Text)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, choices)
}
