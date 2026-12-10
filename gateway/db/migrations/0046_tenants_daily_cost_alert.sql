-- +goose Up
-- +goose StatementBegin
SET search_path = ai_gateway, public;

-- quick 261210-acd — alerta de custo diário por tenant.
--
-- Limite diário em R$ do custo externo em caixa (billing_events.cost_external_brl,
-- sem o Haiku pago com créditos) que dispara o alerta do gateway. NULL = sem
-- alerta; nenhuma linha existente ganha limite (sem DEFAULT). O valor é
-- configurado por `gatewayctl tenant set-cost-alert`, nunca por esta migration.
ALTER TABLE ai_gateway.tenants
    ADD COLUMN IF NOT EXISTS daily_cost_alert_brl NUMERIC(10,2) NULL
    CHECK (daily_cost_alert_brl > 0);

COMMENT ON COLUMN ai_gateway.tenants.daily_cost_alert_brl IS
    'quick 261210-acd: limite diario em R$ do custo externo em caixa do tenant (billing_events.cost_external_brl, sem o Haiku pago com creditos) que dispara o alerta do gateway. NULL = sem alerta. Configurado por `gatewayctl tenant set-cost-alert`.';

-- Hot-reload: o trigger de UPDATE é filtrado por coluna (0013 → 0016 → 0037 →
-- 0041). WHEN não é alterável → DROP + CREATE com daily_cost_alert_brl
-- acrescentado. Sem a coluna no WHEN o UPDATE não notifica e o limite novo só
-- valeria após restart.
DROP TRIGGER IF EXISTS tenants_update_notify ON ai_gateway.tenants;

CREATE TRIGGER tenants_update_notify
AFTER UPDATE ON ai_gateway.tenants
FOR EACH ROW
WHEN (pg_trigger_depth() = 0 AND (
    NEW.mode                        IS DISTINCT FROM OLD.mode
    OR NEW.peak_window_start        IS DISTINCT FROM OLD.peak_window_start
    OR NEW.peak_window_end          IS DISTINCT FROM OLD.peak_window_end
    OR NEW.schedule_timezone        IS DISTINCT FROM OLD.schedule_timezone
    OR NEW.daily_quota_tokens       IS DISTINCT FROM OLD.daily_quota_tokens
    OR NEW.monthly_quota_tokens     IS DISTINCT FROM OLD.monthly_quota_tokens
    OR NEW.daily_quota_audio_minutes IS DISTINCT FROM OLD.daily_quota_audio_minutes
    OR NEW.monthly_quota_audio_minutes IS DISTINCT FROM OLD.monthly_quota_audio_minutes
    OR NEW.daily_quota_embeds       IS DISTINCT FROM OLD.daily_quota_embeds
    OR NEW.monthly_quota_embeds     IS DISTINCT FROM OLD.monthly_quota_embeds
    OR NEW.rps_limit                IS DISTINCT FROM OLD.rps_limit
    OR NEW.rpm_limit                IS DISTINCT FROM OLD.rpm_limit
    OR NEW.data_class               IS DISTINCT FROM OLD.data_class
    OR NEW.local_inflight_max_llm   IS DISTINCT FROM OLD.local_inflight_max_llm
    OR NEW.local_inflight_max_stt   IS DISTINCT FROM OLD.local_inflight_max_stt
    OR NEW.local_inflight_max_embed IS DISTINCT FROM OLD.local_inflight_max_embed
    OR NEW.priority_tier            IS DISTINCT FROM OLD.priority_tier
    OR NEW.provider_prefs           IS DISTINCT FROM OLD.provider_prefs
    OR OLD.llm_effort IS DISTINCT FROM NEW.llm_effort
    OR NEW.daily_cost_alert_brl     IS DISTINCT FROM OLD.daily_cost_alert_brl
))
EXECUTE FUNCTION ai_gateway.notify_tenants_changed();
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
SET search_path = ai_gateway, public;

-- Restaura o trigger no formato 0041 (inclui llm_effort, que existe no estado
-- 0045) ANTES do DROP COLUMN: o WHEN referenciaria uma coluna inexistente.
DROP TRIGGER IF EXISTS tenants_update_notify ON ai_gateway.tenants;

CREATE TRIGGER tenants_update_notify
AFTER UPDATE ON ai_gateway.tenants
FOR EACH ROW
WHEN (pg_trigger_depth() = 0 AND (
    NEW.mode                        IS DISTINCT FROM OLD.mode
    OR NEW.peak_window_start        IS DISTINCT FROM OLD.peak_window_start
    OR NEW.peak_window_end          IS DISTINCT FROM OLD.peak_window_end
    OR NEW.schedule_timezone        IS DISTINCT FROM OLD.schedule_timezone
    OR NEW.daily_quota_tokens       IS DISTINCT FROM OLD.daily_quota_tokens
    OR NEW.monthly_quota_tokens     IS DISTINCT FROM OLD.monthly_quota_tokens
    OR NEW.daily_quota_audio_minutes IS DISTINCT FROM OLD.daily_quota_audio_minutes
    OR NEW.monthly_quota_audio_minutes IS DISTINCT FROM OLD.monthly_quota_audio_minutes
    OR NEW.daily_quota_embeds       IS DISTINCT FROM OLD.daily_quota_embeds
    OR NEW.monthly_quota_embeds     IS DISTINCT FROM OLD.monthly_quota_embeds
    OR NEW.rps_limit                IS DISTINCT FROM OLD.rps_limit
    OR NEW.rpm_limit                IS DISTINCT FROM OLD.rpm_limit
    OR NEW.data_class               IS DISTINCT FROM OLD.data_class
    OR NEW.local_inflight_max_llm   IS DISTINCT FROM OLD.local_inflight_max_llm
    OR NEW.local_inflight_max_stt   IS DISTINCT FROM OLD.local_inflight_max_stt
    OR NEW.local_inflight_max_embed IS DISTINCT FROM OLD.local_inflight_max_embed
    OR NEW.priority_tier            IS DISTINCT FROM OLD.priority_tier
    OR NEW.provider_prefs           IS DISTINCT FROM OLD.provider_prefs
    OR OLD.llm_effort IS DISTINCT FROM NEW.llm_effort
))
EXECUTE FUNCTION ai_gateway.notify_tenants_changed();

ALTER TABLE ai_gateway.tenants DROP COLUMN IF EXISTS daily_cost_alert_brl;
-- +goose StatementEnd
