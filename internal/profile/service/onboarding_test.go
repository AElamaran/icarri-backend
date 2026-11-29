package service

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/icarri/icarri-backend/internal/fleet"
	"github.com/icarri/icarri-backend/internal/platform/db"
	"github.com/icarri/icarri-backend/internal/platform/pii"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/ratelimit"
	"github.com/icarri/icarri-backend/internal/platform/uploads"
	"github.com/icarri/icarri-backend/internal/platform/uploads/uploadstest"
	"github.com/icarri/icarri-backend/internal/profile/service/servicetest"
)

// fakeVehicles stands in for the fleet module.
type fakeVehicles struct{ item fleet.OnboardingItem }

func (f *fakeVehicles) OnboardingItem(context.Context, uuid.UUID) (fleet.OnboardingItem, error) {
	return f.item, nil
}

type onboardingFixture struct {
	svc      *Onboarding
	repo     *servicetest.Repository
	vehicles *fakeVehicles
	uploads  *uploads.Service
	objects  *uploadstest.Objects
	cipher   *pii.Cipher
}

func newOnboarding(t *testing.T) (*onboardingFixture, uuid.UUID) {
	t.Helper()
	cipher, err := pii.New(map[string][]byte{"k1": bytes.Repeat([]byte{1}, 32)}, "k1", bytes.Repeat([]byte{2}, 32))
	if err != nil {
		t.Fatal(err)
	}
	repo := servicetest.NewRepository()
	objects := uploadstest.NewObjects()
	up := uploads.New(objects, uploads.NewMemoryTickets(), ratelimit.NewMemory())
	vehicles := &fakeVehicles{}
	driver := uuid.New()
	_ = repo.CreateDriver(context.Background(), driver, "INDIVIDUAL", nil)
	return &onboardingFixture{svc: NewOnboarding(db.NoTx{}, repo, cipher, up, vehicles), repo: repo, vehicles: vehicles,
		uploads: up, objects: objects, cipher: cipher}, driver
}

func (f *onboardingFixture) upload(t *testing.T, user uuid.UUID) uuid.UUID {
	t.Helper()
	up, err := f.uploads.Issue(context.Background(), user, uploads.PurposeDriverDocument, "application/pdf", int64(len(uploadstest.PDF)))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.objects.PutURL(up.URL, uploadstest.PDF); err != nil {
		t.Fatal(err)
	}
	return up.ID
}

func (f *onboardingFixture) addAll(t *testing.T, driver uuid.UUID) (nic, licence DriverDocument) {
	t.Helper()
	ctx := context.Background()
	expiry := time.Now().AddDate(2, 0, 0)
	nic, err := f.svc.AddDocument(ctx, driver, NewDocument{Type: ItemNIC, Number: "901234567v", UploadIDs: []uuid.UUID{f.upload(t, driver)}})
	if err != nil {
		t.Fatal(err)
	}
	licence, err = f.svc.AddDocument(ctx, driver, NewDocument{Type: ItemLicence, Number: "B-123 4567", ExpiresOn: &expiry, UploadIDs: []uuid.UUID{f.upload(t, driver)}})
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	f.vehicles.item = fleet.OnboardingItem{VehicleID: &id, Status: "PENDING_REVIEW"}
	return nic, licence
}

func items(c Checklist) map[string]ChecklistItem {
	out := map[string]ChecklistItem{}
	for _, i := range c.Items {
		out[i.Key] = i
	}
	return out
}

func TestONB01_NewDriverHasEverythingMissing(t *testing.T) {
	f, driver := newOnboarding(t)
	c, err := f.svc.Status(context.Background(), driver)
	if err != nil || c.DriverStatus != "ONBOARDING" || c.CanSubmit || len(c.Items) != 3 {
		t.Fatalf("%+v %v", c, err)
	}
	for _, i := range c.Items {
		if i.State != StateMissing || i.ReferenceID != nil {
			t.Errorf("%s: %+v", i.Key, i)
		}
	}
}

// ONB-03: the number is encrypted, indexed on its normal form, and shown only as a hint.
func TestONB03_DocumentNumberIsProtected(t *testing.T) {
	f, driver := newOnboarding(t)
	nic, _ := f.addAll(t, driver)
	if nic.Status != "PENDING" || nic.NumberHint != "••••567V" {
		t.Fatalf("nic: %+v", nic)
	}
	taken, _ := f.repo.DocumentNumberTaken(context.Background(), uuid.New(), ItemNIC, f.cipher.BlindIndex(pii.DomainDocument, "901234567V"))
	if !taken {
		t.Fatal("the blind index must be computed on the normalised number")
	}
	if len(f.repo.Files) != 2 || f.repo.Files[0].Side != "SINGLE" || f.repo.Files[0].ContentType != "application/pdf" {
		t.Fatalf("files: %+v", f.repo.Files)
	}
	c, _ := f.svc.Status(context.Background(), driver)
	if items(c)[ItemNIC].State != StatePending || *items(c)[ItemNIC].ReferenceID != nic.ID {
		t.Fatalf("checklist: %+v", c)
	}
}

// ONB-04: one NIC number per account.
func TestONB04_NumberOfAnotherAccount(t *testing.T) {
	f, driver := newOnboarding(t)
	f.addAll(t, driver)
	other := uuid.New()
	_ = f.repo.CreateDriver(context.Background(), other, "INDIVIDUAL", nil)
	upload := f.upload(t, other)
	_, err := f.svc.AddDocument(context.Background(), other, NewDocument{Type: ItemNIC, Number: "901234567V", UploadIDs: []uuid.UUID{upload}})
	if p, ok := problem.As(err); !ok || p.Status != 409 || p.Code != problem.CodeConflict {
		t.Fatalf("want 409 conflict, got %v", err)
	}
	// The refused request didn't use up the upload.
	if _, err := f.svc.AddDocument(context.Background(), other, NewDocument{Type: ItemNIC, Number: "199155555555", UploadIDs: []uuid.UUID{upload}}); err != nil {
		t.Fatalf("retry with the right number: %v", err)
	}
}

func TestDocumentValidation(t *testing.T) {
	f, driver := newOnboarding(t)
	past := time.Now().AddDate(0, 0, -1)
	future := time.Now().AddDate(0, 0, 3)
	for name, in := range map[string]NewDocument{
		"bad NIC":          {Type: ItemNIC, Number: "12345", UploadIDs: []uuid.UUID{uuid.New()}},
		"licence, expiry":  {Type: ItemLicence, Number: "B1234567", UploadIDs: []uuid.UUID{uuid.New()}},
		"expired":          {Type: ItemLicence, Number: "B1234567", ExpiresOn: &past, UploadIDs: []uuid.UUID{uuid.New()}},
		"issued in future": {Type: ItemNIC, Number: "199012345678", IssuedOn: &future, UploadIDs: []uuid.UUID{uuid.New()}},
		"no files":         {Type: ItemNIC, Number: "199012345678"},
		"same file twice":  {Type: ItemNIC, Number: "199012345678", UploadIDs: []uuid.UUID{driver, driver}},
		"wrong type":       {Type: "PASSPORT", Number: "N1234567", UploadIDs: []uuid.UUID{uuid.New()}},
	} {
		_, err := f.svc.AddDocument(context.Background(), driver, in)
		if p, ok := problem.As(err); !ok || p.Status != 422 {
			t.Errorf("%s: want 422, got %v", name, err)
		}
	}
}

// ONB-09: an upload of another user is not found.
func TestONB09_UploadOfAnotherUser(t *testing.T) {
	f, driver := newOnboarding(t)
	_, err := f.svc.AddDocument(context.Background(), driver, NewDocument{Type: ItemNIC, Number: "199012345678", UploadIDs: []uuid.UUID{f.upload(t, uuid.New())}})
	if p, ok := problem.As(err); !ok || p.Status != 404 {
		t.Fatalf("want 404, got %v", err)
	}
}

func TestNewDocumentSupersedesTheOldOne(t *testing.T) {
	f, driver := newOnboarding(t)
	first, _ := f.addAll(t, driver)
	second, err := f.svc.AddDocument(context.Background(), driver, NewDocument{Type: ItemNIC, Number: "901234567V", UploadIDs: []uuid.UUID{f.upload(t, driver)}})
	if err != nil {
		t.Fatal(err)
	}
	docs, _ := f.repo.DriverDocuments(context.Background(), driver)
	for _, d := range docs {
		if d.ID == first.ID {
			t.Fatal("the first NIC should be superseded")
		}
	}
	if c, _ := f.svc.Status(context.Background(), driver); *items(c)[ItemNIC].ReferenceID != second.ID {
		t.Fatalf("checklist should show the new NIC: %+v", c)
	}
}

// ONB-07: submit lists what is missing, then moves a complete driver to review.
func TestONB07_Submit(t *testing.T) {
	f, driver := newOnboarding(t)
	ctx := context.Background()
	draft := uuid.New()
	f.vehicles.item = fleet.OnboardingItem{VehicleID: &draft, Status: "DRAFT"}
	_, err := f.svc.Submit(ctx, driver)
	p, ok := problem.As(err)
	if !ok || p.Status != 409 || p.Code != problem.CodeOnboardingIncomplete || len(p.Errors) != 3 {
		t.Fatalf("want 409 onboarding_incomplete listing 3 items, got %v", err)
	}
	if p.Errors[2].Field != ItemVehicle || p.Errors[2].Message != "Submit your vehicle for review." {
		t.Fatalf("a draft vehicle needs submitting: %+v", p.Errors[2])
	}

	f.addAll(t, driver)
	c, err := f.svc.Submit(ctx, driver)
	if err != nil || c.DriverStatus != "PENDING_REVIEW" || c.CanSubmit {
		t.Fatalf("submit: %+v %v", c, err)
	}
	if c, err := f.svc.Submit(ctx, driver); err != nil || c.DriverStatus != "PENDING_REVIEW" {
		t.Fatalf("submitting again changes nothing: %+v %v", c, err)
	}
}

// ONB-08: a rejected driver uploads a new document and resubmits.
func TestONB08_RejectedDriverResubmits(t *testing.T) {
	f, driver := newOnboarding(t)
	ctx := context.Background()
	_, licence := f.addAll(t, driver)
	reason := "The licence photo is blurred."
	f.repo.SetDocumentStatus(licence.ID, "REJECTED", &reason)
	_ = f.repo.SetDriverStatus(ctx, driver, "ONBOARDING", "REJECTED")
	f.repo.Rejections[driver] = reason

	c, _ := f.svc.Status(ctx, driver)
	if c.DriverStatus != "REJECTED" || *c.RejectionReason != reason || c.CanSubmit ||
		items(c)[ItemLicence].State != StateRejected || *items(c)[ItemLicence].Reason != reason {
		t.Fatalf("rejected: %+v", c)
	}
	if _, err := f.svc.Submit(ctx, driver); err == nil {
		t.Fatal("can't resubmit with a rejected licence")
	}

	expiry := time.Now().AddDate(2, 0, 0)
	if _, err := f.svc.AddDocument(ctx, driver, NewDocument{Type: ItemLicence, Number: "B1234567", ExpiresOn: &expiry, UploadIDs: []uuid.UUID{f.upload(t, driver)}}); err != nil {
		t.Fatal(err)
	}
	if c, err := f.svc.Submit(ctx, driver); err != nil || c.DriverStatus != "PENDING_REVIEW" {
		t.Fatalf("resubmit: %+v %v", c, err)
	}
}

func TestExpiredApprovedLicenceShowsExpired(t *testing.T) {
	f, driver := newOnboarding(t)
	_, licence := f.addAll(t, driver)
	f.repo.SetDocumentStatus(licence.ID, "APPROVED", nil)
	f.svc.now = func() time.Time { return time.Now().AddDate(3, 0, 0) }
	c, _ := f.svc.Status(context.Background(), driver)
	if items(c)[ItemLicence].State != StateExpired || c.CanSubmit {
		t.Fatalf("checklist: %+v", c)
	}
}

func TestApprovedDriverCannotResubmit(t *testing.T) {
	f, driver := newOnboarding(t)
	f.addAll(t, driver)
	_ = f.repo.SetDriverStatus(context.Background(), driver, "ONBOARDING", "APPROVED")
	_, err := f.svc.Submit(context.Background(), driver)
	if p, ok := problem.As(err); !ok || p.Code != problem.CodeInvalidState {
		t.Fatalf("want invalid_state, got %v", err)
	}
}

func TestUploadPurposeIsChecked(t *testing.T) {
	f, driver := newOnboarding(t)
	if _, err := f.svc.CreateUpload(context.Background(), driver, "PROFILE_PHOTO", "image/jpeg", 100); err == nil {
		t.Fatal("want 422 for an unknown purpose")
	}
	if up, err := f.svc.CreateUpload(context.Background(), driver, uploads.PurposeVehicleDocument, "image/jpeg", 100); err != nil || up.URL == "" {
		t.Fatalf("vehicle document upload: %+v %v", up, err)
	}
}
