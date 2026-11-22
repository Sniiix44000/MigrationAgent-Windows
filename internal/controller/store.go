package controller

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"

	_ "github.com/jackc/pgx/v5/stdlib"
)

type Store interface {
	View(context.Context, func(*state) error) error
	Update(context.Context, func(*state) error) error
}

type Postgres struct{ db *sql.DB }

func (p *Postgres) CheckMode(ctx context.Context, demo bool) error {
	mode := "live"
	if demo {
		mode = "demo"
	}
	_, err := p.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS migration_controller_mode (
		id integer PRIMARY KEY CHECK (id=1), mode text NOT NULL
	)`)
	if err != nil {
		return errors.New("cannot initialize controller mode")
	}
	if _, err = p.db.ExecContext(ctx, `INSERT INTO migration_controller_mode (id,mode) VALUES (1,$1) ON CONFLICT DO NOTHING`, mode); err != nil {
		return errors.New("cannot persist controller mode")
	}
	var saved string
	if err = p.db.QueryRowContext(ctx, `SELECT mode FROM migration_controller_mode WHERE id=1`).Scan(&saved); err != nil {
		return errors.New("cannot verify controller mode")
	}
	if saved != mode {
		return errors.New("simulation and live mode require separate databases")
	}
	return nil
}

func OpenPostgres(ctx context.Context, dsn string) (*Postgres, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(8)
	_, err = db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS migration_controller_state (
		id integer PRIMARY KEY CHECK (id=1), document jsonb NOT NULL
	)`)
	if err == nil {
		initial, _ := json.Marshal(emptyState())
		_, err = db.ExecContext(ctx, `INSERT INTO migration_controller_state (id, document) VALUES (1, $1) ON CONFLICT DO NOTHING`, initial)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Postgres{db: db}, nil
}

func (p *Postgres) Close() error { return p.db.Close() }

// Keep one scheduler per database. The lock is released with the connection.
func (p *Postgres) Lock(ctx context.Context) (*sql.Conn, error) {
	conn, err := p.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	var locked bool
	err = conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(602793183)`).Scan(&locked)
	if err != nil || !locked {
		conn.Close()
		if err == nil {
			err = errors.New("controller already running for this database")
		}
		return nil, err
	}
	return conn, nil
}

func readState(row *sql.Row) (*state, error) {
	var data []byte
	if err := row.Scan(&data); err != nil {
		return nil, err
	}
	s := emptyState()
	return s, json.Unmarshal(data, s)
}

func (p *Postgres) View(ctx context.Context, f func(*state) error) error {
	s, err := readState(p.db.QueryRowContext(ctx, `SELECT document FROM migration_controller_state WHERE id=1`))
	if err != nil {
		return err
	}
	return f(s)
}

func (p *Postgres) Update(ctx context.Context, f func(*state) error) error {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	s, err := readState(tx.QueryRowContext(ctx, `SELECT document FROM migration_controller_state WHERE id=1 FOR UPDATE`))
	if err != nil {
		return err
	}
	before, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err = f(s); err != nil {
		return err
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if !bytes.Equal(before, data) {
		if _, err = tx.ExecContext(ctx, `UPDATE migration_controller_state SET document=$1 WHERE id=1`, data); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// MemoryStore is used for local simulation and tests.
type MemoryStore struct {
	mu   sync.Mutex
	data []byte
}

func (m *MemoryStore) View(ctx context.Context, f func(*state) error) error {
	return m.access(ctx, f, false)
}
func (m *MemoryStore) Update(ctx context.Context, f func(*state) error) error {
	return m.access(ctx, f, true)
}

func (m *MemoryStore) access(ctx context.Context, f func(*state) error, write bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	s := emptyState()
	if len(m.data) > 0 {
		if err := json.Unmarshal(m.data, s); err != nil {
			return err
		}
	}
	if err := f(s); err != nil {
		return err
	}
	if write {
		data, err := json.Marshal(s)
		if err != nil {
			return err
		}
		m.data = data
	}
	return nil
}
