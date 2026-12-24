package tunnel

import "github.com/desx/bittle/host"

// Module gives a host the agent's `tunnel` command.
func Module(ts *Tunnels) host.Module {
	return host.Module{
		Name:   "tunnel",
		Prompt: Prompt,
		Commands: map[string]func(c host.Call) int{
			"tunnel": func(c host.Call) int { return ts.Command(c.Args, c.Out) },
		},
	}
}
