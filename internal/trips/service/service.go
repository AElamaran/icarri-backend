// Package service holds the trips module's business rules: drivers post trips and run them
// (spec TRIP), customers find, book, cancel and pay for seats (spec BOOK). Seats can't be
// double-booked or oversold and trips can't overlap: the database refuses it, and this package
// turns the refusals into the API's problems.
package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/fleet"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	pb "github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1"
	"github.com/icarri/icarri-backend/internal/profile"
	"github.com/icarri/icarri-backend/internal/trips/internal/repository"
)

// Repository is the storage the service needs.
type Repository interface {
	SearchPlaces(ctx context.Context, query string, limit int) ([]repository.Place, error)
	PlaceWithin(ctx context.Context, id int32) ([]int32, error)
	UpsertCard(ctx context.Context, c repository.Card) error
	Emit(ctx context.Context, aggregateType string, aggregateID uuid.UUID, eventType string, payload any) error

	CreateTrip(ctx context.Context, n repository.NewTrip) (uuid.UUID, error)
	Trip(ctx context.Context, id uuid.UUID) (repository.Trip, error)
	LockTrip(ctx context.Context, id uuid.UUID) (repository.Trip, error)
	TripsByID(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]repository.Trip, error)
	SearchTrips(ctx context.Context, s repository.Search) ([]repository.Trip, error)
	DriverTrips(ctx context.Context, driverID uuid.UUID, upcoming bool, after *repository.Cursor, limit int) ([]repository.Trip, error)
	Seats(ctx context.Context, tripID uuid.UUID) ([]repository.Seat, error)
	SetTripStatus(ctx context.Context, tripID uuid.UUID, from []string, to string, reason *string) error
	DriverBusy(ctx context.Context, driverID uuid.UUID) (bool, error)

	FreeSeats(ctx context.Context, tripID uuid.UUID, n int) ([]int, error)
	CreateBooking(ctx context.Context, n repository.NewBooking) (uuid.UUID, error)
	Booking(ctx context.Context, id uuid.UUID) (repository.Booking, error)
	BookingsByID(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]repository.Booking, error)
	BookingByKey(ctx context.Context, customerID uuid.UUID, key string) (repository.Booking, error)
	TripBookings(ctx context.Context, tripID uuid.UUID) ([]repository.Booking, error)
	CustomerBookings(ctx context.Context, customerID uuid.UUID, upcoming bool, after *repository.Cursor, limit int) ([]repository.Booking, error)
	SetBookingStatus(ctx context.Context, bookingID uuid.UUID, c repository.Change) error
	SetTripBookingsStatus(ctx context.Context, tripID uuid.UUID, c repository.Change) ([]uuid.UUID, error)
	ReleaseSeats(ctx context.Context, bookingIDs []uuid.UUID) error
	SetPayment(ctx context.Context, bookingID uuid.UUID, method, status string, paymentID *uuid.UUID) error
	BookingParties(ctx context.Context, bookingID uuid.UUID) (repository.Parties, error)
	CreateSOS(ctx context.Context, bookingID, raisedBy uuid.UUID, lat, lng *float64) (repository.SOS, error)

	AdminRepository
}

// Vehicles is what trips needs from the fleet module.
type Vehicles interface {
	TripVehicle(ctx context.Context, driverID, vehicleID uuid.UUID) (fleet.TripVehicle, error)
}

// People is what trips needs from the profile module.
type People interface {
	Card(ctx context.Context, userID uuid.UUID) (profile.Card, error)
}

// Phones is what trips needs from the identity module.
type Phones interface {
	Phone(ctx context.Context, userID uuid.UUID) (string, error)
}

// Payments is what trips needs from the Payments service (generated client).
type Payments interface {
	PayBookingFromWallet(context.Context, *connect.Request[pb.PayBookingFromWalletRequest]) (*connect.Response[pb.PayBookingFromWalletResponse], error)
	RecordCashPayment(context.Context, *connect.Request[pb.RecordCashPaymentRequest]) (*connect.Response[pb.RecordCashPaymentResponse], error)
	RefundBooking(context.Context, *connect.Request[pb.RefundBookingRequest]) (*connect.Response[pb.RefundBookingResponse], error)
	GetBookingRefunds(context.Context, *connect.Request[pb.GetBookingRefundsRequest]) (*connect.Response[pb.GetBookingRefundsResponse], error)
}

// Deps are the other modules and services trips uses.
type Deps struct {
	Vehicles Vehicles
	People   People
	Phones   Phones // returns ErrNoPhone when the account has no number any more
	Payments Payments
	Audit    audit.Recorder // staff actions
}

// Config holds the spec's limits.
type Config struct {
	Currency           string
	MaxSeatsPerBooking int           // 6
	BookingCutoff      time.Duration // bookable until 15 minutes before departure
	PostAtLeast        time.Duration // post at least 30 minutes ahead
	PostAtMost         time.Duration // and at most 60 days ahead
	StartWindow        time.Duration // boarding opens 60 minutes before departure
	NoShowAfter        time.Duration // a passenger may be marked no-show 10 minutes after departure
	MinPrice, MaxPrice int64         // Rs. 50 to Rs. 100,000 per seat
	SpeedKmh           float64       // to estimate arrival: 40 km/h
	ArrivalBuffer      time.Duration // plus 15 minutes
}

// DefaultConfig is the spec's limits.
func DefaultConfig() Config {
	return Config{
		Currency: "LKR", MaxSeatsPerBooking: 6, BookingCutoff: 15 * time.Minute, PostAtLeast: 30 * time.Minute,
		PostAtMost: 60 * 24 * time.Hour, StartWindow: 60 * time.Minute, NoShowAfter: 10 * time.Minute,
		MinPrice: 5000, MaxPrice: 10000000, SpeedKmh: 40, ArrivalBuffer: 15 * time.Minute,
	}
}

// Service is the trips module's business logic.
type Service struct {
	cfg     Config
	tx      db.Transactor
	repo    Repository
	deps    Deps
	ratings Ratings // set later (UseRatings): reviews depends on trips
	chats   Chats   // set later (UseChats): chat depends on trips
	now     func() time.Time
}

// New returns the service.
func New(cfg Config, tx db.Transactor, repo Repository, d Deps) *Service {
	return &Service{cfg: cfg, tx: tx, repo: repo, deps: d, now: time.Now}
}

// Public storage types the handler maps to the contract.
type (
	Trip     = repository.Trip
	Booking  = repository.Booking
	Seat     = repository.Seat
	Place    = repository.Place
	Endpoint = repository.Endpoint
)

// Booking statuses.
var (
	liveBooking    = []string{"HELD", "CONFIRMED", "DRIVER_EN_ROUTE", "DRIVER_ARRIVED", "ONBOARD"}
	contactBooking = []string{"CONFIRMED", "DRIVER_EN_ROUTE", "DRIVER_ARRIVED", "ONBOARD"} // phone numbers are shown
	cancellable    = []string{"CONFIRMED", "DRIVER_EN_ROUTE", "DRIVER_ARRIVED"}
)

func in(s string, set ...string) bool {
	for _, v := range set {
		if s == v {
			return true
		}
	}
	return false
}

// syncCard copies the person's card from the profile module, so search results and passenger
// lists show names and ratings without asking profile per row.
func (s *Service) syncCard(ctx context.Context, userID uuid.UUID) error {
	c, err := s.deps.People.Card(ctx, userID)
	if err != nil {
		return err
	}
	return s.repo.UpsertCard(ctx, repository.Card{
		UserID: userID, DisplayName: c.DisplayName, Verified: c.Verified,
		DriverRatingAvg: c.DriverRatingAvg, DriverRatingCount: c.DriverRatingCount,
		CustomerRatingAvg: c.CustomerRatingAvg, CustomerRatingCount: c.CustomerRatingCount,
		Version: s.now().UnixNano(),
	})
}

// newRef makes a short reference people can read out: "TR-7KQ2MXPA". No 0/O or 1/I/L.
func newRef(prefix string) string {
	const alphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	var sb strings.Builder
	sb.WriteString(prefix + "-")
	for _, c := range b {
		sb.WriteByte(alphabet[int(c)%len(alphabet)])
	}
	return sb.String()
}

// Initials returns up to two capital initials: "Nimal Perera" → "NP".
func Initials(name string) string {
	var out []rune
	for _, w := range strings.Fields(name) {
		if r := []rune(w)[0]; unicode.IsLetter(r) {
			out = append(out, unicode.ToUpper(r))
		}
		if len(out) == 2 {
			break
		}
	}
	return string(out)
}

// ShortName is how passengers appear to drivers: first name and initial, "Ishan F.".
func ShortName(name string) string {
	words := strings.Fields(name)
	switch len(words) {
	case 0:
		return "Passenger"
	case 1:
		return words[0]
	}
	return words[0] + " " + string([]rune(words[1])[0]) + "."
}

// RouteLabel is how a trip appears in earnings and receipts: "Colombo → Kandy".
func RouteLabel(t Trip) string { return t.Origin.Label + " → " + t.Destination.Label }

// Distance is the great-circle distance between two points in kilometres.
func Distance(a, b Endpoint) float64 {
	const earthKm = 6371.0
	lat1, lat2 := a.Lat*math.Pi/180, b.Lat*math.Pi/180
	dLat, dLng := lat2-lat1, (b.Lng-a.Lng)*math.Pi/180
	h := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(lat1)*math.Cos(lat2)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * earthKm * math.Asin(math.Sqrt(h))
}

// Page sizes.
const (
	defaultLimit = 20
	maxLimit     = 50
)

func pageSize(limit int) int {
	if limit <= 0 {
		return defaultLimit
	}
	return min(limit, maxLimit)
}

var badCursor = problem.Validation(problem.FieldError{Field: "cursor", Code: "format", Message: "Start again from the first page."})

func encodeCursor(at time.Time, id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(at.UnixNano(), 10) + "|" + id.String()))
}

func decodeCursor(s string) (*repository.Cursor, error) {
	if s == "" {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	at, id, ok := strings.Cut(string(raw), "|")
	if err != nil || !ok {
		return nil, badCursor
	}
	nanos, err := strconv.ParseInt(at, 10, 64)
	u, uerr := uuid.Parse(id)
	if err != nil || uerr != nil {
		return nil, badCursor
	}
	return &repository.Cursor{At: time.Unix(0, nanos), ID: u}, nil
}

// Places finds places by name for From / To autocomplete.
func (s *Service) Places(ctx context.Context, query string, limit int) ([]Place, error) {
	query = strings.TrimSpace(query)
	if n := len([]rune(query)); n < 2 || n > 60 {
		return nil, problem.Validation(problem.FieldError{Field: "query", Code: "length", Message: "Type at least 2 letters."})
	}
	if limit <= 0 || limit > 20 {
		limit = 10
	}
	return s.repo.SearchPlaces(ctx, query, limit)
}
