package handler

import (
	"encoding/json"
	"net/http"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/icarri/icarri-backend/internal/platform/api"
	"github.com/icarri/icarri-backend/internal/platform/httpx"
	"github.com/icarri/icarri-backend/internal/platform/problem"
	"github.com/icarri/icarri-backend/internal/platform/reqctx"
	"github.com/icarri/icarri-backend/internal/profile/service"
)

// Extras serves saved addresses and emergency contacts.
type Extras struct{ svc *service.Extras }

// NewExtras returns the handler.
func NewExtras(svc *service.Extras) *Extras { return &Extras{svc: svc} }

// Register adds the routes under /v1/me.
func (h *Extras) Register(g httpx.Groups) {
	g.Me.GET("/addresses", h.addresses)
	g.Me.POST("/addresses", h.createAddress)
	g.Me.PATCH("/addresses/:addressId", h.updateAddress)
	g.Me.DELETE("/addresses/:addressId", h.deleteAddress)
	g.Me.GET("/emergency-contacts", h.contacts)
	g.Me.POST("/emergency-contacts", h.createContact)
	g.Me.DELETE("/emergency-contacts/:contactId", h.deleteContact)
}

func me(c echo.Context) (uuid.UUID, error) {
	p, ok := reqctx.PrincipalFrom(c.Request().Context())
	if !ok {
		return uuid.Nil, problem.Unauthenticated()
	}
	return p.UserID, nil
}

func addressAPI(a service.Address) api.Address {
	return api.Address{Id: a.ID, LabelKind: api.AddressLabelKind(a.Kind), Label: a.Label, AddressText: a.Text, PlaceId: a.PlaceID,
		Lat: a.Lat, Lng: a.Lng, IsDefault: a.Default}
}

func contactAPI(c service.Contact) api.EmergencyContact {
	return api.EmergencyContact{Id: c.ID, FullName: c.FullName, Relationship: c.Relationship, PhoneHint: c.PhoneHint, IsPrimary: c.Primary}
}

func (h *Extras) addresses(c echo.Context) error {
	id, err := me(c)
	if err != nil {
		return err
	}
	list, err := h.svc.Addresses(c.Request().Context(), id)
	if err != nil {
		return err
	}
	items := make([]api.Address, len(list))
	for i, a := range list {
		items[i] = addressAPI(a)
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items})
}

func (h *Extras) createAddress(c echo.Context) error {
	id, err := me(c)
	if err != nil {
		return err
	}
	var in api.AddressInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	kind := string(in.LabelKind)
	a, err := h.svc.CreateAddress(c.Request().Context(), id, service.AddressFields{
		Kind: &kind, Label: in.Label, Text: &in.AddressText, PlaceID: in.PlaceId, Lat: &in.Lat, Lng: &in.Lng, Default: in.IsDefault,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, addressAPI(a))
}

// addressUpdate tells "absent" apart from "null" for the nullable fields.
type addressUpdate struct {
	Label       json.RawMessage `json:"label"`
	AddressText *string         `json:"address_text"`
	PlaceID     json.RawMessage `json:"place_id"`
	Lat         *float64        `json:"lat"`
	Lng         *float64        `json:"lng"`
	IsDefault   *bool           `json:"is_default"`
}

// optional decodes an optional, nullable value: absent → false; null → true and nil.
func optional[T any](raw json.RawMessage) (bool, *T, error) {
	if raw == nil {
		return false, nil, nil
	}
	if string(raw) == "null" {
		return true, nil, nil
	}
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return false, nil, problem.BadRequest("The request body is not valid JSON.").WithCause(err)
	}
	return true, &v, nil
}

func (h *Extras) updateAddress(c echo.Context) error {
	user, err := me(c)
	if err != nil {
		return err
	}
	id, err := pathUUID(c, "addressId")
	if err != nil {
		return err
	}
	var in addressUpdate
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	f := service.AddressFields{Text: in.AddressText, Lat: in.Lat, Lng: in.Lng, Default: in.IsDefault}
	if f.SetLabel, f.Label, err = optional[string](in.Label); err != nil {
		return err
	}
	if f.SetPlace, f.PlaceID, err = optional[int32](in.PlaceID); err != nil {
		return err
	}
	a, err := h.svc.UpdateAddress(c.Request().Context(), user, id, f)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, addressAPI(a))
}

func (h *Extras) deleteAddress(c echo.Context) error {
	user, err := me(c)
	if err != nil {
		return err
	}
	id, err := pathUUID(c, "addressId")
	if err != nil {
		return err
	}
	if err := h.svc.DeleteAddress(c.Request().Context(), user, id); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (h *Extras) contacts(c echo.Context) error {
	id, err := me(c)
	if err != nil {
		return err
	}
	list, err := h.svc.Contacts(c.Request().Context(), id)
	if err != nil {
		return err
	}
	items := make([]api.EmergencyContact, len(list))
	for i, ct := range list {
		items[i] = contactAPI(ct)
	}
	return c.JSON(http.StatusOK, map[string]any{"items": items})
}

func (h *Extras) createContact(c echo.Context) error {
	id, err := me(c)
	if err != nil {
		return err
	}
	var in api.EmergencyContactInput
	if err := httpx.Decode(c, &in); err != nil {
		return err
	}
	ct, err := h.svc.CreateContact(c.Request().Context(), id, service.NewContact{
		FullName: in.FullName, Relationship: in.Relationship, Phone: string(in.Phone), Primary: in.IsPrimary != nil && *in.IsPrimary,
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, contactAPI(ct))
}

func (h *Extras) deleteContact(c echo.Context) error {
	user, err := me(c)
	if err != nil {
		return err
	}
	id, err := pathUUID(c, "contactId")
	if err != nil {
		return err
	}
	if err := h.svc.DeleteContact(c.Request().Context(), user, id); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}
