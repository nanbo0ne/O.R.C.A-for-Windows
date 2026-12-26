// Wire contract - mirrors desktop/wire.go (itself mirroring internal/serve/wire.go).
// One event channel carries every kind; `kind` discriminates the payload.

export type EventKind =
  | "turn_started"
  | "reasoning"
  | "text"
  | "message"
  | "tool_dispatch"
  | "tool_result"
  | "tool_progress"
  | "usage"
  | "notice"
  | "phase"
  | "approval_request"
  | "approval_resolved"
  | "ask_request"
  | "turn_done"
  | "compaction_started"
  | "compaction_done"
  | "retrying"
  | "external_user"
  | "session_updated"
  | "steer"
  | "answer_committed"
  | "item_started"
  | "item_delta"
  | "item_completed";

export type TurnOutcome = "success" | "failed" | "cancelled" | "interrupted" | "background";
export type TurnItemType = "user_message" | "agent_message" | "reasoning" | "tool" | "plan" | "notice" | "compaction";
export type TurnItemStatus = "started" | "streaming" | "completed" | "failed";

export interface WireCompaction {
  trigger?: string; // "auto" | "manual"
  messages?: number; // done: how many messages were folded into the summary
  summary?: string; // done: the briefing (empty on an aborted pass)
  archive?: string; // done: archive path, if any
}

export interface WireProfile {
  model?: string;
  effort?: string;
}

export interface WireTool {
  id?: string;
  name: string;
  args?: string;
  output?: string;
  err?: string;
  readOnly: boolean;
  truncated?: boolean;
  durationMs?: number;
  partial?: boolean; // an early dispatch (name only) - a full one with args follows
  parentId?: string; // set on a sub-agent's calls - the parent `task` call's id
  profile?: WireProfile; // subagent model/effort resolved for this call
}

export interface WireUsage {
  composition?: ContextComposition;
  promptTokens: number;
  completionTokens: number;
  totalTokens: number;
  cacheHitTokens: number;
  cacheMissTokens: number;
  reasoningTokens?: number;
  reasoningTokensAvailable?: boolean;
  // Session-cumulative cache tokens - the status bar shows the aggregate
  // hit-rate (hit/(hit+miss)), steadier than the single-turn cacheHitTokens.
  sessionCacheHitTokens: number;
  sessionCacheMissTokens: number;
  cost?: number;
  costAvailable?: boolean;
  currency?: string;
  // Deprecated compatibility alias. Prefer cost + currency.
  costUsd?: number;
}

export interface WireApproval {
  id: string;
  tool: string;
  subject: string;
}

export interface WireAskOption {
  label: string;
  description?: string;
}

export interface WireAskQuestion {
  id: string;
  header?: string;
  prompt: string;
  options: WireAskOption[];
  multi?: boolean;
}

export interface WireAsk {
  id: string;
  async?: boolean;
  questions: WireAskQuestion[];
}

// QuestionAnswer is the reply for one question, sent back via AnswerQuestion.
export interface QuestionAnswer {
  questionId: string;
  selected: string[];
}

export interface WireEvent {
  kind: EventKind;
  turnId?: string;
  itemId?: string;
  messageId?: string;
  finalItemId?: string;
  finalMessageId?: string;
  itemType?: TurnItemType;
  itemStatus?: TurnItemStatus;
  outcome?: TurnOutcome;
  // TurnDone carries the backend-authoritative aggregate for this turn. The
  // cost flag is deliberately separate so clients never infer official pricing.
  turnTokens?: number;
  turnCost?: number;
  turnCurrency?: string;
  turnCostAvailable?: boolean;
  text?: string;
  reasoning?: string;
  level?: "info" | "warn";
  tool?: WireTool;
  usage?: WireUsage;
  approval?: WireApproval;
  approvalId?: string;
  ask?: WireAsk;
  compaction?: WireCompaction;
  err?: string;
  retryAttempt?: number;
  retryMax?: number;
  // Tab routing: set by the Go-side tabEventSink so multi-tab frontends
  // route each event to the correct per-tab reducer.
  tabId?: string;
  sessionHitTokens?: number;
  sessionMissTokens?: number;
  sessionCost?: number;
  costAvailable?: boolean;
  sessionCurrency?: string;
  // Deprecated compatibility alias. Prefer sessionCost + sessionCurrency.
  sessionCostUsd?: number;
}

// Tab management types (desktop/tabs.go).
export interface TabMeta {
  id: string;
  tabType?: "session" | "file";
  scope: string;
  workspaceRoot: string;
  workspaceName: string;
  topicId: string;
  topicTitle: string;
  draft?: boolean;
  draftHasPages?: boolean;
  filePath?: string;
  projectColor?: string;
  label: string;
  ready: boolean;
  running: boolean;
  turnId?: string;
  cancelRequested?: boolean;
  outcome?: TurnOutcome;
  mode: Mode;
  collaborationMode?: CollaborationMode;
  toolApprovalMode?: ToolApprovalMode;
  askWorkflowEnabled?: boolean;
  stepThinkingEnabled?: boolean;
  promptMode?: PromptMode;
  enhancedModeEnabled?: boolean;
  paused?: boolean;
  goal?: string;
  goalStatus?: GoalStatus;
  startupErr?: string;
  readOnly?: boolean;
  active: boolean;
  cwd: string;
}

export interface ProjectNode {
  key: string;
  kind: "project" | "topic" | "global_folder" | "global_topic" | "orca_topic" | "pinned_folder";
  label: string;
  root?: string;
  topicId?: string;
  projectColor?: string;
  turns?: number;
  createdAt?: number;
  lastActivityAt?: number;
  open?: boolean;
  running?: boolean;
  status?: ProjectTopicStatus;
  pinned?: boolean;
  readOnly?: boolean;
  primary?: boolean;
  projectPath?: string | null;
  children?: ProjectNode[];
}

export type ProjectTopicStatus = "thinking" | "streaming" | "waiting_confirmation" | "paused" | "error";

export interface TopicMeta {
  id: string;
  title: string;
  createdAt: number;
}

export interface ToolLibrarySettings {
  threadManagementEnabled: boolean;
  webSearchEnabled: boolean;
  replRuntimeEnabled: boolean;
  documentToolsEnabled: boolean;
  hostSystemToolsEnabled: boolean;
  conversationSearchEnabled: boolean;
  proactiveToolUseEnabled: boolean;
}

export interface SessionStats {
  latestTurn?: {
    turnId: string;
    ttftMs: number | null;
    outputTPS: number | null;
    decodeMs: number;
    completionTokens: number;
    reasoningTokens: number | null;
    reasoningMs: number | null;
    reasoningPartial: boolean;
    samples: number;
    requests: number;
  };
  promptTokens: number;
  completionTokens: number;
  totalTokens: number;
  reasoningTokens: number;
  reasoningTokensAvailable: boolean;
  reasoningTokensPartial: boolean;
  cacheHitTokens: number;
  cacheMissTokens: number;
  requestCount: number;
  usageRequestCount: number;
  promptTokensComplete?: boolean;
  completionTokensComplete?: boolean;
  totalTokensComplete?: boolean;
  cacheHitTokensComplete?: boolean;
  turnCount: number;
  toolCount: number;
  toolDurationMs: number;
  modelDurationMs: number;
  averageTTFTMs: number | null;
  outputTPS: number | null;
  ttftSampleCount: number;
  outputTPSSampleCount: number;
  modelDurationSampleCount: number;
  missing: string[] | null;
}

export type ContextComposition = Partial<Record<"system" | "tools" | "reasoning" | "assistant" | "user" | "tool" | "other", number>>;

export interface ContextPanelInfo {
  composition?: ContextComposition;
  sessionStats?: SessionStats;
  contextUsedAvailable?: boolean;
  contextUsedSource?: string;
  usedTokens: number;
  windowTokens: number;
  windowConfirmed?: boolean;
  windowSource?: string;
  modelRef?: string;
  promptTokens: number;
  completionTokens: number;
  totalTokens: number;
  reasoningTokens: number;
  reasoningTokensAvailable?: boolean;
  lastRequestAvailable?: boolean;
  lastRequestTotalTokens?: number;
  cacheHitTokens: number;
  cacheMissTokens: number;
  sessionPromptTokens?: number;
  sessionCompletionTokens?: number;
  sessionReasoningTokens?: number;
  sessionReasoningTokensAvailable?: boolean;
  sessionReasoningTokensPartial?: boolean;
  sessionCacheHitTokens?: number;
  sessionCacheMissTokens?: number;
  requestCount?: number;
  elapsedMs?: number;
  sessionCost?: number;
  costAvailable?: boolean;
  sessionCurrency?: string;
  // Deprecated compatibility alias. Prefer sessionCost + sessionCurrency.
  sessionCostUsd?: number;
  mock?: boolean;
  readFiles: ReadFileRecord[];
  changedFiles: ChangedFileInfo[];
}

export interface ReadFileRecord {
  path: string;
  turn: number;
  time: number;
  offset?: number;
  limit?: number;
  truncated?: boolean;
}

export interface ChangedFileInfo {
  path: string;
  oldPath?: string;
  sources: string[];
  gitStatus?: string;
  turns: number[];
  latestPrompt?: string;
  latestTime?: number;
}

// Bound-method payloads (desktop/app.go).
export interface HistoryMessage {
  role: string;
  content: string;
  reasoning?: string;
  level?: "info" | "warn" | "legacy";
  toolCalls?: HistoryToolCall[];
  toolStatus?: "done" | "error" | "stopped";
  toolError?: string;
  toolCallId?: string;
  toolName?: string;
  pending?: boolean;
  trigger?: string;
  messages?: number;
  summary?: string;
  archive?: string;
  turnId?: string;
  itemId?: string;
  messageId?: string;
  final?: boolean;
  outcome?: TurnOutcome;
  elapsedMs?: number;
  tokens?: number;
  cost?: number;
  currency?: string;
  costAvailable?: boolean;
  finalMessageId?: string;
  switchId?: string;
  switchFromMode?: PromptMode;
  switchToMode?: PromptMode;
  switchAppliedMode?: PromptMode;
  switchPhase?: RuntimeSwitchPhase;
  switchProgress?: number;
  switchStartedAt?: number;
  switchCompletedAt?: number;
  switchError?: string;
}

export interface HistoryToolCall {
  id: string;
  name: string;
  arguments: string;
}

// CheckpointMeta is one rewind point (a user turn) for the rewind UI.
export interface CheckpointMeta {
  turn: number;
  prompt: string;
  files: string[];
  time: number; // unix ms
  canCode?: boolean;
  canConversation?: boolean;
}

// SessionMeta is one saved session for the history panel.
export interface SessionMeta {
  path: string;
  preview: string;
  title?: string; // user-chosen name; falls back to preview when empty
  turns: number;
  createdAt: number; // unix milliseconds
  lastActivityAt: number; // unix milliseconds
  modTime: number; // compatibility alias for lastActivityAt
  deletedAt?: number; // unix milliseconds, present for trashed sessions
  current: boolean;
  open: boolean;
  scope?: string;       // "project" | "global"; empty for legacy -> treated as "global"
  workspaceRoot?: string;
  topicId?: string;
  topicTitle?: string;
}

// SessionReference is a session selected via @ past:chats for context injection.
export interface SessionReference {
  path: string;
  title: string;
  preview?: string;
  turns?: number;
  createdAt?: number;
  lastActivityAt?: number;
}

export interface WorkspaceView {
  path: string;
  name: string;
  current: boolean;
}

export interface ContextInfo {
  composition?: ContextComposition;
  sessionStats?: SessionStats;
  contextUsedAvailable?: boolean;
  contextUsedSource?: string;
  used: number;
  window: number;
  windowConfirmed?: boolean;
  windowSource?: string;
  modelRef?: string;
  sessionTokens: number;
  compactRatio?: number;
  promptTokens?: number;
  completionTokens?: number;
  totalTokens?: number;
  reasoningTokens?: number;
  reasoningTokensAvailable?: boolean;
  cacheHitTokens?: number;
  cacheMissTokens?: number;
  sessionPromptTokens?: number;
  sessionCompletionTokens?: number;
  sessionReasoningTokens?: number;
  sessionReasoningTokensAvailable?: boolean;
  sessionReasoningTokensPartial?: boolean;
  sessionCacheHitTokens?: number;
  sessionCacheMissTokens?: number;
  requestCount?: number;
  elapsedMs?: number;
  sessionCost?: number;
  costAvailable?: boolean;
  sessionCurrency?: string;
  // Deprecated compatibility alias. Prefer sessionCost + sessionCurrency.
  sessionCostUsd?: number;
}

export interface Meta {
  scope?: string;
  label: string;
  ready: boolean;
  startupErr?: string;
  modelUnavailable?: boolean;
  needsModel?: boolean;
  eventChannel: string;
  cwd: string;
  autoApproveTools?: boolean;
  bypass?: boolean; // legacy JSON key for YOLO/full-access tool auto-approval
  toolApprovalMode?: ToolApprovalMode;
  askWorkflowEnabled?: boolean;
  stepThinkingEnabled?: boolean;
  promptMode?: PromptMode;
  enhancedModeEnabled?: boolean;
  paused?: boolean;
  goal?: string;
  goalStatus?: GoalStatus;
  readOnly?: boolean;
  automationFullAccessApproved?: boolean;
}

export type CollaborationMode = "normal" | "plan" | "goal";
export type ToolApprovalMode = "ask" | "auto" | "yolo";
export type PromptMode = "coding" | "assistant";
export interface TurnStatus { running: boolean; turnId?: string; cancelRequested?: boolean; outcome?: TurnOutcome }
// An accepted queued alias can resolve to the actual turnId here. Subsequent
// cancellation status polling must follow that acknowledged identity.
export interface CancelAck extends TurnStatus { accepted: boolean }
export type RuntimeSwitchPhase = "preparing" | "building" | "restoring" | "swapping" | "completed" | "failed" | "interrupted";
export interface RuntimeSwitchResult {
  requestedMode: PromptMode;
  appliedMode?: PromptMode;
  generation?: number;
  completed: boolean;
}
export interface RuntimeSwitchProgress {
  tabId: string;
  switchId: string;
  generation: number;
  fromMode: PromptMode;
  toMode: PromptMode;
  appliedMode?: PromptMode;
  phase: RuntimeSwitchPhase;
  progress: number;
  recorded: boolean;
  startedAt: number;
  completedAt?: number;
  error?: string;
}
export type VisionMode = "off" | "auto" | "on";
export type VisionCapabilityStatus = "supported" | "unsupported" | "unknown" | "probing";
export type VisionCapabilityOverride = "auto" | "supported" | "unsupported";
export interface VisionCapability {
  modelRef: string;
  key: string;
  status: VisionCapabilityStatus;
  automaticStatus?: VisionCapabilityStatus;
  checkedAt?: number;
  reason?: string;
  attempts?: number;
  source?: "probe" | "metadata" | "manual";
  override?: VisionCapabilityOverride;
}
export interface ProductCapabilities {
  edition: "engineering" | "assistant" | string;
	promptModes: PromptMode[];
	conversationModes?: PromptMode[];
	orcaEnabled?: boolean;
  assistantMemoryEnabled: boolean;
  automationWorkspaceEnabled?: boolean;
}
export type GoalStatus = "running" | "complete" | "blocked" | "stopped";

export function normalizeCollaborationMode(mode?: string, goal?: string, legacyMode?: Mode): CollaborationMode {
  if (mode === "plan" || mode === "goal" || mode === "normal") return mode;
  if (legacyMode && modeHasPlan(legacyMode)) return "plan";
  if ((goal ?? "").trim()) return "goal";
  return "normal";
}

export function normalizeToolApprovalMode(mode?: string, legacyMode?: Mode, legacyAutoApproveTools?: boolean): ToolApprovalMode {
  if (mode === "auto" || mode === "yolo" || mode === "ask") return mode;
  if (legacyAutoApproveTools || (legacyMode && modeHasAutoApproveTools(legacyMode))) return "yolo";
  return "ask";
}

// Mode is the compatibility string for two independent composer axes:
// plan (read-only/user-plan gate) and yolo/full access (tool auto-approval).
export type Mode = "normal" | "plan" | "yolo" | "plan-yolo";

export function normalizeMode(mode?: string): Mode {
  if (mode === "plan" || mode === "yolo" || mode === "plan-yolo" || mode === "yolo-plan") {
    return mode === "yolo-plan" ? "plan-yolo" : mode;
  }
  return "normal";
}

export function modeHasPlan(mode: Mode): boolean {
  return mode === "plan" || mode === "plan-yolo";
}

export function modeHasAutoApproveTools(mode: Mode): boolean {
  return mode === "yolo" || mode === "plan-yolo";
}

export function modeFromAxes(plan: boolean, autoApproveTools: boolean): Mode {
  if (plan && autoApproveTools) return "plan-yolo";
  if (plan) return "plan";
  if (autoApproveTools) return "yolo";
  return "normal";
}

export function modeWithPlan(mode: Mode, plan: boolean): Mode {
  return modeFromAxes(plan, modeHasAutoApproveTools(mode));
}

export function modeWithAutoApproveTools(mode: Mode, autoApproveTools: boolean): Mode {
  return modeFromAxes(modeHasPlan(mode), autoApproveTools);
}

export interface CommandInfo {
  name: string; // without the leading slash
  description: string;
  hint?: string;
  kind: "builtin" | "custom" | "mcp" | "skill";
}

export interface DirEntry {
  name: string;
  isDir: boolean;
}

export interface DroppedItem {
  kind: "workspace" | "attachment";
  path: string;
  isDir?: boolean;
  previewUrl?: string;
}

export interface FilePreview {
  path: string;
  body: string;
  size: number;
  truncated: boolean;
  binary: boolean;
  kind?: "image" | "pdf";
  mime?: string;
  url?: string;
  err?: string;
}

export interface WorkspaceChangeView {
  path: string;
  oldPath?: string;
  sources: string[];
  gitStatus?: string;
  turns?: number[];
  latestPrompt?: string;
  latestTime?: number;
}

export interface WorkspaceChangesView {
  files: WorkspaceChangeView[];
  gitAvailable: boolean;
  gitErr?: string;
  gitBranch?: string;
}

export interface GitCommitView {
  hash: string;
  author: string;
  date: string;
  message: string;
}

export interface GitCommitDetailView {
  diff?: string;
  files?: string[];
}

export interface ComposerInsertRequest {
  id: number;
  text: string;
  mode?: "insert" | "replace";
}

export interface AutomationView {
  id: string;
  label: string;
  kind: string;
  schedule: string;
  action: string;
  createdAt: string;
  lastRunAt?: string;
  nextRunAt?: string;
  status: string;
  result?: string;
  error?: string;
  intervalSeconds?: number;
  dailyTime?: string;
  weeklyDay?: string;
  weeklyTime?: string;
  monitor?: string;
}

export interface SideChatMessage {
  id: string;
  role: "user" | "assistant";
  content: string;
  createdAt: number;
}

// MCP & Skills drawer (desktop/app.go Capabilities) - the GUI counterpart to
// /mcp + /skill: connected/failed servers and discoverable skills.
export interface ServerView {
  name: string;
  transport: string;
  status: "connected" | "deferred" | "failed" | "initializing" | "disabled";
  builtIn?: boolean;
  configured?: boolean;
  autoStart: boolean;
  tier?: "lazy" | "background" | "eager" | string;
  command?: string;
  args?: string[];
  url?: string;
  envKeys?: string[];
  tools: number;
  prompts: number;
  resources: number;
  error?: string;
  toolList?: MCPToolView[];
  authStatus?: "none" | "possible" | "required" | string;
  authUrl?: string;
  authConfigured?: boolean;
}
export interface MCPToolView {
  name: string;
  description: string;
}
export interface SkillView {
  name: string;
  description: string;
  scope: string;
  runAs: string;
  enabled: boolean;
}
export interface SkillRootSkillView {
  name: string;
  description: string;
  scope: string;
  runAs: string;
}
export interface SkillRootView {
  dir: string;
  scope: string;
  priority: number;
  status: string;
  configured: boolean;
  removable: boolean;
  skills: number;
  skillItems?: SkillRootSkillView[];
  warning?: string;
}
export interface CapabilitiesView {
  servers: ServerView[];
  skills: SkillView[];
  skillRoots: SkillRootView[];
}
export interface MCPServerInput {
  name: string;
  transport: string; // stdio | http | sse
  command: string;
  args: string[];
  url: string;
  env?: Record<string, string> | null;
}

export interface ModelInfo {
  displayName?: string;
  ref: string; // "provider/model" - pass to SetModel
  provider: string;
  model: string;
  current: boolean;
  // Optional at the frontend boundary so older desktop bridges and persisted
  // mock fixtures remain readable during an in-place V2/V3 upgrade.
  contextWindow?: number;
  contextWindowConfirmed?: boolean;
  contextSource?: string;
  vision?: "supported" | "unsupported" | "unknown" | string;
  toolUse?: "supported" | "unsupported" | "unknown" | string;
  structuredOutput?: "supported" | "unsupported" | "unknown" | string;
  pricingAvailable?: boolean;
  currency?: string;
  metadataSource?: string;
}

export interface EffortInfo {
  source?: "manual" | "catalog" | "disabled";
  supported: boolean;
  current: string; // "auto" | "low" | "medium" | "high" | "xhigh" | "max"
  default: string;
  levels: string[];
}

// Slash sub-command / argument completion (desktop/app.go SlashArgs). Mirrors the
// CLI's arg hints so the composer can suggest e.g. /skill -> list/show/new/paths.
export interface SlashArgItem {
  label: string;
  insert: string; // token to place at the current position
  hint: string;
  descend: boolean; // re-open the menu one level deeper after accepting
}
export interface SlashArgsResult {
  items: SlashArgItem[];
  from: number; // byte offset where the current token begins
}

// Memory panel payloads (desktop/app.go MemoryView).
export interface MemoryDoc {
  path: string;
  scope: string; // "user" | "ancestor" | "project" | "local"
  body: string;
}

export interface MemoryFact {
  name: string;
  title?: string;
  description: string;
  type: string; // "user" | "feedback" | "project" | "reference"
  body: string;
  profile?: string; // "assistant" | "shared-agent"
  source?: string; // "manual" | "tool" | "auto"
  createdAt?: string;
  updatedAt?: string;
  confidence?: number;
  lastEvidenceAt?: string;
}

export interface MemoryScope {
  scope: string; // "user" | "project" | "local"
  path: string;
}

export interface MemoryView {
  docs: MemoryDoc[];
  facts: MemoryFact[];
  scopes: MemoryScope[];
  storeDir: string;
  available: boolean;
}

export interface AssistantMemorySettings {
  assistantAutoMemoryEnabled: boolean;
  assistantMemoryRecallEnabled: boolean;
}

export type ProcessDisplayMode = "minimal" | "compact" | "detailed";

// SettingsTab is the top-level navigation item in the Settings Centre modal.
export type SettingsTab = "general" | "models" | "providers" | "bots" | "mcp" | "skills" | "memory" | "permissions" | "sandbox" | "network" | "localAI" | "computer" | "appearance" | "about";

// Settings panel payloads (desktop/settings_app.go).
export interface ProviderView {
  name: string;
  builtIn: boolean;
  added: boolean;
  kind: string;
  baseUrl: string;
  models: string[];
  modelsUrl: string; // optional override for model discovery; empty derives from baseUrl
  default: string;
  apiKeyEnv: string;
  keySet: boolean; // the env var currently resolves to a value
  keyless?: boolean; // gateway needs no credential; requests skip Authorization
  balanceUrl: string; // optional wallet-balance endpoint; "" disables the readout
  contextWindow: number;
  modelContextWindows?: Record<string, number>;
  reasoningProtocol: string; // auto|deepseek|openai|none; empty = auto/model registry
  supportedEfforts: string[]; // custom /effort levels; empty = use built-in Kind/BaseURL default
  defaultEffort: string; // /effort level when user picks "auto" or unset; "" = supportedEfforts[0]
}

// BalanceInfo is the wallet-balance readout (desktop/app.go Balance). available
// is false when the provider declares no balanceUrl or a fetch failed; display is
// the formatted amount (e.g. "¥110.00").
export interface BalanceInfo {
  available: boolean;
  display: string;
  err?: string;
  loading?: boolean;
}

// JobView is one running background job (desktop/app.go Jobs) for the status bar.
export interface JobView {
  id: string;
  kind: string; // "bash" | "task"
  label: string;
  status: string; // "running"
  startedAt: number; // unix milliseconds
}

export interface PermissionsView {
  mode: string; // "ask" | "allow" | "deny"
  autoReviewModel: string;
  allow: string[];
  ask: string[];
  deny: string[];
}

export interface SandboxView {
  bash: string; // "enforce" | "off"
  network: boolean;
  workspaceRoot: string;
  allowWrite: string[];
}

export interface NetworkProxyView {
  type: string;
  server: string;
  port: number;
  username: string;
  password: string;
}

export interface NetworkView {
  proxyMode: string; // "auto" | "custom" | "off" (backend may still return legacy "env")
  proxyUrl: string;
  noProxy: string;
  proxy: NetworkProxyView;
}

export interface AgentView {
  temperature: number;
  maxSteps: number;
  plannerMaxSteps: number;
  softCompactRatio: number;
  compactRatio: number;
  compactForceRatio: number;
  systemPrompt: string;
}

export interface BotAllowlistView {
  enabled: boolean;
  allowAll: boolean;
  qqUsers: string[];
  feishuUsers: string[];
  weixinUsers: string[];
  qqGroups: string[];
  feishuGroups: string[];
  weixinGroups: string[];
}

export interface QQBotView {
  enabled: boolean;
  appId: string;
  appSecretEnv: string;
  secretSet: boolean;
  environment: "sandbox" | "production" | string;
}

export interface FeishuBotView {
  enabled: boolean;
  domain: string;
  appId: string;
  appSecretEnv: string;
  secretSet: boolean;
  verificationToken: string;
  mode: string;
  webhookPort: number;
  requireMention: boolean;
}

export interface WeixinBotView {
  enabled: boolean;
  accountId: string;
  tokenEnv: string;
  tokenSet: boolean;
  apiBase: string;
}

export interface BotConnectionCredentialView {
  appId: string;
  appSecretEnv: string;
  accountId: string;
  tokenEnv: string;
  environment: "sandbox" | "production" | string;
  secretSet: boolean;
}

export interface BotConnectionSessionMappingView {
  remoteId: string;
  sessionId: string;
  updatedAt: string;
}

export interface BotConnectionView {
  id: string;
  provider: "qq" | "feishu" | "weixin" | string;
  domain: "qq" | "feishu" | "lark" | "weixin" | string;
  label: string;
  enabled: boolean;
  status: "disconnected" | "pending" | "connected" | "error" | string;
  credential: BotConnectionCredentialView;
  sessionMappings: BotConnectionSessionMappingView[];
  guideSent: boolean;
  lastError: string;
  createdAt: string;
  updatedAt: string;
}

export interface BotSettingsView {
  enabled: boolean;
  model: string;
  promptMode: string;
  workspaceRoot: string;
  maxSteps: number;
  debounceMs: number;
  allowlist: BotAllowlistView;
  qq: QQBotView;
  feishu: FeishuBotView;
  weixin: WeixinBotView;
  connections: BotConnectionView[];
}

export interface BotInstallStartResult {
  ok: boolean;
  provider: string;
  domain: string;
  installId: string;
  url: string;
  deviceCode: string;
  userCode: string;
  interval: number;
  expireIn: number;
  message: string;
}

export interface BotInstallPollResult {
  done: boolean;
  connection: BotConnectionView;
  status: string;
  message: string;
  error: string;
}

export interface BotConnectionDiagnostic {
  id: string;
  label: string;
  status: string;
  message: string;
  messageId: string;
}

export interface BotRuntimeStatusView {
  status: string;
  message: string;
  channels: string[];
}

export interface SettingsView {
  portableQA?: boolean;
  defaultModel: string;
  automationModel: string;
  plannerModel: string;
  subagentModel: string;
  subagentEffort: string;
  autoPlan: string;
  providers: ProviderView[];
  officialProviders: ProviderView[];
  permissions: PermissionsView;
  sandbox: SandboxView;
  network: NetworkView;
  agent: AgentView;
  bot: BotSettingsView;
  desktopLanguage: string; // "" | "en" | "zh"; empty = auto
  desktopTheme: string; // "auto" | "dark" | "light"
  desktopThemeStyle: string;
  desktopUIStyle: "modern" | "classic";
  closeBehavior: string; // "background" | "quit"
  checkUpdates: boolean;
  expandThinking: boolean; // show reasoning text expanded by default
  processDisplayMode: ProcessDisplayMode;
  activityIndicatorEnabled: boolean;
  visionEnabled: boolean;
  visionMode: VisionMode;
  uiScale: number; // legacy bridge field; V3 always returns 0 and uses system DPI
  effectiveUIScale: number;
  automationFullAccessApproved: boolean;
  computerControlModel: string;
  computerUseFullAccessApproved: boolean;
  configPath: string;
  providerKinds: string[]; // provider implementations the kernel registered (for the kind picker)
  autoApproveTools: boolean;
  bypass: boolean; // legacy JSON key for live YOLO/full-access tool auto-approval
}

export interface OnboardingState {
  required: boolean;
  completed: boolean;
  hasCloudModel: boolean;
  hasLocalRuntime: boolean;
  platform: string;
  providers: ProviderView[];
}

export interface HardwareGPU {
  name: string;
  vendor: string;
  dedicatedMiB: number;
  availableMiB: number;
  backend: string;
}

export interface HardwareProfile {
  platform: string;
  supported: boolean;
  gpus: HardwareGPU[];
  gpuDetectionFailed: boolean;
  memoryTotalMiB: number;
  memoryFreeMiB: number;
  cpuLogicalCores: number;
  diskFreeBytes: number;
  recommendedRuntime: string;
  recommendedModel: string;
  localAIRecommended?: boolean;
}

export interface LocalArtifact { name: string; size: number; sha256: string; sources: string[] }
export interface LocalModelSpec {
  id: string; name: string; description: string; license: string;
  minVramGiB: number; recommendedVramGiB: number; contextSize: number;
  contextFallback: number[]; vision: boolean; toolUse: boolean; artifacts: LocalArtifact[];
}
export interface LocalRuntimeSpec { id: string; backend: string; version: string; artifacts: LocalArtifact[] }
export interface LocalModelInstallation { id: string; name: string; path: string; modelPath: string; mmprojPath?: string; size: number; installedAt: string; vision: boolean; toolUse: boolean }
export interface LocalRuntimeInstallation { id: string; backend: string; version: string; installedAt: string; path: string; serverPath: string }
export interface LocalDownloadTask {
  id: string; kind: string; targetId: string; label: string; state: string; artifact?: string; downloadedBytes: number; totalBytes: number;
  bytesPerSecond: number; etaSeconds: number; source: string; error?: string;
}
export interface LocalRuntimeStatus {
  state: string; modelId?: string; baseUrl?: string; profile?: { contextSize: number; gpuLayers: string; batchSize: number; ubatchSize: number; threads: number }; lastError?: string;
}
export interface LocalAICatalogView {
  supported: boolean; platform: string; models: LocalModelSpec[]; runtimes: LocalRuntimeSpec[];
  installedModels: LocalModelInstallation[]; runtime?: LocalRuntimeInstallation;
  downloads: LocalDownloadTask[]; status: LocalRuntimeStatus; hardware: HardwareProfile; modelsDirectory: string;
}

export interface ComputerUseCapabilities {
  platform: string; supported: boolean; screenCapture: boolean; uiAutomation: boolean;
  inputInjection: boolean; overlay: boolean; emergencyStop: boolean; unavailableReason?: string;
  temporarilyDisabled?: boolean;
}
export interface ComputerUseSession {
  id: string; tabId?: string; goal: string; successCriteria?: string; restrictions?: string; modelRef?: string;
  state: string; currentApp?: string; currentAction?: string; actionCount: number; lastError?: string;
}
export interface ComputerUseState {
  capabilities: ComputerUseCapabilities; session: ComputerUseSession; approved: boolean; consentVersion: number; modelRef?: string;
}

export interface UpdateInfo {
  available: boolean;
  current: string;
  latest: string;
  notes: string;
  canDownload: boolean;
  canSelfUpdate: boolean;
  downloadUrl: string;
  assetSize: number;
  source?: string;
  sources?: string[];
  err?: string;
}

export type UpdateProgressPhase = "idle" | "downloading" | "verifying" | "ready" | "cancelled" | "applying" | "error";

export interface UpdateProgress {
  phase: UpdateProgressPhase;
  received: number;
  total: number;
  err?: string;
  version?: string;
  canSelfUpdate?: boolean;
  source?: string;
  sources?: string[];
  speedBps?: number;
  etaSeconds?: number;
  suggestAlternate?: boolean;
}

