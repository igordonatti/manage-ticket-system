package event

import (
	"errors"
	"fmt"
	"strings"
)

var ErrInvalidAvailability = errors.New(
	"invalid event availability",
)

type Availability struct {
	eventID   string
	capacity  int
	available int
	reserved  int
	sold      int
	version   int64
}

func NewAvailability(
	eventID string,
	capacity int,
	available int,
	reserved int,
	sold int,
) (*Availability, error) {
	return NewAvailabilityWithVersion(eventID, capacity, available, reserved, sold, 1)
}

func NewAvailabilityWithVersion(eventID string, capacity, available, reserved, sold int, version int64) (*Availability, error) {
	eventID = strings.TrimSpace(eventID)

	if eventID == "" {
		return nil, fmt.Errorf(
			"%w: event ID cannot be empty",
			ErrInvalidAvailability,
		)
	}

	if capacity <= 0 {
		return nil, fmt.Errorf(
			"%w: capacity must be greater than zero",
			ErrInvalidAvailability,
		)
	}

	if available < 0 || reserved < 0 || sold < 0 {
		return nil, fmt.Errorf(
			"%w: counters cannot be negative",
			ErrInvalidAvailability,
		)
	}

	if version < 1 {
		return nil, fmt.Errorf("%w: version must be positive", ErrInvalidAvailability)
	}

	if available+reserved+sold != capacity {
		return nil, fmt.Errorf(
			"%w: counters must add up to capacity",
			ErrInvalidAvailability,
		)
	}

	return &Availability{
		eventID:   eventID,
		capacity:  capacity,
		available: available,
		reserved:  reserved,
		sold:      sold,
		version:   version,
	}, nil
}

func (a *Availability) EventID() string {
	return a.eventID
}

func (a *Availability) Capacity() int {
	return a.capacity
}

func (a *Availability) Available() int {
	return a.available
}

func (a *Availability) Reserved() int {
	return a.reserved
}

func (a *Availability) Sold() int {
	return a.sold
}

func (a *Availability) Version() int64 { return a.version }
