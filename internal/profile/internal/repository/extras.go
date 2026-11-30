package repository

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/icarri/icarri-backend/internal/platform/db"
)

// Errors of saved addresses and emergency contacts.
var (
	ErrNoPlace   = errors.New("profile: no such place") // a saved address names an unknown place
	ErrDuplicate = errors.New("profile: already there") // a second HOME or WORK address, a contact's number twice
)

// LockProfile locks the user's profile until the transaction ends, so per-user limits (10
// addresses, 3 contacts) hold under concurrent requests. ErrNotFound before the profile exists.
func (r *Repository) LockProfile(ctx context.Context, userID uuid.UUID) error {
	var one int
	err := db.Q(ctx, r.pool).QueryRow(ctx, `SELECT 1 FROM profile.user_profiles WHERE user_id = $1 FOR UPDATE`, userID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// Address is a saved address.
type Address struct {
	ID        uuid.UUID
	Kind      string // HOME, WORK or OTHER
	Label     *string
	Text      string
	PlaceID   *int32
	Lat, Lng  float64
	Default   bool
	CreatedAt time.Time
}

const addressColumns = `id, label_kind, label, address_text, place_id, ST_Y(location::geometry), ST_X(location::geometry), is_default, created_at`

func scanAddress(row pgx.Row) (Address, error) {
	var a Address
	err := row.Scan(&a.ID, &a.Kind, &a.Label, &a.Text, &a.PlaceID, &a.Lat, &a.Lng, &a.Default, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Address{}, ErrNotFound
	}
	return a, err
}

// Addresses returns the user's saved addresses, the default first.
func (r *Repository) Addresses(ctx context.Context, userID uuid.UUID) ([]Address, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `SELECT `+addressColumns+` FROM profile.saved_addresses
		 WHERE user_id = $1 ORDER BY is_default DESC, created_at, id`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Address, error) { return scanAddress(r) })
}

// Address returns one of the user's addresses, or ErrNotFound (also for someone else's).
func (r *Repository) Address(ctx context.Context, userID, id uuid.UUID) (Address, error) {
	return scanAddress(db.Q(ctx, r.pool).QueryRow(ctx, `SELECT `+addressColumns+` FROM profile.saved_addresses
		 WHERE id = $1 AND user_id = $2`, id, userID))
}

// AddressFields are an address's fields; nil means "leave as it is" on an update.
type AddressFields struct {
	Kind     *string // create only
	SetLabel bool
	Label    *string
	Text     *string
	SetPlace bool
	PlaceID  *int32
	Lat, Lng *float64 // together
	Default  *bool
}

func addressError(err error) error {
	if c, ok := db.ConstraintError(err, db.CodeUniqueViolation); ok && c == "saved_addresses_home_work_key" {
		return ErrDuplicate
	}
	if c, ok := db.ConstraintError(err, db.CodeForeignKey); ok && c == "saved_addresses_place_id_fkey" {
		return ErrNoPlace
	}
	return err
}

// ClearDefaultAddress makes none of the user's addresses the default.
func (r *Repository) ClearDefaultAddress(ctx context.Context, userID uuid.UUID) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `UPDATE profile.saved_addresses SET is_default = false WHERE user_id = $1 AND is_default`, userID)
	return err
}

// CreateAddress saves an address. ErrDuplicate for a second HOME or WORK, ErrNoPlace for an
// unknown place.
func (r *Repository) CreateAddress(ctx context.Context, userID uuid.UUID, f AddressFields) (uuid.UUID, error) {
	isDefault := f.Default != nil && *f.Default
	var id uuid.UUID
	err := db.Q(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO profile.saved_addresses (user_id, label_kind, label, address_text, place_id, location, is_default)
		VALUES ($1, $2, $3, $4, $5, ST_SetSRID(ST_MakePoint($7, $6), 4326)::geography, $8)
		RETURNING id`, userID, f.Kind, f.Label, f.Text, f.PlaceID, f.Lat, f.Lng, isDefault).Scan(&id)
	return id, addressError(err)
}

// UpdateAddress applies the fields to one of the user's addresses. ErrNotFound when it isn't theirs.
func (r *Repository) UpdateAddress(ctx context.Context, userID, id uuid.UUID, f AddressFields) error {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `
		UPDATE profile.saved_addresses
		   SET label = CASE WHEN $3 THEN $4 ELSE label END,
		       address_text = coalesce($5, address_text),
		       place_id = CASE WHEN $6 THEN $7 ELSE place_id END,
		       location = CASE WHEN $8::float8 IS NULL THEN location ELSE ST_SetSRID(ST_MakePoint($9, $8), 4326)::geography END,
		       is_default = coalesce($10, is_default)
		 WHERE id = $1 AND user_id = $2`, id, userID, f.SetLabel, f.Label, f.Text, f.SetPlace, f.PlaceID, f.Lat, f.Lng, f.Default)
	if err = addressError(err); err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteAddress removes one of the user's addresses; false when it isn't theirs.
func (r *Repository) DeleteAddress(ctx context.Context, userID, id uuid.UUID) (bool, error) {
	tag, err := db.Q(ctx, r.pool).Exec(ctx, `DELETE FROM profile.saved_addresses WHERE id = $1 AND user_id = $2`, id, userID)
	return tag.RowsAffected() > 0, err
}

// Contact is an emergency contact; the number is held only encrypted and shown as a hint.
type Contact struct {
	ID           uuid.UUID
	FullName     string
	Relationship *string
	PhoneHint    string
	Primary      bool
}

const contactColumns = `id, full_name, relationship, phone_hint, is_primary`

func scanContact(row pgx.Row) (Contact, error) {
	var c Contact
	err := row.Scan(&c.ID, &c.FullName, &c.Relationship, &c.PhoneHint, &c.Primary)
	if errors.Is(err, pgx.ErrNoRows) {
		return Contact{}, ErrNotFound
	}
	return c, err
}

// Contacts returns the user's emergency contacts, the primary first.
func (r *Repository) Contacts(ctx context.Context, userID uuid.UUID) ([]Contact, error) {
	rows, err := db.Q(ctx, r.pool).Query(ctx, `SELECT `+contactColumns+` FROM profile.emergency_contacts
		 WHERE user_id = $1 ORDER BY is_primary DESC, created_at, id`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Contact, error) { return scanContact(r) })
}

// NewContact is an emergency contact to add.
type NewContact struct {
	UserID       uuid.UUID
	FullName     string
	Relationship *string
	PhoneEnc     []byte
	PhoneBidx    []byte
	PhoneHint    string
	Primary      bool
}

// ClearPrimaryContact makes none of the user's contacts the primary one.
func (r *Repository) ClearPrimaryContact(ctx context.Context, userID uuid.UUID) error {
	_, err := db.Q(ctx, r.pool).Exec(ctx, `UPDATE profile.emergency_contacts SET is_primary = false WHERE user_id = $1 AND is_primary`, userID)
	return err
}

// CreateContact adds an emergency contact. ErrDuplicate when the user already has the number.
func (r *Repository) CreateContact(ctx context.Context, n NewContact) (Contact, error) {
	c, err := scanContact(db.Q(ctx, r.pool).QueryRow(ctx, `
		INSERT INTO profile.emergency_contacts (user_id, full_name, relationship, phone_enc, phone_bidx, phone_hint, is_primary)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING `+contactColumns, n.UserID, n.FullName, n.Relationship, n.PhoneEnc, n.PhoneBidx, n.PhoneHint, n.Primary))
	if name, ok := db.ConstraintError(err, db.CodeUniqueViolation); ok && name == "emergency_contacts_phone_key" {
		return Contact{}, ErrDuplicate
	}
	return c, err
}

// DeleteContact removes one of the user's contacts and, if it was the primary one, makes the
// oldest remaining contact primary. False when it isn't theirs.
func (r *Repository) DeleteContact(ctx context.Context, userID, id uuid.UUID) (bool, error) {
	q := db.Q(ctx, r.pool)
	var primary bool
	err := q.QueryRow(ctx, `DELETE FROM profile.emergency_contacts WHERE id = $1 AND user_id = $2 RETURNING is_primary`, id, userID).Scan(&primary)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil || !primary {
		return err == nil, err
	}
	_, err = q.Exec(ctx, `
		UPDATE profile.emergency_contacts SET is_primary = true
		 WHERE id = (SELECT id FROM profile.emergency_contacts WHERE user_id = $1 ORDER BY created_at, id LIMIT 1)`, userID)
	return true, err
}

// Anonymise removes the user's name, photo, saved addresses and emergency contacts. Driver
// documents stay (KYC records; see the background-jobs spec).
func (r *Repository) Anonymise(ctx context.Context, userID uuid.UUID) error {
	q := db.Q(ctx, r.pool)
	if _, err := q.Exec(ctx, `
		UPDATE profile.user_profiles SET full_name = 'Anonymous', preferred_name = NULL, avatar_object_key = NULL
		 WHERE user_id = $1`, userID); err != nil {
		return err
	}
	if _, err := q.Exec(ctx, `DELETE FROM profile.saved_addresses WHERE user_id = $1`, userID); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `DELETE FROM profile.emergency_contacts WHERE user_id = $1`, userID)
	return err
}
