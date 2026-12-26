package server

import (
	"strings"
	"testing"
)

// TestV2R13HandedOffConflictPreservesOriginalEvidence verifies that a second
// hand-off report with a different idempotency key and different evidence
// returns 409 outcome_conflict and never overwrites the original evidence.
func TestV2R13HandedOffConflictPreservesOriginalEvidence(t *testing.T) {
	e := setupV2Env(t)
	base := testBaseMs()
	useFakeClock(e, base)
	cid, albumID := e.createAlbumCID(tokOwnerA, "r13hc-create", "小蓝")
	rev := e.updateAlbumSharing(tokOwnerA, cid, "r13hc-limits", 1, true, 10, 35, 5, 120)
	vA, shaA, _ := e.uploadDailyAsset(albumID, "r13hc-upA", "src:r13hc-A", "照片A客厅", 13, 53, 93)
	e.bindDeliveryHost(tokHost, tokOwnerA, "r13hc-bind", albumID)

	dA := e.mustCreateDelivery(albumID, tokHost, "r13hc-kA", deliveryCreateBody(vA, "daily", "sess-A", "", rev))
	original := outcomeBody("handed_off", "sess-A", shaA, vA, "msg-orig", "", rfcOfMs(base+1000))
	e.mustOutcome(albumID, dA, tokHost, "r13hc-o-orig", original)

	before, err := e.srv.v2.store.GetDeliveryInAlbum(spaceA, albumID, dA)
	if err != nil {
		t.Fatal(err)
	}
	if !before.EvidenceJSON.Valid || !strings.Contains(before.EvidenceJSON.String, "msg-orig") {
		t.Fatalf("original evidence not stored: %q", before.EvidenceJSON.String)
	}

	conflict := outcomeBody("handed_off", "sess-A", shaA, vA, "msg-different", "", rfcOfMs(base+1500))
	resp, out := e.reportOutcome(albumID, dA, tokHost, "r13hc-o-conflict", conflict)
	if resp.StatusCode != 409 || errCode(out) != "outcome_conflict" {
		t.Fatalf("handed_off different evidence = %d %v, want 409 outcome_conflict", resp.StatusCode, out)
	}
	after, err := e.srv.v2.store.GetDeliveryInAlbum(spaceA, albumID, dA)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != "handed_off" || after.EvidenceJSON != before.EvidenceJSON ||
		after.HandedOffMs != before.HandedOffMs || after.UpdatedMs != before.UpdatedMs {
		t.Fatalf("conflict mutated original hand-off:\nbefore=%+v\nafter=%+v", before, after)
	}
	if strings.Contains(after.EvidenceJSON.String, "msg-different") {
		t.Fatalf("conflicting evidence overwrote original: %q", after.EvidenceJSON.String)
	}

	// Re-reporting the identical evidence under a new key stays idempotent and
	// keeps the first hand-off time.
	repeat := e.mustOutcome(albumID, dA, tokHost, "r13hc-o-same",
		outcomeBody("handed_off", "sess-A", shaA, vA, "msg-orig", "", rfcOfMs(base+1800)))
	if repeat["status"] != "handed_off" || repeat["handed_off_at"] != rfcOfMs(base+1000) {
		t.Fatalf("identical evidence repeat = %v", repeat)
	}
}
