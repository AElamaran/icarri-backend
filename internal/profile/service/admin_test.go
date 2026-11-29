package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/audit"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/platform/uploads/uploadstest"
	"github.com/icarri/icarri-backend/internal/profile/internal/repository"
	"github.com/icarri/icarri-backend/internal/profile/service/servicetest"
)

type fakeStaffAccounts struct{}

func (fakeStaffAccounts) Accounts(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]AccountView, error) {
	out := map[uuid.UUID]AccountView{}
	for _, id := range ids {
		out[id] = AccountView{Status: "ACTIVE", PhoneHint: "•••• 4567"}
	}
	return out, nil
}
func (fakeStaffAccounts) Suspend(context.Context, uuid.UUID, string) error { return nil }
func (fakeStaffAccounts) Reactivate(context.Context, uuid.UUID) error      { return nil }
func (fakeStaffAccounts) UserByPhone(context.Context, string) (uuid.UUID, bool, error) {
	return uuid.Nil, false, nil
}

// fakeFleet holds one vehicle file, as the fleet module would.
type fakeFleet struct{ file uuid.UUID }

func (fakeFleet) OwnerVehicles(context.Context, uuid.UUID) ([]api.AdminVehicle, error) {
	return nil, nil
}
func (f fakeFleet) FileKey(_ context.Context, id uuid.UUID) (string, error) {
	if id == f.file {
		return "uploads/vehicle/front", nil
	}
	return "", ErrNoFile
}

// TestApproveDriverNeedsDocumentsInDate checks ADM-04 and ADM-05 at the service: the NIC and the
// licence must be approved and expire after today.
func TestApproveDriverNeedsDocumentsInDate(t *testing.T) {
	yesterday, nextYear := time.Now().AddDate(0, 0, -1), time.Now().AddDate(1, 0, 0)
	tests := []struct {
		name    string
		licence *time.Time // expiry of an approved licence; nil: no licence
		missing []string
	}{
		{"no licence", nil, []string{"DRIVING_LICENCE"}},
		{"expired licence", &yesterday, []string{"DRIVING_LICENCE"}},
		{"both in date", &nextYear, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo := servicetest.NewRepository()
			rec := &audit.Memory{}
			admin := NewAdmin(db.NoTx{}, repo, AdminDeps{Accounts: fakeStaffAccounts{}, Fleet: fakeFleet{}, Downloads: uploadstest.NewObjects(), Audit: rec})
			driver, staff := uuid.New(), uuid.New()
			ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{UserID: staff, Roles: []string{"ADMIN"}})
			_ = repo.CreateProfile(ctx, driver, repository.Names{FullName: "Kasun Perera"})
			_ = repo.CreateDriver(ctx, driver, "INDIVIDUAL", nil)
			add := func(docType string, expires *time.Time) {
				d, err := repo.AddDriverDocument(ctx, repository.NewDriverDocument{DriverID: driver, Type: docType, NumberBidx: []byte(docType), ExpiresOn: expires})
				if err != nil {
					t.Fatal(err)
				}
				repo.SetDocumentStatus(d.ID, "APPROVED", nil)
			}
			add("NIC", nil)
			if tc.licence != nil {
				add("DRIVING_LICENCE", tc.licence)
			}
			_ = repo.SetDriverStatus(ctx, driver, "ONBOARDING", "PENDING_REVIEW")

			d, err := admin.ApproveDriver(ctx, driver)
			if tc.missing == nil {
				if err != nil || d.Status != "APPROVED" || d.PhoneHint == "" {
					t.Fatalf("approve: %+v %v", d, err)
				}
				if e := rec.Find("driver.approve"); len(e) != 1 || e[0].ActorID != staff.String() {
					t.Fatalf("audit: %+v", e)
				}
				return
			}
			p, ok := problem.As(err)
			if !ok || p.Code != problem.CodeDocumentsNotApproved || len(p.Errors) != len(tc.missing) || p.Errors[0].Field != tc.missing[0] {
				t.Fatalf("want documents_not_approved for %v, got %v", tc.missing, err)
			}
			if len(rec.Entries) != 0 {
				t.Fatalf("a refused approval is not audited: %+v", rec.Entries)
			}
		})
	}
}

// TestDownloadFindsVehicleFiles checks that a download link covers driver and vehicle files,
// is audited, and that an unknown file is 404.
func TestDownloadFindsVehicleFiles(t *testing.T) {
	vehicleFile := uuid.New()
	rec := &audit.Memory{}
	admin := NewAdmin(db.NoTx{}, servicetest.NewRepository(), AdminDeps{Accounts: fakeStaffAccounts{}, Fleet: fakeFleet{file: vehicleFile},
		Downloads: uploadstest.NewObjects(), Audit: rec})
	ctx := reqctx.WithPrincipal(context.Background(), reqctx.Principal{UserID: uuid.New()})

	url, expires, err := admin.Download(ctx, vehicleFile)
	if err != nil || url == "" || time.Until(expires) <= 0 || time.Until(expires) > 5*time.Minute {
		t.Fatalf("vehicle file: %q %v %v", url, expires, err)
	}
	if e := rec.Find("kyc.file.download"); len(e) != 1 || e[0].TargetID != vehicleFile.String() {
		t.Fatalf("audit: %+v", e)
	}
	if _, _, err := admin.Download(ctx, uuid.New()); err == nil {
		t.Fatal("unknown file: want 404")
	} else if p, ok := problem.As(err); !ok || p.Status != 404 {
		t.Fatalf("unknown file: %v", err)
	}
}
