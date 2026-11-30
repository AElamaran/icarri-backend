// Package service holds the activity module's logic (spec HOME): Home for each mode in one call,
// put together from the other modules, and the Recent Activity list. Home never fails because one
// part does: a wallet or earnings the Payments service can't give is left out and named in
// degraded (HOME-07).
package service

import (
	"context"
	"encoding/base64"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/activity/internal/repository"
	"github.com/icarri/icarri-backend/internal/dispatch"
	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/lktime"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	pb "github.com/icarri/icarri-backend/internal/platform/rpc/paymentsv1"
	"github.com/icarri/icarri-backend/internal/trips"
)

// Repository is the storage the service needs.
type Repository interface {
	Items(ctx context.Context, userID uuid.UUID, after *repository.Cursor, limit int) ([]repository.Item, error)
	AddItem(ctx context.Context, userID, sourceEventID uuid.UUID, it repository.Item) error
	Anonymise(ctx context.Context, userID uuid.UUID) error
}

// Profiles is what Home needs from the profile module.
type Profiles interface {
	Me(ctx context.Context, userID uuid.UUID) (api.Me, error)
}

// Trips is what Home needs from the trips module.
type Trips interface {
	ActiveBooking(ctx context.Context, customerID uuid.UUID) (*api.BookingCard, error)
	NextTrip(ctx context.Context, driverID uuid.UUID) (*api.DriverTripSummary, error)
	BookingFacts(ctx context.Context, bookingID uuid.UUID) (trips.BookingFacts, error)
	TripFacts(ctx context.Context, tripID uuid.UUID) (trips.TripFacts, error)
}

// Dispatch is what Home needs from the dispatch module.
type Dispatch interface {
	ActiveRequest(ctx context.Context, customerID uuid.UUID) (*api.CustomerRideRequest, error)
	DriverState(ctx context.Context, driverID uuid.UUID) (online bool, pendingOffers int, err error)
	RequestFacts(ctx context.Context, id uuid.UUID) (dispatch.RequestFacts, error)
}

// Payments is what Home needs from the Payments service (generated client).
type Payments interface {
	GetWallet(context.Context, *connect.Request[pb.GetWalletRequest]) (*connect.Response[pb.GetWalletResponse], error)
	GetEarnings(context.Context, *connect.Request[pb.GetEarningsRequest]) (*connect.Response[pb.GetEarningsResponse], error)
}

// Deps are the other modules and services Home is made from.
type Deps struct {
	Profiles Profiles
	Trips    Trips
	Dispatch Dispatch
	Payments Payments
	Log      *slog.Logger
}

// Service is the activity module's logic.
type Service struct {
	repo Repository
	deps Deps
	now  func() time.Time
}

// New returns the service.
func New(repo Repository, d Deps) *Service { return &Service{repo: repo, deps: d, now: time.Now} }

// greeting is the first name of the display name: "Ishan Fernando" → "Ishan".
func greeting(me api.Me) string {
	if w := strings.Fields(me.DisplayName); len(w) > 0 {
		return w[0]
	}
	return me.DisplayName
}

// wallet asks Payments for the balance; on failure Home goes on without it.
func (s *Service) wallet(ctx context.Context, userID uuid.UUID) *api.Money {
	res, err := s.deps.Payments.GetWallet(ctx, connect.NewRequest(&pb.GetWalletRequest{UserId: userID.String()}))
	if err != nil {
		s.deps.Log.WarnContext(ctx, "home: wallet unavailable", "error", err)
		return nil
	}
	return &api.Money{AmountCents: res.Msg.Balance.GetAmountCents(), Currency: res.Msg.Balance.GetCurrency()}
}

// CustomerHome is Home in customer mode (HOME-01, HOME-02).
func (s *Service) CustomerHome(ctx context.Context, userID uuid.UUID) (api.CustomerHome, error) {
	me, err := s.deps.Profiles.Me(ctx, userID)
	if err != nil {
		return api.CustomerHome{}, err
	}
	out := api.CustomerHome{GreetingName: greeting(me), Degraded: []api.CustomerHomeDegraded{}}
	if out.ActiveBooking, err = s.deps.Trips.ActiveBooking(ctx, userID); err != nil {
		return api.CustomerHome{}, err
	}
	if out.ActiveRideRequest, err = s.deps.Dispatch.ActiveRequest(ctx, userID); err != nil {
		return api.CustomerHome{}, err
	}
	if out.RecentActivity, _, err = s.Activity(ctx, userID, 5, ""); err != nil {
		return api.CustomerHome{}, err
	}
	if out.Wallet = s.wallet(ctx, userID); out.Wallet == nil {
		out.Degraded = append(out.Degraded, "wallet")
	}
	return out, nil
}

// DriverHome is Home in driver mode; it works before approval and shows driver_status (HOME-03
// to HOME-05).
func (s *Service) DriverHome(ctx context.Context, userID uuid.UUID) (api.DriverHome, error) {
	me, err := s.deps.Profiles.Me(ctx, userID)
	if err != nil {
		return api.DriverHome{}, err
	}
	if me.Modes.Driver == nil {
		return api.DriverHome{}, problem.Forbidden()
	}
	out := api.DriverHome{GreetingName: greeting(me), DriverStatus: api.DriverHomeDriverStatus(me.Modes.Driver.Status), Degraded: []api.DriverHomeDegraded{}}
	if out.Online, out.PendingOfferCount, err = s.deps.Dispatch.DriverState(ctx, userID); err != nil {
		return api.DriverHome{}, err
	}
	if out.NextTrip, err = s.deps.Trips.NextTrip(ctx, userID); err != nil {
		return api.DriverHome{}, err
	}
	if out.RecentActivity, _, err = s.Activity(ctx, userID, 5, ""); err != nil {
		return api.DriverHome{}, err
	}
	if out.Wallet = s.wallet(ctx, userID); out.Wallet == nil {
		out.Degraded = append(out.Degraded, "wallet")
	}
	res, err := s.deps.Payments.GetEarnings(ctx, connect.NewRequest(&pb.GetEarningsRequest{DriverUserId: userID.String()}))
	if err != nil {
		s.deps.Log.WarnContext(ctx, "home: earnings unavailable", "error", err)
		out.Degraded = append(out.Degraded, "earnings")
		return out, nil
	}
	e := res.Msg
	week := api.EarningsSummary{Gross: money(e.Gross), Net: money(e.Net), TripCount: int(e.RideCount + e.ParcelCount)}
	today := api.EarningsSummary{Gross: api.Money{Currency: e.Gross.GetCurrency()}, Net: api.Money{Currency: e.Net.GetCurrency()}}
	day := lktime.Today(s.now())
	for _, it := range e.Items {
		if lktime.Today(it.EarnedAt.AsTime()).Equal(day) {
			today.Gross.AmountCents += it.Gross.GetAmountCents()
			today.Net.AmountCents += it.Net.GetAmountCents()
			today.TripCount++
		}
	}
	out.Today, out.ThisWeek = &today, &week
	return out, nil
}

func money(m *pb.Money) api.Money {
	return api.Money{AmountCents: m.GetAmountCents(), Currency: m.GetCurrency()}
}

var badCursor = problem.Validation(problem.FieldError{Field: "cursor", Code: "format", Message: "Start again from the first page."})

// Activity pages through the user's Recent Activity, newest first (HOME-06).
func (s *Service) Activity(ctx context.Context, userID uuid.UUID, limit int, cursor string) ([]api.ActivityItem, string, error) {
	if limit <= 0 {
		limit = 20
	}
	limit = min(limit, 100)
	var after *repository.Cursor
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		at, id, ok := strings.Cut(string(raw), "|")
		nanos, nerr := strconv.ParseInt(at, 10, 64)
		u, uerr := uuid.Parse(id)
		if err != nil || !ok || nerr != nil || uerr != nil {
			return nil, "", badCursor
		}
		after = &repository.Cursor{At: time.Unix(0, nanos), ID: u}
	}
	items, err := s.repo.Items(ctx, userID, after, limit+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(items) > limit {
		items = items[:limit]
		last := items[limit-1]
		next = base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(last.OccurredAt.UnixNano(), 10) + "|" + last.ID.String()))
	}
	out := make([]api.ActivityItem, len(items))
	for i, it := range items {
		params := it.TitleParams
		if params == nil {
			params = map[string]string{}
		}
		out[i] = api.ActivityItem{Id: it.ID, Type: it.Type, TitleKey: it.TitleKey, TitleParams: params, OccurredAt: it.OccurredAt.UTC()}
		out[i].Subject.Id, out[i].Subject.Type = it.SubjectID, api.ActivityItemSubjectType(it.SubjectType)
		if it.Action != nil {
			a := api.ActivityItemAction(*it.Action)
			out[i].Action = &a
		}
	}
	return out, next, nil
}
