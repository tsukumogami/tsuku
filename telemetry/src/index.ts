export interface Env {
  ANALYTICS: AnalyticsEngineDataset;
  BATCH_METRICS: D1Database;
  CF_ACCOUNT_ID: string;
  CF_API_TOKEN: string;
  VERSION_TOKEN: string;
  BATCH_METRICS_TOKEN: string;
  COMMIT_SHA: string;
  DEPLOY_TIME: string;
}

interface RecipeResult {
  recipe_name: string;
  ecosystem: string;
  result: string;
  error_category?: string;
  error_message?: string;
  duration_seconds?: number;
}

interface BatchMetricsPayload {
  batch_id: string;
  ecosystem: string;
  started_at: string;
  completed_at?: string;
  total_recipes: number;
  passed: number;
  failed: number;
  skipped: number;
  success_rate: number;
  macos_minutes?: number;
  linux_minutes?: number;
  results: RecipeResult[];
}

const SCHEMA_VERSION = "1";
const LLM_SCHEMA_VERSION = "1";
const DISCOVERY_SCHEMA_VERSION = "1";
const UPDATE_OUTCOME_SCHEMA_VERSION = "1";

type ActionType = "install" | "update" | "remove" | "create" | "command";

type LLMActionType =
  | "llm_generation_started"
  | "llm_generation_completed"
  | "llm_repair_attempt"
  | "llm_validation_result"
  | "llm_circuit_breaker_trip";

type DiscoveryActionType =
  | "discovery_registry_hit"
  | "discovery_ecosystem_hit"
  | "discovery_llm_hit"
  | "discovery_not_found"
  | "discovery_disambiguation"
  | "discovery_error";

type UpdateOutcomeActionType =
  | "update_outcome_success"
  | "update_outcome_failure"
  | "update_outcome_rollback";

interface TelemetryEvent {
  action: ActionType;
  recipe?: string;
  version_constraint?: string;
  version_resolved?: string;
  version_previous?: string;
  os?: string;
  arch?: string;
  tsuku_version?: string;
  is_dependency?: boolean;
  command?: string;
  flags?: string;
  template?: string;
}

interface LLMTelemetryEvent {
  action: LLMActionType;
  provider?: string;
  tool_name?: string;
  success?: boolean;
  duration_ms?: number;
  attempts?: number;
  attempt_number?: number;
  error_category?: string;
  passed?: boolean;
  reason?: string;
  failures?: number;
  os?: string;
  arch?: string;
  tsuku_version?: string;
  schema_version?: string;
}

interface DiscoveryTelemetryEvent {
  action: DiscoveryActionType;
  tool_name?: string;
  confidence?: string;
  builder?: string;
  source?: string;
  match_count?: number;
  error_category?: string;
  duration_ms?: number;
  os?: string;
  arch?: string;
  tsuku_version?: string;
  schema_version?: string;
}

const VALID_ERROR_TYPES = [
  "download_failed",
  "checksum_failed",
  "extraction_failed",
  "permission_failed",
  "symlink_failed",
  "verification_failed",
  "state_failed",
  "version_resolve_failed",
  "unknown",
] as const;

const MAX_RECIPE_LENGTH = 128;
const MAX_VERSION_LENGTH = 64;

interface UpdateOutcomeTelemetryEvent {
  action: UpdateOutcomeActionType;
  recipe: string;
  version_previous: string;
  version_target: string;
  trigger: string;
  error_type: string;
  os: string;
  arch: string;
  tsuku_version: string;
  schema_version: string;
}

// The store keeps only text that looks like a tool name or a version. Any other
// text is stored as REMOVED, which can't be a recipe's name. The client uses
// the same patterns, length limit and replacement text, in
// internal/telemetry/event.go. Change both.
const REMOVED = "(removed)";
const MAX_KEPT_LENGTH = 64;
const NAME_PATTERN = /^[A-Za-z0-9._-]+$/;
// Also a constraint, such as "@LTS" or ">=1.0", and build data ("1.2.3+4").
const VERSION_PATTERN = /^@?[<>=~^]{0,2}[A-Za-z0-9._-]+(\+[A-Za-z0-9._-]+)?$/;

function keepText(value: unknown, pattern: RegExp): string {
  if (typeof value !== "string" || value === "") return "";
  return value.length <= MAX_KEPT_LENGTH && pattern.test(value) ? value : REMOVED;
}

const keepName = (value: unknown): string => keepText(value, NAME_PATTERN);
const keepVersion = (value: unknown): string => keepText(value, VERSION_PATTERN);

function keepNumber(value: unknown): string {
  return typeof value === "number" || typeof value === "boolean" ? String(value) : "";
}

function validateEvent(event: TelemetryEvent): string | null {
  const { action } = event;

  // Helper to check if a string field is set
  const hasString = (value: unknown): boolean =>
    typeof value === "string" && value !== "";

  // Helper to check if a field should be empty
  const mustBeEmpty = (field: string, value: unknown): string | null => {
    if (value !== undefined && value !== "" && value !== null) {
      return `${field} must be empty for ${action} action`;
    }
    return null;
  };

  // Common required fields for all actions
  if (!hasString(event.os)) {
    return "os is required";
  }
  if (!hasString(event.arch)) {
    return "arch is required";
  }
  if (!hasString(event.tsuku_version)) {
    return "tsuku_version is required";
  }

  switch (action) {
    case "install": {
      // Required: recipe, version_resolved
      if (!hasString(event.recipe)) return "recipe is required for install";
      if (!hasString(event.version_resolved))
        return "version_resolved is required for install";
      // Must be empty: command, flags, template
      let err = mustBeEmpty("command", event.command);
      if (err) return err;
      err = mustBeEmpty("flags", event.flags);
      if (err) return err;
      err = mustBeEmpty("template", event.template);
      if (err) return err;
      break;
    }
    case "update": {
      // Required: recipe, version_resolved, version_previous
      if (!hasString(event.recipe)) return "recipe is required for update";
      if (!hasString(event.version_resolved))
        return "version_resolved is required for update";
      if (!hasString(event.version_previous))
        return "version_previous is required for update";
      // Must be empty: is_dependency, command, flags, template
      if (event.is_dependency !== undefined)
        return "is_dependency must be empty for update action";
      let err = mustBeEmpty("command", event.command);
      if (err) return err;
      err = mustBeEmpty("flags", event.flags);
      if (err) return err;
      err = mustBeEmpty("template", event.template);
      if (err) return err;
      break;
    }
    case "remove": {
      // Required: recipe, version_previous
      if (!hasString(event.recipe)) return "recipe is required for remove";
      if (!hasString(event.version_previous))
        return "version_previous is required for remove";
      // Must be empty: version_constraint, version_resolved, is_dependency, command, flags, template
      let err = mustBeEmpty("version_constraint", event.version_constraint);
      if (err) return err;
      err = mustBeEmpty("version_resolved", event.version_resolved);
      if (err) return err;
      if (event.is_dependency !== undefined)
        return "is_dependency must be empty for remove action";
      err = mustBeEmpty("command", event.command);
      if (err) return err;
      err = mustBeEmpty("flags", event.flags);
      if (err) return err;
      err = mustBeEmpty("template", event.template);
      if (err) return err;
      break;
    }
    case "create": {
      // Required: template
      if (!hasString(event.template)) return "template is required for create";
      // Must be empty: recipe, version_*, is_dependency, command, flags
      let err = mustBeEmpty("recipe", event.recipe);
      if (err) return err;
      err = mustBeEmpty("version_constraint", event.version_constraint);
      if (err) return err;
      err = mustBeEmpty("version_resolved", event.version_resolved);
      if (err) return err;
      err = mustBeEmpty("version_previous", event.version_previous);
      if (err) return err;
      if (event.is_dependency !== undefined)
        return "is_dependency must be empty for create action";
      err = mustBeEmpty("command", event.command);
      if (err) return err;
      err = mustBeEmpty("flags", event.flags);
      if (err) return err;
      break;
    }
    case "command": {
      // Required: command
      if (!hasString(event.command))
        return "command field is required for command action";
      // Must be empty: recipe, version_*, is_dependency, template
      let err = mustBeEmpty("recipe", event.recipe);
      if (err) return err;
      err = mustBeEmpty("version_constraint", event.version_constraint);
      if (err) return err;
      err = mustBeEmpty("version_resolved", event.version_resolved);
      if (err) return err;
      err = mustBeEmpty("version_previous", event.version_previous);
      if (err) return err;
      if (event.is_dependency !== undefined)
        return "is_dependency must be empty for command action";
      err = mustBeEmpty("template", event.template);
      if (err) return err;
      break;
    }
  }

  return null;
}

function validateLLMEvent(event: LLMTelemetryEvent): string | null {
  // Common required fields for all LLM events
  if (!event.os || typeof event.os !== "string") {
    return "os is required";
  }
  if (!event.arch || typeof event.arch !== "string") {
    return "arch is required";
  }
  if (!event.tsuku_version || typeof event.tsuku_version !== "string") {
    return "tsuku_version is required";
  }

  // Action-specific validation
  switch (event.action) {
    case "llm_generation_started":
      if (!event.tool_name) return "tool_name is required for llm_generation_started";
      break;
    case "llm_generation_completed":
      if (!event.provider) return "provider is required for llm_generation_completed";
      if (!event.tool_name) return "tool_name is required for llm_generation_completed";
      break;
    case "llm_repair_attempt":
      if (!event.provider) return "provider is required for llm_repair_attempt";
      if (event.attempt_number === undefined) return "attempt_number is required for llm_repair_attempt";
      break;
    case "llm_validation_result":
      if (event.attempt_number === undefined) return "attempt_number is required for llm_validation_result";
      break;
    case "llm_circuit_breaker_trip":
      if (!event.provider) return "provider is required for llm_circuit_breaker_trip";
      if (event.failures === undefined) return "failures is required for llm_circuit_breaker_trip";
      break;
  }

  return null;
}

// Tool name validation: max 128 chars, must match ^[a-z0-9][a-z0-9-]*$
const TOOL_NAME_PATTERN = /^[a-z0-9][a-z0-9-]*$/;
const MAX_TOOL_NAME_LENGTH = 128;
const MAX_SOURCE_LENGTH = 256;

function validateDiscoveryEvent(event: DiscoveryTelemetryEvent): string | null {
  // Common required fields
  if (!event.os || typeof event.os !== "string") {
    return "os is required";
  }
  if (!event.arch || typeof event.arch !== "string") {
    return "arch is required";
  }
  if (!event.tsuku_version || typeof event.tsuku_version !== "string") {
    return "tsuku_version is required";
  }

  // tool_name is required for all discovery events
  if (!event.tool_name || typeof event.tool_name !== "string") {
    return "tool_name is required";
  }
  if (event.tool_name.length > MAX_TOOL_NAME_LENGTH) {
    return `tool_name exceeds max length of ${MAX_TOOL_NAME_LENGTH}`;
  }
  if (!TOOL_NAME_PATTERN.test(event.tool_name)) {
    return "tool_name must match ^[a-z0-9][a-z0-9-]*$";
  }

  // source length validation (if provided)
  if (event.source && event.source.length > MAX_SOURCE_LENGTH) {
    return `source exceeds max length of ${MAX_SOURCE_LENGTH}`;
  }

  // Action-specific validation
  switch (event.action) {
    case "discovery_registry_hit":
    case "discovery_ecosystem_hit":
    case "discovery_llm_hit":
      // Hit actions require confidence and builder
      if (!event.confidence) return `confidence is required for ${event.action}`;
      if (!event.builder) return `builder is required for ${event.action}`;
      break;
    case "discovery_disambiguation":
      // Disambiguation requires builder
      if (!event.builder) return "builder is required for discovery_disambiguation";
      break;
    case "discovery_error":
      // Error requires error_category
      if (!event.error_category) return "error_category is required for discovery_error";
      break;
    case "discovery_not_found":
      // No additional requirements
      break;
  }

  return null;
}

function validateUpdateOutcomeEvent(event: UpdateOutcomeTelemetryEvent): string | null {
  // Common required fields
  if (!event.os || typeof event.os !== "string") return "os is required";
  if (!event.arch || typeof event.arch !== "string") return "arch is required";
  if (!event.tsuku_version || typeof event.tsuku_version !== "string") return "tsuku_version is required";

  // recipe required, max 128 chars
  if (!event.recipe || typeof event.recipe !== "string") return "recipe is required";
  if (event.recipe.length > MAX_RECIPE_LENGTH) return `recipe exceeds max length of ${MAX_RECIPE_LENGTH}`;

  // version fields required, max 64 chars
  if (!event.version_previous || typeof event.version_previous !== "string") return "version_previous is required";
  if (event.version_previous.length > MAX_VERSION_LENGTH) return `version_previous exceeds max length of ${MAX_VERSION_LENGTH}`;
  if (!event.version_target || typeof event.version_target !== "string") return "version_target is required";
  if (event.version_target.length > MAX_VERSION_LENGTH) return `version_target exceeds max length of ${MAX_VERSION_LENGTH}`;

  // trigger must be "auto" or "manual"
  if (event.trigger !== "auto" && event.trigger !== "manual") return 'trigger must be "auto" or "manual"';

  // error_type validation is action-dependent
  if (event.action === "update_outcome_success") {
    if (event.error_type && event.error_type !== "") return "error_type must be empty for success action";
  } else {
    // failure and rollback require error_type from taxonomy (or empty for rollback)
    if (event.action === "update_outcome_failure") {
      if (!event.error_type) return "error_type is required for failure action";
      if (!VALID_ERROR_TYPES.includes(event.error_type as typeof VALID_ERROR_TYPES[number])) {
        return `error_type must be one of: ${VALID_ERROR_TYPES.join(", ")}`;
      }
    }
    // rollback: error_type can be empty or from taxonomy
    if (event.action === "update_outcome_rollback" && event.error_type && event.error_type !== "") {
      if (!VALID_ERROR_TYPES.includes(event.error_type as typeof VALID_ERROR_TYPES[number])) {
        return `error_type must be one of: ${VALID_ERROR_TYPES.join(", ")}`;
      }
    }
  }

  return null;
}

function validateBatchMetrics(payload: BatchMetricsPayload): string | null {
  if (!payload.batch_id || typeof payload.batch_id !== "string") {
    return "batch_id is required";
  }
  if (!payload.ecosystem || typeof payload.ecosystem !== "string") {
    return "ecosystem is required";
  }
  if (!payload.started_at || typeof payload.started_at !== "string") {
    return "started_at is required";
  }
  if (typeof payload.total_recipes !== "number") {
    return "total_recipes is required";
  }
  if (!Array.isArray(payload.results)) {
    return "results array is required";
  }
  for (let i = 0; i < payload.results.length; i++) {
    const r = payload.results[i];
    if (!r.recipe_name) return `results[${i}].recipe_name is required`;
    if (!r.ecosystem) return `results[${i}].ecosystem is required`;
    if (!r.result) return `results[${i}].result is required`;
  }
  return null;
}

const corsHeaders = {
  "Access-Control-Allow-Origin": "*",
  "Access-Control-Allow-Methods": "GET, POST, OPTIONS",
  "Access-Control-Allow-Headers": "Content-Type",
};

interface AnalyticsRow {
  [key: string]: string | number;
}

interface AnalyticsResponse {
  data: AnalyticsRow[];
  meta: { name: string; type: string }[];
  rows: number;
}

async function queryAnalyticsEngine(
  env: Env,
  sql: string
): Promise<AnalyticsRow[]> {
  const response = await fetch(
    `https://api.cloudflare.com/client/v4/accounts/${env.CF_ACCOUNT_ID}/analytics_engine/sql`,
    {
      method: "POST",
      headers: {
        Authorization: `Bearer ${env.CF_API_TOKEN}`,
        "Content-Type": "text/plain",
      },
      body: sql,
    }
  );

  if (!response.ok) {
    const errorBody = await response.text();
    throw new Error(`Analytics Engine query failed: ${response.status} - ${errorBody}`);
  }

  const result = (await response.json()) as AnalyticsResponse;
  return result.data || [];
}

interface StatsResponse {
  generated_at: string;
  period: string;
  total_installs: number;
  recipes: { name: string; installs: number; updates: number }[];
  by_os: Record<string, number>;
  by_arch: Record<string, number>;
}

interface DiscoveryStatsResponse {
  generated_at: string;
  period: string;
  total_lookups: number;
  by_stage: {
    registry: number;
    ecosystem: number;
    llm: number;
    not_found: number;
  };
  top_not_found: { name: string; count: number }[];
  error_rate: number;
}

// The public statistics list only names. Their totals count every event.
function rowsWithName(rows: AnalyticsRow[], column: string): AnalyticsRow[] {
  return rows.filter((row) => {
    const text = String(row[column]);
    return text.length <= MAX_KEPT_LENGTH && NAME_PATTERN.test(text);
  });
}

async function getStats(env: Env): Promise<StatsResponse> {
  // Query for total installs and recipe breakdown
  // Analytics Engine uses 1-indexed blobs: blob1=action, blob2=recipe, blob6=os, blob7=arch
  const recipeQuery = `
    SELECT blob2 as recipe,
           sum(if(blob1 = 'install', 1, 0)) as installs,
           sum(if(blob1 = 'update', 1, 0)) as updates
    FROM tsuku_telemetry
    WHERE blob2 != ''
    GROUP BY blob2
    ORDER BY installs DESC
    LIMIT 20
  `;

  // Query for OS breakdown
  const osQuery = `
    SELECT blob6 as os, count() as count
    FROM tsuku_telemetry
    WHERE blob1 = 'install'
    GROUP BY blob6
  `;

  // Query for architecture breakdown
  const archQuery = `
    SELECT blob7 as arch, count() as count
    FROM tsuku_telemetry
    WHERE blob1 = 'install'
    GROUP BY blob7
  `;

  const [recipeData, osData, archData] = await Promise.all([
    queryAnalyticsEngine(env, recipeQuery),
    queryAnalyticsEngine(env, osQuery),
    queryAnalyticsEngine(env, archQuery),
  ]);

  // Calculate total installs from recipe data
  const totalInstalls = recipeData.reduce(
    (sum, row) => sum + (Number(row.installs) || 0),
    0
  );

  // Transform recipe data
  const recipes = rowsWithName(recipeData, "recipe").map((row) => ({
    name: String(row.recipe),
    installs: Number(row.installs) || 0,
    updates: Number(row.updates) || 0,
  }));

  // Transform OS data
  const byOs: Record<string, number> = {};
  for (const row of rowsWithName(osData, "os")) {
    const os = String(row.os);
    if (os && os !== "unknown") {
      byOs[os] = Number(row.count) || 0;
    }
  }

  // Transform arch data
  const byArch: Record<string, number> = {};
  for (const row of rowsWithName(archData, "arch")) {
    const arch = String(row.arch);
    if (arch && arch !== "unknown") {
      byArch[arch] = Number(row.count) || 0;
    }
  }

  return {
    generated_at: new Date().toISOString(),
    period: "all_time",
    total_installs: totalInstalls,
    recipes,
    by_os: byOs,
    by_arch: byArch,
  };
}

async function getDiscoveryStats(env: Env): Promise<DiscoveryStatsResponse> {
  // Discovery events use blob0=action, blob1=tool_name, blob2=confidence
  // Actions: discovery_registry_hit, discovery_ecosystem_hit, discovery_llm_hit,
  //          discovery_not_found, discovery_disambiguation, discovery_error

  // Query for stage distribution (based on action type)
  const stageQuery = `
    SELECT blob1 as action, count() as count
    FROM tsuku_telemetry
    WHERE blob1 LIKE 'discovery_%'
    GROUP BY blob1
  `;

  // Query for top not-found tools
  const notFoundQuery = `
    SELECT blob2 as tool_name, count() as count
    FROM tsuku_telemetry
    WHERE blob1 = 'discovery_not_found'
      AND blob2 != ''
    GROUP BY blob2
    ORDER BY count DESC
    LIMIT 10
  `;

  const [stageData, notFoundData] = await Promise.all([
    queryAnalyticsEngine(env, stageQuery),
    queryAnalyticsEngine(env, notFoundQuery),
  ]);

  // Calculate stage counts
  let registry = 0;
  let ecosystem = 0;
  let llm = 0;
  let notFound = 0;
  let errorCount = 0;
  let totalLookups = 0;

  for (const row of stageData) {
    const action = String(row.action);
    const count = Number(row.count) || 0;
    totalLookups += count;

    switch (action) {
      case "discovery_registry_hit":
        registry = count;
        break;
      case "discovery_ecosystem_hit":
        ecosystem = count;
        break;
      case "discovery_llm_hit":
        llm = count;
        break;
      case "discovery_not_found":
        notFound = count;
        break;
      case "discovery_error":
        errorCount = count;
        break;
      // discovery_disambiguation counted in total but not in by_stage
    }
  }

  // Transform not-found data
  const topNotFound = rowsWithName(notFoundData, "tool_name").map((row) => ({
    name: String(row.tool_name),
    count: Number(row.count) || 0,
  }));

  // Calculate error rate
  const errorRate = totalLookups > 0 ? errorCount / totalLookups : 0;

  return {
    generated_at: new Date().toISOString(),
    period: "all_time",
    total_lookups: totalLookups,
    by_stage: {
      registry,
      ecosystem,
      llm,
      not_found: notFound,
    },
    top_not_found: topNotFound,
    error_rate: errorRate,
  };
}

interface UpdateStatsResponse {
  generated_at: string;
  period: string;
  total_updates: number;
  by_outcome: {
    success: number;
    failure: number;
    rollback: number;
  };
  success_rate: number;
  by_trigger: {
    auto: number;
    manual: number;
  };
  by_error_type: { type: string; count: number }[];
  top_failing: { name: string; failures: number; total: number }[];
}

async function getUpdateStats(env: Env): Promise<UpdateStatsResponse> {
  // Update outcome events: blob0=action, blob1=recipe, blob4=trigger, blob5=error_type

  // Outcome counts
  const outcomeQuery = `
    SELECT blob1 as action, count() as count
    FROM tsuku_telemetry
    WHERE blob1 LIKE 'update_outcome_%'
    GROUP BY blob1
  `;

  // Trigger breakdown
  const triggerQuery = `
    SELECT blob5 as trigger, count() as count
    FROM tsuku_telemetry
    WHERE blob1 LIKE 'update_outcome_%'
    GROUP BY blob5
  `;

  // Error type distribution (top 10)
  const errorTypeQuery = `
    SELECT blob6 as error_type, count() as count
    FROM tsuku_telemetry
    WHERE blob1 LIKE 'update_outcome_%'
      AND blob6 != ''
    GROUP BY blob6
    ORDER BY count DESC
    LIMIT 10
  `;

  // Top failing recipes (top 10)
  const failingQuery = `
    SELECT blob2 as recipe,
           sum(if(blob1 = 'update_outcome_failure', 1, 0)) as failures,
           count() as total
    FROM tsuku_telemetry
    WHERE blob1 LIKE 'update_outcome_%'
      AND blob2 != ''
    GROUP BY blob2
    HAVING failures > 0
    ORDER BY failures DESC
    LIMIT 10
  `;

  const [outcomeData, triggerData, errorTypeData, failingData] = await Promise.all([
    queryAnalyticsEngine(env, outcomeQuery),
    queryAnalyticsEngine(env, triggerQuery),
    queryAnalyticsEngine(env, errorTypeQuery),
    queryAnalyticsEngine(env, failingQuery),
  ]);

  let success = 0;
  let failure = 0;
  let rollback = 0;
  for (const row of outcomeData) {
    const action = String(row.action);
    const count = Number(row.count) || 0;
    switch (action) {
      case "update_outcome_success": success = count; break;
      case "update_outcome_failure": failure = count; break;
      case "update_outcome_rollback": rollback = count; break;
    }
  }
  const totalUpdates = success + failure + rollback;

  let auto = 0;
  let manual = 0;
  for (const row of triggerData) {
    const trigger = String(row.trigger);
    const count = Number(row.count) || 0;
    if (trigger === "auto") auto = count;
    else if (trigger === "manual") manual = count;
  }

  const byErrorType = rowsWithName(errorTypeData, "error_type").map((row) => ({
    type: String(row.error_type),
    count: Number(row.count) || 0,
  }));

  const topFailing = rowsWithName(failingData, "recipe").map((row) => ({
    name: String(row.recipe),
    failures: Number(row.failures) || 0,
    total: Number(row.total) || 0,
  }));

  return {
    generated_at: new Date().toISOString(),
    period: "all_time",
    total_updates: totalUpdates,
    by_outcome: { success, failure, rollback },
    success_rate: totalUpdates > 0 ? success / totalUpdates : 0,
    by_trigger: { auto, manual },
    by_error_type: byErrorType,
    top_failing: topFailing,
  };
}

export default {
  async fetch(request: Request, env: Env): Promise<Response> {
    const url = new URL(request.url);

    // Handle CORS preflight
    if (request.method === "OPTIONS") {
      return new Response(null, { headers: corsHeaders });
    }

    // POST /event - receive telemetry
    if (request.method === "POST" && url.pathname === "/event") {
      try {
        const event = (await request.json()) as Record<string, unknown>;

        // Check if it's an LLM event
        const llmActions: LLMActionType[] = [
          "llm_generation_started",
          "llm_generation_completed",
          "llm_repair_attempt",
          "llm_validation_result",
          "llm_circuit_breaker_trip",
        ];

        if (typeof event.action === "string" && llmActions.includes(event.action as LLMActionType)) {
          // Handle LLM event
          const llmEvent: LLMTelemetryEvent = {
            action: event.action as LLMActionType,
            // The CLI up to and including v0.16.5 also sends provider and repo
            // with llm_generation_started. Neither is kept: the event says no
            // more than an install does.
            provider:
              event.action === "llm_generation_started"
                ? undefined
                : (event.provider as string | undefined),
            tool_name: event.tool_name as string | undefined,
            success: event.success as boolean | undefined,
            duration_ms: event.duration_ms as number | undefined,
            attempts: event.attempts as number | undefined,
            attempt_number: event.attempt_number as number | undefined,
            error_category: event.error_category as string | undefined,
            passed: event.passed as boolean | undefined,
            reason: event.reason as string | undefined,
            failures: event.failures as number | undefined,
            os: event.os as string | undefined,
            arch: event.arch as string | undefined,
            tsuku_version: event.tsuku_version as string | undefined,
            schema_version: event.schema_version as string | undefined,
          };

          const validationError = validateLLMEvent(llmEvent);
          if (validationError) {
            return new Response(`Bad request: ${validationError}`, {
              status: 400,
              headers: corsHeaders,
            });
          }

          // Write LLM event to analytics engine
          // Using a separate blob layout for LLM events
          env.ANALYTICS.writeDataPoint({
            blobs: [
              llmEvent.action, // blob0: action
              keepName(llmEvent.provider), // blob1: provider
              keepName(llmEvent.tool_name), // blob2: tool_name
              "", // blob3: unused (was repo); keeps the later blobs in place
              keepNumber(llmEvent.success), // blob4: success
              keepNumber(llmEvent.duration_ms), // blob5: duration_ms
              keepNumber(llmEvent.attempts), // blob6: attempts
              keepNumber(llmEvent.attempt_number), // blob7: attempt_number
              keepName(llmEvent.error_category), // blob8: error_category
              keepNumber(llmEvent.passed), // blob9: passed
              keepName(llmEvent.reason), // blob10: reason
              keepNumber(llmEvent.failures), // blob11: failures
              keepName(llmEvent.os), // blob12: os
              keepName(llmEvent.arch), // blob13: arch
              keepVersion(llmEvent.tsuku_version), // blob14: tsuku_version
              LLM_SCHEMA_VERSION, // blob15: schema_version
            ],
            indexes: [llmEvent.action],
          });

          return new Response("ok", { status: 200, headers: corsHeaders });
        }

        // Check if it's a discovery event
        const discoveryActions: DiscoveryActionType[] = [
          "discovery_registry_hit",
          "discovery_ecosystem_hit",
          "discovery_llm_hit",
          "discovery_not_found",
          "discovery_disambiguation",
          "discovery_error",
        ];

        if (typeof event.action === "string" && discoveryActions.includes(event.action as DiscoveryActionType)) {
          // Handle discovery event
          const discoveryEvent: DiscoveryTelemetryEvent = {
            action: event.action as DiscoveryActionType,
            tool_name: event.tool_name as string | undefined,
            confidence: event.confidence as string | undefined,
            builder: event.builder as string | undefined,
            source: event.source as string | undefined,
            match_count: event.match_count as number | undefined,
            error_category: event.error_category as string | undefined,
            duration_ms: event.duration_ms as number | undefined,
            os: event.os as string | undefined,
            arch: event.arch as string | undefined,
            tsuku_version: event.tsuku_version as string | undefined,
            schema_version: event.schema_version as string | undefined,
          };

          const validationError = validateDiscoveryEvent(discoveryEvent);
          if (validationError) {
            return new Response(`Bad request: ${validationError}`, {
              status: 400,
              headers: corsHeaders,
            });
          }

          // Write discovery event to analytics engine with 12-blob layout
          env.ANALYTICS.writeDataPoint({
            blobs: [
              discoveryEvent.action, // blob0: action
              keepName(discoveryEvent.tool_name), // blob1: tool_name
              keepName(discoveryEvent.confidence), // blob2: confidence
              keepName(discoveryEvent.builder), // blob3: builder
              keepName(discoveryEvent.source), // blob4: source
              keepNumber(discoveryEvent.match_count), // blob5: match_count
              keepName(discoveryEvent.error_category), // blob6: error_category
              keepNumber(discoveryEvent.duration_ms), // blob7: duration_ms
              keepName(discoveryEvent.os), // blob8: os
              keepName(discoveryEvent.arch), // blob9: arch
              keepVersion(discoveryEvent.tsuku_version), // blob10: tsuku_version
              DISCOVERY_SCHEMA_VERSION, // blob11: schema_version
            ],
            indexes: [keepName(discoveryEvent.tool_name)],
          });

          return new Response("ok", { status: 200, headers: corsHeaders });
        }

        // Check if it's an update outcome event
        const updateOutcomeActions: UpdateOutcomeActionType[] = [
          "update_outcome_success",
          "update_outcome_failure",
          "update_outcome_rollback",
        ];

        if (typeof event.action === "string" && updateOutcomeActions.includes(event.action as UpdateOutcomeActionType)) {
          const outcomeEvent: UpdateOutcomeTelemetryEvent = {
            action: event.action as UpdateOutcomeActionType,
            recipe: (event.recipe as string) || "",
            version_previous: (event.version_previous as string) || "",
            version_target: (event.version_target as string) || "",
            trigger: (event.trigger as string) || "",
            error_type: (event.error_type as string) || "",
            os: (event.os as string) || "",
            arch: (event.arch as string) || "",
            tsuku_version: (event.tsuku_version as string) || "",
            schema_version: (event.schema_version as string) || "",
          };

          const validationError = validateUpdateOutcomeEvent(outcomeEvent);
          if (validationError) {
            return new Response(`Bad request: ${validationError}`, {
              status: 400,
              headers: corsHeaders,
            });
          }

          // Write update outcome event with 10-blob layout
          env.ANALYTICS.writeDataPoint({
            blobs: [
              outcomeEvent.action,           // blob0: action
              keepName(outcomeEvent.recipe), // blob1: recipe
              keepVersion(outcomeEvent.version_previous), // blob2: version_previous
              keepVersion(outcomeEvent.version_target), // blob3: version_target
              keepName(outcomeEvent.trigger), // blob4: trigger
              keepName(outcomeEvent.error_type), // blob5: error_type
              keepName(outcomeEvent.os), // blob6: os
              keepName(outcomeEvent.arch), // blob7: arch
              keepVersion(outcomeEvent.tsuku_version), // blob8: tsuku_version
              UPDATE_OUTCOME_SCHEMA_VERSION, // blob9: schema_version
            ],
            indexes: [keepName(outcomeEvent.recipe)],
          });

          return new Response("ok", { status: 200, headers: corsHeaders });
        }

        // Validate required action field for regular events
        const validActions: ActionType[] = [
          "install",
          "update",
          "remove",
          "create",
          "command",
        ];
        if (
          typeof event.action !== "string" ||
          !validActions.includes(event.action as ActionType)
        ) {
          return new Response("Bad request: invalid action", {
            status: 400,
            headers: corsHeaders,
          });
        }

        // Validate event fields based on action type
        const telemetryEvent: TelemetryEvent = {
          action: event.action as ActionType,
          recipe: event.recipe as string | undefined,
          version_constraint: event.version_constraint as string | undefined,
          version_resolved: event.version_resolved as string | undefined,
          version_previous: event.version_previous as string | undefined,
          os: event.os as string | undefined,
          arch: event.arch as string | undefined,
          tsuku_version: event.tsuku_version as string | undefined,
          is_dependency: event.is_dependency as boolean | undefined,
          command: event.command as string | undefined,
          flags: event.flags as string | undefined,
          template: event.template as string | undefined,
        };
        const validationError = validateEvent(telemetryEvent);
        if (validationError) {
          return new Response(`Bad request: ${validationError}`, {
            status: 400,
            headers: corsHeaders,
          });
        }

        const action = event.action as ActionType;

        // Build 13-element blob array per schema
        const recipe = keepName(event.recipe);
        const index =
          action === "install" || action === "update" || action === "remove"
            ? recipe
            : action;

        env.ANALYTICS.writeDataPoint({
          blobs: [
            action, // blob0: action
            recipe, // blob1: recipe
            keepVersion(event.version_constraint), // blob2
            keepVersion(event.version_resolved), // blob3
            keepVersion(event.version_previous), // blob4
            keepName(event.os), // blob5
            keepName(event.arch), // blob6
            keepVersion(event.tsuku_version), // blob7
            keepNumber(event.is_dependency), // blob8
            keepName(event.command), // blob9
            keepName(event.flags), // blob10
            keepName(event.template), // blob11
            SCHEMA_VERSION, // blob12
          ],
          indexes: [index],
        });

        return new Response("ok", { status: 200, headers: corsHeaders });
      } catch {
        return new Response("Bad request: invalid JSON", {
          status: 400,
          headers: corsHeaders,
        });
      }
    }

    // GET /stats - return aggregated statistics
    if (request.method === "GET" && url.pathname === "/stats") {
      try {
        const stats = await getStats(env);
        return new Response(JSON.stringify(stats), {
          status: 200,
          headers: { ...corsHeaders, "Content-Type": "application/json" },
        });
      } catch (error) {
        return new Response(JSON.stringify({ error: String(error) }), {
          status: 500,
          headers: { ...corsHeaders, "Content-Type": "application/json" },
        });
      }
    }

    // GET /stats/discovery - return discovery resolver statistics
    if (request.method === "GET" && url.pathname === "/stats/discovery") {
      try {
        const stats = await getDiscoveryStats(env);
        return new Response(JSON.stringify(stats), {
          status: 200,
          headers: { ...corsHeaders, "Content-Type": "application/json" },
        });
      } catch (error) {
        return new Response(JSON.stringify({ error: String(error) }), {
          status: 500,
          headers: { ...corsHeaders, "Content-Type": "application/json" },
        });
      }
    }

    // GET /stats/updates - return update outcome statistics
    if (request.method === "GET" && url.pathname === "/stats/updates") {
      try {
        const stats = await getUpdateStats(env);
        return new Response(JSON.stringify(stats), {
          status: 200,
          headers: { ...corsHeaders, "Content-Type": "application/json" },
        });
      } catch (error) {
        return new Response(JSON.stringify({ error: String(error) }), {
          status: 500,
          headers: { ...corsHeaders, "Content-Type": "application/json" },
        });
      }
    }

    // GET /health - health check
    if (url.pathname === "/health") {
      return new Response("ok", { status: 200, headers: corsHeaders });
    }

    // GET /version - deployment info (protected by token)
    if (request.method === "GET" && url.pathname === "/version") {
      const authHeader = request.headers.get("Authorization");
      const expectedToken = env.VERSION_TOKEN;

      if (!expectedToken) {
        return new Response("Version endpoint not configured", {
          status: 503,
          headers: corsHeaders,
        });
      }

      if (!authHeader || authHeader !== `Bearer ${expectedToken}`) {
        return new Response("Unauthorized", {
          status: 401,
          headers: corsHeaders,
        });
      }

      return new Response(
        JSON.stringify({
          commit_sha: env.COMMIT_SHA || "unknown",
          deploy_time: env.DEPLOY_TIME || "unknown",
          schema_version: SCHEMA_VERSION,
        }),
        {
          status: 200,
          headers: { ...corsHeaders, "Content-Type": "application/json" },
        }
      );
    }

    // POST /batch-metrics - upload batch validation results to D1
    if (request.method === "POST" && url.pathname === "/batch-metrics") {
      const authHeader = request.headers.get("Authorization");
      if (!env.BATCH_METRICS_TOKEN || !authHeader || authHeader !== `Bearer ${env.BATCH_METRICS_TOKEN}`) {
        return new Response("Unauthorized", { status: 401, headers: corsHeaders });
      }

      let payload: BatchMetricsPayload;
      try {
        payload = (await request.json()) as BatchMetricsPayload;
      } catch {
        return new Response("Bad request: invalid JSON", { status: 400, headers: corsHeaders });
      }

      const validationError = validateBatchMetrics(payload);
      if (validationError) {
        return new Response(`Bad request: ${validationError}`, { status: 400, headers: corsHeaders });
      }

      try {
        const batchResult = await env.BATCH_METRICS.prepare(
          `INSERT INTO batch_runs (batch_id, ecosystem, started_at, completed_at, total_recipes, passed, failed, skipped, success_rate, macos_minutes, linux_minutes)
           VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
        )
          .bind(
            payload.batch_id,
            payload.ecosystem,
            payload.started_at,
            payload.completed_at || null,
            payload.total_recipes,
            payload.passed,
            payload.failed,
            payload.skipped,
            payload.success_rate,
            payload.macos_minutes || 0,
            payload.linux_minutes || 0
          )
          .run();

        const batchRunId = batchResult.meta.last_row_id;

        if (payload.results.length > 0) {
          const stmt = env.BATCH_METRICS.prepare(
            `INSERT INTO recipe_results (batch_run_id, recipe_name, ecosystem, result, error_category, error_message, duration_seconds)
             VALUES (?, ?, ?, ?, ?, ?, ?)`
          );

          const inserts = payload.results.map((r) =>
            stmt.bind(
              batchRunId,
              r.recipe_name,
              r.ecosystem,
              r.result,
              r.error_category || null,
              r.error_message || null,
              r.duration_seconds || 0
            )
          );

          await env.BATCH_METRICS.batch(inserts);
        }

        return new Response(
          JSON.stringify({ batch_run_id: batchRunId }),
          { status: 201, headers: { ...corsHeaders, "Content-Type": "application/json" } }
        );
      } catch (error) {
        const message = error instanceof Error ? error.message : "Unknown error";
        return new Response(
          JSON.stringify({ error: "Failed to insert batch metrics", detail: message }),
          { status: 500, headers: { ...corsHeaders, "Content-Type": "application/json" } }
        );
      }
    }

    return new Response("Not found", { status: 404, headers: corsHeaders });
  },
};
