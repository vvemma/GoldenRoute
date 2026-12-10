package projector

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

type Postgres struct {
	Conn *pgx.Conn
}

// WriteBatch 는 병원 행과 전이를 같은 트랜잭션에 기록한다.
func (p *Postgres) WriteBatch(ctx context.Context, events []Event) error {
	tx, err := p.Conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	defer tx.Rollback(context.Background())

	batch := &pgx.Batch{}
	for _, event := range events {
		if h := event.Hospital; h != nil {
			if h.Name == "" {
				batch.Queue(`INSERT INTO hospital (id) VALUES ($1) ON CONFLICT (id) DO NOTHING`, h.HospitalID)
			} else {
				batch.Queue(`INSERT INTO hospital (id, name, location)
					VALUES ($1, $2, ST_SetSRID(ST_MakePoint($3, $4), 4326)::geography)
					ON CONFLICT (id) DO UPDATE SET name = EXCLUDED.name, location = EXCLUDED.location`,
					h.HospitalID, h.Name, h.Lng, h.Lat)
			}
		}
		if t := event.Transition; t != nil {
			batch.Queue(`INSERT INTO hospital (id) VALUES ($1) ON CONFLICT (id) DO NOTHING`, t.HospitalID)
			batch.Queue(`INSERT INTO bed_transition (reservation_id, hospital_id, from_state, to_state, reason, at)
				VALUES ($1, $2, $3, $4, $5, $6)
				ON CONFLICT (reservation_id, to_state, at) DO NOTHING`,
				t.ReservationID, t.HospitalID, t.From, t.To, t.Reason, time.UnixMilli(t.At).UTC())
		}
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("execute batch: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}
