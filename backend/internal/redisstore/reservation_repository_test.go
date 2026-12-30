package redisstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/igordonatti/sistema-gestao-ingressos/backend/internal/event"
)

func TestReservationsAtomicLifecycle(t *testing.T) {
	if os.Getenv("REDIS_INTEGRATION") != "1" {
		t.Skip("set REDIS_INTEGRATION=1 to run Redis integration tests")
	}
	addr := os.Getenv("REDIS_ADDR")
	if addr == "" {
		addr = "localhost:6379"
	}
	client := New(addr)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := client.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("integration-%d", time.Now().UnixNano())
	now := time.Now().UTC().Truncate(time.Millisecond)
	item, err := event.New(id, "Evento concorrente", "Local de teste", now.Add(3*time.Hour), now.Add(-time.Hour), 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	events := NewEventRepository(client)
	if err := events.Create(ctx, item); err != nil {
		t.Fatal(err)
	}
	reservations := NewReservationRepository(client)
	var created []Reservation
	var mu sync.Mutex
	t.Cleanup(func() {
		cleanup := New(addr)
		defer cleanup.Close()
		cleanupCtx, c := context.WithTimeout(context.Background(), 3*time.Second)
		defer c()
		keys := []string{eventKey(id), inventoryKey(id), expiryKey(id)}
		for _, r := range created {
			keys = append(keys, reservationKey(id, r.ID), reservationLocator(r.ID))
		}
		for i := 0; i < 40; i++ {
			keys = append(keys, idempotencyKey(id, fmt.Sprintf("request-%08d", i)))
		}
		cleanup.client.Del(cleanupCtx, keys...)
		cleanup.client.ZRem(cleanupCtx, eventsByStartKey, id)
	})
	var wg sync.WaitGroup
	var failures []error
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			value := Reservation{ID: fmt.Sprintf("reservation-%d", i), EventID: id, Quantity: 1, Status: "pending", CreatedAt: now, ExpiresAt: now.Add(10 * time.Minute)}
			stored, replayed, err := reservations.Create(ctx, value, fmt.Sprintf("request-%08d", i))
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				if replayed {
					failures = append(failures, fmt.Errorf("new request replayed"))
				}
				created = append(created, stored)
			} else if !errors.Is(err, ErrInsufficientInventory) {
				failures = append(failures, err)
			}
		}(i)
	}
	wg.Wait()
	if len(failures) > 0 {
		t.Fatal(failures)
	}
	if len(created) != 10 {
		t.Fatalf("accepted %d reservations, want 10", len(created))
	}
	availability, err := events.FindAvailabilityByEventID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if availability.Available() != 0 || availability.Reserved() != 10 {
		t.Fatalf("unexpected inventory: available=%d reserved=%d", availability.Available(), availability.Reserved())
	}
	first := created[0]
	var firstIndex int
	if _, err := fmt.Sscanf(first.ID, "reservation-%d", &firstIndex); err != nil {
		t.Fatal(err)
	}
	replay, wasReplay, err := reservations.Create(ctx, Reservation{ID: "new-id", EventID: id, Quantity: 1, Status: "pending", CreatedAt: now, ExpiresAt: now.Add(10 * time.Minute)}, fmt.Sprintf("request-%08d", firstIndex))
	if err != nil || !wasReplay || replay.ID != first.ID {
		t.Fatalf("unexpected replay: %+v %t %v", replay, wasReplay, err)
	}
	_, _, err = reservations.Create(ctx, Reservation{ID: "other-id", EventID: id, Quantity: 2, Status: "pending", CreatedAt: now, ExpiresAt: now.Add(10 * time.Minute)}, fmt.Sprintf("request-%08d", firstIndex))
	if !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("expected idempotency conflict: %v", err)
	}
	original, err := reservations.Find(ctx, first.ID)
	if err != nil || original.Status != "pending" {
		t.Fatalf("find reservation: %+v %v", original, err)
	}
	if err := reservations.Cancel(ctx, first.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := reservations.Cancel(ctx, first.ID, now); err != nil {
		t.Fatal(err)
	}
	availability, err = events.FindAvailabilityByEventID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if availability.Available() != 1 || availability.Reserved() != 9 {
		t.Fatalf("cancel returned wrong inventory: %+v", availability)
	}
	count, err := reservations.ExpireDue(ctx, now.Add(11*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if count != 9 {
		t.Fatalf("expired %d, want 9", count)
	}
	count, err = reservations.ExpireDue(ctx, now.Add(12*time.Minute))
	if err != nil || count != 0 {
		t.Fatalf("second expiry: %d %v", count, err)
	}
	availability, err = events.FindAvailabilityByEventID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if availability.Available() != 10 || availability.Reserved() != 0 {
		t.Fatalf("expiry returned wrong inventory: %+v", availability)
	}
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := New(addr)
	defer reopened.Close()
	loaded, err := NewReservationRepository(reopened).Find(ctx, first.ID)
	if err != nil || loaded.Status != "cancelled" {
		t.Fatalf("reopened reservation: %+v %v", loaded, err)
	}
}
