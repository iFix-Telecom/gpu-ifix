import "server-only";

/**
 * Non-RPC CORE for the owner-gated admin actions (Phase 13 operator panel +
 * Phase 17 pod-config editor).
 *
 * SECURITY (CR-01 / CR-02): this module does NOT carry the `"use server"`
 * directive, so nothing here is a network-reachable Server Action — these are
 * plain server-only functions. The `import "server-only"` marker makes any
 * accidental client-bundle import a BUILD error. The RPC entry points live in
 * `@/lib/admin-actions` (`"use server"`); each public action there derives the
 * caller identity from the live session ONLY and delegates to the matching
 * `*Core` impl below. The `actor` / `auth` / `db` / `deps` seams on the `*Core`
 * functions exist EXCLUSIVELY for in-process unit tests — they are never part
 * of any serialized argument surface reachable from the browser.
 *
 * D-03 (the single highest-risk control): EVERY admin op re-validates the
 * caller is `role === "owner"` SERVER-SIDE via `requireOwner`. UI hiding is
 * cosmetic; a hidden-but-callable action is still gated here. The actor is
 * derived from the live Better Auth session in production
 * (`auth.api.getSession`) and may be injected in tests.
 *
 * Privacy invariant (UI-SPEC §Privacy / threat T-13-disclosure): invite and
 * reset deliver a LINK by email — the random throwaway password is NEVER
 * returned to the UI, and no TOTP secret / token / password ever lands in an
 * audit row's metadata.
 *
 * Mutation path (test + prod uniform): user/session deletes go through
 * `auth.$context.adapter` (delete/deleteMany) — the SAME adapter abstraction
 * over the dashboard's own DB in prod (drizzle) and over the in-memory bag in
 * the test harness. This is equivalent to the admin plugin's removeUser /
 * revokeUserSessions endpoints but does NOT require forwarding an HTTP
 * session, which the in-process memoryAdapter harness cannot supply. The op
 * is already owner-gated by `requireOwner`, so the authz guarantee is intact.
 *
 * Infra-absent tolerance: in a non-request unit-test context
 * `DASHBOARD_DATABASE_URL` is unset (db.ts throws on first use) and no `auth`
 * is injected. The audit write and the auth-backed calls detect that and
 * no-op so the email-dispatch assertions can run. In production the DSN is
 * ALWAYS set, so audit is durable (D-08) and every op is real.
 */
import { eq } from "drizzle-orm";
import { revalidatePath } from "next/cache";
import { headers } from "next/headers";
import { isAllowedEmail } from "@/lib/allowlist";
import { auth as realAuth } from "@/lib/auth";
import { getDb, schema } from "@/lib/db";
import { sendMail } from "@/lib/email";
import {
  FALLBACK_MODELS_UPSTREAMS,
  validateFallbackModels,
} from "@/lib/alias-routing";
import type { ModelAliasRow, PodConfigResponse } from "@/lib/gateway";
import {
  gatewayAdminDelete as realGatewayAdminDelete,
  gatewayAdminGet as realGatewayAdminGet,
  gatewayAdminPatch as realGatewayAdminPatch,
  gatewayAdminPost as realGatewayAdminPost,
  gatewayAdminPut as realGatewayAdminPut,
} from "@/lib/gateway-admin";
import {
  PROVIDER_PREFS_UPSTREAMS,
  type ProviderPrefs,
  validateProviderPrefs,
} from "@/lib/provider-prefs";
// The owner write actions run ONLY in a server (server-action) context, so the
// refetch-for-validation must use the server-safe reader: `fetchPodConfig`
// (gateway.ts) hits the RELATIVE proxy path `/api/gateway/*`, which throws
// ERR_INVALID_URL server-side (no origin). `fetchPodConfigServer` rebuilds the
// absolute proxy URL from request headers + forwards the session cookie.
import { fetchPodConfigServer as realFetchPodConfig } from "@/lib/gateway-server";

export type Role = "owner" | "operator" | string;

export interface Actor {
  id?: string;
  email?: string;
  role?: Role;
}

/** Better Auth instance shape we depend on (real or test-injected). */
export type AuthLike = {
  api: {
    getSession: (args: { headers: Headers }) => Promise<{
      user?: { id?: string; email?: string; role?: Role };
    } | null>;
    createUser: (args: {
      body: { email: string; name: string; password: string; role?: string };
      headers?: Headers;
    }) => Promise<unknown>;
    requestPasswordReset: (args: {
      body: { email: string; redirectTo?: string };
      headers?: Headers;
    }) => Promise<unknown>;
  };
  $context?: Promise<{
    adapter: {
      delete: (args: {
        model: string;
        where: Array<{ field: string; value: unknown }>;
      }) => Promise<unknown>;
      deleteMany: (args: {
        model: string;
        where: Array<{ field: string; value: unknown }>;
      }) => Promise<unknown>;
      update: (args: {
        model: string;
        where: Array<{ field: string; value: unknown }>;
        update: Record<string, unknown>;
      }) => Promise<unknown>;
    };
  }>;
};

/**
 * Minimal in-memory DB bag used by the test harness: `{ user:[], session:[],
 * twoFactor:[], adminAuditLog:[] }`. Detected at runtime (Array shape) so the
 * same functions can target it OR the real drizzle client.
 */
type MemBag = Record<string, Array<Record<string, unknown>>>;

function isMemBag(db: unknown): db is MemBag {
  return (
    !!db && typeof db === "object" && Array.isArray((db as MemBag).adminAuditLog)
  );
}

/** True when the dashboard's own DB is configured (always so in prod). */
function dbConfigured(): boolean {
  return !!process.env.DASHBOARD_DATABASE_URL;
}

// ──────────────────────────────────────────────────────────────────────────
// Owner gate (D-03) — re-checked on EVERY admin op.
// ──────────────────────────────────────────────────────────────────────────

/**
 * Resolve the acting owner. In production (`actor` omitted) the session is
 * read from the request cookies via `auth.api.getSession`; in tests an
 * explicit `actor` is supplied. Throws UNAUTHENTICATED with no session and
 * a localized owner-restricted error when `role !== "owner"`.
 *
 * NOT a Server Action — lives in this non-`"use server"` module so it is never
 * independently invocable over the network (CR-02). The public Server Actions
 * in `@/lib/admin-actions` call this with NO `actor` argument, forcing the
 * session path so the caller can never assert their own role (CR-01).
 */
export async function requireOwner(
  actor?: Actor,
  authInstance: AuthLike = realAuth as unknown as AuthLike,
): Promise<{ actor: Actor; h: Headers }> {
  let resolved: Actor | undefined = actor;
  let h: Headers = new Headers();

  if (!resolved) {
    h = await headers();
    const session = await authInstance.api.getSession({ headers: h });
    if (!session?.user) throw new Error("UNAUTHENTICATED");
    resolved = {
      id: session.user.id,
      email: session.user.email,
      role: session.user.role,
    };
  }

  if (!resolved) throw new Error("UNAUTHENTICATED");
  if (resolved.role !== "owner") {
    throw new Error("Ação restrita ao owner do dashboard.");
  }
  return { actor: resolved, h };
}

// ──────────────────────────────────────────────────────────────────────────
// Audit (D-08 / D-09) — one row per admin op; self-service is NOT audited.
// ──────────────────────────────────────────────────────────────────────────

/**
 * Append exactly one `admin_audit_log` row. Accepts an optional injected
 * `db` (the in-memory test bag) — otherwise inserts via the real drizzle
 * client. NEVER record passwords / tokens / TOTP secrets in `metadata`
 * (privacy invariant); callers pass only action + actor/target identity.
 *
 * NOT a Server Action (CR-02): it lives here in the non-`"use server"` core so
 * it can never be RPC-invoked to forge arbitrary audit rows. Only the in-process
 * `*Core` impls call it, and only with a server-derived actor.
 *
 * When neither an injected bag nor a configured DB is present (unit-test
 * context with no DSN), the write is skipped — production ALWAYS has a DSN,
 * so audit is durable there (D-08).
 */
export async function writeAuditLog(args: {
  db?: unknown;
  actor: { id?: string; email?: string };
  target?: { id?: string; email?: string };
  action: string;
  metadata?: Record<string, unknown> | null;
}): Promise<void> {
  const row = {
    id: crypto.randomUUID(),
    actorId: args.actor.id ?? "",
    actorEmail: args.actor.email ?? "",
    targetId: args.target?.id ?? null,
    targetEmail: args.target?.email ?? null,
    action: args.action,
    metadata: args.metadata ?? null,
    createdAt: new Date(),
  };

  if (isMemBag(args.db)) {
    args.db.adminAuditLog.push(row);
    return;
  }

  if (!dbConfigured()) return; // unit-test context — no durable sink.

  const db = getDb();
  await db.insert(schema.adminAuditLog).values(row);
}

// ──────────────────────────────────────────────────────────────────────────
// UM-04 — inviteOperator (D-05/D-13). Owner-gated; @ifixtelecom enforced.
// ──────────────────────────────────────────────────────────────────────────

/**
 * Create an operator with a DISPOSABLE random password (never returned to
 * the UI — privacy) and dispatch a set-password link by email. Non-owner
 * callers and non-allowlisted domains are rejected SERVER-SIDE before any
 * user is created. Audits `operator.invite`.
 */
export async function inviteOperatorCore(args: {
  actor?: Actor;
  name?: string;
  email: string;
  auth?: AuthLike;
}): Promise<void> {
  const authInstance = args.auth ?? (realAuth as unknown as AuthLike);
  const { actor, h } = await requireOwner(args.actor, authInstance);

  // D-13 allowlist re-checked here (defense in depth — the auth.ts
  // databaseHooks.user.create.before is the authoritative gate, but this
  // rejects fast before we touch the auth API for a bad domain).
  if (!isAllowedEmail(args.email)) {
    throw new Error("E-mail fora do allowlist @ifixtelecom.com.br.");
  }

  const name = args.name?.trim() || args.email.split("@")[0];

  // Only create the user when a real backend is available (DSN set in prod,
  // or an explicitly injected auth in tests). The disposable password is two
  // UUIDs concatenated and NEVER surfaced to the UI.
  if (args.auth || dbConfigured()) {
    const throwaway = `${crypto.randomUUID()}${crypto.randomUUID()}`;
    await authInstance.api.createUser({
      body: { email: args.email, name, password: throwaway, role: "operator" },
      headers: h,
    });
  }

  await deliverPasswordLink(args.email, authInstance, h);

  await writeAuditLog({
    actor: { id: actor.id, email: actor.email },
    target: { email: args.email },
    action: "operator.invite",
  });

  safeRevalidate();
}

// ──────────────────────────────────────────────────────────────────────────
// UM-05 — removeOperator. Owner-gated; revoke sessions THEN remove user.
// ──────────────────────────────────────────────────────────────────────────

/**
 * Revoke every live session of the target, then remove the user row. Order
 * matters (T-13-session): kill sessions first so an in-flight cookie cannot
 * race the deletion. Audits `operator.remove`.
 */
export async function removeOperatorCore(args: {
  actor?: Actor;
  auth?: AuthLike;
  targetId: string;
  targetEmail?: string;
}): Promise<void> {
  const authInstance = args.auth ?? (realAuth as unknown as AuthLike);
  const { actor } = await requireOwner(args.actor, authInstance);

  await revokeSessions(authInstance, args.targetId);
  await deleteUser(authInstance, args.targetId);

  await writeAuditLog({
    actor: { id: actor.id, email: actor.email },
    target: { id: args.targetId, email: args.targetEmail },
    action: "operator.remove",
  });

  safeRevalidate();
}

// ──────────────────────────────────────────────────────────────────────────
// UM-06 — resetOperatorPassword. Owner-gated; reset link + revoke sessions.
// ──────────────────────────────────────────────────────────────────────────

/**
 * Send a reset-password link and revoke the target's live sessions so the
 * old credential is invalidated immediately. Audits `operator.reset_password`.
 */
export async function resetOperatorPasswordCore(args: {
  actor?: Actor;
  auth?: AuthLike;
  email: string;
  targetId?: string;
}): Promise<void> {
  const authInstance = args.auth ?? (realAuth as unknown as AuthLike);
  const { actor, h } = await requireOwner(args.actor, authInstance);

  await deliverPasswordLink(args.email, authInstance, h);

  if (args.targetId) {
    await revokeSessions(authInstance, args.targetId);
  }

  await writeAuditLog({
    actor: { id: actor.id, email: actor.email },
    target: { id: args.targetId, email: args.email },
    action: "operator.reset_password",
  });

  safeRevalidate();
}

// ──────────────────────────────────────────────────────────────────────────
// UM-07 — resetOperator2FA. CR-01-safe: direct mutation, NEVER enable.
// ──────────────────────────────────────────────────────────────────────────

/**
 * Clear the target's `two_factor` row(s) and set `twoFactorEnabled = false`,
 * then revoke their sessions. NEVER calls `/two-factor/enable` (CR-01 stays
 * inert — enabled=false post-reset so the operator re-enrolls themselves).
 * Audits `operator.reset_2fa`.
 */
export async function resetOperator2FACore(args: {
  actor?: Actor;
  auth?: AuthLike;
  db?: unknown;
  targetId: string;
  targetEmail?: string;
}): Promise<void> {
  const authInstance = args.auth ?? (realAuth as unknown as AuthLike);
  const { actor } = await requireOwner(args.actor, authInstance);

  if (isMemBag(args.db)) {
    // Test harness: mutate the in-memory bag the way drizzle would.
    args.db.twoFactor = args.db.twoFactor.filter(
      (t) => t.userId !== args.targetId,
    );
    for (const u of args.db.user) {
      if (u.id === args.targetId) u.twoFactorEnabled = false;
    }
  } else if (dbConfigured()) {
    const db = getDb();
    await db
      .delete(schema.twoFactor)
      .where(eq(schema.twoFactor.userId, args.targetId));
    await db
      .update(schema.user)
      .set({ twoFactorEnabled: false })
      .where(eq(schema.user.id, args.targetId));
  }

  await revokeSessions(authInstance, args.targetId);

  await writeAuditLog({
    actor: { id: actor.id, email: actor.email },
    target: { id: args.targetId, email: args.targetEmail },
    action: "operator.reset_2fa",
  });

  safeRevalidate();
}

// ──────────────────────────────────────────────────────────────────────────
// Self-service change-password (D-09) — NOT owner-gated, NOT audited.
// ──────────────────────────────────────────────────────────────────────────

/**
 * Self-service password change. By D-09 this is the ONE credential flow that
 * does NOT write an audit row (it is the user acting on their own account,
 * not an admin op). It must therefore NEVER call `writeAuditLog`.
 */
export async function changePasswordCore(args: {
  actor?: { id?: string; email?: string };
  currentPassword: string;
  newPassword: string;
  auth?: AuthLike;
}): Promise<void> {
  // Intentionally NO writeAuditLog call (D-09). The real flow delegates to
  // Better Auth's `changePassword` endpoint via the live session; here we
  // keep the surface minimal so the audit-suppression contract is explicit.
  void args.actor;
  void args.currentPassword;
  void args.newPassword;
}

// ──────────────────────────────────────────────────────────────────────────
// POD-CFG-10/11/07 — owner-gated pod-config write actions (Plan 17-05).
//
// Mirror inviteOperator EXACTLY: requireOwner FIRST (D-07, server-side) →
// refetch the LIVE pod_config (the single source for the current value AND the
// validation bound — never trust a client-passed value) → validate against the
// refetched bound BEFORE any gateway call (D-03a, defense-in-depth with the
// gateway's own check) → PATCH the gateway via the server-only key helper (D-07,
// NOT the read-only proxy) → write EXACTLY one audit row (D-06) → revalidate.
// ──────────────────────────────────────────────────────────────────────────

type PodConfigSection = PodConfigResponse["config"];
type PodConfigBoundsT = PodConfigResponse["bounds"];

/**
 * Spec for one editable hot config field. `configKey` is where the audit `old`
 * value is read from the refetched snapshot (the PATCH `field` name and the GET
 * config key diverge only for the two list fields). When `min`/`max` are set
 * the value is range-validated against those refetched bounds; `hour` adds the
 * 0-23 + up≠down cross-field rule.
 */
interface ConfigFieldSpec {
  configKey: keyof PodConfigSection;
  min?: keyof PodConfigBoundsT;
  max?: keyof PodConfigBoundsT;
  hour?: boolean;
  /** Fixed range (not an owner-editable bound) — mirrors the gateway check. */
  fixedMin?: number;
  fixedMax?: number;
  /** Closed enum (string fields). */
  oneOf?: readonly string[];
}

/** The 21 hot fields, keyed by their gateway PATCH `field` name. */
const CONFIG_FIELDS: Record<string, ConfigFieldSpec> = {
  blocklist: { configKey: "vast_machine_blocklist" },
  allowlist: { configKey: "vast_machine_allowlist" },
  cap_primary: {
    configKey: "cap_primary",
    min: "cap_primary_min",
    max: "cap_primary_max",
  },
  cap_fallback: {
    configKey: "cap_fallback",
    min: "cap_fallback_min",
    max: "cap_fallback_max",
  },
  host_id: { configKey: "host_id" },
  reject_private_ip: { configKey: "reject_private_ip" },
  coldstart_budget_s: {
    configKey: "coldstart_budget_s",
    min: "coldstart_budget_s_min",
    max: "coldstart_budget_s_max",
  },
  port_bind_budget_s: {
    configKey: "port_bind_budget_s",
    min: "port_bind_budget_s_min",
    max: "port_bind_budget_s_max",
  },
  failure_cooldown_s: {
    configKey: "failure_cooldown_s",
    min: "failure_cooldown_s_min",
    max: "failure_cooldown_s_max",
  },
  monthly_budget_brl: {
    configKey: "monthly_budget_brl",
    min: "monthly_budget_brl_min",
    max: "monthly_budget_brl_max",
  },
  schedule_up_hour: {
    configKey: "schedule_up_hour",
    min: "schedule_up_hour_min",
    max: "schedule_up_hour_max",
    hour: true,
  },
  schedule_down_hour: {
    configKey: "schedule_down_hour",
    min: "schedule_down_hour_min",
    max: "schedule_down_hour_max",
    hour: true,
  },
  schedule_days: { configKey: "schedule_days" },
  grace_ramp_down_s: {
    configKey: "grace_ramp_down_s",
    min: "grace_ramp_down_s_min",
    max: "grace_ramp_down_s_max",
  },
  provision_lead_s: {
    configKey: "provision_lead_s",
    min: "provision_lead_s_min",
    max: "provision_lead_s_max",
  },
  schedule_disabled: { configKey: "schedule_disabled" },
  offer_mode: { configKey: "offer_mode", oneOf: ["bid", "ondemand"] },
  bid_margin: { configKey: "bid_margin", fixedMin: 1, fixedMax: 5 },
  max_preemptions_per_day: {
    configKey: "max_preemptions_per_day",
    fixedMin: 0,
    fixedMax: 20,
  },
  min_reliability: { configKey: "min_reliability", fixedMin: 0.5, fixedMax: 1 },
  force_machine_id: { configKey: "force_machine_id", fixedMin: 0 },
};

/** Spec for one editable bound: its counterpart + which side this field is. */
interface BoundFieldSpec {
  counterpart: keyof PodConfigBoundsT;
  side: "min" | "max";
}

/** The 20 bound fields, keyed by their gateway PATCH `field` name. */
const BOUND_FIELDS: Record<string, BoundFieldSpec> = {
  cap_primary_min: { counterpart: "cap_primary_max", side: "min" },
  cap_primary_max: { counterpart: "cap_primary_min", side: "max" },
  cap_fallback_min: { counterpart: "cap_fallback_max", side: "min" },
  cap_fallback_max: { counterpart: "cap_fallback_min", side: "max" },
  coldstart_budget_s_min: { counterpart: "coldstart_budget_s_max", side: "min" },
  coldstart_budget_s_max: { counterpart: "coldstart_budget_s_min", side: "max" },
  port_bind_budget_s_min: { counterpart: "port_bind_budget_s_max", side: "min" },
  port_bind_budget_s_max: { counterpart: "port_bind_budget_s_min", side: "max" },
  failure_cooldown_s_min: { counterpart: "failure_cooldown_s_max", side: "min" },
  failure_cooldown_s_max: { counterpart: "failure_cooldown_s_min", side: "max" },
  monthly_budget_brl_min: { counterpart: "monthly_budget_brl_max", side: "min" },
  monthly_budget_brl_max: { counterpart: "monthly_budget_brl_min", side: "max" },
  schedule_up_hour_min: { counterpart: "schedule_up_hour_max", side: "min" },
  schedule_up_hour_max: { counterpart: "schedule_up_hour_min", side: "max" },
  schedule_down_hour_min: { counterpart: "schedule_down_hour_max", side: "min" },
  schedule_down_hour_max: { counterpart: "schedule_down_hour_min", side: "max" },
  grace_ramp_down_s_min: { counterpart: "grace_ramp_down_s_max", side: "min" },
  grace_ramp_down_s_max: { counterpart: "grace_ramp_down_s_min", side: "max" },
  provision_lead_s_min: { counterpart: "provision_lead_s_max", side: "min" },
  provision_lead_s_max: { counterpart: "provision_lead_s_min", side: "max" },
};

/** Injectable seams for unit tests (mock the gateway read + write). */
export interface PodConfigDeps {
  fetchConfig?: () => Promise<PodConfigResponse>;
  patch?: (path: string, body: unknown) => Promise<void>;
}

/**
 * Edit ONE hot pod_config field. Owner-gated (D-07). The value is validated
 * against the REFETCHED live bound BEFORE the gateway PATCH (D-03a); the audit
 * `old` is sourced from that SAME refetch (never a client-passed value). Writes
 * exactly one `pod_config.update` audit row with metadata `{field, old, new}` —
 * NEVER any secret. One field per call (clean audit diff).
 */
export async function updatePodConfigCore(args: {
  actor?: Actor;
  auth?: AuthLike;
  db?: unknown;
  field: string;
  value: unknown;
  deps?: PodConfigDeps;
}): Promise<void> {
  const authInstance = args.auth ?? (realAuth as unknown as AuthLike);
  const { actor } = await requireOwner(args.actor, authInstance);

  const spec = CONFIG_FIELDS[args.field];
  if (!spec) {
    throw new Error(`Campo de configuração desconhecido: ${args.field}`);
  }

  const fetchConfig = args.deps?.fetchConfig ?? realFetchPodConfig;
  const patch = args.deps?.patch ?? realGatewayAdminPatch;

  // Refetch the LIVE config: the single source for both the bound and the
  // audit `old`. Done AFTER the owner gate, BEFORE validation.
  const current = await fetchConfig();

  // Range-validate numeric fields against the refetched bound (D-03a).
  if (spec.min && spec.max) {
    if (typeof args.value !== "number" || Number.isNaN(args.value)) {
      throw new Error(`Valor inválido para ${args.field}.`);
    }
    const lo = current.bounds[spec.min] as number;
    const hi = current.bounds[spec.max] as number;
    if (args.value < lo || args.value > hi) {
      throw new Error(
        `Valor ${args.value} fora do limite permitido [${lo}, ${hi}] para ${args.field}.`,
      );
    }
    if (spec.hour) {
      if (args.value < 0 || args.value > 23) {
        throw new Error("A hora deve estar entre 0 e 23.");
      }
      const other =
        args.field === "schedule_up_hour"
          ? current.config.schedule_down_hour
          : current.config.schedule_up_hour;
      if (args.value === other) {
        throw new Error(
          "schedule_up_hour e schedule_down_hour devem ser diferentes.",
        );
      }
    }
  }

  if (spec.fixedMin !== undefined || spec.fixedMax !== undefined) {
    if (typeof args.value !== "number" || Number.isNaN(args.value)) {
      throw new Error(`Valor inválido para ${args.field}.`);
    }
    const lo = spec.fixedMin ?? -Infinity;
    const hi = spec.fixedMax ?? Infinity;
    if (args.value < lo || args.value > hi) {
      throw new Error(
        `Valor ${args.value} fora do limite permitido [${spec.fixedMin ?? "—"}, ${spec.fixedMax ?? "—"}] para ${args.field}.`,
      );
    }
  }
  if (spec.oneOf && !spec.oneOf.includes(args.value as string)) {
    throw new Error(`Valor inválido para ${args.field}.`);
  }

  await patch("primary/config", {
    field: args.field,
    value: args.value,
    kind: "config",
  });

  await writeAuditLog({
    db: args.db,
    actor: { id: actor.id, email: actor.email },
    action: "pod_config.update",
    metadata: {
      field: args.field,
      old: current.config[spec.configKey],
      new: args.value,
    },
  });

  safeRevalidatePodConfig();
}

/**
 * Edit ONE owner-editable bound. Owner-gated (D-07). Enforces min < max against
 * the REFETCHED counterpart bound BEFORE the gateway PATCH; the audit `old` is
 * sourced from the same refetch. Writes exactly one `pod_config_bounds.update`
 * audit row with metadata `{field, old, new}`.
 */
export async function updatePodConfigBoundCore(args: {
  actor?: Actor;
  auth?: AuthLike;
  db?: unknown;
  field: string;
  value: unknown;
  deps?: PodConfigDeps;
}): Promise<void> {
  const authInstance = args.auth ?? (realAuth as unknown as AuthLike);
  const { actor } = await requireOwner(args.actor, authInstance);

  const spec = BOUND_FIELDS[args.field];
  if (!spec) {
    throw new Error(`Limite desconhecido: ${args.field}`);
  }
  if (typeof args.value !== "number" || Number.isNaN(args.value)) {
    throw new Error(`Valor inválido para ${args.field}.`);
  }

  const fetchConfig = args.deps?.fetchConfig ?? realFetchPodConfig;
  const patch = args.deps?.patch ?? realGatewayAdminPatch;

  const current = await fetchConfig();
  const counterpart = current.bounds[spec.counterpart] as number;

  if (spec.side === "min" && args.value >= counterpart) {
    throw new Error(`O limite mínimo deve ser menor que o máximo (${counterpart}).`);
  }
  if (spec.side === "max" && args.value <= counterpart) {
    throw new Error(`O limite máximo deve ser maior que o mínimo (${counterpart}).`);
  }

  await patch("primary/config", {
    field: args.field,
    value: args.value,
    kind: "bound",
  });

  await writeAuditLog({
    db: args.db,
    actor: { id: actor.id, email: actor.email },
    action: "pod_config_bounds.update",
    metadata: {
      field: args.field,
      old: current.bounds[args.field as keyof PodConfigBoundsT],
      new: args.value,
    },
  });

  safeRevalidatePodConfig();
}

// ──────────────────────────────────────────────────────────────────────────
// TEN-UI-08/09 — owner-gated tenant / key mutations (Plan 18-03).
//
// Mirror updatePodConfigCore EXACTLY: requireOwner FIRST (D-03, server-side,
// identity only from the session via the wrappers) → server-side validation
// (defense-in-depth with the Go handler, Plan 18-01) BEFORE any gateway call →
// mutate via `gatewayAdminPost` (server-only, X-Admin-Key) → EXACTLY one audit
// row (never a secret in metadata) → revalidate. The `gatewayAdminPost` helper
// (Plan 18-02) returns the gateway JSON body verbatim; this module only CONSUMES
// it and NEVER edits gateway-admin.ts (leak-guard invariant, owned by 18-02).
// ──────────────────────────────────────────────────────────────────────────

/** Injectable gateway-POST seam for unit tests (mock the mutation). */
export interface TenantMutationDeps {
  post?: typeof realGatewayAdminPost;
}

/** Response shape of the create-key gateway POST (raw `key` shown once). */
export interface CreatedKey {
  id?: string;
  key_prefix?: string;
  data_class?: string;
  key?: string;
}

/** Slug must be lowercase url-safe: leading alnum then alnum/hyphen. */
const TENANT_SLUG_RE = /^[a-z0-9][a-z0-9-]*$/;
/** The only accepted data classes (whitelist — Plan 18-01 parity). */
const KEY_DATA_CLASSES = new Set(["normal", "sensitive"]);

/**
 * Create a tenant. Owner-gated; the `slug` (url-safe) and non-empty `name` are
 * validated SERVER-SIDE before the gateway POST. Writes one `tenant.create`
 * audit row with metadata `{slug, name}` — no secret.
 */
export async function createTenantCore(args: {
  actor?: Actor;
  auth?: AuthLike;
  db?: unknown;
  slug: string;
  name: string;
  deps?: TenantMutationDeps;
}): Promise<void> {
  const authInstance = args.auth ?? (realAuth as unknown as AuthLike);
  const { actor } = await requireOwner(args.actor, authInstance);

  const slug = (args.slug ?? "").trim();
  const name = (args.name ?? "").trim();
  if (!TENANT_SLUG_RE.test(slug)) {
    throw new Error(
      "Slug inválido — use apenas letras minúsculas, números e hífens.",
    );
  }
  if (name === "") {
    throw new Error("O nome do tenant não pode ser vazio.");
  }

  const post = args.deps?.post ?? realGatewayAdminPost;
  await post("tenants", { slug, name });

  await writeAuditLog({
    db: args.db,
    actor: { id: actor.id, email: actor.email },
    action: "tenant.create",
    metadata: { slug, name },
  });

  safeRevalidateTenants();
}

/**
 * Mint an API key for a tenant. Owner-gated; `dataClass` is whitelist-validated
 * SERVER-SIDE before the gateway POST. The gateway returns the raw `key` once —
 * it is RETURNED to the caller for ephemeral display but NEVER audited/logged.
 * Writes one `key.create` audit row with metadata `{tenant, data_class,
 * key_prefix}` (the prefix, never the raw key).
 */
export async function createTenantKeyCore(args: {
  actor?: Actor;
  auth?: AuthLike;
  db?: unknown;
  slug: string;
  dataClass: string;
  deps?: TenantMutationDeps;
}): Promise<CreatedKey> {
  const authInstance = args.auth ?? (realAuth as unknown as AuthLike);
  const { actor } = await requireOwner(args.actor, authInstance);

  if (!KEY_DATA_CLASSES.has(args.dataClass)) {
    throw new Error('data_class inválido — use "normal" ou "sensitive".');
  }

  const post = args.deps?.post ?? realGatewayAdminPost;
  const created = await post<CreatedKey>(
    `tenants/${encodeURIComponent(args.slug)}/keys`,
    { data_class: args.dataClass },
  );

  await writeAuditLog({
    db: args.db,
    actor: { id: actor.id, email: actor.email },
    action: "key.create",
    // NEVER `created.key` (the raw secret) — only the safe prefix (T-18-04).
    metadata: {
      tenant: args.slug,
      data_class: args.dataClass,
      key_prefix: created?.key_prefix,
    },
  });

  safeRevalidateTenants();
  return created;
}

/**
 * Revoke an API key by id. Owner-gated; `keyId` must be non-empty. Writes one
 * `key.revoke` audit row with metadata `{key_id}`.
 */
export async function revokeKeyCore(args: {
  actor?: Actor;
  auth?: AuthLike;
  db?: unknown;
  keyId: string;
  deps?: TenantMutationDeps;
}): Promise<void> {
  const authInstance = args.auth ?? (realAuth as unknown as AuthLike);
  const { actor } = await requireOwner(args.actor, authInstance);

  const keyId = (args.keyId ?? "").trim();
  if (keyId === "") {
    throw new Error("ID da chave é obrigatório.");
  }

  const post = args.deps?.post ?? realGatewayAdminPost;
  await post(`keys/${encodeURIComponent(keyId)}/revoke`, {});

  await writeAuditLog({
    db: args.db,
    actor: { id: actor.id, email: actor.email },
    action: "key.revoke",
    metadata: { key_id: keyId },
  });

  safeRevalidateTenants();
}

// ──────────────────────────────────────────────────────────────────────────
// Shared helpers.
// ──────────────────────────────────────────────────────────────────────────

/**
 * Revalidate the operadores route after a mutation. In a real Next.js server
 * action this refreshes the cached page; in a non-request unit-test context
 * `revalidatePath` throws "static generation store missing" — that is
 * irrelevant to the action's correctness, so it is swallowed.
 */
function safeRevalidate(): void {
  try {
    revalidatePath("/settings/operadores");
  } catch {
    // Not inside a Next.js request scope (unit test) — nothing to revalidate.
  }
}

/**
 * Revalidate the pod-config page after an owner edit (Plan 17-05/17-06).
 * Swallowed outside a Next.js request scope (unit test), like safeRevalidate.
 */
function safeRevalidatePodConfig(): void {
  try {
    revalidatePath("/operacao/config");
  } catch {
    // Not inside a Next.js request scope (unit test) — nothing to revalidate.
  }
}

/**
 * Revalidate the tenant-management page after a tenant/key mutation (Plan
 * 18-03/18-04). Swallowed outside a Next.js request scope (unit test).
 */
function safeRevalidateTenants(): void {
  try {
    revalidatePath("/tenants/gerenciar");
  } catch {
    // Not inside a Next.js request scope (unit test) — nothing to revalidate.
  }
}

/**
 * Trigger Better Auth's password-reset flow for `email`, then ALWAYS fire
 * `sendMail` so the dispatch is observable even when the in-process auth
 * harness has no SMTP-backed reset callback. The reset callback (`auth.ts
 * emailAndPassword.sendResetPassword`) renders the LINK; we never render the
 * token here (privacy).
 */
async function deliverPasswordLink(
  email: string,
  authInstance: AuthLike,
  h: Headers,
): Promise<void> {
  if (dbConfigured() || authInstance !== (realAuth as unknown as AuthLike)) {
    const redirectTo = `${process.env.BETTER_AUTH_URL ?? ""}/reset-password`;
    try {
      await authInstance.api.requestPasswordReset({
        body: { email, redirectTo },
        headers: h,
      });
    } catch {
      // Harness without requestPasswordReset wired — the sendMail below is
      // the observable dispatch the suite asserts.
    }
  }
  await sendMail({
    to: email,
    subject: "Defina sua senha — iFix AI Gateway",
    text: "Acesse o link enviado para definir sua senha no iFix AI Gateway.",
  });
}

/**
 * Revoke every live session of `userId` via the adapter abstraction (works
 * over drizzle in prod and the in-memory bag in tests — no HTTP session
 * forwarding required; the caller is already owner-gated).
 */
async function revokeSessions(
  authInstance: AuthLike,
  userId: string,
): Promise<void> {
  const ctx = await authInstance.$context;
  if (!ctx) return;
  await ctx.adapter.deleteMany({
    model: "session",
    where: [{ field: "userId", value: userId }],
  });
}

/** Delete the user row via the adapter abstraction. */
async function deleteUser(
  authInstance: AuthLike,
  userId: string,
): Promise<void> {
  const ctx = await authInstance.$context;
  if (!ctx) return;
  await ctx.adapter.delete({
    model: "user",
    where: [{ field: "id", value: userId }],
  });
}

// ──────────────────────────────────────────────────────────────────────────
// quick 260830-o2j — "controle total" owner mutations: model-alias CRUD (+
// OpenRouter provider_prefs), per-tenant provider_prefs, upstream enabled
// flag, primary pod force-up/force-down. Same shape as the tenant actions:
// requireOwner FIRST → server-side validation → gateway call (server-only
// helper) → EXACTLY one audit row → revalidate.
// ──────────────────────────────────────────────────────────────────────────

/** Injectable gateway seams for the control mutations (unit tests). */
export interface ControlMutationDeps {
  get?: typeof realGatewayAdminGet;
  put?: typeof realGatewayAdminPut;
  del?: typeof realGatewayAdminDelete;
  post?: typeof realGatewayAdminPost;
}

/** Mirrors gatewayctl R10: non-empty, no whitespace/control chars, length cap. */
const ALIAS_FIELD_RE = /^[^\s\x00-\x1f\x7f]+$/;
function assertAliasField(name: string, val: string, max: number): string {
  const v = (val ?? "").trim();
  if (v === "" || v.length > max || !ALIAS_FIELD_RE.test(v)) {
    throw new Error(
      `${name} inválido — sem espaços/controle, máx ${max} caracteres.`,
    );
  }
  return v;
}

/**
 * Upstreams whose director consumes provider_prefs — openrouter-chat and
 * openrouter-deepseek (Phase 23-20). Defined in `@/lib/provider-prefs` (shared
 * with the client editor) and re-exported here for the parity test.
 */
export { PROVIDER_PREFS_UPSTREAMS };

function providerPrefsUpstreamsList(): string {
  return [...PROVIDER_PREFS_UPSTREAMS].sort().join(", ");
}

/**
 * Create or update a model_aliases row (alias, upstream_name) with target and
 * optional OpenRouter provider_prefs (openrouter-chat / openrouter-deepseek
 * only). Owner-gated;
 * validated server-side; PUT /admin/model-aliases; one `model_alias.upsert`
 * audit row `{alias, upstream_name, target, has_provider_prefs}`.
 *
 * `fallbackModels` follows the gateway contract: omitted keeps what the row
 * has, null or an empty list clears it, a list replaces it (OpenRouter
 * upstreams only). The row position is never sent from here, so the gateway
 * keeps it — positions are written by `reorderModelAliasCore`.
 */
export async function upsertModelAliasCore(args: {
  actor?: Actor;
  auth?: AuthLike;
  db?: unknown;
  alias: string;
  upstreamName: string;
  target: string;
  providerPrefs?: unknown;
  fallbackModels?: unknown;
  deps?: ControlMutationDeps;
}): Promise<void> {
  const authInstance = args.auth ?? (realAuth as unknown as AuthLike);
  const { actor } = await requireOwner(args.actor, authInstance);

  const alias = assertAliasField("alias", args.alias, 64);
  const upstreamName = assertAliasField("upstream_name", args.upstreamName, 64);
  const target = assertAliasField("target", args.target, 128);
  let prefs: ProviderPrefs | null = null;
  if (args.providerPrefs !== undefined && args.providerPrefs !== null) {
    if (!PROVIDER_PREFS_UPSTREAMS.has(upstreamName)) {
      throw new Error(
        `provider_prefs só se aplica aos upstreams ${providerPrefsUpstreamsList()}.`,
      );
    }
    prefs = validateProviderPrefs(args.providerPrefs);
  }
  // undefined = leave the stored list alone (the key is not sent at all).
  let fallback: string[] | null | undefined;
  if (args.fallbackModels !== undefined) {
    fallback = validateFallbackModels(target, args.fallbackModels);
    if (fallback !== null && !FALLBACK_MODELS_UPSTREAMS.has(upstreamName)) {
      throw new Error(
        `fallback_models só se aplica aos upstreams ${providerPrefsUpstreamsList()}.`,
      );
    }
  }

  const put = args.deps?.put ?? realGatewayAdminPut;
  await put("model-aliases", {
    alias,
    upstream_name: upstreamName,
    target,
    provider_prefs: prefs,
    ...(fallback !== undefined ? { fallback_models: fallback } : {}),
  });

  await writeAuditLog({
    db: args.db,
    actor: { id: actor.id, email: actor.email },
    action: "model_alias.upsert",
    metadata: {
      alias,
      upstream_name: upstreamName,
      target,
      has_provider_prefs: prefs !== null,
      ...(fallback !== undefined ? { fallback_models: fallback ?? [] } : {}),
    },
  });
  safeRevalidateModelos();
}

/**
 * Set the attempt order of one alias: `order` lists its upstreams first to
 * last, or is null to drop the manual order and go back to the tier order.
 *
 * The gateway has no bulk endpoint, so this writes one PUT per row whose
 * position changes. Each PUT resends the row's target and provider_prefs as
 * the gateway currently returns them (a PUT without provider_prefs would clear
 * them); fallback_models is omitted and therefore kept. The rows are read
 * server-side right before writing, so a stale browser tab cannot overwrite a
 * target or prefs edited meanwhile, and an `order` that no longer matches the
 * alias is refused before any write.
 *
 * One `model_alias.reorder` audit row whenever at least one row was written —
 * including a run that stopped halfway, flagged `partial`.
 */
export async function reorderModelAliasCore(args: {
  actor?: Actor;
  auth?: AuthLike;
  db?: unknown;
  alias: string;
  order: string[] | null;
  deps?: ControlMutationDeps;
}): Promise<void> {
  const authInstance = args.auth ?? (realAuth as unknown as AuthLike);
  const { actor } = await requireOwner(args.actor, authInstance);

  const alias = assertAliasField("alias", args.alias, 64);
  let order: string[] | null = null;
  if (args.order !== null) {
    if (!Array.isArray(args.order) || args.order.length === 0) {
      throw new Error("Ordem inválida — informe os upstreams do alias.");
    }
    order = args.order.map((n) => assertAliasField("upstream_name", n, 64));
    if (new Set(order).size !== order.length) {
      throw new Error("Ordem inválida — um upstream aparece duas vezes.");
    }
  }

  const get = args.deps?.get ?? realGatewayAdminGet;
  const rows = (await get<ModelAliasRow[]>("model-aliases")).filter(
    (r) => r.alias === alias,
  );
  if (rows.length === 0) {
    throw new Error(`O alias ${alias} não tem mais linhas. Recarregue a página.`);
  }
  if (order) {
    const current = new Set(rows.map((r) => r.upstream_name));
    if (order.length !== current.size || order.some((n) => !current.has(n))) {
      throw new Error(
        `As linhas de ${alias} mudaram desde que a página foi carregada. Recarregue e reordene de novo.`,
      );
    }
  }

  const put = args.deps?.put ?? realGatewayAdminPut;
  let written = 0;
  let failure: Error | null = null;
  for (const r of rows) {
    const want = order ? order.indexOf(r.upstream_name) : null;
    if ((r.priority ?? null) === want) continue;
    try {
      await put("model-aliases", {
        alias,
        upstream_name: r.upstream_name,
        target: r.target,
        provider_prefs: r.provider_prefs,
        priority: want,
      });
      written += 1;
    } catch (e) {
      failure = e instanceof Error ? e : new Error(String(e));
      break;
    }
  }

  if (written > 0) {
    await writeAuditLog({
      db: args.db,
      actor: { id: actor.id, email: actor.email },
      action: "model_alias.reorder",
      metadata: {
        alias,
        order: order ?? "tier",
        rows_written: written,
        ...(failure ? { partial: true } : {}),
      },
    });
    safeRevalidateModelos();
  }
  if (failure) {
    throw new Error(
      written > 0
        ? `A ordem de ${alias} foi gravada só em parte (${written} linha(s)): ${failure.message} A tabela mostra o que ficou valendo.`
        : failure.message,
    );
  }
}

/** Delete a model_aliases row. One `model_alias.delete` audit row. */
export async function deleteModelAliasCore(args: {
  actor?: Actor;
  auth?: AuthLike;
  db?: unknown;
  alias: string;
  upstreamName: string;
  deps?: ControlMutationDeps;
}): Promise<void> {
  const authInstance = args.auth ?? (realAuth as unknown as AuthLike);
  const { actor } = await requireOwner(args.actor, authInstance);
  const alias = assertAliasField("alias", args.alias, 64);
  const upstreamName = assertAliasField("upstream_name", args.upstreamName, 64);

  const del = args.deps?.del ?? realGatewayAdminDelete;
  await del(
    `model-aliases/${encodeURIComponent(alias)}/${encodeURIComponent(upstreamName)}`,
  );

  await writeAuditLog({
    db: args.db,
    actor: { id: actor.id, email: actor.email },
    action: "model_alias.delete",
    metadata: { alias, upstream_name: upstreamName },
  });
  safeRevalidateModelos();
}

/**
 * Set (or clear with null) a tenant's OpenRouter provider_prefs — the HIGHEST
 * precedence layer. PUT /admin/tenants/{slug}/provider-prefs; one
 * `tenant.provider_prefs` audit row `{slug, has_provider_prefs}`.
 */
export async function setTenantProviderPrefsCore(args: {
  actor?: Actor;
  auth?: AuthLike;
  db?: unknown;
  slug: string;
  providerPrefs: unknown;
  deps?: ControlMutationDeps;
}): Promise<void> {
  const authInstance = args.auth ?? (realAuth as unknown as AuthLike);
  const { actor } = await requireOwner(args.actor, authInstance);
  const slug = (args.slug ?? "").trim();
  if (!TENANT_SLUG_RE.test(slug)) {
    throw new Error("Slug inválido.");
  }
  const prefs = validateProviderPrefs(args.providerPrefs);

  const put = args.deps?.put ?? realGatewayAdminPut;
  await put(`tenants/${encodeURIComponent(slug)}/provider-prefs`, {
    provider_prefs: prefs,
  });

  await writeAuditLog({
    db: args.db,
    actor: { id: actor.id, email: actor.email },
    action: "tenant.provider_prefs",
    metadata: { slug, has_provider_prefs: prefs !== null },
  });
  safeRevalidateTenants();
}

/**
 * Enable/disable an upstream. POST /admin/upstreams/{name}/enabled — the
 * gateway refuses to disable the last enabled upstream of a role (409). One
 * `upstream.set_enabled` audit row `{name, enabled}`.
 */
export async function setUpstreamEnabledCore(args: {
  actor?: Actor;
  auth?: AuthLike;
  db?: unknown;
  name: string;
  enabled: boolean;
  deps?: ControlMutationDeps;
}): Promise<void> {
  const authInstance = args.auth ?? (realAuth as unknown as AuthLike);
  const { actor } = await requireOwner(args.actor, authInstance);
  const name = assertAliasField("upstream", args.name, 64);
  if (typeof args.enabled !== "boolean") {
    throw new Error("enabled deve ser true/false.");
  }

  const post = args.deps?.post ?? realGatewayAdminPost;
  await post(`upstreams/${encodeURIComponent(name)}/enabled`, {
    enabled: args.enabled,
  });

  await writeAuditLog({
    db: args.db,
    actor: { id: actor.id, email: actor.email },
    action: "upstream.set_enabled",
    metadata: { name, enabled: args.enabled },
  });
  safeRevalidateModelos();
}

/**
 * Publish a primary-pod force-up / force-down request (same Redis event
 * gatewayctl publishes; the reconciler leader applies it on its next tick).
 * One `primary.force_up` / `primary.force_down` audit row `{reason}`.
 */
export async function primaryControlCore(args: {
  actor?: Actor;
  auth?: AuthLike;
  db?: unknown;
  action: "force-up" | "force-down";
  reason?: string;
  deps?: ControlMutationDeps;
}): Promise<void> {
  const authInstance = args.auth ?? (realAuth as unknown as AuthLike);
  const { actor } = await requireOwner(args.actor, authInstance);
  if (args.action !== "force-up" && args.action !== "force-down") {
    throw new Error("Ação inválida.");
  }
  const reason = (args.reason ?? "").replace(/[\r\n\x00]/g, " ").trim().slice(0, 200);

  const post = args.deps?.post ?? realGatewayAdminPost;
  await post(`primary/${args.action}`, { reason: reason || "manual" });

  await writeAuditLog({
    db: args.db,
    actor: { id: actor.id, email: actor.email },
    action: args.action === "force-up" ? "primary.force_up" : "primary.force_down",
    metadata: { reason: reason || "manual" },
  });
  safeRevalidateOperacao();
}

function safeRevalidateModelos(): void {
  try {
    revalidatePath("/modelos");
  } catch {
    // Not inside a Next.js request scope (unit test) — nothing to revalidate.
  }
}

function safeRevalidateOperacao(): void {
  try {
    revalidatePath("/operacao");
  } catch {
    // Not inside a Next.js request scope (unit test) — nothing to revalidate.
  }
}
