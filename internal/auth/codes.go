// Package auth is the profile registry and resolver of the pre-v1 auth
// specification: who may pay for an agent's inference, through which route,
// decided deterministically and authorized before any secret is read.
package auth

// Stable error codes (specification chapter 17). They ride on ops.Error.Code
// next to the category so that clients match on them.
const (
	CodeProfileRequired    = "AUTH_PROFILE_REQUIRED"
	CodeProfileNotFound    = "AUTH_PROFILE_NOT_FOUND"
	CodeProfileDisabled    = "AUTH_PROFILE_DISABLED"
	CodeSecretUnavailable  = "AUTH_SECRET_UNAVAILABLE" //nolint:gosec // G101: a code or key name, not a credential
	CodeExpired            = "AUTH_EXPIRED"
	CodeIdentityUnverified = "AUTH_IDENTITY_UNVERIFIED"
	CodePolicyDenied       = "AUTH_POLICY_DENIED"
	CodeProjectNotAuth     = "PROJECT_NOT_AUTHORIZED"
	CodeConfigConflict     = "AUTH_CONFIG_CONFLICT"
	CodeEndpointNotAppr    = "ENDPOINT_NOT_APPROVED"
	CodeModelMappingMiss   = "MODEL_MAPPING_MISSING"
	// CodeModelNotInRoute: the start model of a sandbox is neither a role
	// name nor a model of the gateway route it would launch through
	// (T-0024).
	CodeModelNotInRoute    = "MODEL_NOT_IN_ROUTE"
	CodeContextIncompat    = "CONTEXT_INCOMPATIBLE"
	CodeProviderUnsupp     = "PROVIDER_UNSUPPORTED"
	CodeGatewayUnreachable = "GATEWAY_UNREACHABLE"
	CodeQuotaOrRateLimit   = "QUOTA_OR_RATE_LIMIT"
	CodeAgentBusy          = "AGENT_BUSY"
	CodeNativeMissing      = "NATIVE_SANDBOX_MISSING"
	CodeSwitchFailed       = "SWITCH_FAILED"
	CodeRecoveryRequired   = "RECOVERY_REQUIRED"
	CodeConcurrentOp       = "CONCURRENT_OPERATION"
)
