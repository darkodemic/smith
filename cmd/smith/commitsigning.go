package main

import (
	"github.com/darkodemic/smith/internal/gitident"
	"github.com/darkodemic/smith/internal/sandbox"
)

// Commit signing of a sandbox as create, up and inspect show it (ADR-0035
// D6): per forge host, the key of the git-forge profile that serves it and
// whether the sandbox signs with it.

// commitSigningText renders one host of the sandbox info. warn marks a
// state the operator must not miss: the profile has a key and the sandbox
// does not sign with it. Without a key there is nothing to say after a
// create; inspect says so.
func commitSigningText(info *sandbox.SandboxInfo, h gitident.HostSigning) (text string, warn bool) {
	key := "ssh key " + h.Fingerprint + " (profile " + h.Profile + ")"
	switch h.State {
	case gitident.SigningNone:
		return "none (profile " + h.Profile + " has no signing key; make one with `smith auth set " + h.Profile + " --signing`)", false
	case gitident.SigningNotStaged:
		// The daemon log has the reason; the one an operator meets is an
		// image from before commit signing.
		return "not staged, commits are not signed: " + key + " did not reach the sandbox (the smithd log says why); an image built before commit signing cannot take it: rebuild the image and run `smith upgrade " + info.Sandbox.Name + "`", true
	case gitident.SigningSigned:
		if info.GitIdentity.HostIdentityOf(h.Host) == nil {
			return key + "; the profile has no git identity, so the forge may show the commits as unverified", false
		}
		return key, false
	}
	// No state: the runtime was not asked. A paused one cannot answer; a
	// sandbox that does not run holds no key, because the tmpfs is gone.
	if info.Sandbox.ObservedRuntimeState == string(sandbox.RuntimePaused) {
		return key + ", not checked while the sandbox is paused", false
	}
	return key + ", staged when the sandbox starts", false
}

// describeCommitSigning tells, when create or up made a sandbox, which
// hosts sign commits. It runs after the start, because only the started
// runtime shows whether the key arrived; a create without a start says
// that the key waits for the start. A profile without a key says nothing.
func (a *app) describeCommitSigning(info *sandbox.SandboxInfo) {
	a.commitSigningLines(info, false)
}

// warnCommitSigning says, after a plain start, only what went wrong: a key
// that did not reach the sandbox.
func (a *app) warnCommitSigning(info *sandbox.SandboxInfo) {
	a.commitSigningLines(info, true)
}

func (a *app) commitSigningLines(info *sandbox.SandboxInfo, warningsOnly bool) {
	if info == nil || info.GitIdentity == nil {
		return
	}
	u := a.out()
	for _, h := range info.GitIdentity.Signing {
		if !h.HasKey() {
			continue
		}
		text, warn := commitSigningText(info, h)
		switch {
		case warn:
			u.Note("commit signing on " + h.Host + ": " + text)
		case !warningsOnly:
			u.Info("commit signing on " + h.Host + ": " + text)
		}
	}
}

// sandboxCommitSigningPairs are the commit signing lines of inspect, one
// per forge host that could sign.
func sandboxCommitSigningPairs(info *sandbox.SandboxInfo) [][2]string {
	if info == nil || info.GitIdentity == nil {
		return nil
	}
	var pairs [][2]string
	for _, h := range info.GitIdentity.Signing {
		text, _ := commitSigningText(info, h)
		if h.State == gitident.SigningSigned {
			text = "signed, " + text
		}
		pairs = append(pairs, [2]string{"commit signing on " + h.Host, text})
	}
	return pairs
}
