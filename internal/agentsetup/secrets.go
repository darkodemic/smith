package agentsetup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"

	"github.com/darkodemic/smith/internal/auth/secrets"
	"github.com/darkodemic/smith/internal/ops"
)

// SetSecretStore wires the secret store that holds the values of setup
// secrets (ADR-0011); without it secrets cannot be set or resolved.
func (s *Service) SetSecretStore(st secrets.Store) { s.secrets = st }

// SecretRef is the secret store reference of one variable of one setup. It
// is a hash so that any setup and variable name fits the store's alphabet.
func SecretRef(setup, variable string) string {
	sum := sha256.Sum256([]byte(setup + "\x00" + variable))
	return "setup-" + hex.EncodeToString(sum[:12])
}

// revisionSecrets returns the variables a stored revision declares. Only the
// secrets list is decoded, so a manifest whose other parts no longer decode
// still names them; ok is false when not even that list can be read.
func (s *Service) revisionSecrets(ctx context.Context, id string) (vars []string, ok bool, err error) {
	r, err := s.store.GetAgentSetupRevision(ctx, id)
	if err != nil {
		return nil, false, err
	}
	var part struct {
		Secrets []string `json:"secrets"`
	}
	if json.Unmarshal([]byte(r.Manifest), &part) != nil {
		return nil, false, nil
	}
	return part.Secrets, true, nil
}

// SecretState says whether a declared variable has a value.
type SecretState struct {
	Name       string `json:"name"`
	Set        bool   `json:"set"`
	Generation int    `json:"generation,omitempty"`
}

func (s *Service) requireSecrets() error {
	if s.secrets == nil {
		return ops.New(ops.CategoryPrecondition, "the secret store is not available in this daemon")
	}
	return nil
}

// declared returns the secrets the setup's current revision declares,
// after checking the caller owns the setup.
func (s *Service) declared(ctx context.Context, owner, name string) ([]string, error) {
	a, err := s.store.GetAgentSetup(ctx, name)
	if err != nil {
		return nil, err
	}
	if owner != "" && a.Owner != owner {
		return nil, ops.Newf(ops.CategoryUnauthorized, "setup %s belongs to another account (%s)", name, a.Owner)
	}
	if a.CurrentRevision == "" {
		return nil, nil
	}
	rev, err := s.Revision(ctx, a.CurrentRevision)
	if err != nil {
		return nil, err
	}
	return rev.Secrets, nil
}

// SetSecret stores the value of a variable the setup declares. A value is
// replaced, never shown again.
func (s *Service) SetSecret(ctx context.Context, owner, name, variable string, value []byte) (*SecretState, error) {
	if err := s.requireSecrets(); err != nil {
		return nil, err
	}
	vars, err := s.declared(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	if !contains(vars, variable) {
		return nil, ops.Newf(ops.CategoryInvalidInput, "setup %s does not declare the secret %s", name, variable).
			WithRemediation("add it under secrets in the manifest and push the setup first")
	}
	if bytes.ContainsAny(value, "\x00\n\r") {
		// Neither adapter can carry such a value: it travels as one
		// environment variable, and the launch refuses newlines there.
		// Refusing it here keeps a multi-line key out of the store rather
		// than letting the agent start fail with the value in its error.
		return nil, ops.Newf(ops.CategoryInvalidInput, "the value of %s contains a newline or NUL byte, which an environment variable cannot carry", variable).
			WithRemediation("store a single-line value (for a multi-line key, base64 it and decode it in the sandbox)")
	}
	ref := SecretRef(name, variable)
	gen, err := s.secrets.Current(ctx, ref)
	switch {
	case err == nil && gen > 0:
		gen, err = s.secrets.Replace(ctx, ref, value)
	case err == nil || errors.Is(err, secrets.ErrNotFound):
		gen, err = s.secrets.Import(ctx, ref, value)
	}
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInvalidInput, err, "the value of "+variable+" could not be stored")
	}
	return &SecretState{Name: variable, Set: true, Generation: gen}, nil
}

// Secrets lists the setup's declared secrets and whether each has a value.
func (s *Service) Secrets(ctx context.Context, name string) ([]SecretState, error) {
	vars, err := s.declared(ctx, "", name)
	if err != nil {
		return nil, err
	}
	out := make([]SecretState, 0, len(vars))
	for _, v := range vars {
		st := SecretState{Name: v}
		if s.secrets != nil {
			if gen, err := s.secrets.Current(ctx, SecretRef(name, v)); err == nil && gen > 0 {
				st.Set, st.Generation = true, gen
			}
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// RemoveSecret deletes the value of a variable.
func (s *Service) RemoveSecret(ctx context.Context, owner, name, variable string) error {
	if err := s.requireSecrets(); err != nil {
		return err
	}
	if _, err := s.declared(ctx, owner, name); err != nil {
		return err
	}
	if err := s.secrets.Remove(ctx, SecretRef(name, variable)); err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return ops.Wrap(ops.CategoryBackend, err, "the value of "+variable+" could not be removed")
	}
	return nil
}

// ResolveSecrets returns the values of the variables a revision declares
// for one launch, and the names that have none yet.
func (s *Service) ResolveSecrets(ctx context.Context, rev *Revision) (map[string]secrets.Secret, []string) {
	out := map[string]secrets.Secret{}
	var missing []string
	for _, v := range rev.Secrets {
		if s.secrets == nil {
			missing = append(missing, v)
			continue
		}
		ref := SecretRef(rev.Setup, v)
		gen, err := s.secrets.Current(ctx, ref)
		if err != nil || gen == 0 {
			missing = append(missing, v)
			continue
		}
		val, err := s.secrets.Resolve(ctx, ref, gen)
		if err != nil {
			missing = append(missing, v)
			continue
		}
		out[v] = val
	}
	return out, missing
}
