package main

// A harness is the agent CLI that runs the model: Claude Code, Codex, pi.
// The model is named apart from it, as provider/model, so one harness can
// run another provider's model (pi with a Claude model).

// harnesses are the ones agentctl knows how to start, with the herdr agent
// kind of each, which is also its program and its old name in the config.
var harnesses = []struct{ name, kind string }{
	{"claude-code", "claude"},
	{"codex", "codex"},
	{"pi-coding-agent", "pi"},
	{"antigravity", "agy"},
}

// harnessName is the name of a harness from its name or its herdr kind
// ("claude" was the name before). Others keep their name: herdr starts more
// kinds than agentctl knows.
func harnessName(s string) string {
	for _, h := range harnesses {
		if s == h.kind {
			return h.name
		}
	}
	return s
}

// harnessKind is the herdr agent kind of a harness, which is its program.
func harnessKind(s string) string {
	for _, h := range harnesses {
		if s == h.name {
			return h.kind
		}
	}
	return s
}

func harnessNames() []string {
	var names []string
	for _, h := range harnesses {
		names = append(names, h.name)
	}
	return names
}

// harnessKinds are the programs of the harnesses agentctl knows.
func harnessKinds() []string {
	var kinds []string
	for _, h := range harnesses {
		kinds = append(kinds, h.kind)
	}
	return kinds
}

// kind is the herdr agent kind of the configured harness.
func (c Config) kind() string { return harnessKind(c.Harness) }
