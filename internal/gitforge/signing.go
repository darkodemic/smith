package gitforge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Commit signing keys on the forge account (ADR-0035 D2). The CLI
// registers a profile's public key at the one moment the token is in
// hand (auth add, auth import); smithd never calls a forge. GitHub takes
// the key through POST /user/ssh_signing_keys, which a fine-grained token
// may use only with the account permission "SSH signing keys" and only
// when the resource owner is the user, never an organisation. GitLab
// takes it through POST /user/keys with usage_type=signing, which the api
// scope of every profile covers. Where the token cannot register, the
// operator adds the key by hand on the account settings page.

// PermSigningKeys is the GitHub account permission "SSH signing keys" as
// the template URL and the stored permission spell it.
const PermSigningKeys = "git_signing_ssh_public_keys"

// SigningKeysWrite is the stored permission a token needs to register a
// signing key on GitHub.
const SigningKeysWrite = PermSigningKeys + "=write"

// SigningSupported reports whether a forge has a documented API and a
// settings page for signing keys; a generic forge has neither.
func SigningSupported(forge string) bool { return forge == ForgeGitHub || forge == ForgeGitLab }

// SigningKeyURL is the account page where the operator adds a signing key
// by hand: GitHub's "New SSH key" form (key type "Signing Key"), GitLab's
// SSH keys page (usage type "Signing").
func SigningKeyURL(forge, host string) string {
	switch forge {
	case ForgeGitHub:
		return "https://" + host + "/settings/ssh/new"
	case ForgeGitLab:
		return "https://" + host + "/-/user_settings/ssh_keys"
	}
	return ""
}

// CanRegisterSigningKey reports whether a token described by the stored
// forge metadata may register a signing key: GitLab always (api scope),
// GitHub only when the resource owner is the operator (ownerIsOrg false)
// and the token asked for the account permission. The forge still has the
// last word: the request may come back 403.
func CanRegisterSigningKey(forge string, ownerIsOrg bool, perms []string) bool {
	switch forge {
	case ForgeGitLab:
		return true
	case ForgeGitHub:
		return !ownerIsOrg && HasPermission(perms, SigningKeysWrite)
	}
	return false
}

// RegisterRequest adds a public key to the account the token belongs to.
type RegisterRequest struct {
	Forge string
	Host  string
	// Token is the credential in hand. It goes into a request header and
	// nowhere else.
	Token string
	// Title is the name the account shows for the key.
	Title string
	// PublicKey is the one-line authorized_keys form.
	PublicKey string
}

// Registration is what the forge recorded.
type Registration struct {
	// ID is the forge's key id, kept for a later delete.
	ID string
}

// Registration errors the caller tells apart: a token without the
// permission (manual step), a key already on an account (treated as
// registered, with a note) and a rejected token.
var (
	ErrSigningKeyForbidden = errors.New("the token may not add SSH signing keys to the account")
	ErrSigningKeyExists    = errors.New("the key is already on an account")
)

// Registrar adds signing keys on a forge. The CLI runs it as the operator;
// tests use a fake.
type Registrar interface {
	RegisterSigningKey(ctx context.Context, req RegisterRequest) (Registration, error)
}

// RegisterSigningKey implements Registrar.
func (v HTTPVerifier) RegisterSigningKey(ctx context.Context, req RegisterRequest) (Registration, error) {
	if req.Token == "" {
		return Registration{}, errors.New("no token to register with")
	}
	if strings.TrimSpace(req.PublicKey) == "" {
		return Registration{}, errors.New("no public key to register")
	}
	switch req.Forge {
	case ForgeGitHub:
		return v.registerGitHub(ctx, req)
	case ForgeGitLab:
		return v.registerGitLab(ctx, req)
	default:
		return Registration{}, ErrVerifyUnsupported
	}
}

// idString reads a numeric or string id from a forge answer.
type idString string

func (s *idString) UnmarshalJSON(b []byte) error {
	var n json.Number
	if err := json.Unmarshal(b, &n); err == nil {
		*s = idString(n.String())
		return nil
	}
	var str string
	if err := json.Unmarshal(b, &str); err != nil {
		return err
	}
	*s = idString(str)
	return nil
}

func (v HTTPVerifier) registerGitHub(ctx context.Context, req RegisterRequest) (Registration, error) {
	body, _ := json.Marshal(map[string]string{"title": req.Title, "key": strings.TrimSpace(req.PublicKey)})
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, v.githubAPI(req.Host)+"/user/ssh_signing_keys", bytes.NewReader(body))
	if err != nil {
		return Registration{}, err
	}
	githubHeaders(r, req.Token)
	r.Header.Set("Content-Type", "application/json")
	status, res, err := v.do(r)
	if err != nil {
		return Registration{}, err
	}
	switch status {
	case http.StatusCreated:
		var doc struct {
			ID idString `json:"id"`
		}
		if err := json.Unmarshal(res, &doc); err != nil || doc.ID == "" {
			return Registration{}, errors.New("the GitHub API answer to the key registration is not the expected JSON")
		}
		return Registration{ID: string(doc.ID)}, nil
	case http.StatusUnauthorized:
		return Registration{}, ErrTokenRejected
	case http.StatusForbidden, http.StatusNotFound:
		// 404 is what GitHub answers a fine-grained token without the
		// account permission; 403 "Resource not accessible" the rest.
		return Registration{}, fmt.Errorf("%w (HTTP %d%s)", ErrSigningKeyForbidden, status, apiMessage(res))
	case http.StatusUnprocessableEntity:
		if strings.Contains(strings.ToLower(string(res)), "already in use") {
			return Registration{}, ErrSigningKeyExists
		}
		return Registration{}, fmt.Errorf("GitHub refused the key (HTTP 422%s)", apiMessage(res))
	}
	return Registration{}, fmt.Errorf("unexpected HTTP %d from the GitHub API%s", status, apiMessage(res))
}

func (v HTTPVerifier) registerGitLab(ctx context.Context, req RegisterRequest) (Registration, error) {
	body, _ := json.Marshal(map[string]string{"title": req.Title, "key": strings.TrimSpace(req.PublicKey), "usage_type": "signing"})
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, v.gitlabAPI(req.Host)+"/user/keys", bytes.NewReader(body))
	if err != nil {
		return Registration{}, err
	}
	gitlabHeaders(r, req.Token)
	r.Header.Set("Content-Type", "application/json")
	status, res, err := v.do(r)
	if err != nil {
		return Registration{}, err
	}
	switch status {
	case http.StatusCreated:
		var doc struct {
			ID idString `json:"id"`
		}
		if err := json.Unmarshal(res, &doc); err != nil || doc.ID == "" {
			return Registration{}, errors.New("the GitLab API answer to the key registration is not the expected JSON")
		}
		return Registration{ID: string(doc.ID)}, nil
	case http.StatusUnauthorized:
		return Registration{}, ErrTokenRejected
	case http.StatusForbidden:
		return Registration{}, fmt.Errorf("%w (HTTP 403%s)", ErrSigningKeyForbidden, apiMessage(res))
	case http.StatusBadRequest:
		if strings.Contains(strings.ToLower(string(res)), "already been taken") {
			return Registration{}, ErrSigningKeyExists
		}
		return Registration{}, fmt.Errorf("GitLab refused the key (HTTP 400%s)", apiMessage(res))
	}
	return Registration{}, fmt.Errorf("unexpected HTTP %d from the GitLab API%s", status, apiMessage(res))
}

// apiMessage extracts the "message" of a forge error body for the error
// text, bounded; empty when there is none.
func apiMessage(body []byte) string {
	var doc struct {
		Message any `json:"message"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.Message == nil {
		return ""
	}
	msg := strings.TrimSpace(fmt.Sprint(doc.Message))
	if msg == "" {
		return ""
	}
	if len(msg) > 200 {
		msg = msg[:200] + "..."
	}
	return ": " + strconv.Quote(msg)
}

// OwnerKind asks GitHub whether a resource owner is a user or an
// organisation, without a token (GET /users/{owner} is public): the
// account permission a signing key needs exists only on a token whose
// resource owner is the user. It returns true for an organisation, false
// for a user, and an error when the forge cannot be asked; the caller then
// assumes an organisation and plans the manual step.
func (v HTTPVerifier) OwnerIsOrg(ctx context.Context, host, owner string) (bool, error) {
	if owner == "" {
		return false, nil
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, v.githubAPI(host)+"/users/"+url.PathEscape(owner), nil)
	if err != nil {
		return false, err
	}
	r.Header.Set("Accept", "application/vnd.github+json")
	r.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	r.Header.Set("User-Agent", "smith-auth-add")
	status, body, err := v.do(r)
	if err != nil {
		return false, err
	}
	if status != http.StatusOK {
		return false, fmt.Errorf("unexpected HTTP %d from the GitHub API for owner %s", status, owner)
	}
	var doc struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || doc.Type == "" {
		return false, errors.New("the GitHub API answer for the owner is not the expected JSON")
	}
	return strings.EqualFold(doc.Type, "Organization"), nil
}

// OwnerClassifier tells a user from an organisation on GitHub; tests use a
// fake.
type OwnerClassifier interface {
	OwnerIsOrg(ctx context.Context, host, owner string) (bool, error)
}
