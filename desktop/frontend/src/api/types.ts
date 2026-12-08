// The types the screens work with are the screen types of the Go package
// services, as the bindings generator writes them: one source for both
// sides. Nothing else of the generated bindings is imported outside
// api/wails.ts.
export type {
  AccessDetails,
  AccessKeyAdded,
  AccessKeyInput,
  AccessKeyRevoked,
  AccessKeyRow,
  ActionRequest,
  ActionResult,
  AgentDetails,
  AuthDetails,
  BackendInfo,
  CommitDetails,
  CommitHost,
  CreateInput,
  DefaultChange,
  DeviceOutput,
  EgressDestinationRow,
  EgressRow,
  EgressView,
  FleetSnapshot,
  FolderSandboxInput,
  FolderStarted,
  ForgeAddInput,
  ForgeAdded,
  ForgeInput,
  ForgePlanView,
  ForgeRenewInput,
  ForgeView,
  ForwardRow,
  ForwardStarted,
  GitIdentityView,
  HostInfo,
  ImageComponent,
  ImageInfo,
  ImportRequest,
  LoginInput,
  LoginStarted,
  ModelChoice,
  NewProfileInput,
  Problem,
  ProfileChanged,
  ProfileCheckRow,
  ProfileKind,
  ProfileRoute,
  ProfileView,
  ProjectDefaultsInput,
  ProjectDefaultsRow,
  ProjectGrantRow,
  ProjectRepoInput,
  ProjectRepoRow,
  ProjectView,
  RemoteInput,
  RemoteRow,
  RemoteSyncResult,
  RemotesView,
  RouteInput,
  RouteProtocol,
  SetupDetailView,
  SetupGrantRow,
  SetupSecretInput,
  SetupSecretRow,
  SetupView,
  SwitchPlanView,
  Progress,
  PurgePlan,
  RepoDetails,
  ExplainView,
  ProjectRotationInput,
  ProjectRotationSet,
  RepoConfigView,
  ReconcileView,
  RefreshCheckView,
  RotationDetails,
  UnreferencedView,
  RotationSet,
  SetupRemoved,
  RunDetails,
  SandboxDetails,
  SandboxLogs,
  SandboxRow,
  SetupDetails,
  Target,
  TaskDetails,
  UpgradeCheckRow,
  UsageRow,
  UsageView,
  UsageWindowRow,
  UpgradePlanView,
  Usage,
} from "../../bindings/github.com/darkodemic/smith/desktop/services/models";

import type { Problem } from "../../bindings/github.com/darkodemic/smith/desktop/services/models";

/** ApiError is how every failed call of SmithAPI rejects. */
export class ApiError extends Error {
  readonly problem: Problem;

  constructor(problem: Problem) {
    super(problem.message);
    this.name = "ApiError";
    this.problem = problem;
  }
}

/** problemOf turns whatever a call rejected with into a Problem to show. */
export function problemOf(err: unknown): Problem {
  if (err instanceof ApiError) return err.problem;
  const message = err instanceof Error ? err.message : String(err);
  return { category: "internal", message, remediation: "" };
}
