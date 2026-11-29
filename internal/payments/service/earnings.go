package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/payments/internal/repository"
	"github.com/icarri/icarri-backend/internal/platform/lktime"
	"github.com/icarri/icarri-backend/internal/platform/problem"
)

// Earnings is a driver's week (Monday to Sunday, Asia/Colombo).
type Earnings struct {
	Week               string // 2026-W36
	Start, End         time.Time
	Gross              Money
	RateBps            int
	Commission         Money
	Net                Money
	RideCount          int
	ParcelCount        int
	CashCommissionOwed Money
	Available          Money
	NextPayout         time.Time
	Items              []Earning
}

// ParseWeek reads an ISO week such as 2026-W36 and returns its Monday (a date, midnight UTC).
func ParseWeek(s string) (time.Time, error) {
	var year, w int
	if n, err := fmt.Sscanf(s, "%4d-W%2d", &year, &w); err != nil || n != 2 || len(s) != 8 {
		return time.Time{}, errors.New("not an ISO week")
	}
	// Week 1 is the week with 4 January in it.
	jan4 := time.Date(year, time.January, 4, 0, 0, 0, 0, time.UTC)
	monday := jan4.AddDate(0, 0, -((int(jan4.Weekday())+6)%7)+(w-1)*7)
	if y, wk := monday.ISOWeek(); y != year || wk != w {
		return time.Time{}, errors.New("no such week")
	}
	return monday, nil
}

// Earnings returns the driver's earnings for the ISO week ("" for this week): totals after
// commission (PAY-05, PAY-06), the commission owed on cash rides, what can be paid out now, and
// the week's rides.
func (s *Service) Earnings(ctx context.Context, driverID uuid.UUID, isoWeek string) (Earnings, error) {
	now := s.now()
	start, _ := week(now)
	if isoWeek != "" {
		var err error
		if start, err = ParseWeek(isoWeek); err != nil {
			return Earnings{}, problem.Validation(problem.FieldError{Field: "week", Code: "format", Message: "Use an ISO week such as 2026-W36."})
		}
	}
	from := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, lktime.Zone)
	to := from.AddDate(0, 0, 7)
	items, err := s.repo.Earnings(ctx, driverID, from, to)
	if err != nil {
		return Earnings{}, err
	}
	y, w := start.ISOWeek()
	e := Earnings{Week: fmt.Sprintf("%04d-W%02d", y, w), Start: start, End: start.AddDate(0, 0, 6), Items: items}
	var gross, commission, net int64
	for _, it := range items {
		gross, commission, net = gross+it.Gross, commission+it.Commission, net+it.Net
		if it.ServiceType == "PARCEL" {
			e.ParcelCount++
		} else {
			e.RideCount++
		}
	}
	e.Gross, e.Commission, e.Net = s.money(gross), s.money(commission), s.money(net)

	at := now
	if to.Before(now) {
		at = to.Add(-time.Second) // a past week shows the rate it ended with
	}
	if rule, err := s.repo.CommissionRule(ctx, "SEAT_BOOKING", "", at); err == nil {
		e.RateBps = rule.Bps
	} else if !errors.Is(err, repository.ErrNotFound) {
		return Earnings{}, err
	}

	owed, available, err := s.available(ctx, driverID)
	if err != nil {
		return Earnings{}, err
	}
	e.CashCommissionOwed, e.Available = s.money(owed), s.money(available)
	today := lktime.Today(now)
	e.NextPayout = today.AddDate(0, 0, 7-(int(today.Weekday())+6)%7)
	return e, nil
}

// available is what the driver could be paid now: earnings minus the commission they owe on cash
// rides minus payouts already requested, never below zero. It also returns the commission owed.
func (s *Service) available(ctx context.Context, driverID uuid.UUID) (owed, available int64, err error) {
	balance := func(accountType string) (int64, error) {
		acc, err := s.repo.UserAccount(ctx, accountType, driverID, s.cfg.Currency)
		if errors.Is(err, repository.ErrNotFound) {
			return 0, nil
		}
		return acc.Balance, err
	}
	earned, err := balance(repository.DriverEarnings)
	if err != nil {
		return 0, 0, err
	}
	if owed, err = balance(repository.CashReceivable); err != nil {
		return 0, 0, err
	}
	pending, err := s.repo.PayoutsInProgress(ctx, driverID)
	if err != nil {
		return 0, 0, err
	}
	return owed, max(0, earned-owed-pending), nil
}
