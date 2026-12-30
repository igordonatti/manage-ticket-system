package redisstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

var (
	ErrNotFound              = errors.New("reservation or event not found")
	ErrInsufficientInventory = errors.New("insufficient inventory")
	ErrIdempotencyConflict   = errors.New("idempotency key reused with different request")
	ErrSalesClosed           = errors.New("sales are not open")
)

type Reservation struct {
	ID        string    `json:"id"`
	EventID   string    `json:"event_id"`
	Quantity  int       `json:"quantity"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type ReservationRepository struct{ client *Client }

func NewReservationRepository(client *Client) *ReservationRepository {
	return &ReservationRepository{client: client}
}

func reservationKey(eventID, id string) string { return "reservation:{" + eventID + "}:" + id }
func reservationLocator(id string) string      { return "reservation:locator:" + id }
func expiryKey(eventID string) string          { return "reservations:expiring:{" + eventID + "}" }
func idempotencyKey(eventID, key string) string {
	digest := sha256.Sum256([]byte(key))
	return "idempotency:{" + eventID + "}:" + hex.EncodeToString(digest[:])
}

var reserveScript = redis.NewScript(`
local previous = redis.call('HGETALL', KEYS[3])
if #previous > 0 then
 local values = {}
 for i = 1, #previous, 2 do values[previous[i]] = previous[i+1] end
 if values.quantity ~= ARGV[1] then return {'conflict', ''} end
 local existing = redis.call('GET', KEYS[4]:sub(1, -#ARGV[3]-1) .. values.reservation_id)
 if not existing then return {'corrupt', ''} end
 return {'replay', existing}
end
if redis.call('EXISTS', KEYS[1]) == 0 then return {'not_found', ''} end
if tonumber(redis.call('HGET', KEYS[1], 'sales_start_ms')) > tonumber(ARGV[4]) then return {'closed', ''} end
if tonumber(redis.call('HGET', KEYS[1], 'event_start_ms')) <= tonumber(ARGV[4]) then return {'closed', ''} end
local available = tonumber(redis.call('HGET', KEYS[2], 'available'))
if not available then return {'corrupt', ''} end
if available < tonumber(ARGV[1]) then return {'insufficient', ''} end
redis.call('HINCRBY', KEYS[2], 'available', -tonumber(ARGV[1]))
redis.call('HINCRBY', KEYS[2], 'reserved', tonumber(ARGV[1]))
redis.call('HINCRBY', KEYS[2], 'version', 1)
redis.call('SET', KEYS[4], ARGV[2])
redis.call('SET', KEYS[6], ARGV[5])
redis.call('HSET', KEYS[3], 'quantity', ARGV[1], 'reservation_id', ARGV[3])
redis.call('EXPIRE', KEYS[3], 86400)
redis.call('ZADD', KEYS[5], ARGV[6], ARGV[3])
return {'created', ARGV[2]}
`)

func (r *ReservationRepository) Create(ctx context.Context, value Reservation, idem string) (Reservation, bool, error) {
	if err := r.ensureEventTimes(ctx, value.EventID); err != nil {
		return Reservation{}, false, err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return Reservation{}, false, err
	}
	keys := []string{eventKey(value.EventID), inventoryKey(value.EventID), idempotencyKey(value.EventID, idem), reservationKey(value.EventID, value.ID), expiryKey(value.EventID), reservationLocator(value.ID)}
	result, err := reserveScript.Run(ctx, r.client.client, keys, value.Quantity, string(raw), value.ID, value.CreatedAt.UnixMilli(), value.EventID, value.ExpiresAt.UnixMilli()).StringSlice()
	if err != nil {
		return Reservation{}, false, fmt.Errorf("reserve: %w", err)
	}
	if len(result) != 2 {
		return Reservation{}, false, fmt.Errorf("invalid reserve result")
	}
	switch result[0] {
	case "created", "replay":
		var stored Reservation
		if err := json.Unmarshal([]byte(result[1]), &stored); err != nil {
			return Reservation{}, false, fmt.Errorf("decode reservation: %w", err)
		}
		return stored, result[0] == "replay", nil
	case "not_found":
		return Reservation{}, false, ErrNotFound
	case "closed":
		return Reservation{}, false, ErrSalesClosed
	case "insufficient":
		return Reservation{}, false, ErrInsufficientInventory
	case "conflict":
		return Reservation{}, false, ErrIdempotencyConflict
	default:
		return Reservation{}, false, fmt.Errorf("inconsistent reservation state: %s", result[0])
	}
}

// Existing events created before the HTTP API did not store numeric timestamps.
func (r *ReservationRepository) ensureEventTimes(ctx context.Context, eventID string) error {
	key := eventKey(eventID)
	values, err := r.client.client.HMGet(ctx, key, "sales_start_ms", "event_start_ms").Result()
	if err != nil {
		return fmt.Errorf("read event times: %w", err)
	}
	if values[0] != nil && values[1] != nil {
		return r.ensureInventoryVersion(ctx, eventID)
	}
	fields, err := r.client.client.HMGet(ctx, key, "sales_start", "event_start").Result()
	if err != nil {
		return fmt.Errorf("read legacy event times: %w", err)
	}
	if fields[0] == nil || fields[1] == nil {
		return nil
	}
	if err := r.ensureInventoryVersion(ctx, eventID); err != nil {
		return err
	}
	names := []string{"sales_start_ms", "event_start_ms"}
	for i, name := range names {
		parsed, err := time.Parse(time.RFC3339Nano, fields[i].(string))
		if err != nil {
			return fmt.Errorf("decode event time: %w", err)
		}
		if err := r.client.client.HSetNX(ctx, key, name, parsed.UnixMilli()).Err(); err != nil {
			return fmt.Errorf("migrate event time: %w", err)
		}
	}
	return nil
}

func (r *ReservationRepository) ensureInventoryVersion(ctx context.Context, eventID string) error {
	if err := r.client.client.HSetNX(ctx, inventoryKey(eventID), "version", 1).Err(); err != nil {
		return fmt.Errorf("migrate inventory version: %w", err)
	}
	return nil
}

func (r *ReservationRepository) Find(ctx context.Context, id string) (Reservation, error) {
	eventID, err := r.client.client.Get(ctx, reservationLocator(id)).Result()
	if errors.Is(err, redis.Nil) {
		return Reservation{}, ErrNotFound
	}
	if err != nil {
		return Reservation{}, fmt.Errorf("find reservation locator: %w", err)
	}
	raw, err := r.client.client.Get(ctx, reservationKey(eventID, id)).Bytes()
	if errors.Is(err, redis.Nil) {
		return Reservation{}, ErrNotFound
	}
	if err != nil {
		return Reservation{}, fmt.Errorf("find reservation: %w", err)
	}
	var value Reservation
	if err := json.Unmarshal(raw, &value); err != nil {
		return Reservation{}, fmt.Errorf("decode reservation: %w", err)
	}
	if value.ID != id || value.EventID != eventID {
		return Reservation{}, fmt.Errorf("reservation identity mismatch")
	}
	return value, nil
}

var finishScript = redis.NewScript(`
local raw = redis.call('GET', KEYS[1])
if not raw then return 'not_found' end
local reservation = cjson.decode(raw)
if reservation.status ~= 'pending' then return reservation.status end
if ARGV[1] == 'expired' and tonumber(ARGV[2]) < tonumber(ARGV[3]) then return 'pending' end
reservation.status = ARGV[1]
redis.call('SET', KEYS[1], cjson.encode(reservation))
redis.call('HINCRBY', KEYS[2], 'available', tonumber(reservation.quantity))
redis.call('HINCRBY', KEYS[2], 'reserved', -tonumber(reservation.quantity))
redis.call('HINCRBY', KEYS[2], 'version', 1)
redis.call('ZREM', KEYS[3], reservation.id)
return reservation.status
`)

func (r *ReservationRepository) finish(ctx context.Context, value Reservation, status string, now time.Time) (string, error) {
	result, err := finishScript.Run(ctx, r.client.client, []string{reservationKey(value.EventID, value.ID), inventoryKey(value.EventID), expiryKey(value.EventID)}, status, now.UnixMilli(), value.ExpiresAt.UnixMilli()).Text()
	if err != nil {
		return "", fmt.Errorf("finish reservation: %w", err)
	}
	if result == "not_found" {
		return "", ErrNotFound
	}
	return result, nil
}

func (r *ReservationRepository) Cancel(ctx context.Context, id string, now time.Time) error {
	value, err := r.Find(ctx, id)
	if err != nil {
		return err
	}
	_, err = r.finish(ctx, value, "cancelled", now)
	return err
}

func (r *ReservationRepository) ExpireDue(ctx context.Context, now time.Time) (int, error) {
	ids, err := r.client.client.ZRange(ctx, eventsByStartKey, 0, -1).Result()
	if err != nil {
		return 0, fmt.Errorf("list events for expiry: %w", err)
	}
	count := 0
	for _, eventID := range ids {
		due, err := r.client.client.ZRangeByScore(ctx, expiryKey(eventID), &redis.ZRangeBy{Min: "-inf", Max: strconv.FormatInt(now.UnixMilli(), 10), Offset: 0, Count: 100}).Result()
		if err != nil {
			return count, fmt.Errorf("find expiring reservations: %w", err)
		}
		for _, id := range due {
			value, err := r.Find(ctx, id)
			if err != nil {
				return count, err
			}
			status, err := r.finish(ctx, value, "expired", now)
			if err != nil {
				return count, err
			}
			if status == "expired" {
				count++
			}
		}
	}
	return count, nil
}
