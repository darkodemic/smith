package services

import (
	"slices"
	"strings"

	"github.com/darkodemic/smith/internal/client"
)

// Commits of a sandbox (ADR-0021, ADR-0035 D6): whom they name and, per
// forge host, whether the sandbox signs them. The daemon says whether a
// key reached the runtime only for a start and for an inspect with the
// checks; every other read leaves the state empty, and the screen then
// says why it does not know.

// commitsOf maps the git identity of a sandbox to the screen type.
func commitsOf(d *client.SandboxDetails) *CommitDetails {
	g := d.GitIdentity
	if g == nil {
		return nil
	}
	out := &CommitDetails{Source: g.DefaultSource, Hosts: []CommitHost{}}
	if g.Default != nil {
		out.Name, out.Email = g.Default.Name, g.Default.Email
	}
	// A row is a host and the profile that serves it: two grants for one
	// host, which the daemon refuses at a start but still shows, stay two
	// rows rather than one that mixes them.
	type row struct{ host, profile string }
	byRow := map[row]int{}
	host := func(name, profile string) *CommitHost {
		i, ok := byRow[row{name, profile}]
		if !ok {
			i = len(out.Hosts)
			byRow[row{name, profile}] = i
			out.Hosts = append(out.Hosts, CommitHost{Host: name, Profile: profile, Signing: SigningNotReported})
		}
		return &out.Hosts[i]
	}
	for _, h := range g.Hosts {
		c := host(h.Host, h.Profile)
		c.Name, c.Email = h.Name, h.Email
	}
	for _, sg := range g.Signing {
		c := host(sg.Host, sg.Profile)
		c.Fingerprint = sg.Fingerprint
		c.Signing = signingState(d.Sandbox.ObservedRuntimeState, sg)
	}
	slices.SortFunc(out.Hosts, func(a, b CommitHost) int {
		if c := strings.Compare(a.Host, b.Host); c != 0 {
			return c
		}
		return strings.Compare(a.Profile, b.Profile)
	})
	return out
}

// signingState is the screen's state of one host. A key without a state
// was not observed: the runtime does not run, is paused, or could not be
// asked.
func signingState(runtime string, sg client.SandboxSigning) string {
	switch {
	case sg.Fingerprint == "" || sg.State == client.SigningNone:
		return SigningNoKey
	case sg.State == client.SigningSigned:
		return SigningSigned
	case sg.State == client.SigningNotStaged:
		return SigningNotStaged
	case strings.EqualFold(runtime, "PAUSED"):
		return SigningPaused
	case strings.EqualFold(runtime, "RUNNING"):
		return SigningUnchecked
	}
	return SigningAtStart
}

// signingNotes are what a create, a start or a resume of a stopped sandbox tells about commit signing, as
// the CLI does after create, up and start: with all, every host whose
// profile has a key; otherwise only a key that did not reach the sandbox.
func signingNotes(d *client.SandboxDetails, all bool) []string {
	c := commitsOf(d)
	if c == nil {
		return nil
	}
	var notes []string
	for _, h := range c.Hosts {
		key := "SSH key " + h.Fingerprint + " of " + h.Profile
		switch h.Signing {
		case SigningNotStaged:
			notes = append(notes, "commits on "+h.Host+" are not signed: the "+key+" did not reach the sandbox (the smithd log says why); an image built before commit signing cannot take it, so refresh the image and upgrade "+d.Sandbox.Name)
		case SigningAtStart:
			if all {
				notes = append(notes, "commits on "+h.Host+" are signed with the "+key+" once the sandbox starts")
			}
		case SigningSigned:
			if !all {
				continue
			}
			if h.Email == "" {
				notes = append(notes, "commits on "+h.Host+" are signed with the "+key+"; the profile has no git identity, so the forge may show them as unverified")
			} else {
				notes = append(notes, "commits on "+h.Host+" are signed with the "+key)
			}
		}
	}
	return notes
}
