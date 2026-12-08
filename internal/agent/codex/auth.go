package codex

import (
	"path"
	"sort"
	"strings"

	"github.com/darkodemic/smith/internal/agent"
	"github.com/darkodemic/smith/internal/auth"
	"github.com/darkodemic/smith/internal/authenv"
	"github.com/darkodemic/smith/internal/ops"
)

// GatewayKeyEnv carries the key of an openai-responses route into the
// launch environment. Codex reads it through the custom provider's env_key
// (ADR-0032 D3): a key in OPENAI_API_KEY alone is not a login for the
// built-in provider (spike S4, 0.153.4), and auth.json stays the ChatGPT
// login's file.
const GatewayKeyEnv = authenv.CodexGatewayKey

// ProviderID is the model provider a managed launch through a route
// configures in argv; `model_providers.<id>` is Codex's documented way to
// reach an OpenAI-compatible endpoint (config-reference, read 2026-10-27).
const ProviderID = "smith"

// IsAuthEnvKey reports whether a variable belongs to the environment
// inventory of a managed Codex launch (authenv, the Codex counterpart of
// the Claude adapter's): anything matching that arrives from the approved
// sandbox environment is a conflict, never a silent override.
func IsAuthEnvKey(k string) bool { return authenv.Codex(k) }

// EnvConflicts implements agent.AuthConsumer.
func (a *Adapter) EnvConflicts(env map[string]string) []string {
	var out []string
	for k := range env {
		if IsAuthEnvKey(k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// AuthEnv implements agent.AuthConsumer. A route of the openai-responses
// protocol (the OpenAI API itself or a gateway speaking it) delivers its
// key as GatewayKeyEnv; the base URL and the model ride in argv
// (providerOverrides), where a secret never goes. Measured offline on
// 0.153.4 (spike S9): Codex then starts without a login screen and without
// auth.json and sends a plain POST /v1/responses with the bearer from the
// environment. The ChatGPT login (codex-subscription, ADR-0032 D2) is not
// delivered yet: its file shape and refresh wait for spike S5 and S6.
func (a *Adapter) AuthEnv(la agent.LaunchAuth) (map[string]string, error) {
	// A ChatGPT login travels as the file CredentialFile names, never
	// through the environment.
	if la.Kind == auth.TypeCodexSubscription {
		return nil, nil
	}
	if la.Kind != auth.KindOpenAIGateway {
		return nil, ops.Newf(ops.CategoryUnsupported, "auth kind %q is not supported by the codex adapter", la.Kind).WithCode(auth.CodeProviderUnsupp)
	}
	if la.Secret.Len() == 0 {
		return nil, ops.New(ops.CategoryPrecondition, "launch credential is empty").WithCode(auth.CodeSecretUnavailable)
	}
	value := string(la.Secret.Bytes())
	if strings.ContainsAny(value, "\x00\n\r") {
		return nil, ops.New(ops.CategoryInvalidInput, "credential contains control characters").WithCode(auth.CodeSecretUnavailable)
	}
	if la.BaseURL == "" {
		return nil, ops.New(ops.CategoryPrecondition, "gateway profile has no approved base URL").WithCode(auth.CodeEndpointNotAppr)
	}
	if la.Models[auth.RolePrimary] == "" {
		return nil, ops.Newf(ops.CategoryPrecondition, "gateway profile maps no model for role %s", auth.RolePrimary).WithCode(auth.CodeModelMappingMiss)
	}
	return map[string]string{GatewayKeyEnv: value}, nil
}

// providerOverrides are the -c overrides that point a managed launch at
// its route: the custom provider with the route's base URL, the key by
// name from the environment, and the Responses wire API, the only one
// Codex documents. The built-in provider with openai_base_url was not
// chosen: it first tries Responses over WebSocket, which a gateway bridge
// does not offer (spike S9, case F). Nil without a gateway route.
func providerOverrides(la *agent.LaunchAuth) []string {
	if la == nil || la.Kind != auth.KindOpenAIGateway {
		return nil
	}
	p := "model_providers." + ProviderID + "."
	return []string{
		"-c", "model_provider=" + tomlBasicString(ProviderID),
		"-c", p + "name=" + tomlBasicString("Smith gateway"),
		"-c", p + "base_url=" + tomlBasicString(la.BaseURL),
		"-c", p + "env_key=" + tomlBasicString(GatewayKeyEnv),
		"-c", p + "wire_api=" + tomlBasicString("responses"),
	}
}

// RouteModel implements agent.ModelRouter. A route maps one model, its
// primary, and Codex takes the model as a plain --model, so only the
// primary role and the map's own model pass: the role is dropped (the
// launch sends the primary itself), the model goes as it is, and anything
// else would reach the gateway verbatim and be refused there as a model
// the key may not use (T-0024, the rule of the Claude adapter). Without a
// route the model passes unchanged.
func (a *Adapter) RouteModel(model string, la agent.LaunchAuth) (string, error) {
	if la.Kind != auth.KindOpenAIGateway {
		return model, nil
	}
	if model == "" || model == auth.RolePrimary {
		return "", nil
	}
	for _, m := range la.Models {
		if m == model {
			return model, nil
		}
	}
	return "", ops.Newf(ops.CategoryPolicy, "start model %q is not in the model map of the gateway route", model).WithCode(auth.CodeModelNotInRoute).
		WithRemediation("use the route's model: " + strings.Join(auth.RouteModelValues(la.Models), ", ") + ", or change the route with `smith auth route set`")
}

// CredentialFile implements agent.CredentialFileConsumer: a ChatGPT login
// is $CODEX_HOME/auth.json, the file `codex login` writes and Codex reads
// and refreshes itself (spike S4 and S5, 16 November 2026).
func (a *Adapter) CredentialFile(spec agent.Spec) string {
	return path.Join(CodexHome(spec.Home), "auth.json")
}

var (
	_ agent.AuthConsumer           = (*Adapter)(nil)
	_ agent.ModelRouter            = (*Adapter)(nil)
	_ agent.CredentialFileConsumer = (*Adapter)(nil)
)
