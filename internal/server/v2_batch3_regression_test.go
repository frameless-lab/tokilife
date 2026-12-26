package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/frameless-lab/tokilife/internal/v2store"
)

func sqlNullStr(s string) sql.NullString {
	return sql.NullString{String: s, Valid: true}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func assertPathNotExist(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected path %q to not exist, got err=%v", p, err)
	}
}

func assertPathExists(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("expected path %q to exist, got err=%v", p, err)
	}
}

// TestV2PurgeDeletesUnreferencedOriginalFile verifies P1-04 scenario 1:
// R23 purge deletes the physical original file after tx.Commit() when no other
// non-purged asset references the same storage_ref.
func TestV2PurgeDeletesUnreferencedOriginalFile(t *testing.T) {
	e := setupV2Env(t)
	e.srv.v2.genManual.Store(true)

	cid, albumID := e.createAlbumCID(tokOwnerA, "b3-purge-del-char", "彻底清理测试")
	verID, _, _ := e.uploadDailyAsset(albumID, "b3-purge-up-1", "src:b3-purge-1", "独享原图", 11, 22, 33)

	asset, err := e.srv.v2.store.GetAssetByVersion(verID)
	if err != nil {
		t.Fatalf("GetAssetByVersion: %v", err)
	}
	absPath, err := e.srv.v2.resolveStoredAsset(asset)
	if err != nil {
		t.Fatalf("resolveStoredAsset: %v", err)
	}
	assertPathExists(t, absPath)

	// Delete single photo (moves to recycle bin; file must remain restorable).
	reqDel := e.albumRequest("DELETE", "/v2/albums/"+albumID+"/photos/"+verID, tokOwnerA, "b3-del-photo-1", nil)
	reqDel.Header.Set("If-Match", `"1"`)
	respDel, outDel := e.doReq(reqDel)
	if respDel.StatusCode != 200 {
		t.Fatalf("delete photo = %d %v", respDel.StatusCode, outDel)
	}
	assertPathExists(t, absPath)

	// Purge single photo via R23 -> file must be deleted on disk.
	respPurge, outPurge := e.do("POST", "/v2/recycle-bin/purge", tokOwnerA, "b3-purge-photo-1", map[string]any{
		"scope":      "photo",
		"version_id": verID,
	})
	if respPurge.StatusCode != 200 {
		t.Fatalf("purge photo = %d %v", respPurge.StatusCode, outPurge)
	}
	assertPathNotExist(t, absPath)

	// Idempotent replay of the same purge key remains 200.
	respReplay, outReplay := e.do("POST", "/v2/recycle-bin/purge", tokOwnerA, "b3-purge-photo-1", map[string]any{
		"scope":      "photo",
		"version_id": verID,
	})
	if respReplay.StatusCode != 200 {
		t.Fatalf("purge photo replay = %d %v", respReplay.StatusCode, outReplay)
	}

	// Also verify character-scope purge removes unreferenced originals.
	verID2, _, _ := e.uploadDailyAsset(albumID, "b3-purge-up-2", "src:b3-purge-2", "角色独享原图", 44, 55, 66)
	asset2, err := e.srv.v2.store.GetAssetByVersion(verID2)
	if err != nil {
		t.Fatalf("GetAssetByVersion 2: %v", err)
	}
	absPath2, err := e.srv.v2.resolveStoredAsset(asset2)
	if err != nil {
		t.Fatalf("resolveStoredAsset 2: %v", err)
	}
	assertPathExists(t, absPath2)

	reqDelChar := e.albumRequest("DELETE", "/v2/characters/"+cid, tokOwnerA, "b3-del-char-1", map[string]any{
		"confirm_disconnect_bindings": true,
	})
	reqDelChar.Header.Set("If-Match", `"1"`)
	respDelChar, outDelChar := e.doReq(reqDelChar)
	if respDelChar.StatusCode != 200 {
		t.Fatalf("delete character = %d %v", respDelChar.StatusCode, outDelChar)
	}
	assertPathExists(t, absPath2)

	respPurgeChar, outPurgeChar := e.do("POST", "/v2/recycle-bin/purge", tokOwnerA, "b3-purge-char-1", map[string]any{
		"scope":        "character",
		"character_id": cid,
	})
	if respPurgeChar.StatusCode != 200 {
		t.Fatalf("purge character = %d %v", respPurgeChar.StatusCode, outPurgeChar)
	}
	assertPathNotExist(t, absPath2)
}

// TestV2PurgePreservesSharedOriginalFile verifies P1-04 scenario 2:
// when another non-purged asset shares the same storage_ref (reference count > 0),
// R23 purge preserves the physical original file on disk.
func TestV2PurgePreservesSharedOriginalFile(t *testing.T) {
	e := setupV2Env(t)
	e.srv.v2.genManual.Store(true)

	_, albumID := e.createAlbumCID(tokOwnerA, "b3-purge-shared-char", "共享原图测试")
	sharedImg := makePNGFor(t, 16, 16, 77, 88, 99)
	otherImg := makePNGFor(t, 16, 16, 12, 34, 56)

	// Import sharedImg as photo 1 (v1), then replace photo 1 with otherImg (v2),
	// leaving v1 as an archived non-purged row referencing sharedImg's storage_ref.
	resp1, out1 := e.importDaily(albumID, tokOwnerA, "b3-shared-1", "src:b3-shared-1", "共享图一", sharedImg)
	if resp1.StatusCode != 201 {
		t.Fatalf("import shared 1 = %d %v", resp1.StatusCode, out1)
	}
	d1 := e.data(resp1, out1)
	photo1 := d1["photo_id"].(string)
	ver1 := d1["version_id"].(string)

	respRep, outRep := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "b3-shared-rep", map[string]any{
		"source_ref":     "src:b3-shared-1",
		"purpose":        "daily",
		"sha256":         sha256Hex(otherImg),
		"visual_summary": "替换图",
		"photo_id":       photo1,
		"replace":        "true",
	}, otherImg)
	if respRep.StatusCode != 201 {
		t.Fatalf("replace photo 1 = %d %v", respRep.StatusCode, outRep)
	}

	// Now import sharedImg again under a new source_ref -> creates photo 2 (v3)
	// sharing the exact same storage_ref as archived v1.
	resp2, out2 := e.importDaily(albumID, tokOwnerA, "b3-shared-2", "src:b3-shared-2", "共享图二", sharedImg)
	if resp2.StatusCode != 201 {
		t.Fatalf("import shared 2 = %d %v", resp2.StatusCode, out2)
	}
	ver3 := e.data(resp2, out2)["version_id"].(string)

	a1, err := e.srv.v2.store.GetAssetByVersion(ver1)
	if err != nil {
		t.Fatalf("GetAssetByVersion v1: %v", err)
	}
	a3, err := e.srv.v2.store.GetAssetByVersion(ver3)
	if err != nil {
		t.Fatalf("GetAssetByVersion v3: %v", err)
	}
	if a1.StorageRef.String != a3.StorageRef.String {
		t.Fatalf("expected shared storage_ref, got %q vs %q", a1.StorageRef.String, a3.StorageRef.String)
	}
	absPath, err := e.srv.v2.resolveStoredAsset(a3)
	if err != nil {
		t.Fatalf("resolveStoredAsset: %v", err)
	}
	assertPathExists(t, absPath)

	// Delete and purge v3 -> v1 (archived, purged_ms IS NULL) still references
	// the same storage_ref, so the physical file must remain intact.
	reqDel := e.albumRequest("DELETE", "/v2/albums/"+albumID+"/photos/"+ver3, tokOwnerA, "b3-shared-del", nil)
	reqDel.Header.Set("If-Match", `"1"`)
	respDel, outDel := e.doReq(reqDel)
	if respDel.StatusCode != 200 {
		t.Fatalf("delete v3 = %d %v", respDel.StatusCode, outDel)
	}
	respPurge, outPurge := e.do("POST", "/v2/recycle-bin/purge", tokOwnerA, "b3-shared-purge", map[string]any{
		"scope":      "photo",
		"version_id": ver3,
	})
	if respPurge.StatusCode != 200 {
		t.Fatalf("purge v3 = %d %v", respPurge.StatusCode, outPurge)
	}
	assertPathExists(t, absPath)
}

// TestV2GenPublishRollbackAndSoftDeleteCleansGhostFile verifies P1-04 scenario 3a:
// 1) genPublish on a soft-deleted character removes newly copied finalAbs and staging dir;
// 2) genPublish on a soft-deleted character does NOT delete a pre-existing shared finalAbs;
// 3) genPublish on a rolled-back write transaction removes newly copied finalAbs while keeping staging.
func TestV2GenPublishRollbackAndSoftDeleteCleansGhostFile(t *testing.T) {
	t.Run("soft_delete_removes_new_final_and_staging", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		e := g.e

		imgNew := makePNGFor(t, 16, 16, 101, 102, 103)
		sha := sha256Hex(imgNew)
		taskID := v2store.NewID("g")
		leaseID := v2store.NewID("lease")

		now := e.srv.v2.nowMs()
		if err := e.srv.v2.genWriteTx(func(tx *v2store.WriteTx) error {
			if err := e.srv.v2.store.InsertGenerationTx(tx, v2store.GenerationRow{
				TaskID: taskID, OwnerID: spaceA, CharacterID: g.cid, AlbumID: g.albumID,
				GapDigest: "gap-b3-sd-1", TriggerKind: "missing", State: "queued",
				EstimateUnits: 100, QuotaDay: "2026-12-16", QuotaTimezone: "Asia/Shanghai",
				RequestJSON: sqlNullStr(`{"purpose":"daily","must":{"scene_tag":"desk"},"visual_intent":"test"}`),
				CreatedMs:   now, UpdatedMs: now,
			}); err != nil {
				return err
			}
			_, err := tx.Tx().Exec(`UPDATE generations SET state='downloaded', dispatched_ms=?, lease_id=?, lease_worker='w1', lease_expires_ms=? WHERE task_id=?`,
				now, leaseID, now+60000, taskID)
			return err
		}); err != nil {
			t.Fatalf("seed generation: %v", err)
		}

		// Stage output and set output_ref/output_sha256.
		relRef, gotSha, bad, err := e.srv.v2.genStoreOutput(taskID, leaseID, imgNew, "image/png")
		if err != nil || bad != "" || gotSha != sha || relRef == "" {
			t.Fatalf("genStoreOutput = (%q,%q,%q,%v)", relRef, gotSha, bad, err)
		}
		stagingDir := filepath.Join(e.dataDir, "v2", "generation-staging", taskID)
		assertPathExists(t, stagingDir)

		// Soft-delete the character before genPublish.
		charRow, err := e.srv.v2.store.GetCharacterByAlbum(spaceA, g.albumID)
		if err != nil {
			t.Fatalf("GetCharacterByAlbum: %v", err)
		}
		reqDel := e.albumRequest("DELETE", "/v2/characters/"+g.cid, tokOwnerA, "b3-sd-del", map[string]any{
			"confirm_disconnect_bindings": true,
		})
		reqDel.Header.Set("If-Match", fmt.Sprintf(`"%d"`, charRow.ProfileRevision))
		respDel, outDel := e.doReq(reqDel)
		if respDel.StatusCode != 200 {
			t.Fatalf("delete character = %d %v", respDel.StatusCode, outDel)
		}

		finalAbs, err := e.srv.v2.assetAbsPath(spaceA, g.cid, "daily", sha+".png")
		if err != nil {
			t.Fatalf("assetAbsPath: %v", err)
		}
		assertPathNotExist(t, finalAbs)

		state, err := e.srv.v2.genPublish(taskID, "downloaded", leaseID, false)
		if err != nil {
			t.Fatalf("genPublish: %v", err)
		}
		if state != "failed_consumed" {
			t.Fatalf("genPublish state = %q, want failed_consumed", state)
		}
		assertPathNotExist(t, finalAbs)
		assertPathNotExist(t, stagingDir)
	})

	t.Run("soft_delete_preserves_preexisting_shared_final", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		e := g.e

		imgShared := makePNGFor(t, 16, 16, 111, 122, 133)
		sha := sha256Hex(imgShared)
		respUp, outUp := e.importDaily(g.albumID, tokOwnerA, "b3-sd-shared-up", "src:b3-sd-shared", "已有共享图", imgShared)
		if respUp.StatusCode != 201 {
			t.Fatalf("import shared = %d %v", respUp.StatusCode, outUp)
		}
		finalAbs, err := e.srv.v2.assetAbsPath(spaceA, g.cid, "daily", sha+".png")
		if err != nil {
			t.Fatalf("assetAbsPath: %v", err)
		}
		assertPathExists(t, finalAbs)

		taskID := v2store.NewID("g")
		leaseID := v2store.NewID("lease")
		now := e.srv.v2.nowMs()
		if err := e.srv.v2.genWriteTx(func(tx *v2store.WriteTx) error {
			if err := e.srv.v2.store.InsertGenerationTx(tx, v2store.GenerationRow{
				TaskID: taskID, OwnerID: spaceA, CharacterID: g.cid, AlbumID: g.albumID,
				GapDigest: "gap-b3-sd-2", TriggerKind: "missing", State: "queued",
				EstimateUnits: 100, QuotaDay: "2026-12-16", QuotaTimezone: "Asia/Shanghai",
				RequestJSON: sqlNullStr(`{"purpose":"daily","must":{"scene_tag":"desk"},"visual_intent":"test"}`),
				CreatedMs:   now, UpdatedMs: now,
			}); err != nil {
				return err
			}
			_, err := tx.Tx().Exec(`UPDATE generations SET state='downloaded', dispatched_ms=?, lease_id=?, lease_worker='w1', lease_expires_ms=? WHERE task_id=?`,
				now, leaseID, now+60000, taskID)
			return err
		}); err != nil {
			t.Fatalf("seed generation: %v", err)
		}
		if _, _, bad, err := e.srv.v2.genStoreOutput(taskID, leaseID, imgShared, "image/png"); err != nil || bad != "" {
			t.Fatalf("genStoreOutput = (%q, %v)", bad, err)
		}
		stagingDir := filepath.Join(e.dataDir, "v2", "generation-staging", taskID)
		assertPathExists(t, stagingDir)

		charRow, err := e.srv.v2.store.GetCharacterByAlbum(spaceA, g.albumID)
		if err != nil {
			t.Fatalf("GetCharacterByAlbum: %v", err)
		}
		reqDel := e.albumRequest("DELETE", "/v2/characters/"+g.cid, tokOwnerA, "b3-sd-del-2", map[string]any{
			"confirm_disconnect_bindings": true,
		})
		reqDel.Header.Set("If-Match", fmt.Sprintf(`"%d"`, charRow.ProfileRevision))
		respDel, outDel := e.doReq(reqDel)
		if respDel.StatusCode != 200 {
			t.Fatalf("delete character = %d %v", respDel.StatusCode, outDel)
		}

		state, err := e.srv.v2.genPublish(taskID, "downloaded", leaseID, false)
		if err != nil {
			t.Fatalf("genPublish: %v", err)
		}
		if state != "failed_consumed" {
			t.Fatalf("genPublish state = %q, want failed_consumed", state)
		}
		// Pre-existing shared file must NOT be deleted; staging dir must be removed.
		assertPathExists(t, finalAbs)
		assertPathNotExist(t, stagingDir)
	})

	t.Run("tx_rollback_removes_new_final_keeps_staging", func(t *testing.T) {
		g := setupGenCtx(t, genTestStartMs)
		e := g.e

		imgRollback := makePNGFor(t, 16, 16, 141, 142, 143)
		sha := sha256Hex(imgRollback)
		taskID := v2store.NewID("g")
		leaseID := v2store.NewID("lease")
		now := e.srv.v2.nowMs()
		if err := e.srv.v2.genWriteTx(func(tx *v2store.WriteTx) error {
			if err := e.srv.v2.store.InsertGenerationTx(tx, v2store.GenerationRow{
				TaskID: taskID, OwnerID: spaceA, CharacterID: g.cid, AlbumID: g.albumID,
				GapDigest: "gap-b3-rb-1", TriggerKind: "missing", State: "queued",
				EstimateUnits: 100, QuotaDay: "2026-12-16", QuotaTimezone: "Asia/Shanghai",
				RequestJSON: sqlNullStr(`{"purpose":"daily","must":{"scene_tag":"desk"},"visual_intent":"test"}`),
				CreatedMs:   now, UpdatedMs: now,
			}); err != nil {
				return err
			}
			_, err := tx.Tx().Exec(`UPDATE generations SET state='downloaded', dispatched_ms=?, lease_id=?, lease_worker='w1', lease_expires_ms=? WHERE task_id=?`,
				now, leaseID, now+60000, taskID)
			return err
		}); err != nil {
			t.Fatalf("seed generation: %v", err)
		}
		if _, _, bad, err := e.srv.v2.genStoreOutput(taskID, leaseID, imgRollback, "image/png"); err != nil || bad != "" {
			t.Fatalf("genStoreOutput = (%q, %v)", bad, err)
		}
		stagingDir := filepath.Join(e.dataDir, "v2", "generation-staging", taskID)
		assertPathExists(t, stagingDir)

		finalAbs, err := e.srv.v2.assetAbsPath(spaceA, g.cid, "daily", sha+".png")
		if err != nil {
			t.Fatalf("assetAbsPath: %v", err)
		}

		// Force a DB rollback by passing a mismatched leaseID after setting a different
		// lease in DB? Note: genPublish checks row.LeaseID before copying, so we force
		// rollback inside tx by using an invalid state in DB via direct SQL after staging
		// OR by using a trigger? Even cleaner: create a temporary BEFORE INSERT trigger
		// on assets that raises ABORT, causing InsertAsset to fail and tx to rollback!
		if _, err := e.srv.v2.store.DB().Exec(`CREATE TEMP TRIGGER fail_b3_insert BEFORE INSERT ON assets BEGIN SELECT RAISE(ABORT, 'injected_b3_rollback'); END;`); err != nil {
			t.Fatalf("create trigger: %v", err)
		}
		defer func() {
			_, _ = e.srv.v2.store.DB().Exec(`DROP TRIGGER IF EXISTS temp.fail_b3_insert`)
		}()

		_, err = e.srv.v2.genPublish(taskID, "downloaded", leaseID, false)
		if err == nil {
			t.Fatalf("expected genPublish error on injected DB rollback, got nil")
		}
		// Newly copied finalAbs must be cleaned up; staging must stay for retry.
		assertPathNotExist(t, finalAbs)
		assertPathExists(t, stagingDir)
	})
}

// TestV2R07ImportRollbackCleansNewFileAndPreservesSharedFile verifies P1-04 scenario 3b:
// R07 cleans up a newly renamed finalPath when the DB transaction rolls back,
// and never deletes a pre-existing shared finalPath on rollback.
func TestV2R07ImportRollbackCleansNewFileAndPreservesSharedFile(t *testing.T) {
	e := setupV2Env(t)
	e.srv.v2.genManual.Store(true)

	cid, albumID := e.createAlbumCID(tokOwnerA, "b3-r07-rb-char", "R07回滚测试")
	imgNew := makePNGFor(t, 16, 16, 151, 152, 153)
	imgShared := makePNGFor(t, 16, 16, 161, 162, 163)
	imgOther := makePNGFor(t, 16, 16, 171, 172, 173)

	// 1. New file placed then DB rollback -> finalPath must NOT remain on disk.
	e.srv.v2.importHooks.afterPlaceBeforeCommit = func(tx *v2store.WriteTx) error {
		return fmt.Errorf("injected r07 rollback")
	}
	resp, out := e.importDaily(albumID, tokOwnerA, "b3-r07-fail-new", "src:b3-r07-new", "回滚新文件", imgNew)
	e.srv.v2.importHooks.afterPlaceBeforeCommit = nil
	if resp.StatusCode != 500 {
		t.Fatalf("r07 injected failure = %d %v, want 500", resp.StatusCode, out)
	}
	newFinalAbs, err := e.srv.v2.assetAbsPath(spaceA, cid, "daily", sha256Hex(imgNew)+".png")
	if err != nil {
		t.Fatalf("assetAbsPath new: %v", err)
	}
	assertPathNotExist(t, newFinalAbs)

	// 2. Pre-existing shared file + DB rollback -> finalPath must be preserved.
	resp1, out1 := e.importDaily(albumID, tokOwnerA, "b3-r07-shared-1", "src:b3-r07-s1", "共享原图", imgShared)
	if resp1.StatusCode != 201 {
		t.Fatalf("import shared = %d %v", resp1.StatusCode, out1)
	}
	photo1 := e.data(resp1, out1)["photo_id"].(string)
	// Replace photo1 with imgOther so imgShared stays archived (and not reused by FindCurrentAssetByContentTx).
	respRep, outRep := e.uploadPath("/v2/albums/"+albumID+"/photo-versions", tokOwnerA, "b3-r07-shared-rep", map[string]any{
		"source_ref":     "src:b3-r07-s1",
		"purpose":        "daily",
		"sha256":         sha256Hex(imgOther),
		"visual_summary": "替换图",
		"photo_id":       photo1,
		"replace":        "true",
	}, imgOther)
	if respRep.StatusCode != 201 {
		t.Fatalf("replace shared = %d %v", respRep.StatusCode, outRep)
	}
	sharedFinalAbs, err := e.srv.v2.assetAbsPath(spaceA, cid, "daily", sha256Hex(imgShared)+".png")
	if err != nil {
		t.Fatalf("assetAbsPath shared: %v", err)
	}
	assertPathExists(t, sharedFinalAbs)

	e.srv.v2.importHooks.afterPlaceBeforeCommit = func(tx *v2store.WriteTx) error {
		return fmt.Errorf("injected r07 shared rollback")
	}
	resp2, out2 := e.importDaily(albumID, tokOwnerA, "b3-r07-fail-shared", "src:b3-r07-s2", "回滚共享文件", imgShared)
	e.srv.v2.importHooks.afterPlaceBeforeCommit = nil
	if resp2.StatusCode != 500 {
		t.Fatalf("r07 shared rollback = %d %v, want 500", resp2.StatusCode, out2)
	}
	assertPathExists(t, sharedFinalAbs)
}

// TestV2GenerationStagingLifecycleCleanup verifies P1-04 scenario 4:
// generation-staging/{task_id} directories are removed when tasks reach terminal
// states (completed, failed_consumed, cancelled, R16 decisions) and orphan/terminal
// directories are swept on startup without touching in-flight or failed_uncertain tasks.
func TestV2GenerationStagingLifecycleCleanup(t *testing.T) {
	g := setupGenCtx(t, genTestStartMs)
	e := g.e

	makeStagingDir := func(taskID string) string {
		dir := filepath.Join(e.dataDir, "v2", "generation-staging", taskID)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir staging %s: %v", taskID, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "dummy.tmp"), []byte("x"), 0o644); err != nil {
			t.Fatalf("write staging dummy %s: %v", taskID, err)
		}
		return dir
	}

	seedTask := func(taskID, state, leaseID string) {
		now := e.srv.v2.nowMs()
		if err := e.srv.v2.genWriteTx(func(tx *v2store.WriteTx) error {
			if err := e.srv.v2.store.InsertGenerationTx(tx, v2store.GenerationRow{
				TaskID: taskID, OwnerID: spaceA, CharacterID: g.cid, AlbumID: g.albumID,
				GapDigest: "gap-" + taskID, TriggerKind: "missing", State: "queued",
				EstimateUnits: 100, QuotaDay: "2026-12-16", QuotaTimezone: "Asia/Shanghai",
				RequestJSON: sqlNullStr(`{"purpose":"daily","must":{"scene_tag":"desk"},"visual_intent":"test"}`),
				CreatedMs:   now, UpdatedMs: now,
			}); err != nil {
				return err
			}
			if state != "queued" || leaseID != "" {
				var l any
				if leaseID != "" {
					l = leaseID
				}
				_, err := tx.Tx().Exec(`UPDATE generations SET state=?, dispatched_ms=?, lease_id=?, lease_worker='w1', lease_expires_ms=? WHERE task_id=?`,
					state, now, l, now+60000, taskID)
				return err
			}
			return nil
		}); err != nil {
			t.Fatalf("seedTask %s: %v", taskID, err)
		}
	}

	// 1. Sync generation completes -> staging directory removed.
	g.addDefaultRefs()
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		return generationSubmitResult{Kind: genResultSync, Media: makePNGFor(t, 16, 16, 181, 182, 183), MimeType: "image/png"}
	})
	respReq, outReq := e.do("POST", "/v2/albums/"+g.albumID+"/generations", tokHost, "b3-stage-sync", genReqBody("kitchen", "dress01", "", "窗边测试图"))
	if respReq.StatusCode != 202 {
		t.Fatalf("request generation = %d %v", respReq.StatusCode, outReq)
	}
	syncTaskID := e.data(respReq, outReq)["task_id"].(string)
	if err := e.srv.v2.runGenerationTick(context.Background()); err != nil {
		t.Fatalf("runGenerationTick: %v", err)
	}
	rowSync, err := e.srv.v2.store.GetGenerationByID(syncTaskID)
	if err != nil || rowSync.State != "completed" {
		t.Fatalf("sync task = (%v, %v), want completed", rowSync, err)
	}
	assertPathNotExist(t, filepath.Join(e.dataDir, "v2", "generation-staging", syncTaskID))

	// 2. genFailLeased to terminal failed_consumed -> staging removed.
	failTaskID := v2store.NewID("g")
	failLease := v2store.NewID("lease")
	seedTask(failTaskID, "dispatched", failLease)
	failDir := makeStagingDir(failTaskID)
	if err := e.srv.v2.genFailLeased(failTaskID, failLease, []string{"dispatched"}, "failed_consumed", "provider_consumed_failure", e.srv.v2.nowMs()); err != nil {
		t.Fatalf("genFailLeased: %v", err)
	}
	assertPathNotExist(t, failDir)

	// 3. R16 close_consumed decision -> staging removed.
	closeTaskID := v2store.NewID("g")
	seedTask(closeTaskID, "failed_uncertain", "")
	closeDir := makeStagingDir(closeTaskID)
	reqClose := e.albumRequest("POST", "/v2/albums/"+g.albumID+"/generations/"+closeTaskID+"/decisions", tokOwnerA, "b3-r16-close", map[string]any{
		"resolution": "close_consumed",
		"evidence":   "confirmed",
	})
	reqClose.Header.Set("If-Match", `"1"`)
	respClose, outClose := e.doReq(reqClose)
	if respClose.StatusCode != 200 {
		t.Fatalf("R16 close_consumed = %d %v", respClose.StatusCode, outClose)
	}
	assertPathNotExist(t, closeDir)

	// 4. Startup orphan cleanup: removes missing & terminal task dirs, preserves in-flight & failed_uncertain.
	orphanDir := makeStagingDir("g-nonexistent-orphan")
	terminalID := v2store.NewID("g")
	seedTask(terminalID, "failed_consumed", "")
	terminalDir := makeStagingDir(terminalID)

	inflightID := v2store.NewID("g")
	seedTask(inflightID, "downloaded", "lease-inflight")
	inflightDir := makeStagingDir(inflightID)

	uncertainID := v2store.NewID("g")
	seedTask(uncertainID, "failed_uncertain", "")
	uncertainDir := makeStagingDir(uncertainID)

	e.srv.v2.cleanupOrphanGenerationStaging()

	assertPathNotExist(t, orphanDir)
	assertPathNotExist(t, terminalDir)
	assertPathExists(t, inflightDir)
	assertPathExists(t, uncertainDir)
}
