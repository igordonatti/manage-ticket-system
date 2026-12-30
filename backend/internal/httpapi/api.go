package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/igordonatti/sistema-gestao-ingressos/backend/internal/event"
	"github.com/igordonatti/sistema-gestao-ingressos/backend/internal/redisstore"
)

type API struct {
	Events       *redisstore.EventRepository
	Reservations *redisstore.ReservationRepository
	Now          func() time.Time
}

func (a *API) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /events", a.listEvents)
	mux.HandleFunc("POST /events", a.createEvent)
	mux.HandleFunc("GET /events/{eventId}/availability", a.availability)
	mux.HandleFunc("POST /events/{eventId}/reservations", a.reserve)
	mux.HandleFunc("GET /reservations/{reservationId}", a.getReservation)
	mux.HandleFunc("DELETE /reservations/{reservationId}", a.cancelReservation)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]string{"code": code, "message": message})
}
func unavailable(w http.ResponseWriter) {
	writeError(w, 503, "UNAVAILABLE", "Estado operacional temporariamente indisponível")
}
func badInput(w http.ResponseWriter) { writeError(w, 422, "VALIDATION_ERROR", "Entrada inválida") }
func decode(r *http.Request, value any) error {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		return errors.New("content type")
	}
	reader := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	reader.DisallowUnknownFields()
	if err := reader.Decode(value); err != nil {
		return err
	}
	var extra any
	if err := reader.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("extra JSON")
	}
	return nil
}
func uuid() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
}

type eventResponse struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Venue        string       `json:"venue"`
	StartsAt     time.Time    `json:"starts_at"`
	SalesStartAt time.Time    `json:"sales_start_at"`
	Capacity     int          `json:"capacity"`
	PriceCents   int64        `json:"price_cents"`
	Status       event.Status `json:"status"`
}

func eventDTO(value *event.Event, now time.Time, available int) eventResponse {
	status := event.StatusDraft
	if !now.Before(value.EventStart()) {
		status = "closed"
	} else if !now.Before(value.SalesStart()) {
		if available == 0 {
			status = "sold_out"
		} else {
			status = "on_sale"
		}
	}
	return eventResponse{value.ID(), value.Name(), value.Location(), value.EventStart(), value.SalesStart(), value.Capacity(), value.PriceCents(), status}
}
func (a *API) listEvents(w http.ResponseWriter, r *http.Request) {
	items, err := a.Events.List(r.Context())
	if err != nil {
		unavailable(w)
		return
	}
	result := make([]eventResponse, 0, len(items))
	for _, item := range items {
		availability, err := a.Events.FindAvailabilityByEventID(r.Context(), item.ID())
		if err != nil {
			unavailable(w)
			return
		}
		result = append(result, eventDTO(item, a.Now(), availability.Available()))
	}
	writeJSON(w, 200, map[string]any{"items": result})
}
func (a *API) createEvent(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name         string    `json:"name"`
		Venue        string    `json:"venue"`
		StartsAt     time.Time `json:"starts_at"`
		SalesStartAt time.Time `json:"sales_start_at"`
		Capacity     int       `json:"capacity"`
		PriceCents   int64     `json:"price_cents"`
	}
	if decode(r, &input) != nil || len([]rune(input.Name)) > 120 || len([]rune(input.Venue)) > 120 {
		badInput(w)
		return
	}
	id, err := uuid()
	if err != nil {
		unavailable(w)
		return
	}
	item, err := event.New(id, input.Name, input.Venue, input.StartsAt, input.SalesStartAt, input.Capacity, input.PriceCents)
	if err != nil {
		badInput(w)
		return
	}
	if err := a.Events.Create(r.Context(), item); err != nil {
		unavailable(w)
		return
	}
	writeJSON(w, 201, eventDTO(item, a.Now(), item.Capacity()))
}
func (a *API) availability(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("eventId")
	value, err := a.Events.FindAvailabilityByEventID(r.Context(), id)
	if errors.Is(err, event.ErrAvailabilityNotFound) {
		writeError(w, 404, "NOT_FOUND", "Evento não encontrado")
		return
	}
	if err != nil {
		unavailable(w)
		return
	}
	writeJSON(w, 200, map[string]any{"event_id": id, "capacity": value.Capacity(), "available": value.Available(), "reserved": value.Reserved(), "sold": value.Sold(), "version": value.Version()})
}
func validKey(key string) bool {
	return len(key) >= 8 && len(key) <= 128 && strings.TrimSpace(key) == key && !strings.ContainsAny(key, "\r\n")
}
func (a *API) reserve(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Idempotency-Key")
	var input struct {
		Quantity int `json:"quantity"`
	}
	if !validKey(key) || decode(r, &input) != nil || input.Quantity < 1 || input.Quantity > 10 {
		badInput(w)
		return
	}
	id, err := uuid()
	if err != nil {
		unavailable(w)
		return
	}
	now := a.Now().UTC()
	value := redisstore.Reservation{ID: id, EventID: r.PathValue("eventId"), Quantity: input.Quantity, Status: "pending", CreatedAt: now, ExpiresAt: now.Add(10 * time.Minute)}
	created, replayed, err := a.Reservations.Create(r.Context(), value, key)
	switch {
	case errors.Is(err, redisstore.ErrNotFound):
		writeError(w, 404, "NOT_FOUND", "Evento não encontrado")
		return
	case errors.Is(err, redisstore.ErrSalesClosed):
		writeError(w, 409, "SALES_CLOSED", "Vendas indisponíveis")
		return
	case errors.Is(err, redisstore.ErrInsufficientInventory):
		writeError(w, 409, "INSUFFICIENT_INVENTORY", "Estoque insuficiente")
		return
	case errors.Is(err, redisstore.ErrIdempotencyConflict):
		writeError(w, 409, "IDEMPOTENCY_CONFLICT", "Chave de idempotência usada com outra quantidade")
		return
	case err != nil:
		unavailable(w)
		return
	}
	if replayed {
		writeJSON(w, 200, created)
		return
	}
	w.Header().Set("Location", "/reservations/"+created.ID)
	writeJSON(w, 201, created)
}
func (a *API) getReservation(w http.ResponseWriter, r *http.Request) {
	value, err := a.Reservations.Find(r.Context(), r.PathValue("reservationId"))
	if errors.Is(err, redisstore.ErrNotFound) {
		writeError(w, 404, "NOT_FOUND", "Reserva não encontrada")
		return
	}
	if err != nil {
		unavailable(w)
		return
	}
	writeJSON(w, 200, value)
}
func (a *API) cancelReservation(w http.ResponseWriter, r *http.Request) {
	if !validKey(r.Header.Get("Idempotency-Key")) {
		badInput(w)
		return
	}
	err := a.Reservations.Cancel(r.Context(), r.PathValue("reservationId"), a.Now())
	if errors.Is(err, redisstore.ErrNotFound) {
		writeError(w, 404, "NOT_FOUND", "Reserva não encontrada")
		return
	}
	if err != nil {
		unavailable(w)
		return
	}
	w.WriteHeader(204)
}
