// Browser DTOs and their field-level aliases are derived from the OpenAPI contract.
import type { Operation, Run, Session } from "./contract.generated";

export type {
  AuthorizationMode,
  AuditReconciliationResult,
  ChatInput,
  ChatResult,
  Decision,
  DecisionSummary,
  DelegationEvidence,
  DisclosureEvidence,
  Draft,
  Dispatch,
  DraftCreate,
  DraftEdit,
  DraftFields,
  ErrorCode,
  ErrorEnvelope,
  IdentityEvidence,
  Login as LoginInput,
  IssuedMcpToken,
  McpInfo,
  McpToken,
  McpTokenCreate,
  McpTokenKind,
  Operation,
  OperationProposal,
  Order,
  ProductId,
  PresentedProposal,
  ProposalReceipt,
  ProposalTerms,
  PurchaseProposalEdit,
  PurchaseEvidence,
  PurchasingAuthority,
  Quote,
  Ready as ReadyResponse,
  Run,
  RunEvidence,
  RunProgress,
  RunList as RunListResponse,
  RunStep,
  SetPurchasingAuthority as SetPurchasingAuthorityInput,
  ToolTrace,
} from "./contract.generated";

export type DomainId = Session["domainId"];
export type Role = Session["role"];
export type ActionName = Session["actions"][number];
export type OperationStatus = Operation["status"];
export type RunStage = Run["stage"];
export type RunStatus = Run["status"];
export type GrantStatus = NonNullable<Run["grantStatus"]>;
export type RunAction = NonNullable<Run["allowedActions"]>[number];
export type { Session } from "./contract.generated";
