// Package events writes domain events to the transactional outbox. A relay publishes them to RabbitMQ
// (production) and to in-process subscribers such as webhook delivery.
package events

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/apubd24/racetalk/backend/internal/db"
)

// Emit stores an event in the same transaction as the change that caused it.
func Emit(ctx context.Context, q db.Querier, tenantID *string, typ string, payload any) error {
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO outbox_events(tenant_id, type, payload) VALUES ($1,$2,$3)`, tenantID, typ, b)
	return err
}

type Event struct {
	ID       int64
	EventID  string
	TenantID *string
	Type     string
	Payload  json.RawMessage
	Created  time.Time
}

// Subscriber handles a published event; it must be idempotent by EventID.
type Subscriber func(ctx context.Context, e Event) error

// Relay drains the outbox in order. Publish errors leave the event for the next pass.
type Relay struct {
	DB   *pgxpool.Pool
	Subs []Subscriber
}

func (r *Relay) RunOnce(ctx context.Context, batch int) (int, error) {
	rows, err := r.DB.Query(ctx, `SELECT id, event_id, tenant_id, type, payload, created_at
		FROM outbox_events WHERE published_at IS NULL ORDER BY id LIMIT $1`, batch)
	if err != nil {
		return 0, err
	}
	var evs []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.EventID, &e.TenantID, &e.Type, &e.Payload, &e.Created); err != nil {
			rows.Close()
			return 0, err
		}
		evs = append(evs, e)
	}
	rows.Close()
	n := 0
	for _, e := range evs {
		ok := true
		for _, s := range r.Subs {
			if err := s(ctx, e); err != nil {
				slog.Warn("event subscriber failed", "type", e.Type, "event", e.EventID, "err", err)
				ok = false
			}
		}
		if ok {
			if _, err := r.DB.Exec(ctx, `UPDATE outbox_events SET published_at=now() WHERE id=$1`, e.ID); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

func (r *Relay) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, err := r.RunOnce(ctx, 200); err != nil {
				slog.Error("outbox relay", "err", err)
			}
		}
	}
}
