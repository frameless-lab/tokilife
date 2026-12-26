package server

import (
	"testing"
	"time"
)

// TestV2R10R13NoSessionRequiredAndLegacySessionCannotConfirm covers:
//   - R10 omitting session_ref must not create a delivery (422 invalid_argument).
//   - R13 success receipts must match the original trusted session.
//   - A legacy delivery row without session evidence cannot accept an arbitrary
//     session as a confirmed/handed_off success receipt.
func TestV2R10R13NoSessionRequiredAndLegacySessionCannotConfirm(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	useFakeClock(e, base)
	const min = int64(time.Minute / time.Millisecond)
	cid, albumID := e.createAlbumCID(tokOwnerA, "nosess-create", "小蓝")
	rev := e.updateAlbumSharing(tokOwnerA, cid, "nosess-limits", 1, true, 5, 35, 3, 120)
	vA, shaA, _ := e.uploadDailyAsset(albumID, "nosess-upA", "src:nosess-A", "照片A客厅", 14, 54, 94)
	vB, shaB, _ := e.uploadDailyAsset(albumID, "nosess-upB", "src:nosess-B", "照片B厨房", 24, 64, 104)
	bindingID := e.bindDeliveryHost(tokHost, tokOwnerA, "nosess-bind", albumID)

	// R10 without session_ref is rejected before any reservation is created.
	omitted := map[string]any{"version_id": vA, "kind": "daily", "expected_context_revision": rev}
	resp, out := e.createDelivery(albumID, tokHost, "nosess-k-omit", omitted)
	if resp.StatusCode != 422 || errCode(out) != "invalid_argument" || errField(out) != "session_ref" {
		t.Fatalf("R10 omitted session_ref = %d %v, want 422 invalid_argument session_ref", resp.StatusCode, out)
	}
	if countTable(t, e, "deliveries") != 0 {
		t.Fatalf("rejected no-session R10 still created a delivery")
	}

	// Fresh valid delivery cannot be confirmed with another session.
	dA := e.mustCreateDelivery(albumID, tokHost, "nosess-kA", deliveryCreateBody(vA, "daily", "sess-A", "", rev))
	forged := outcomeBody("confirmed", "sess-OTHER", shaA, vA, "chan-X", "", rfcOfMs(base+1000))
	if r, o := e.reportOutcome(albumID, dA, tokHost, "nosess-o-forged", forged); r.StatusCode != 409 || errCode(o) != "evidence_conflict" {
		t.Fatalf("R13 wrong session confirm = %d %v, want 409 evidence_conflict", r.StatusCode, o)
	}
	if item := e.deliveryItem(albumID, tokHost, dA); item["status"] != "reserved" {
		t.Fatalf("wrong-session confirm mutated delivery: %v", item)
	}

	// Legacy row with NULL session_ref (historical data before R10 required it).
	legacyID := "d-legacy-nosess"
	if _, err := e.srv.v2.store.DB().Exec(
		`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
			kind, session_ref, status, lease_expires_ms, occupied, created_ms, updated_ms)
		 VALUES (?, ?, ?, ?, ?, ?, 'daily', NULL, 'reserved', ?, 1, ?, ?)`,
		legacyID, spaceA, cid, albumID, bindingID, vB, base+5*min, base, base); err != nil {
		t.Fatalf("seed legacy no-session delivery: %v", err)
	}
	for i, body := range []map[string]any{
		outcomeBody("confirmed", "sess-any", shaB, vB, "chan-legacy", "", rfcOfMs(base+1500)),
		outcomeBody("handed_off", "sess-any", shaB, vB, "msg-legacy", "", rfcOfMs(base+1500)),
	} {
		key := "nosess-o-legacy-" + string(rune('a'+i))
		r, o := e.reportOutcome(albumID, legacyID, tokHost, key, body)
		if r.StatusCode != 409 || errCode(o) != "evidence_conflict" {
			t.Fatalf("legacy no-session success receipt %d = %d %v, want 409 evidence_conflict", i, r.StatusCode, o)
		}
	}
	row, err := e.srv.v2.store.GetDeliveryInAlbum(spaceA, albumID, legacyID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "reserved" || row.HandedOffMs.Valid || row.ConfirmedMs.Valid {
		t.Fatalf("legacy row accepted forged success receipt: %+v", row)
	}
	// Non-success housekeeping (explicit release) still works without a session.
	released := e.mustOutcome(albumID, legacyID, tokHost, "nosess-o-legacy-release",
		outcomeBody("released", "", "", "", "", "session_disposed", rfcOfMs(base+2000)))
	if released["status"] != "released" || released["reason"] != "session_disposed" {
		t.Fatalf("legacy non-success release = %v", released)
	}
}
