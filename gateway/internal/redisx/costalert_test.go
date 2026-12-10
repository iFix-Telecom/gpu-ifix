// Package redisx (costalert_test.go): ida e volta do evento de alerta de custo
// diário (quick 261210-acd) contra um miniredis.
package redisx

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestPublishCostAlertEvent_RoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, _ := newTestClient(t)

	ps := c.Subscribe(ctx, CostAlertEventsChannel)
	defer ps.Close()
	// Confirmação da assinatura: sem isso o PUBLISH seguinte poderia se perder.
	if _, err := ps.Receive(ctx); err != nil {
		t.Fatalf("subscribe confirmation: %v", err)
	}

	want := CostAlertEvent{
		TenantSlug: "acme", TenantID: "11111111-2222-3333-4444-555555555555",
		Day: "2026-12-10", CostBRL: 52.3, LimitBRL: 50, TSUnix: 1765000000,
	}
	if err := PublishCostAlertEvent(ctx, c, want); err != nil {
		t.Fatalf("publish: %v", err)
	}

	select {
	case msg := <-ps.Channel():
		if msg.Channel != "gw:costalert:events" {
			t.Fatalf("canal = %q, want gw:costalert:events", msg.Channel)
		}
		var got CostAlertEvent
		if err := json.Unmarshal([]byte(msg.Payload), &got); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if got != want {
			t.Fatalf("evento = %+v, want %+v", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("nenhuma mensagem em 2s")
	}
}

// As tags json são o contrato com o alertador (internal/alert).
func TestCostAlertEvent_JSONTags(t *testing.T) {
	b, err := json.Marshal(CostAlertEvent{TenantSlug: "s", TenantID: "i", Day: "d", CostBRL: 1.5, LimitBRL: 1, TSUnix: 2})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"tenant_slug", "tenant_id", "day", "cost_brl", "limit_brl", "ts_unix"} {
		if _, ok := m[k]; !ok {
			t.Errorf("tag json %q ausente em %s", k, b)
		}
	}
}
