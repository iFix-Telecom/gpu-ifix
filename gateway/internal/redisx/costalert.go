// Package redisx (costalert.go): evento de alerta de custo diário por tenant
// (quick 261210-acd). O laço internal/costalert publica um evento quando o
// custo externo em caixa do tenant, no dia de São Paulo, passa do limite
// configurado (tenants.daily_cost_alert_brl). O alerter consome e manda
// ClickUp + Brevo (tier warning), com dedup de 26 h por tenant + dia.
package redisx

import (
	"context"
	"encoding/json"
	"time"

	"github.com/redis/go-redis/v9"
)

// CostAlertEventsChannel é o canal Pub/Sub dos eventos de custo diário.
const CostAlertEventsChannel = "gw:costalert:events"

// CostAlertEvent é o payload publicado em CostAlertEventsChannel. Carrega só
// identificação do tenant, o dia, o custo e o limite: nenhum conteúdo de prompt,
// chave ou dado de cliente.
type CostAlertEvent struct {
	TenantSlug string `json:"tenant_slug"`
	TenantID   string `json:"tenant_id"`
	// Day é o dia de America/Sao_Paulo (YYYY-MM-DD) a que o custo se refere; é
	// o mesmo dia do fingerprint de dedup.
	Day      string  `json:"day"`
	CostBRL  float64 `json:"cost_brl"`
	LimitBRL float64 `json:"limit_brl"`
	TSUnix   int64   `json:"ts_unix"`
}

// PublishCostAlertEvent publica ev com o timeout padrão de 2 s do pacote.
func PublishCostAlertEvent(ctx context.Context, rdb *redis.Client, ev CostAlertEvent) error {
	payload, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return rdb.Publish(ctx, CostAlertEventsChannel, payload).Err()
}
