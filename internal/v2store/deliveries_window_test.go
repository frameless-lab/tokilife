package v2store

import (
	"database/sql"
	"testing"
)

func TestComputeShareWindowNextEligibleWaitsForEnoughExits(t *testing.T) {
	const min = int64(60000)
	t0 := int64(1_800_000_000_000)
	window := 35
	limit := 2

	handOff := func(id string, effectiveMs int64) DeliveryRow {
		return DeliveryRow{
			DeliveryID:  id,
			Kind:        DeliveryKindDaily,
			Status:      DeliveryStatusHandedOff,
			HandedOffMs: sql.NullInt64{Int64: effectiveMs, Valid: true},
		}
	}
	confirmed := func(id string, effectiveMs int64) DeliveryRow {
		return DeliveryRow{
			DeliveryID:  id,
			Kind:        DeliveryKindDaily,
			Status:      DeliveryStatusConfirmed,
			ConfirmedMs: sql.NullInt64{Int64: effectiveMs, Valid: true},
		}
	}
	reserved := func(id string, leaseExpiresMs int64) DeliveryRow {
		return DeliveryRow{
			DeliveryID:     id,
			Kind:           DeliveryKindDaily,
			Status:         DeliveryStatusReserved,
			Occupied:       true,
			LeaseExpiresMs: sql.NullInt64{Int64: leaseExpiresMs, Valid: true},
		}
	}

	// Scenario 1: used=3 > limit=2. Exits are t0+36m, t0+41m and t0+45m.
	// Eligibility requires the two earliest exits, so the retry moment is the
	// second earliest exit t0+41m rather than the earliest t0+36m.
	rows := []DeliveryRow{
		handOff("d1", t0+1*min),
		confirmed("d2", t0+6*min),
		reserved("d3", t0+45*min),
	}
	u := ComputeShareWindow(rows, DeliveryKindDaily, limit, window, t0)
	if u.Used != 3 || u.ActiveReservations != 1 || u.EffectiveDeliveries != 2 {
		t.Fatalf("usage = %+v", u)
	}
	if got, want := u.NextEligibleMs, t0+41*min; got != want {
		t.Fatalf("next eligible = %d, want %d (second earliest exit)", got, want)
	}

	// At full usage used == limit a single exit is enough.
	rows2 := []DeliveryRow{
		handOff("d1", t0+1*min),
		confirmed("d2", t0+6*min),
	}
	u2 := ComputeShareWindow(rows2, DeliveryKindDaily, limit, window, t0)
	if u2.Used != 2 || u2.NextEligibleMs != t0+36*min {
		t.Fatalf("at-limit usage = %+v, want next %d", u2, t0+36*min)
	}

	// used=4 > limit=2 needs the third earliest exit.
	rows3 := []DeliveryRow{
		reserved("d1", t0+20*min),
		handOff("d2", t0-5*min), // exits at t0+30m
		confirmed("d3", t0+5*min),
		reserved("d4", t0+50*min),
	}
	u3 := ComputeShareWindow(rows3, DeliveryKindDaily, limit, window, t0)
	if u3.Used != 4 || u3.NextEligibleMs != t0+40*min {
		t.Fatalf("over-by-two usage = %+v, want next %d", u3, t0+40*min)
	}
}