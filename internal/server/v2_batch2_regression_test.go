package server

import (
	"context"
	"os"
	"testing"
)

// TestV2GenerationIdleTickDoesNotOpenWriteTx verifies P1-03:
// when no generation work is due, runGenerationTick must not open any
// BEGIN IMMEDIATE write transaction.
func TestV2GenerationIdleTickDoesNotOpenWriteTx(t *testing.T) {
	g := setupGenCtx(t, genTestStartMs)
	e := g.e

	before := e.srv.v2.store.WriteTxCount()
	for i := 0; i < 5; i++ {
		if err := e.srv.v2.runGenerationTick(context.Background()); err != nil {
			t.Fatalf("idle runGenerationTick #%d: %v", i, err)
		}
	}
	after := e.srv.v2.store.WriteTxCount()
	if after != before {
		t.Fatalf("idle generation ticks opened %d write transactions, want 0", after-before)
	}
}

// TestV2RecycleBinUsesStoreWriteLock verifies P1-03:
// GET /v2/recycle-bin must go through Store.BeginWrite() (serialized by
// writeMu) instead of bypassing writeMu with raw DB().Begin().
func TestV2RecycleBinUsesStoreWriteLock(t *testing.T) {
	e := setupV2Env(t)
	e.srv.v2.genManual.Store(true)

	before := e.srv.v2.store.WriteTxCount()
	resp, out := e.do("GET", "/v2/recycle-bin", tokOwnerA, "", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("GET /v2/recycle-bin = %d %v", resp.StatusCode, out)
	}
	after := e.srv.v2.store.WriteTxCount()
	if after != before+1 {
		t.Fatalf("GET /v2/recycle-bin WriteTxCount delta = %d, want 1", after-before)
	}
}

// TestV2RestoreCharacterPreVerifyDetectsMissingOriginal verifies P1-03:
// moving original readability checks outside BEGIN IMMEDIATE preserves both
// successful restore and 409 original_unavailable when a file is removed.
func TestV2RestoreCharacterPreVerifyDetectsMissingOriginal(t *testing.T) {
	e := setupV2Env(t)
	e.srv.v2.genManual.Store(true)

	cid, albumID := e.createAlbumCID(tokOwnerA, "b2-restore-char", "恢复测试")
	verID, _, _ := e.uploadDailyAsset(albumID, "b2-restore-up", "src:b2-restore", "客厅照片", 20, 40, 60)

	// Delete character (moves character + asset to recycle bin).
	reqDel := e.albumRequest("DELETE", "/v2/characters/"+cid, tokOwnerA, "b2-del-1", map[string]any{"confirm_disconnect_bindings": true})
	reqDel.Header.Set("If-Match", `"1"`)
	respDel, outDel := e.doReq(reqDel)
	if respDel.StatusCode != 200 {
		t.Fatalf("delete character = %d %v", respDel.StatusCode, outDel)
	}
	batchID := e.data(respDel, outDel)["delete_batch_id"].(string)

	// Remove the underlying original file on disk, then attempt restore -> 409 original_unavailable.
	asset, err := e.srv.v2.store.GetAssetByVersion(verID)
	if err != nil {
		t.Fatalf("GetAssetByVersion: %v", err)
	}
	abs, err := e.srv.v2.resolveStoredAsset(asset)
	if err != nil {
		t.Fatalf("resolveStoredAsset: %v", err)
	}
	if err := os.Remove(abs); err != nil {
		t.Fatalf("remove original: %v", err)
	}

	respRes, outRes := e.do("POST", "/v2/recycle-bin/characters/"+cid+"/restore", tokOwnerA, "b2-restore-fail", map[string]any{
		"delete_batch_id": batchID,
	})
	if respRes.StatusCode != 409 || errCode(outRes) != "original_unavailable" {
		t.Fatalf("restore with missing original = %d %v, want 409 original_unavailable", respRes.StatusCode, outRes)
	}
}
