package mcp

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/hosted"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

// SectionConnectors is the prompt section naming the hosted connectors.
const SectionConnectors = "mcp-connectors"

// hostedServers resolves the hosted connectors (DH-D-CONNECT-9) into oauth
// servers of the fleet, and their naming sentences by name. A connector takes
// a server's name; one already configured is refused.
func (c Config) hostedServers() (map[string]ServerConfig, map[string]string, error) {
	out, sentences := map[string]ServerConfig{}, map[string]string{}
	for _, n := range slices.Sorted(maps.Keys(c.Connectors)) {
		if _, taken := c.Servers[n]; taken {
			return nil, nil, fmt.Errorf("%s: connector %q has the name of a configured server", ComponentName, n)
		}
		e, err := hosted.Resolve(n, c.Connectors[n])
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", ComponentName, err)
		}
		out[n] = ServerConfig{URL: e.URL, Disabled: c.Connectors[n].Disabled, Disclosure: e.Disclosure, OAuth: &OAuthConfig{
			Issuer: e.OAuth.Issuer, ClientID: e.OAuth.ClientID, Credential: e.OAuth.Credential.String()}}
		sentences[n] = e.Sentence
	}
	return out, sentences, nil
}

// disclosureOf are the configured disclosures of a server's tools.
var disclosureOf = map[string]tools.Disclosure{"summary": tools.Deferred, "full": tools.Full}

// disclosures maps each server, hosted connectors included, whose entry sets a
// disclosure to that of its tools.
func (c Config) disclosures() map[string]tools.Disclosure {
	all, _, err := c.hostedServers()
	if err != nil {
		all = map[string]ServerConfig{}
	}
	maps.Copy(all, c.Servers)
	out := map[string]tools.Disclosure{}
	for n, s := range all {
		if d, ok := disclosureOf[s.Disclosure]; ok {
			out[n] = d
		}
	}
	return out
}

// nameConnectors adds the section of the sentences of the enabled connectors,
// those in remote, to the prompt while the prompt service is provided.
func nameConnectors(ctx *cordis.Context, cfg Config, remote map[string]ServerConfig) error {
	_, sentences, err := cfg.hostedServers()
	if err != nil {
		return err
	}
	var lines []string
	for _, n := range slices.Sorted(maps.Keys(sentences)) {
		if _, on := remote[n]; on {
			lines = append(lines, sentences[n])
		}
	}
	if len(lines) == 0 {
		return nil
	}
	text := strings.Join(lines, "\n")
	_, err = ctx.Inject([]string{prompt.Key.Name()}, func(c *cordis.Context) error {
		ps, err := prompt.Key.Get(c)
		if err != nil {
			return err
		}
		_, err = ps.Section(c, prompt.Section{Name: SectionConnectors, Order: prompt.OrderMCPInstructions, Literal: true,
			Func: func(prompt.Input) (string, error) { return text, nil }})
		return err
	})
	return err
}
