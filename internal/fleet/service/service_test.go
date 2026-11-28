package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/fleet/service"
	"github.com/icarri/icarri-backend/internal/fleet/service/servicetest"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/ratelimit"
	"github.com/icarri/icarri-backend/internal/platform/uploads"
	"github.com/icarri/icarri-backend/internal/platform/uploads/uploadstest"
)

type fixture struct {
	svc     *service.Service
	repo    *servicetest.Repository
	uploads *uploads.Service
	objects *uploadstest.Objects
}

func setup() fixture {
	repo := servicetest.NewRepository()
	objects := uploadstest.NewObjects()
	up := uploads.New(objects, uploads.NewMemoryTickets(), ratelimit.NewMemory())
	return fixture{svc: service.New(db.NoTx{}, repo, up), repo: repo, uploads: up, objects: objects}
}

// upload sends a file as the app would and returns its upload id.
func (f fixture) upload(t *testing.T, user uuid.UUID) uuid.UUID {
	t.Helper()
	up, err := f.uploads.Issue(context.Background(), user, uploads.PurposeVehicleDocument, "image/jpeg", int64(len(uploadstest.JPEG)))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.objects.PutURL(up.URL, uploadstest.JPEG); err != nil {
		t.Fatal(err)
	}
	return up.ID
}

func van(capacity int, plate string) service.NewVehicle {
	return service.NewVehicle{TypeCode: "VAN", Make: "Toyota", Model: "HiAce", PlateNo: plate, Capacity: capacity}
}

func wantProblem(t *testing.T, err error, status int, code string) *problem.Problem {
	t.Helper()
	p, ok := problem.As(err)
	if !ok || p.Status != status || p.Code != code {
		t.Fatalf("want %d %s, got %v", status, code, err)
	}
	return p
}

// ONB-05: a van gets a seat layout for its capacity; more than the type allows is refused.
func TestONB05_VanGetsSeatLayout(t *testing.T) {
	f := setup()
	driver := uuid.New()
	v, err := f.svc.CreateVehicle(context.Background(), driver, van(15, "WP CAB-1234"))
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != "DRAFT" || !v.IsOwner || v.Layout == nil || v.Layout.Seats != 15 || v.Layout.Cols != 3 || v.Layout.Rows != 6 {
		t.Fatalf("vehicle: %+v layout %+v", v.Vehicle, v.Layout)
	}

	_, err = f.svc.CreateVehicle(context.Background(), driver, van(90, "WP CAB-9999"))
	p := wantProblem(t, err, 422, problem.CodeValidationFailed)
	if p.Errors[0].Field != "passenger_capacity" {
		t.Fatalf("errors: %+v", p.Errors)
	}

	car, err := f.svc.CreateVehicle(context.Background(), driver, service.NewVehicle{TypeCode: "CAR", Make: "Toyota", Model: "Axio", PlateNo: "WP CAR-5521", Capacity: 4})
	if err != nil || car.Layout != nil {
		t.Fatalf("a car has no seat map: %+v %v", car.Layout, err)
	}
}

func TestSeatTemplatesAreReused(t *testing.T) {
	f := setup()
	tmpl := f.repo.AddTemplate(service.DefaultLayout("VAN", "Toyota HiAce", 15))
	if _, err := f.svc.CreateVehicle(context.Background(), uuid.New(), van(15, "WP CAB-1234")); err != nil {
		t.Fatal(err)
	}
	if len(f.repo.Layouts) != 1 || !f.repo.Templates[tmpl] {
		t.Fatalf("want the template reused, have %d layouts", len(f.repo.Layouts))
	}
}

func TestDefaultLayout(t *testing.T) {
	for _, c := range []struct {
		typ              string
		seats            int
		rows, cols       int
		lastRow, lastCol int
	}{
		{"VAN", 15, 6, 3, 6, 1}, // like the seeded HiAce template
		{"VAN", 14, 5, 3, 5, 3},
		{"VAN", 2, 1, 3, 1, 2},
		{"BUS", 44, 12, 4, 12, 4}, // like the seeded coach template
		{"BUS", 45, 13, 4, 13, 1},
	} {
		l := service.DefaultLayout(c.typ, "Test", c.seats)
		last := l.Seats[len(l.Seats)-1]
		bookable, cells := 0, map[[2]int]bool{}
		for _, s := range l.Seats {
			if s.Bookable {
				bookable++
			}
			if cells[[2]int{s.Row, s.Col}] {
				t.Fatalf("%s %d: two seats in row %d col %d", c.typ, c.seats, s.Row, s.Col)
			}
			cells[[2]int{s.Row, s.Col}] = true
		}
		if l.Rows != c.rows || l.Cols != c.cols || last.Row != c.lastRow || last.Col != c.lastCol || bookable != c.seats || l.TotalSeats != c.seats {
			t.Errorf("%s %d: rows %d cols %d last %d/%d bookable %d", c.typ, c.seats, l.Rows, l.Cols, last.Row, last.Col, bookable)
		}
		if d := l.Seats[0]; d.No != 0 || d.Kind != "DRIVER" || d.Bookable || d.Row != 1 || d.Col != c.cols {
			t.Errorf("%s %d: driver seat %+v", c.typ, c.seats, d)
		}
	}
}

// ONB-06: one plate, one active vehicle, however it is typed.
func TestONB06_PlateIsUnique(t *testing.T) {
	f := setup()
	if _, err := f.svc.CreateVehicle(context.Background(), uuid.New(), van(15, "WP CAB-1234")); err != nil {
		t.Fatal(err)
	}
	_, err := f.svc.CreateVehicle(context.Background(), uuid.New(), van(14, "wp cab 1234"))
	wantProblem(t, err, 409, problem.CodeConflict)
}

func TestNormalizePlate(t *testing.T) {
	for in, want := range map[string]string{"WP CAB-1234": "WPCAB1234", "wp cab 1234": "WPCAB1234", "65-1234": "651234"} {
		if got := service.NormalizePlate(in); got != want {
			t.Errorf("NormalizePlate(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestVehicleValidation(t *testing.T) {
	f := setup()
	year := 1900
	_, err := f.svc.CreateVehicle(context.Background(), uuid.New(), service.NewVehicle{TypeCode: "VAN", Make: " ", Model: "HiAce", PlateNo: "A-1", Capacity: 15, ModelYear: &year})
	p := wantProblem(t, err, 422, problem.CodeValidationFailed)
	fields := map[string]bool{}
	for _, e := range p.Errors {
		fields[e.Field] = true
	}
	if !fields["make"] || !fields["plate_no"] || !fields["model_year"] {
		t.Fatalf("errors: %+v", p.Errors)
	}
}

func TestDocumentsAndSubmit(t *testing.T) {
	f := setup()
	ctx := context.Background()
	owner := uuid.New()
	v, _ := f.svc.CreateVehicle(ctx, owner, van(15, "WP CAB-1234"))

	// Nothing uploaded yet: submit lists every missing document.
	_, err := f.svc.Submit(ctx, owner, v.ID)
	p := wantProblem(t, err, 409, problem.CodeOnboardingIncomplete)
	if len(p.Errors) != 3 {
		t.Fatalf("missing: %+v", p.Errors)
	}

	// Revenue licence and insurance need a future expiry date.
	_, err = f.svc.AddDocument(ctx, owner, v.ID, service.NewDocument{Type: "INSURANCE", UploadIDs: []uuid.UUID{f.upload(t, owner)}, Number: "INS-778812"})
	wantProblem(t, err, 422, problem.CodeValidationFailed)
	past := time.Now().AddDate(0, 0, -1)
	_, err = f.svc.AddDocument(ctx, owner, v.ID, service.NewDocument{Type: "INSURANCE", UploadIDs: []uuid.UUID{f.upload(t, owner)}, Number: "INS-778812", ExpiresOn: &past})
	wantProblem(t, err, 422, problem.CodeValidationFailed)

	next := time.Now().AddDate(1, 0, 0)
	for _, typ := range service.RequiredDocuments {
		in := service.NewDocument{Type: typ, UploadIDs: []uuid.UUID{f.upload(t, owner), f.upload(t, owner)}, Number: "cab 1234 reg"}
		if typ != "VEHICLE_REGISTRATION" {
			in.ExpiresOn = &next
		}
		d, err := f.svc.AddDocument(ctx, owner, v.ID, in)
		if err != nil || d.Status != "PENDING" || *d.NumberHint != "••••4REG" {
			t.Fatalf("%s: %+v %v", typ, d, err)
		}
	}
	if len(f.repo.Files) != 6 || f.repo.Files[0].Kind != "DOCUMENT_FRONT" || f.repo.Files[1].Kind != "DOCUMENT_BACK" || len(f.repo.Files[0].SHA256) != 32 {
		t.Fatalf("files: %+v", f.repo.Files)
	}

	got, err := f.svc.Submit(ctx, owner, v.ID)
	if err != nil || got.Status != "PENDING_REVIEW" || len(got.Documents) != 3 {
		t.Fatalf("submit: %+v %v", got.Vehicle, err)
	}
	// Submitting again changes nothing.
	if again, err := f.svc.Submit(ctx, owner, v.ID); err != nil || again.Status != "PENDING_REVIEW" {
		t.Fatalf("resubmit: %v", err)
	}
}

func TestNewDocumentSupersedesTheOldOne(t *testing.T) {
	f := setup()
	ctx := context.Background()
	owner := uuid.New()
	v, _ := f.svc.CreateVehicle(ctx, owner, van(15, "WP CAB-1234"))
	reg := func() {
		if _, err := f.svc.AddDocument(ctx, owner, v.ID, service.NewDocument{Type: "VEHICLE_REGISTRATION", UploadIDs: []uuid.UUID{f.upload(t, owner)}, Number: "REG-1"}); err != nil {
			t.Fatal(err)
		}
	}
	reg()
	reg()
	got, _ := f.svc.Vehicle(ctx, owner, v.ID)
	if len(got.Documents) != 1 {
		t.Fatalf("want only the newest document, got %+v", got.Documents)
	}
}

// ONB-09 for vehicle documents: someone else's upload is not found.
func TestUploadsOfOthersAreNotFound(t *testing.T) {
	f := setup()
	ctx := context.Background()
	owner := uuid.New()
	v, _ := f.svc.CreateVehicle(ctx, owner, van(15, "WP CAB-1234"))
	_, err := f.svc.AddDocument(ctx, owner, v.ID, service.NewDocument{Type: "VEHICLE_REGISTRATION", UploadIDs: []uuid.UUID{f.upload(t, uuid.New())}, Number: "REG-1"})
	wantProblem(t, err, 404, problem.CodeNotFound)
}

func TestOtherDriversCannotSeeTheVehicle(t *testing.T) {
	f := setup()
	ctx := context.Background()
	v, _ := f.svc.CreateVehicle(ctx, uuid.New(), van(15, "WP CAB-1234"))
	stranger := uuid.New()
	_, err := f.svc.Vehicle(ctx, stranger, v.ID)
	wantProblem(t, err, 404, problem.CodeNotFound)
	_, err = f.svc.Submit(ctx, stranger, v.ID)
	wantProblem(t, err, 404, problem.CodeNotFound)
	if vs, err := f.svc.Vehicles(ctx, stranger); err != nil || len(vs) != 0 {
		t.Fatalf("list: %v %v", vs, err)
	}
}

func TestOnboardingItemPicksTheBestVehicle(t *testing.T) {
	f := setup()
	ctx := context.Background()
	driver := uuid.New()
	if item, _ := f.svc.OnboardingItem(ctx, driver); item.Status != "" || item.VehicleID != nil {
		t.Fatalf("no vehicle: %+v", item)
	}
	a, _ := f.svc.CreateVehicle(ctx, driver, van(15, "WP CAB-1234"))
	f.repo.Reject(a.ID, "Plate photo is blurred")
	if item, _ := f.svc.OnboardingItem(ctx, driver); item.Status != "REJECTED" || *item.Reason != "Plate photo is blurred" {
		t.Fatalf("rejected: %+v", item)
	}
	b, _ := f.svc.CreateVehicle(ctx, driver, van(14, "WP CAB-5678"))
	_ = f.repo.SetStatus(ctx, b.ID, "DRAFT", "PENDING_REVIEW")
	if item, _ := f.svc.OnboardingItem(ctx, driver); item.Status != "PENDING_REVIEW" || *item.VehicleID != b.ID {
		t.Fatalf("pending: %+v", item)
	}
}
