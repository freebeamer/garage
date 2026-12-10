package garage

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound      = errors.New("garage: not found")
	ErrInvalid       = errors.New("garage: invalid input")
	ErrDeviceInUse   = errors.New("garage: relay client is already paired to a garage")
	ErrDeviceRetired = errors.New("garage: device is retired")
)

type Garage struct {
	ID        uuid.UUID  `json:"id"`
	Name      string     `json:"name"`
	Address   string     `json:"address"`
	Phone     string     `json:"phone"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	UpdatedBy *uuid.UUID `json:"updated_by,omitempty"`
}

type Settings struct {
	GarageID                 uuid.UUID `json:"garage_id"`
	IncomingTransfersEnabled bool      `json:"incoming_transfers_enabled"`
	UpdatedBy                uuid.UUID `json:"updated_by"`
	UpdatedAt                time.Time `json:"updated_at"`
}

type AuditEntry struct {
	ID            int64     `json:"id"`
	Setting       string    `json:"setting"`
	OldValue      *string   `json:"old_value"`
	NewValue      string    `json:"new_value"`
	ChangedBy     uuid.UUID `json:"changed_by"`
	ChangedByName string    `json:"changed_by_name"`
	ChangedAt     time.Time `json:"changed_at"`
}

type Device struct {
	ID            uuid.UUID  `json:"id"`
	GarageID      uuid.UUID  `json:"garage_id"`
	RelayClientID string     `json:"relay_client_id"`
	Label         string     `json:"label"`
	Kind          string     `json:"kind"`
	CreatedAt     time.Time  `json:"created_at"`
	CreatedBy     uuid.UUID  `json:"created_by"`
	RetiredAt     *time.Time `json:"retired_at,omitempty"`
	RetiredBy     *uuid.UUID `json:"retired_by,omitempty"`
}

// Actor is who made a change, taken from the caller's access token.
type Actor struct {
	AccountID uuid.UUID
	Name      string
}

type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// GarageDetails are the editable fields of a garage.
type GarageDetails struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	Phone   string `json:"phone"`
}

func (d *GarageDetails) normalize() error {
	d.Name, d.Address, d.Phone = strings.TrimSpace(d.Name), strings.TrimSpace(d.Address), strings.TrimSpace(d.Phone)
	if d.Name == "" || len(d.Name) > 200 || len(d.Address) > 500 || len(d.Phone) > 50 {
		return ErrInvalid
	}
	return nil
}

// CreateGarage inserts the garage, calls makeOwner with its new ID
// inside the same transaction, and stores the default settings with the
// returned owner as their author. If makeOwner fails nothing is saved.
func (s *Store) CreateGarage(ctx context.Context, d GarageDetails, makeOwner func(uuid.UUID) (uuid.UUID, error)) (Garage, error) {
	if err := d.normalize(); err != nil {
		return Garage{}, err
	}
	t := now()
	g := Garage{ID: uuid.New(), Name: d.Name, Address: d.Address, Phone: d.Phone, CreatedAt: t, UpdatedAt: t}
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO garages (id, name, address, phone, created_at, updated_at) VALUES ($1,$2,$3,$4,$5,$5)`,
			g.ID, g.Name, g.Address, g.Phone, t); err != nil {
			return err
		}
		owner, err := makeOwner(g.ID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO garage_settings (garage_id, updated_by, updated_at) VALUES ($1,$2,$3)`, g.ID, owner, t)
		return err
	})
	return g, err
}

func (s *Store) Garage(ctx context.Context, id uuid.UUID) (Garage, error) {
	var g Garage
	err := s.pool.QueryRow(ctx, `SELECT id, name, address, phone, created_at, updated_at, updated_by FROM garages WHERE id = $1`, id).
		Scan(&g.ID, &g.Name, &g.Address, &g.Phone, &g.CreatedAt, &g.UpdatedAt, &g.UpdatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return Garage{}, ErrNotFound
	}
	return g, err
}

func (s *Store) UpdateGarage(ctx context.Context, id uuid.UUID, d GarageDetails, by Actor) (Garage, error) {
	if err := d.normalize(); err != nil {
		return Garage{}, err
	}
	tag, err := s.pool.Exec(ctx, `UPDATE garages SET name=$2, address=$3, phone=$4, updated_at=$5, updated_by=$6 WHERE id=$1`,
		id, d.Name, d.Address, d.Phone, now(), by.AccountID)
	if err != nil {
		return Garage{}, err
	}
	if tag.RowsAffected() == 0 {
		return Garage{}, ErrNotFound
	}
	return s.Garage(ctx, id)
}

func (s *Store) Settings(ctx context.Context, garageID uuid.UUID) (Settings, error) {
	var st Settings
	err := s.pool.QueryRow(ctx, `SELECT garage_id, incoming_transfers_enabled, updated_by, updated_at FROM garage_settings WHERE garage_id = $1`, garageID).
		Scan(&st.GarageID, &st.IncomingTransfersEnabled, &st.UpdatedBy, &st.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Settings{}, ErrNotFound
	}
	return st, err
}

// SetIncomingTransfers changes the setting and records who changed it.
// Setting it to its current value changes nothing and logs nothing.
func (s *Store) SetIncomingTransfers(ctx context.Context, garageID uuid.UUID, enabled bool, by Actor) (Settings, error) {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var current bool
		err := tx.QueryRow(ctx, `SELECT incoming_transfers_enabled FROM garage_settings WHERE garage_id = $1 FOR UPDATE`, garageID).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil || current == enabled {
			return err
		}
		t := now()
		if _, err := tx.Exec(ctx, `UPDATE garage_settings SET incoming_transfers_enabled=$2, updated_by=$3, updated_at=$4 WHERE garage_id=$1`,
			garageID, enabled, by.AccountID, t); err != nil {
			return err
		}
		old := strconv.FormatBool(current)
		_, err = tx.Exec(ctx, `INSERT INTO garage_settings_audit (garage_id, setting, old_value, new_value, changed_by, changed_by_name, changed_at)
			VALUES ($1, 'incoming_transfers_enabled', $2, $3, $4, $5, $6)`,
			garageID, old, strconv.FormatBool(enabled), by.AccountID, by.Name, t)
		return err
	})
	if err != nil {
		return Settings{}, err
	}
	return s.Settings(ctx, garageID)
}

// SettingsAudit returns up to limit changes, newest first.
func (s *Store) SettingsAudit(ctx context.Context, garageID uuid.UUID, limit int) ([]AuditEntry, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, setting, old_value, new_value, changed_by, changed_by_name, changed_at
		FROM garage_settings_audit WHERE garage_id = $1 ORDER BY id DESC LIMIT $2`, garageID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (AuditEntry, error) {
		var e AuditEntry
		err := row.Scan(&e.ID, &e.Setting, &e.OldValue, &e.NewValue, &e.ChangedBy, &e.ChangedByName, &e.ChangedAt)
		return e, err
	})
}

const deviceColumns = `id, garage_id, relay_client_id, label, kind, created_at, created_by, retired_at, retired_by`

func scanDevice(row pgx.Row) (Device, error) {
	var d Device
	err := row.Scan(&d.ID, &d.GarageID, &d.RelayClientID, &d.Label, &d.Kind, &d.CreatedAt, &d.CreatedBy, &d.RetiredAt, &d.RetiredBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return Device{}, ErrNotFound
	}
	return d, err
}

func (s *Store) Devices(ctx context.Context, garageID uuid.UUID, includeRetired bool) ([]Device, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+deviceColumns+` FROM garage_devices
		WHERE garage_id = $1 AND ($2 OR retired_at IS NULL) ORDER BY created_at, id`, garageID, includeRetired)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Device, error) { return scanDevice(row) })
}

// Device returns one device of the garage; devices of other garages are
// reported as not found.
func (s *Store) Device(ctx context.Context, garageID, id uuid.UUID) (Device, error) {
	return scanDevice(s.pool.QueryRow(ctx, `SELECT `+deviceColumns+` FROM garage_devices WHERE garage_id = $1 AND id = $2`, garageID, id))
}

func validLabel(label string) (string, error) {
	label = strings.TrimSpace(label)
	if label == "" || len(label) > 200 {
		return "", ErrInvalid
	}
	return label, nil
}

func (s *Store) AddDevice(ctx context.Context, garageID uuid.UUID, relayClientID, label, kind string, by Actor) (Device, error) {
	relayClientID = strings.TrimSpace(relayClientID)
	label, err := validLabel(label)
	if err != nil || relayClientID == "" || len(relayClientID) > 100 || (kind != "phone" && kind != "adapter") {
		return Device{}, ErrInvalid
	}
	d := Device{ID: uuid.New(), GarageID: garageID, RelayClientID: relayClientID, Label: label, Kind: kind, CreatedAt: now(), CreatedBy: by.AccountID}
	_, err = s.pool.Exec(ctx, `INSERT INTO garage_devices (id, garage_id, relay_client_id, label, kind, created_at, created_by) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		d.ID, d.GarageID, d.RelayClientID, d.Label, d.Kind, d.CreatedAt, d.CreatedBy)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			return Device{}, ErrDeviceInUse
		case "23503":
			return Device{}, ErrNotFound
		}
	}
	if err != nil {
		return Device{}, err
	}
	return s.Device(ctx, garageID, d.ID)
}

func (s *Store) RenameDevice(ctx context.Context, garageID, id uuid.UUID, label string) (Device, error) {
	label, err := validLabel(label)
	if err != nil {
		return Device{}, err
	}
	d, err := scanDevice(s.pool.QueryRow(ctx, `UPDATE garage_devices SET label = $3 WHERE garage_id = $1 AND id = $2 AND retired_at IS NULL
		RETURNING `+deviceColumns, garageID, id, label))
	if errors.Is(err, ErrNotFound) {
		if _, gerr := s.Device(ctx, garageID, id); gerr == nil {
			return Device{}, ErrDeviceRetired
		}
	}
	return d, err
}

// RetireDevice keeps the row (it is history: which phone sent which
// readings) but frees the relay client ID for re-pairing. Retiring an
// already retired device is a no-op.
func (s *Store) RetireDevice(ctx context.Context, garageID, id uuid.UUID, by Actor) (Device, error) {
	if _, err := s.pool.Exec(ctx, `UPDATE garage_devices SET retired_at = $3, retired_by = $4
		WHERE garage_id = $1 AND id = $2 AND retired_at IS NULL`, garageID, id, now(), by.AccountID); err != nil {
		return Device{}, err
	}
	return s.Device(ctx, garageID, id)
}

func now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }
