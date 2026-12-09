/**
 * RED test stubs for the owner-gated admin server actions (Phase 13).
 *
 * Covers UM-04 (invite), UM-05 (remove), UM-06 (reset-password),
 * UM-07 (reset-2FA), UM-08/D-09 (audit row per admin op + ZERO rows for
 * self-service change-password).
 *
 * These are EXPECTED TO FAIL (RED) until Waves 1-3 implement
 * `src/lib/admin-actions.ts`. The module does not exist yet, so each test
 * performs a *guarded dynamic import* of `@/lib/admin-actions` and asserts
 * on the resolved module. A missing module surfaces as a FAILING
 * ASSERTION (RED) — NOT a vitest collection/import error — because the
 * import is awaited inside the test body and its rejection is caught and
 * turned into an explicit `expect(...).toBe(...)` failure.
 *
 * The Brevo SMTP mailer (`@/lib/email`) is mocked so no real SMTP fires:
 * the invite/reset assertions inspect the mocked transport's `sendMail`
 * spy. The auth surface reuses the SAME memoryAdapter harness as
 * `auth.test.ts` (admin plugin + twoFactor) so the owner-gate and
 * session-revocation behavior can be exercised in-process once the
 * implementation lands.
 */
import { betterAuth } from "better-auth";
import { memoryAdapter } from "better-auth/adapters/memory";
import { admin as adminPlugin, twoFactor } from "better-auth/plugins";
import { createAccessControl } from "better-auth/plugins/access";
import { defaultStatements } from "better-auth/plugins/admin/access";
import { beforeEach, describe, expect, it, vi } from "vitest";

// Mock the Brevo SMTP mailer transport — no real SMTP in tests. Waves 1-3
// will create `src/lib/email.ts` exporting `sendMail` (the nodemailer
// transport wrapper wired into Better Auth's `sendResetPassword`).
const { sendMailMock } = vi.hoisted(() => ({ sendMailMock: vi.fn() }));
vi.mock("@/lib/email", () => ({
  sendMail: sendMailMock,
  // also expose a transport-shaped surface in case the impl wires the
  // nodemailer transporter object directly.
  mailer: { sendMail: sendMailMock },
}));

// Mock the pod-config read wrapper (the LIVE-bound + audit-old source) and the
// server-only PATCH helper. The owner write actions (Plan 17-05) refetch the
// config via fetchPodConfig server-side, validate, then PATCH via
// gatewayAdminPatch — both are mocked so no proxy/network/admin-key is touched.
const {
  fetchPodConfigMock,
  gatewayAdminGetMock,
  gatewayAdminPatchMock,
  gatewayAdminPostMock,
  gatewayAdminPutMock,
  gatewayAdminDeleteMock,
} = vi.hoisted(() => ({
  fetchPodConfigMock: vi.fn(),
  gatewayAdminGetMock: vi.fn(),
  gatewayAdminPatchMock: vi.fn(),
  gatewayAdminPostMock: vi.fn(),
  gatewayAdminPutMock: vi.fn(),
  gatewayAdminDeleteMock: vi.fn(),
}));
// The owner write actions refetch live config via `fetchPodConfigServer`
// (gateway-server.ts) — the server-safe reader. Mock THAT, and leave
// `@/lib/gateway` real so `GatewayError` (imported by gateway-server) resolves.
vi.mock("@/lib/gateway-server", () => ({
  fetchPodConfigServer: fetchPodConfigMock,
}));
// Both server-only gateway mutation verbs are mocked so no proxy / network /
// admin-key is touched: PATCH for pod-config (Plan 17-05), POST for tenant/key
// mutations (Plan 18-03).
vi.mock("@/lib/gateway-admin", () => ({
  gatewayAdminGet: gatewayAdminGetMock,
  gatewayAdminPatch: gatewayAdminPatchMock,
  gatewayAdminPost: gatewayAdminPostMock,
  gatewayAdminPut: gatewayAdminPutMock,
  gatewayAdminDelete: gatewayAdminDeleteMock,
}));

// `requireOwner`'s session path calls `next/headers` `headers()`, which throws
// outside a Next.js request scope. Stub it so the CR-01 session-gate test can
// exercise the owner check with an injected auth instance (the legacy seam
// tests never hit this — they always pass an explicit `actor`).
vi.mock("next/headers", () => ({ headers: async () => new Headers() }));

/** A representative live pod_config snapshot for the write-action tests. */
function buildPodConfig() {
  return {
    config: {
      vast_machine_blocklist: [55942],
      vast_machine_allowlist: [43803, 55158],
      cap_primary: 0.5,
      cap_fallback: 1.0,
      host_id: 0,
      reject_private_ip: true,
      coldstart_budget_s: 3600,
      port_bind_budget_s: 300,
      failure_cooldown_s: 120,
      monthly_budget_brl: 2400,
      schedule_up_hour: 9,
      schedule_down_hour: 17,
      schedule_days: ["mon", "tue", "wed", "thu", "fri"],
      grace_ramp_down_s: 300,
      provision_lead_s: 600,
      schedule_disabled: false,
      offer_mode: "ondemand",
      bid_margin: 1.15,
      max_preemptions_per_day: 2,
      min_reliability: 0.95,
      force_machine_id: 0,
    },
    bounds: {
      cap_primary_min: 0.1,
      cap_primary_max: 1.5,
      cap_fallback_min: 0.1,
      cap_fallback_max: 3.0,
      coldstart_budget_s_min: 600,
      coldstart_budget_s_max: 7200,
      port_bind_budget_s_min: 60,
      port_bind_budget_s_max: 900,
      failure_cooldown_s_min: 30,
      failure_cooldown_s_max: 600,
      monthly_budget_brl_min: 200,
      monthly_budget_brl_max: 8000,
      schedule_up_hour_min: 0,
      schedule_up_hour_max: 23,
      schedule_down_hour_min: 0,
      schedule_down_hour_max: 23,
      grace_ramp_down_s_min: 0,
      grace_ramp_down_s_max: 1800,
      provision_lead_s_min: 0,
      provision_lead_s_max: 3600,
    },
  };
}

type MemDB = { [k: string]: any[] };

function freshDb(): MemDB {
  return {
    user: [],
    session: [],
    account: [],
    verification: [],
    twoFactor: [],
    // D-08 audit table — present so the in-memory adapter can hold rows
    // once admin-actions writes them via drizzle in prod (mirrored here).
    adminAuditLog: [],
  };
}

/**
 * Build a Better Auth instance mirroring the Phase-13 target auth.ts:
 * the SAME memoryAdapter harness as auth.test.ts PLUS the admin plugin
 * (adminRoles:["owner"], defaultRole:"operator") that Wave 1 wires in.
 */
function buildAdminAuth() {
  const db = freshDb();
  // A2 / 13-RESEARCH Pitfall 4: the admin plugin validates every entry of
  // `adminRoles` against its `roles` access-control map AT CONSTRUCTION
  // (admin.mjs:21-22). The custom string role `owner` is NOT in the default
  // map (`admin`/`user`), so `adminPlugin({ adminRoles:["owner"] })` ALONE
  // throws "Invalid admin roles: owner" before any test body runs. We mirror
  // the exact `ac`/`roles` workaround from `lib/auth.ts` so the harness
  // constructs a valid owner-gated instance.
  const ac = createAccessControl(defaultStatements);
  const ownerRole = ac.newRole({
    user: [
      "create",
      "list",
      "set-role",
      "ban",
      "impersonate",
      "delete",
      "set-password",
      "get",
      "update",
    ],
    session: ["list", "revoke", "delete"],
  });
  const operatorRole = ac.newRole({ user: [], session: [] });
  const auth = betterAuth({
    baseURL: "http://localhost:3001",
    secret: "test-secret-do-not-use-in-prod-aaaaaaaaaaaaaaaa",
    database: memoryAdapter(db),
    emailAndPassword: { enabled: true, autoSignIn: false },
    plugins: [
      twoFactor({ issuer: "Ifix AI Gateway" }),
      adminPlugin({
        ac,
        roles: { owner: ownerRole, operator: operatorRole },
        adminRoles: ["owner"],
        defaultRole: "operator",
      }),
    ],
    advanced: { database: { generateId: () => crypto.randomUUID() } },
  });
  return { auth, db };
}

/**
 * Guarded dynamic import — returns the module or null (RED-friendly).
 *
 * The specifier is built from a variable so Vite's static `import-analysis`
 * plugin does NOT resolve it at transform time (a literal import of a
 * not-yet-created module fails the whole SUITE at collection rather than
 * as a RED assertion — see 13-01 acceptance criteria). At runtime the
 * missing module rejects and is caught → FAILING ASSERTION (RED).
 */
async function importAdminActions(): Promise<Record<string, unknown> | null> {
  // CR-01/CR-02 fix: the injectable surface (actor/auth/db/deps seams) now lives
  // in the non-`"use server"` core module. The public `@/lib/admin-actions`
  // Server Actions take ONLY business args and derive identity from the session,
  // so the in-process injection tests below target the `*Core` impls directly.
  const specifier = ["@/lib", "admin-actions-core"].join("/");
  try {
    return (await import(/* @vite-ignore */ specifier)) as Record<
      string,
      unknown
    >;
  } catch {
    return null;
  }
}

describe("admin-actions — UM-04..UM-08 owner-gated server actions (RED until Wave 1-3)", () => {
  it("(UM-04) inviteOperator: non-owner rejected, non-@ifixtelecom rejected, reset email fired on MOCK mailer", async () => {
    const mod = await importAdminActions();
    // RED: module absent today → fails here as an assertion, not import error.
    expect(mod, "@/lib/admin-actions must export inviteOperator").not.toBeNull();
    const inviteOperator = mod?.inviteOperatorCore as
      | ((args: unknown) => Promise<unknown>)
      | undefined;
    expect(typeof inviteOperator).toBe("function");

    // Non-owner caller must be FORBIDDEN (owner-gate).
    let nonOwnerRejected = false;
    try {
      await inviteOperator?.({
        actor: { role: "operator" },
        email: "new@ifixtelecom.com.br",
      });
    } catch {
      nonOwnerRejected = true;
    }
    expect(nonOwnerRejected).toBe(true);

    // Non-@ifixtelecom target must be rejected even for an owner.
    let badDomainRejected = false;
    try {
      await inviteOperator?.({
        actor: { role: "owner" },
        email: "outsider@gmail.com",
      });
    } catch {
      badDomainRejected = true;
    }
    expect(badDomainRejected).toBe(true);

    // Owner inviting a valid @ifixtelecom address → reset/set-password
    // email dispatched via the MOCKED mailer (no real SMTP).
    await inviteOperator?.({
      actor: { role: "owner" },
      email: "valid@ifixtelecom.com.br",
    });
    expect(sendMailMock).toHaveBeenCalled();
  });

  it("(UM-05) removeOperator: owner-gated; removes user AND revokes all their sessions", async () => {
    const mod = await importAdminActions();
    expect(mod, "@/lib/admin-actions must export removeOperator").not.toBeNull();
    const removeOperator = mod?.removeOperatorCore as
      | ((args: unknown) => Promise<unknown>)
      | undefined;
    expect(typeof removeOperator).toBe("function");

    const { auth, db } = buildAdminAuth();
    // Provision a target operator with at least one session.
    await auth.api.signUpEmail({
      body: {
        email: "target@ifixtelecom.com.br",
        password: "TestPassword!123",
        name: "Target",
      },
    });
    await auth.api.signInEmail({
      body: {
        email: "target@ifixtelecom.com.br",
        password: "TestPassword!123",
      },
    });
    const target = db.user.find(
      (u: { email: string }) => u.email === "target@ifixtelecom.com.br",
    );
    expect(target).toBeDefined();

    await removeOperator?.({
      actor: { role: "owner" },
      auth,
      targetId: target.id,
    });

    // After removal: no user row, no live sessions for that user.
    const stillThere = db.user.some(
      (u: { id: string }) => u.id === target.id,
    );
    expect(stillThere).toBe(false);
    const liveSessions = db.session.filter(
      (s: { userId: string }) => s.userId === target.id,
    );
    expect(liveSessions.length).toBe(0);
  });

  it("(UM-06) resetOperatorPassword: owner-gated; dispatches reset email + revokes target sessions", async () => {
    const mod = await importAdminActions();
    expect(
      mod,
      "@/lib/admin-actions must export resetOperatorPassword",
    ).not.toBeNull();
    const resetOperatorPassword = mod?.resetOperatorPasswordCore as
      | ((args: unknown) => Promise<unknown>)
      | undefined;
    expect(typeof resetOperatorPassword).toBe("function");

    await resetOperatorPassword?.({
      actor: { role: "owner" },
      email: "target@ifixtelecom.com.br",
    });
    expect(sendMailMock).toHaveBeenCalled();
  });

  it("(UM-07) resetOperator2FA: clears two_factor + sets twoFactorEnabled=false; CR-01 enable allowed after", async () => {
    const mod = await importAdminActions();
    expect(
      mod,
      "@/lib/admin-actions must export resetOperator2FA",
    ).not.toBeNull();
    const resetOperator2FA = mod?.resetOperator2FACore as
      | ((args: unknown) => Promise<unknown>)
      | undefined;
    expect(typeof resetOperator2FA).toBe("function");

    const { auth, db } = buildAdminAuth();
    await auth.api.signUpEmail({
      body: {
        email: "twofa@ifixtelecom.com.br",
        password: "TestPassword!123",
        name: "TwoFA",
      },
    });
    const target = db.user.find(
      (u: { email: string }) => u.email === "twofa@ifixtelecom.com.br",
    );
    // Simulate an enrolled 2FA state.
    target.twoFactorEnabled = true;
    db.twoFactor.push({ id: crypto.randomUUID(), userId: target.id });

    await resetOperator2FA?.({
      actor: { role: "owner" },
      auth,
      db,
      targetId: target.id,
    });

    // two_factor row cleared + flag false.
    const remaining2fa = db.twoFactor.filter(
      (t: { userId: string }) => t.userId === target.id,
    );
    expect(remaining2fa.length).toBe(0);
    const after = db.user.find((u: { id: string }) => u.id === target.id);
    expect(after.twoFactorEnabled).toBe(false);
  });

  it("(UM-08/D-09) audit: each admin op writes one admin_audit_log row; self-service change-password writes ZERO", async () => {
    const mod = await importAdminActions();
    expect(
      mod,
      "@/lib/admin-actions must export an audit writer (writeAuditLog) and a self-service changePassword that does NOT audit",
    ).not.toBeNull();
    const writeAuditLog = mod?.writeAuditLog as
      | ((args: unknown) => Promise<unknown> | unknown)
      | undefined;
    const changePassword = mod?.changePasswordCore as
      | ((args: unknown) => Promise<unknown>)
      | undefined;
    expect(typeof writeAuditLog).toBe("function");
    expect(typeof changePassword).toBe("function");

    const { db } = buildAdminAuth();

    // One admin op → exactly one audit row.
    await writeAuditLog?.({
      db,
      actor: { id: "owner-1", email: "owner@ifixtelecom.com.br" },
      target: { id: "op-1", email: "op@ifixtelecom.com.br" },
      action: "invite",
    });
    expect(db.adminAuditLog.length).toBe(1);

    // Self-service change-password → ZERO audit rows (D-09).
    const before = db.adminAuditLog.length;
    await changePassword?.({
      actor: { id: "op-1", email: "op@ifixtelecom.com.br" },
      currentPassword: "old",
      newPassword: "new",
    });
    expect(db.adminAuditLog.length).toBe(before);
  });
});

describe("admin-actions — POD-CFG owner-gated pod-config write actions (Plan 17-05)", () => {
  beforeEach(() => {
    fetchPodConfigMock.mockReset();
    gatewayAdminPatchMock.mockReset();
    sendMailMock.mockReset();
  });

  it("(POD-CFG-10) updatePodConfig: operator is rejected server-side — NO gateway call, NO audit row", async () => {
    const mod = await importAdminActions();
    expect(mod, "@/lib/admin-actions must export updatePodConfig").not.toBeNull();
    const updatePodConfig = mod?.updatePodConfigCore as
      | ((args: unknown) => Promise<unknown>)
      | undefined;
    expect(typeof updatePodConfig).toBe("function");

    const db = freshDb();
    fetchPodConfigMock.mockResolvedValue(buildPodConfig());

    let rejected = false;
    try {
      await updatePodConfig?.({
        actor: { role: "operator" },
        db,
        field: "cap_primary",
        value: 0.7,
      });
    } catch {
      rejected = true;
    }
    expect(rejected).toBe(true);
    // requireOwner throws FIRST — the gateway is never called and nothing is
    // audited.
    expect(gatewayAdminPatchMock).not.toHaveBeenCalled();
    expect(db.adminAuditLog.length).toBe(0);
  });

  it("(POD-CFG-10/11) updatePodConfig: owner success — refetches config, PATCHes the gateway, audits {field, old(from fetch), new}", async () => {
    const mod = await importAdminActions();
    const updatePodConfig = mod?.updatePodConfigCore as
      | ((args: unknown) => Promise<unknown>)
      | undefined;
    expect(typeof updatePodConfig).toBe("function");

    const db = freshDb();
    // cap_primary current value is 0.5 — the audit `old` MUST come from here,
    // not from any client-passed value.
    fetchPodConfigMock.mockResolvedValue(buildPodConfig());
    gatewayAdminPatchMock.mockResolvedValue(undefined);

    await updatePodConfig?.({
      actor: { id: "owner-1", email: "owner@ifixtelecom.com.br", role: "owner" },
      db,
      field: "cap_primary",
      value: 0.7,
    });

    // Refetch happened BEFORE the gateway write (live-bound + audit-old source).
    expect(fetchPodConfigMock).toHaveBeenCalledTimes(1);
    expect(gatewayAdminPatchMock).toHaveBeenCalledTimes(1);
    expect(
      fetchPodConfigMock.mock.invocationCallOrder[0],
    ).toBeLessThan(gatewayAdminPatchMock.mock.invocationCallOrder[0]);

    // PATCH carries the field/value with kind="config".
    const [path, body] = gatewayAdminPatchMock.mock.calls[0];
    expect(path).toBe("primary/config");
    expect(body).toMatchObject({ field: "cap_primary", value: 0.7, kind: "config" });

    // Exactly one audit row, action="pod_config.update", metadata {field, old, new}
    // where `old` is the REFETCHED current value (0.5), not the client value.
    expect(db.adminAuditLog.length).toBe(1);
    const row = db.adminAuditLog[0];
    expect(row.action).toBe("pod_config.update");
    expect(row.metadata).toEqual({ field: "cap_primary", old: 0.5, new: 0.7 });
    // No secret key ever lands in metadata.
    expect(JSON.stringify(row.metadata)).not.toContain("Admin");
  });

  it("(POD-CFG-11) updatePodConfig: a value outside the LIVE bound throws BEFORE any gateway call", async () => {
    const mod = await importAdminActions();
    const updatePodConfig = mod?.updatePodConfigCore as
      | ((args: unknown) => Promise<unknown>)
      | undefined;
    expect(typeof updatePodConfig).toBe("function");

    const db = freshDb();
    // cap_primary_max is 1.5 — 9.9 is out of range.
    fetchPodConfigMock.mockResolvedValue(buildPodConfig());

    let rejected = false;
    try {
      await updatePodConfig?.({
        actor: { role: "owner" },
        db,
        field: "cap_primary",
        value: 9.9,
      });
    } catch {
      rejected = true;
    }
    expect(rejected).toBe(true);
    expect(gatewayAdminPatchMock).not.toHaveBeenCalled();
    expect(db.adminAuditLog.length).toBe(0);
  });

  it("(POD-CFG-07/11) updatePodConfigBound: owner success — enforces min<max, PATCHes kind=bound, audits old from bounds", async () => {
    const mod = await importAdminActions();
    const updatePodConfigBound = mod?.updatePodConfigBoundCore as
      | ((args: unknown) => Promise<unknown>)
      | undefined;
    expect(typeof updatePodConfigBound).toBe("function");

    const db = freshDb();
    // cap_primary_min current value is 0.1 (the audit `old`); new 0.2 < max 1.5.
    fetchPodConfigMock.mockResolvedValue(buildPodConfig());
    gatewayAdminPatchMock.mockResolvedValue(undefined);

    await updatePodConfigBound?.({
      actor: { id: "owner-1", email: "owner@ifixtelecom.com.br", role: "owner" },
      db,
      field: "cap_primary_min",
      value: 0.2,
    });

    const [path, body] = gatewayAdminPatchMock.mock.calls[0];
    expect(path).toBe("primary/config");
    expect(body).toMatchObject({
      field: "cap_primary_min",
      value: 0.2,
      kind: "bound",
    });
    expect(db.adminAuditLog.length).toBe(1);
    const row = db.adminAuditLog[0];
    expect(row.action).toBe("pod_config_bounds.update");
    expect(row.metadata).toEqual({ field: "cap_primary_min", old: 0.1, new: 0.2 });
  });

  it("(POD-CFG-11) updatePodConfigBound: min >= max is rejected BEFORE any gateway call", async () => {
    const mod = await importAdminActions();
    const updatePodConfigBound = mod?.updatePodConfigBoundCore as
      | ((args: unknown) => Promise<unknown>)
      | undefined;
    expect(typeof updatePodConfigBound).toBe("function");

    const db = freshDb();
    // cap_primary_max is 1.5 — setting cap_primary_min=2.0 violates min<max.
    fetchPodConfigMock.mockResolvedValue(buildPodConfig());

    let rejected = false;
    try {
      await updatePodConfigBound?.({
        actor: { role: "owner" },
        db,
        field: "cap_primary_min",
        value: 2.0,
      });
    } catch {
      rejected = true;
    }
    expect(rejected).toBe(true);
    expect(gatewayAdminPatchMock).not.toHaveBeenCalled();
    expect(db.adminAuditLog.length).toBe(0);
  });
});

describe("admin-actions — CR-01/CR-02 authz hardening (session-only identity)", () => {
  beforeEach(() => {
    fetchPodConfigMock.mockReset();
    gatewayAdminPatchMock.mockReset();
  });

  it("(CR-01) requireOwner() with NO actor + a non-owner session is rejected", async () => {
    const core = await import("@/lib/admin-actions-core");
    const requireOwner = core.requireOwner as (
      actor?: unknown,
      authInstance?: unknown,
    ) => Promise<unknown>;
    expect(typeof requireOwner).toBe("function");

    // An injected auth whose live session resolves to an OPERATOR. With no
    // `actor` argument requireOwner MUST read this session (not trust a client
    // claim) and reject — proving the session is the only identity source.
    const operatorSessionAuth = {
      api: {
        getSession: async () => ({
          user: {
            id: "op-1",
            email: "op@ifixtelecom.com.br",
            role: "operator",
          },
        }),
      },
    };

    let rejected = false;
    try {
      await requireOwner(undefined, operatorSessionAuth);
    } catch {
      rejected = true;
    }
    expect(rejected).toBe(true);

    // Sanity: the SAME session resolving to an owner is accepted.
    const ownerSessionAuth = {
      api: {
        getSession: async () => ({
          user: { id: "ow-1", email: "ow@ifixtelecom.com.br", role: "owner" },
        }),
      },
    };
    const ok = (await requireOwner(undefined, ownerSessionAuth)) as {
      actor: { role?: string };
    };
    expect(ok.actor.role).toBe("owner");
  });

  it("(CR-01) the public updatePodConfig action exposes NO actor seam — a forged actor cannot escalate", async () => {
    // The public Server Action surface must not carry actor/auth/db/deps. A
    // forged `actor:{role:"owner"}` is therefore ignored; identity comes from
    // the session (absent here) so the call resolves UNAUTHENTICATED and never
    // touches the gateway.
    const pub = await import("@/lib/admin-actions");
    const updatePodConfig = pub.updatePodConfig as (
      args: unknown,
    ) => Promise<unknown>;
    expect(typeof updatePodConfig).toBe("function");

    fetchPodConfigMock.mockResolvedValue(buildPodConfig());

    let rejected = false;
    try {
      await updatePodConfig({
        // Forged escalation attempt — there is no `actor` param to bind to.
        actor: { role: "owner" },
        field: "cap_primary",
        value: 0.7,
      } as unknown);
    } catch {
      rejected = true;
    }
    expect(rejected).toBe(true);
    expect(gatewayAdminPatchMock).not.toHaveBeenCalled();
  });

  it("(CR-02) requireOwner and writeAuditLog are NOT exported from the `use server` action module", async () => {
    const pub = (await import("@/lib/admin-actions")) as Record<
      string,
      unknown
    >;
    // De-RPC proof: the audit writer and the owner gate must live ONLY in the
    // non-`use server` core, never on the network-reachable action surface.
    expect(pub.requireOwner).toBeUndefined();
    expect(pub.writeAuditLog).toBeUndefined();
    // The genuine entry points are still present.
    expect(typeof pub.updatePodConfig).toBe("function");
    expect(typeof pub.inviteOperator).toBe("function");
  });
});

describe("admin-actions — TEN-UI-08/09 tenant management (Plan 18-03)", () => {
  beforeEach(() => {
    gatewayAdminPostMock.mockReset();
  });

  it("(TEN-UI-08) createTenant: operator rejected — NO gateway call, NO audit row", async () => {
    const mod = await importAdminActions();
    const createTenant = mod?.createTenantCore as
      | ((args: unknown) => Promise<unknown>)
      | undefined;
    expect(typeof createTenant).toBe("function");

    const db = freshDb();
    let rejected = false;
    try {
      await createTenant?.({
        actor: { role: "operator" },
        db,
        slug: "acme",
        name: "Acme",
      });
    } catch {
      rejected = true;
    }
    // requireOwner throws FIRST — the gateway is never called, nothing audited.
    expect(rejected).toBe(true);
    expect(gatewayAdminPostMock).not.toHaveBeenCalled();
    expect(db.adminAuditLog.length).toBe(0);
  });

  it("(TEN-UI-08) createTenant: owner success — POST tenants + one tenant.create audit row", async () => {
    const mod = await importAdminActions();
    const createTenant = mod?.createTenantCore as
      | ((args: unknown) => Promise<unknown>)
      | undefined;
    expect(typeof createTenant).toBe("function");

    const db = freshDb();
    gatewayAdminPostMock.mockResolvedValue({ slug: "acme", name: "Acme" });

    await createTenant?.({
      actor: { id: "ow-1", email: "ow@ifixtelecom.com.br", role: "owner" },
      db,
      slug: "acme",
      name: "Acme",
    });

    expect(gatewayAdminPostMock).toHaveBeenCalledTimes(1);
    const [path, body] = gatewayAdminPostMock.mock.calls[0];
    expect(path).toBe("tenants");
    expect(body).toMatchObject({ slug: "acme", name: "Acme" });

    expect(db.adminAuditLog.length).toBe(1);
    const row = db.adminAuditLog[0];
    expect(row.action).toBe("tenant.create");
    expect(row.metadata).toEqual({ slug: "acme", name: "Acme" });
  });

  it("(TEN-UI-08) createTenant: invalid slug throws BEFORE any gateway call", async () => {
    const mod = await importAdminActions();
    const createTenant = mod?.createTenantCore as
      | ((args: unknown) => Promise<unknown>)
      | undefined;
    expect(typeof createTenant).toBe("function");

    const db = freshDb();
    let rejected = false;
    try {
      await createTenant?.({
        actor: { role: "owner" },
        db,
        slug: "Acme Corp!", // not url-safe
        name: "Acme",
      });
    } catch {
      rejected = true;
    }
    expect(rejected).toBe(true);
    expect(gatewayAdminPostMock).not.toHaveBeenCalled();
    expect(db.adminAuditLog.length).toBe(0);
  });

  it("(TEN-UI-09) createTenantKey: owner returns the raw key to the caller but NEVER audits it", async () => {
    const mod = await importAdminActions();
    const createTenantKey = mod?.createTenantKeyCore as
      | ((args: unknown) => Promise<{ key?: string }>)
      | undefined;
    expect(typeof createTenantKey).toBe("function");

    const db = freshDb();
    const RAW = "ifix_sk_supersecretrawvalue000000000000";
    gatewayAdminPostMock.mockResolvedValue({
      id: "k1",
      key_prefix: "ifix_sk_****0000",
      data_class: "normal",
      key: RAW,
    });

    const out = await createTenantKey?.({
      actor: { id: "ow-1", email: "ow@ifixtelecom.com.br", role: "owner" },
      db,
      slug: "acme",
      dataClass: "normal",
    });

    // Raw key handed back to the caller for one-time ephemeral display.
    expect(out?.key).toBe(RAW);

    const [path, body] = gatewayAdminPostMock.mock.calls[0];
    expect(path).toBe("tenants/acme/keys");
    expect(body).toMatchObject({ data_class: "normal" });

    // Exactly one audit row; metadata carries the prefix but NEVER the raw key.
    expect(db.adminAuditLog.length).toBe(1);
    const row = db.adminAuditLog[0];
    expect(row.action).toBe("key.create");
    expect(row.metadata).toEqual({
      tenant: "acme",
      data_class: "normal",
      key_prefix: "ifix_sk_****0000",
    });
    // The raw secret never leaks into the audit metadata (T-18-04).
    expect(Object.keys(row.metadata)).not.toContain("key");
    expect(JSON.stringify(row.metadata)).not.toContain(RAW);
  });

  it("(TEN-UI-09) createTenantKey: invalid data_class throws BEFORE any gateway call", async () => {
    const mod = await importAdminActions();
    const createTenantKey = mod?.createTenantKeyCore as
      | ((args: unknown) => Promise<unknown>)
      | undefined;
    expect(typeof createTenantKey).toBe("function");

    const db = freshDb();
    let rejected = false;
    try {
      await createTenantKey?.({
        actor: { role: "owner" },
        db,
        slug: "acme",
        dataClass: "public", // not in {normal, sensitive}
      });
    } catch {
      rejected = true;
    }
    expect(rejected).toBe(true);
    expect(gatewayAdminPostMock).not.toHaveBeenCalled();
    expect(db.adminAuditLog.length).toBe(0);
  });

  it("(TEN-UI-09) revokeKey: owner success — POST keys/<id>/revoke + one key.revoke audit row", async () => {
    const mod = await importAdminActions();
    const revokeKey = mod?.revokeKeyCore as
      | ((args: unknown) => Promise<unknown>)
      | undefined;
    expect(typeof revokeKey).toBe("function");

    const db = freshDb();
    gatewayAdminPostMock.mockResolvedValue(undefined);

    await revokeKey?.({
      actor: { id: "ow-1", email: "ow@ifixtelecom.com.br", role: "owner" },
      db,
      keyId: "key-123",
    });

    expect(gatewayAdminPostMock).toHaveBeenCalledTimes(1);
    const [path] = gatewayAdminPostMock.mock.calls[0];
    expect(path).toBe("keys/key-123/revoke");

    expect(db.adminAuditLog.length).toBe(1);
    const row = db.adminAuditLog[0];
    expect(row.action).toBe("key.revoke");
    expect(row.metadata).toEqual({ key_id: "key-123" });
  });
});

describe("admin-actions — quick 260830-o2j controle total (aliases / prefs / upstreams / pod)", () => {
  beforeEach(() => {
    gatewayAdminGetMock.mockReset();
    gatewayAdminPostMock.mockReset();
    gatewayAdminPutMock.mockReset();
    gatewayAdminDeleteMock.mockReset();
  });

  type Core = (args: unknown) => Promise<unknown>;
  const owner = { id: "ow-1", email: "ow@ifixtelecom.com.br", role: "owner" };

  it("upsertModelAlias: operator rejected — NO gateway call, NO audit row", async () => {
    const mod = await importAdminActions();
    const fn = mod?.upsertModelAliasCore as Core;
    const db = freshDb();
    await expect(
      fn({ actor: { role: "operator" }, db, alias: "a", upstreamName: "openrouter-chat", target: "x" }),
    ).rejects.toThrow();
    expect(gatewayAdminPutMock).not.toHaveBeenCalled();
    expect(db.adminAuditLog.length).toBe(0);
  });

  it("upsertModelAlias: owner success — PUT model-aliases with CANONICAL prefs + one audit row (no raw prefs in audit)", async () => {
    const mod = await importAdminActions();
    const fn = mod?.upsertModelAliasCore as Core;
    const db = freshDb();
    gatewayAdminPutMock.mockResolvedValue({});
    await fn({
      actor: owner,
      db,
      alias: "gpt-4o",
      upstreamName: "openrouter-chat",
      target: "deepseek/deepseek-v4-flash",
      providerPrefs: {
        only: ["novita", "deepinfra"],
        allow_fallbacks: true,
        quantizations: ["bf16", "fp16"],
        max_price: { prompt: 0.14, completion: 0.5 },
        preferred_max_latency: { p90: 3 },
        data_collection: "deny",
        zdr: true,
      },
    });
    expect(gatewayAdminPutMock).toHaveBeenCalledTimes(1);
    const [path, body] = gatewayAdminPutMock.mock.calls[0];
    expect(path).toBe("model-aliases");
    expect(body).toMatchObject({
      alias: "gpt-4o",
      upstream_name: "openrouter-chat",
      target: "deepseek/deepseek-v4-flash",
      provider_prefs: { only: ["novita", "deepinfra"], zdr: true, data_collection: "deny" },
    });
    expect(db.adminAuditLog.length).toBe(1);
    expect(db.adminAuditLog[0].action).toBe("model_alias.upsert");
    expect(db.adminAuditLog[0].metadata).toEqual({
      alias: "gpt-4o",
      upstream_name: "openrouter-chat",
      target: "deepseek/deepseek-v4-flash",
      has_provider_prefs: true,
    });
  });

  it("upsertModelAlias: invalid prefs / prefs on non-openrouter / whitespace alias throw BEFORE any gateway call", async () => {
    const mod = await importAdminActions();
    const fn = mod?.upsertModelAliasCore as Core;
    const db = freshDb();
    const bad = [
      { alias: "a", upstreamName: "openrouter-chat", target: "x", providerPrefs: { nope: 1 } },
      { alias: "a", upstreamName: "openrouter-chat", target: "x", providerPrefs: { data_collection: "maybe" } },
      { alias: "a", upstreamName: "openrouter-chat", target: "x", providerPrefs: { quantizations: ["q4"] } },
      { alias: "a", upstreamName: "openrouter-chat", target: "x", providerPrefs: { max_price: { prompt: -1 } } },
      { alias: "a", upstreamName: "local-llm", target: "x", providerPrefs: { zdr: true } },
      { alias: "my alias", upstreamName: "openrouter-chat", target: "x" },
      { alias: "a", upstreamName: "openrouter-chat", target: "" },
    ];
    for (const args of bad) {
      await expect(fn({ actor: owner, db, ...args })).rejects.toThrow();
    }
    expect(gatewayAdminPutMock).not.toHaveBeenCalled();
    expect(db.adminAuditLog.length).toBe(0);
  });

  it("upsertModelAlias (23-20): openrouter-deepseek + prefs DeepSeek → 1 PUT + 1 audit row", async () => {
    const mod = await importAdminActions();
    const fn = mod?.upsertModelAliasCore as Core;
    const db = freshDb();
    gatewayAdminPutMock.mockResolvedValue({});
    await fn({
      actor: owner,
      db,
      alias: "deepseek-flash",
      upstreamName: "openrouter-deepseek",
      target: "deepseek/deepseek-v4.1-flash:exacto",
      providerPrefs: {
        sort: "price",
        preferred_min_throughput: { p90: 100 },
        max_price: { prompt: 0.4 },
        quantizations: ["fp8"],
        data_collection: "deny",
      },
    });
    expect(gatewayAdminPutMock).toHaveBeenCalledTimes(1);
    const [path, body] = gatewayAdminPutMock.mock.calls[0];
    expect(path).toBe("model-aliases");
    expect(body).toMatchObject({
      alias: "deepseek-flash",
      upstream_name: "openrouter-deepseek",
      provider_prefs: { sort: "price", quantizations: ["fp8"], data_collection: "deny" },
    });
    expect(db.adminAuditLog.length).toBe(1);
    expect(db.adminAuditLog[0].metadata).toMatchObject({
      upstream_name: "openrouter-deepseek",
      has_provider_prefs: true,
    });
  });

  it("upsertModelAlias (23-20): anthropic-haiku + prefs → erro sem chamar o gateway", async () => {
    const mod = await importAdminActions();
    const fn = mod?.upsertModelAliasCore as Core;
    const db = freshDb();
    await expect(
      fn({
        actor: owner,
        db,
        alias: "qwen",
        upstreamName: "anthropic-haiku",
        target: "claude-haiku-5-5",
        providerPrefs: { zdr: true },
      }),
    ).rejects.toThrow(/openrouter-deepseek/);
    expect(gatewayAdminPutMock).not.toHaveBeenCalled();
    expect(db.adminAuditLog.length).toBe(0);
  });

  it("PROVIDER_PREFS_UPSTREAMS (23-20): paridade com o fixture do gateway", async () => {
    const mod = await importAdminActions();
    const set = mod?.PROVIDER_PREFS_UPSTREAMS as Set<string>;
    expect(set).toBeInstanceOf(Set);
    const fs = await import("node:fs");
    const raw = fs.readFileSync(
      "../gateway/internal/admin/testdata/provider_prefs_upstreams.json",
      "utf8",
    );
    const fx = JSON.parse(raw) as { provider_prefs_upstreams: string[] };
    expect([...set].sort()).toEqual([...fx.provider_prefs_upstreams].sort());
  });

  it("upsertModelAlias (261209-pvh): fallbackModels omitido NÃO vai no PUT (gateway mantém); lista vai canônica; [] e null limpam", async () => {
    const mod = await importAdminActions();
    const fn = mod?.upsertModelAliasCore as Core;
    const db = freshDb();
    gatewayAdminPutMock.mockResolvedValue({});
    const base = { actor: owner, db, alias: "research", upstreamName: "openrouter-chat", target: "deepseek/a" };

    await fn(base);
    expect(gatewayAdminPutMock.mock.calls[0][1]).not.toHaveProperty("fallback_models");
    expect(gatewayAdminPutMock.mock.calls[0][1]).not.toHaveProperty("priority");

    await fn({ ...base, fallbackModels: ["deepseek/b", "anthropic/c"] });
    expect(gatewayAdminPutMock.mock.calls[1][1]).toMatchObject({
      fallback_models: ["deepseek/b", "anthropic/c"],
    });
    expect(gatewayAdminPutMock.mock.calls[1][1]).not.toHaveProperty("priority");

    await fn({ ...base, fallbackModels: [] });
    await fn({ ...base, fallbackModels: null });
    expect(gatewayAdminPutMock.mock.calls[2][1]).toMatchObject({ fallback_models: null });
    expect(gatewayAdminPutMock.mock.calls[3][1]).toMatchObject({ fallback_models: null });

    expect(db.adminAuditLog.map((r: { metadata: Record<string, unknown> }) => r.metadata.fallback_models)).toEqual([
      undefined,
      ["deepseek/b", "anthropic/c"],
      [],
      [],
    ]);
  });

  it("upsertModelAlias (261209-pvh): fallback inválido ou em upstream não-OpenRouter → erro ANTES do gateway", async () => {
    const mod = await importAdminActions();
    const fn = mod?.upsertModelAliasCore as Core;
    const db = freshDb();
    const or = { actor: owner, db, alias: "a", upstreamName: "openrouter-chat", target: "m/target" };
    const bad: unknown[] = [
      { ...or, fallbackModels: ["m/target"] }, // repete o target
      { ...or, fallbackModels: ["m/x", "m/x"] }, // duplicata
      { ...or, fallbackModels: ["m/com espaco"] },
      { ...or, fallbackModels: [""] },
      { ...or, fallbackModels: ["m/1", "m/2", "m/3", "m/4", "m/5", "m/6"] }, // > 5
      { ...or, fallbackModels: "m/x" }, // não é lista
      { ...or, fallbackModels: ["m/x", 7] },
      { ...or, upstreamName: "anthropic-haiku", fallbackModels: ["m/x"] },
    ];
    for (const args of bad) {
      await expect(fn(args)).rejects.toThrow();
    }
    expect(gatewayAdminPutMock).not.toHaveBeenCalled();
    expect(db.adminAuditLog.length).toBe(0);

    // Limpar a lista de uma linha não-OpenRouter é permitido (não há o que recusar).
    gatewayAdminPutMock.mockResolvedValue({});
    await fn({ ...or, upstreamName: "anthropic-haiku", fallbackModels: [] });
    expect(gatewayAdminPutMock).toHaveBeenCalledTimes(1);
  });

  describe("reorderModelAlias (261209-pvh)", () => {
    const prefs = { sort: "price" };
    const live = () => [
      { alias: "research", upstream_name: "openrouter-chat", role: "llm", target: "m/a", provider_prefs: prefs, priority: null, fallback_models: ["m/z"] },
      { alias: "research", upstream_name: "openrouter-deepseek", role: "llm", target: "m/b", provider_prefs: null, priority: null, fallback_models: null },
      { alias: "research", upstream_name: "anthropic-haiku", role: "llm", target: "m/c", provider_prefs: null, priority: null, fallback_models: null },
      { alias: "outro", upstream_name: "openrouter-chat", role: "llm", target: "m/o", provider_prefs: null, priority: 4, fallback_models: null },
    ];

    it("operator rejeitado — sem leitura, sem escrita, sem audit", async () => {
      const mod = await importAdminActions();
      const fn = mod?.reorderModelAliasCore as Core;
      const db = freshDb();
      await expect(
        fn({ actor: { role: "operator" }, db, alias: "research", order: ["anthropic-haiku"] }),
      ).rejects.toThrow();
      expect(gatewayAdminGetMock).not.toHaveBeenCalled();
      expect(gatewayAdminPutMock).not.toHaveBeenCalled();
      expect(db.adminAuditLog.length).toBe(0);
    });

    it("grava a posição de cada linha do alias reenviando target e prefs ATUAIS do gateway; nunca manda fallback_models; 1 audit", async () => {
      const mod = await importAdminActions();
      const fn = mod?.reorderModelAliasCore as Core;
      const db = freshDb();
      gatewayAdminGetMock.mockResolvedValue(live());
      gatewayAdminPutMock.mockResolvedValue({});
      await fn({
        actor: owner,
        db,
        alias: "research",
        order: ["anthropic-haiku", "openrouter-chat", "openrouter-deepseek"],
      });
      expect(gatewayAdminGetMock).toHaveBeenCalledWith("model-aliases");
      expect(gatewayAdminPutMock.mock.calls.map((c) => c[1])).toEqual([
        { alias: "research", upstream_name: "openrouter-chat", target: "m/a", provider_prefs: prefs, priority: 1 },
        { alias: "research", upstream_name: "openrouter-deepseek", target: "m/b", provider_prefs: null, priority: 2 },
        { alias: "research", upstream_name: "anthropic-haiku", target: "m/c", provider_prefs: null, priority: 0 },
      ]);
      expect(db.adminAuditLog.length).toBe(1);
      expect(db.adminAuditLog[0].action).toBe("model_alias.reorder");
      expect(db.adminAuditLog[0].metadata).toEqual({
        alias: "research",
        order: ["anthropic-haiku", "openrouter-chat", "openrouter-deepseek"],
        rows_written: 3,
      });
    });

    it("só escreve as linhas cuja posição muda; nada a mudar = 0 PUT e 0 audit", async () => {
      const mod = await importAdminActions();
      const fn = mod?.reorderModelAliasCore as Core;
      const db = freshDb();
      const rows = live();
      rows[0].priority = 0 as never;
      rows[1].priority = 1 as never;
      rows[2].priority = 2 as never;
      gatewayAdminGetMock.mockResolvedValue(rows);
      gatewayAdminPutMock.mockResolvedValue({});

      await fn({ actor: owner, db, alias: "research", order: ["openrouter-chat", "anthropic-haiku", "openrouter-deepseek"] });
      expect(gatewayAdminPutMock.mock.calls.map((c) => [c[1].upstream_name, c[1].priority])).toEqual([
        ["openrouter-deepseek", 2],
        ["anthropic-haiku", 1],
      ]);

      gatewayAdminPutMock.mockClear();
      await fn({ actor: owner, db, alias: "research", order: ["openrouter-chat", "openrouter-deepseek", "anthropic-haiku"] });
      expect(gatewayAdminPutMock).not.toHaveBeenCalled();
      expect(db.adminAuditLog.length).toBe(1);
    });

    it("order null volta à ordem por tier: priority null em toda linha que tinha posição", async () => {
      const mod = await importAdminActions();
      const fn = mod?.reorderModelAliasCore as Core;
      const db = freshDb();
      const rows = live();
      rows[0].priority = 1 as never;
      rows[2].priority = 0 as never;
      gatewayAdminGetMock.mockResolvedValue(rows);
      gatewayAdminPutMock.mockResolvedValue({});
      await fn({ actor: owner, db, alias: "research", order: null });
      expect(gatewayAdminPutMock.mock.calls.map((c) => [c[1].upstream_name, c[1].priority])).toEqual([
        ["openrouter-chat", null],
        ["anthropic-haiku", null],
      ]);
      expect(db.adminAuditLog[0].metadata).toEqual({ alias: "research", order: "tier", rows_written: 2 });
    });

    it("ordem que não bate com as linhas atuais do alias (aba desatualizada) → erro sem escrever", async () => {
      const mod = await importAdminActions();
      const fn = mod?.reorderModelAliasCore as Core;
      const db = freshDb();
      gatewayAdminGetMock.mockResolvedValue(live());
      const bad: unknown[] = [
        ["openrouter-chat", "openrouter-deepseek"], // falta uma
        ["openrouter-chat", "openrouter-deepseek", "anthropic-haiku", "local-llm"], // sobra uma
        ["openrouter-chat", "openrouter-chat", "anthropic-haiku"], // repetida
        [],
      ];
      for (const order of bad) {
        await expect(fn({ actor: owner, db, alias: "research", order })).rejects.toThrow();
      }
      await expect(fn({ actor: owner, db, alias: "nao-existe", order: null })).rejects.toThrow(/não tem mais linhas/);
      expect(gatewayAdminPutMock).not.toHaveBeenCalled();
      expect(db.adminAuditLog.length).toBe(0);
    });

    it("falha no meio: para, registra audit parcial e o erro diz quantas linhas ficaram gravadas", async () => {
      const mod = await importAdminActions();
      const fn = mod?.reorderModelAliasCore as Core;
      const db = freshDb();
      gatewayAdminGetMock.mockResolvedValue(live());
      gatewayAdminPutMock.mockResolvedValueOnce({}).mockRejectedValueOnce(new Error("gateway fora do ar."));
      await expect(
        fn({ actor: owner, db, alias: "research", order: ["anthropic-haiku", "openrouter-chat", "openrouter-deepseek"] }),
      ).rejects.toThrow(/só em parte \(1 linha\(s\)\): gateway fora do ar\./);
      expect(gatewayAdminPutMock).toHaveBeenCalledTimes(2);
      expect(db.adminAuditLog.length).toBe(1);
      expect(db.adminAuditLog[0].metadata).toMatchObject({ rows_written: 1, partial: true });
    });

    it("falha já na primeira escrita: erro original, sem audit", async () => {
      const mod = await importAdminActions();
      const fn = mod?.reorderModelAliasCore as Core;
      const db = freshDb();
      gatewayAdminGetMock.mockResolvedValue(live());
      gatewayAdminPutMock.mockRejectedValue(new Error("gateway fora do ar."));
      await expect(
        fn({ actor: owner, db, alias: "research", order: ["anthropic-haiku", "openrouter-chat", "openrouter-deepseek"] }),
      ).rejects.toThrow(/^gateway fora do ar\.$/);
      expect(db.adminAuditLog.length).toBe(0);
    });
  });

  it("deleteModelAlias: owner success — DELETE model-aliases/{alias}/{upstream} + one audit row", async () => {
    const mod = await importAdminActions();
    const fn = mod?.deleteModelAliasCore as Core;
    const db = freshDb();
    gatewayAdminDeleteMock.mockResolvedValue(undefined);
    await fn({ actor: owner, db, alias: "gpt-4o", upstreamName: "openrouter-chat" });
    expect(gatewayAdminDeleteMock).toHaveBeenCalledWith("model-aliases/gpt-4o/openrouter-chat");
    expect(db.adminAuditLog.length).toBe(1);
    expect(db.adminAuditLog[0].action).toBe("model_alias.delete");
  });

  it("setTenantProviderPrefs: owner sets + clears (null) — PUT tenants/{slug}/provider-prefs; operator rejected", async () => {
    const mod = await importAdminActions();
    const fn = mod?.setTenantProviderPrefsCore as Core;
    const db = freshDb();
    gatewayAdminPutMock.mockResolvedValue({});
    await fn({ actor: owner, db, slug: "chat-ifix", providerPrefs: { order: ["novita"], allow_fallbacks: false } });
    await fn({ actor: owner, db, slug: "chat-ifix", providerPrefs: null });
    expect(gatewayAdminPutMock).toHaveBeenCalledTimes(2);
    expect(gatewayAdminPutMock.mock.calls[0][0]).toBe("tenants/chat-ifix/provider-prefs");
    expect(gatewayAdminPutMock.mock.calls[0][1]).toEqual({ provider_prefs: { order: ["novita"], allow_fallbacks: false } });
    expect(gatewayAdminPutMock.mock.calls[1][1]).toEqual({ provider_prefs: null });
    expect(db.adminAuditLog.map((r: { action: string }) => r.action)).toEqual([
      "tenant.provider_prefs",
      "tenant.provider_prefs",
    ]);
    expect(db.adminAuditLog[1].metadata).toEqual({ slug: "chat-ifix", has_provider_prefs: false });

    await expect(
      fn({ actor: { role: "operator" }, db, slug: "chat-ifix", providerPrefs: { zdr: true } }),
    ).rejects.toThrow();
    expect(gatewayAdminPutMock).toHaveBeenCalledTimes(2);
  });

  it("setUpstreamEnabled: owner → POST upstreams/{name}/enabled + audit; operator rejected", async () => {
    const mod = await importAdminActions();
    const fn = mod?.setUpstreamEnabledCore as Core;
    const db = freshDb();
    gatewayAdminPostMock.mockResolvedValue(undefined);
    await fn({ actor: owner, db, name: "local-tts", enabled: true });
    expect(gatewayAdminPostMock).toHaveBeenCalledWith("upstreams/local-tts/enabled", { enabled: true });
    expect(db.adminAuditLog[0].action).toBe("upstream.set_enabled");
    expect(db.adminAuditLog[0].metadata).toEqual({ name: "local-tts", enabled: true });
    await expect(fn({ actor: { role: "operator" }, db, name: "local-tts", enabled: false })).rejects.toThrow();
    expect(gatewayAdminPostMock).toHaveBeenCalledTimes(1);
  });

  it("primaryControl: owner → POST primary/force-up|force-down with sanitized reason + audit; bad action rejected", async () => {
    const mod = await importAdminActions();
    const fn = mod?.primaryControlCore as Core;
    const db = freshDb();
    gatewayAdminPostMock.mockResolvedValue({ queued: true });
    await fn({ actor: owner, db, action: "force-up", reason: "teste\nlinha" });
    await fn({ actor: owner, db, action: "force-down" });
    expect(gatewayAdminPostMock.mock.calls[0]).toEqual(["primary/force-up", { reason: "teste linha" }]);
    expect(gatewayAdminPostMock.mock.calls[1]).toEqual(["primary/force-down", { reason: "manual" }]);
    expect(db.adminAuditLog.map((r: { action: string }) => r.action)).toEqual([
      "primary.force_up",
      "primary.force_down",
    ]);
    await expect(fn({ actor: owner, db, action: "destroy" })).rejects.toThrow();
    expect(gatewayAdminPostMock).toHaveBeenCalledTimes(2);
  });
});
