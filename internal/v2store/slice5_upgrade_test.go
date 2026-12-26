package v2store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSlice5UpgradeFromV2PreservesLegacyEvidenceAndRollbackFailsClosed is the
// slice 5 compatibility drill for the seven-table store: a v2 database holding
// source refs, original digests, version history, deliveries and generation
// history is upgraded in place to v5 without rewriting facts, and a newer
// schema version refuses to open without touching the file (rollback guard).
//
// Rework 1: the fixture is built from an isolated old data dir with real
// original files on disk. A byte-for-byte backup plus an isolated upgrade copy
// are taken first; before and after the upgrade the SHA-256 of the original
// bytes read back from disk (historical, current and reference assets) is
// matched against storage_ref, source_ref, revision, deliveries, generation
// history and the receipt ledger. The backup and the untouched original dir
// must hash identically afterwards.
func TestSlice5UpgradeFromV2PreservesLegacyEvidenceAndRollbackFailsClosed(t *testing.T) {
	dir := t.TempDir()
	oldDir := filepath.Join(dir, "old-data")
	dbPath := filepath.Join(oldDir, "v2", "tokilife_v2.db")
	raw := buildRawSchemaDB(t, dbPath, 2)
	now := int64(1797490900000)
	// The v3 migration compares the live lease against the migration clock; keep
	// the fixture lease in the future even when this test runs long after now.
	future := time.Now().Add(time.Hour).UnixMilli()

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := raw.Exec(q, args...); err != nil {
			t.Fatalf("fixture exec %q: %v", q, err)
		}
	}
	mustExec(`INSERT INTO characters (character_id, owner_id, display_name, album_id, album_mode, album_timezone, album_revision, life_revision, created_ms, updated_ms)
		VALUES ('c1','o1','小蓝','a1','standalone','Asia/Shanghai',3,2,?,?)`, now, now)
	mustExec(`INSERT INTO bindings (binding_id, owner_id, host_id, subject_digest, granted_ms, created_ms, updated_ms)
		VALUES ('b1','o1','host-dsh','subject-digest-1',?,?,?)`, now, now, now)
	mustExec(`INSERT INTO grants (binding_id, album_id, owner_id, scopes_json, is_default, granted_ms, created_ms, updated_ms)
		VALUES ('b1','a1','o1','["read","deliver","request_image"]',1,?,?,?)`, now, now, now)

	// Real original bytes for a historical daily version, the current daily
	// version and a face reference image. Digests in the DB are computed from
	// these bytes, never compared only as database strings.
	oldBytes := []byte("\x89PNG\r\n\x1a\nlegacy-daily-old-v1-" + strings.Repeat("old-bytes|", 16))
	newBytes := []byte("\x89PNG\r\n\x1a\nlegacy-daily-new-v2-" + strings.Repeat("new-bytes|", 16))
	refBytes := []byte("\x89PNG\r\n\x1a\nlegacy-face-reference-" + strings.Repeat("ref-bytes|", 16))
	sumOf := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	writeOriginal := func(rel string, b []byte) {
		t.Helper()
		p := filepath.Join(oldDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	shaOld, shaNew, shaRef := sumOf(oldBytes), sumOf(newBytes), sumOf(refBytes)
	refOld := "storage/o1/c1/assets/daily/" + shaOld + ".png"
	refNew := "storage/o1/c1/assets/daily/" + shaNew + ".png"
	refRef := "storage/o1/c1/assets/reference/" + shaRef + ".png"
	writeOriginal(refOld, oldBytes)
	writeOriginal(refNew, newBytes)
	writeOriginal(refRef, refBytes)

	mustExec(`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
		media_type, purpose, scene_tag, time_slot, source_ref, visual_summary, character_note,
		availability, revision, tags_json, created_ms, updated_ms)
		VALUES ('v-old','o1','c1','a1','p1',?,?,'image','daily','bed','morning',
		'import:legacy-old','卧室晨光旧版','清晨窗边', 'archived', 1, '["旧版"]', ?, ?)`,
		shaOld, refOld, now-3000, now-2000)
	mustExec(`INSERT INTO assets (version_id, owner_id, character_id, album_id, photo_id, sha256, storage_ref,
		media_type, purpose, scene_tag, time_slot, source_ref, visual_summary, character_note,
		availability, revision, tags_json, created_ms, updated_ms)
		VALUES ('v-new','o1','c1','a1','p1',?,?,'image','daily','bed','morning',
		'import:legacy-new','卧室晨光新版','窗边更新', 'current', 2, '["新版","窗边"]', ?, ?)`,
		shaNew, refNew, now-1000, now)
	mustExec(`INSERT INTO assets (version_id, owner_id, character_id, photo_id, sha256, storage_ref,
		media_type, purpose, reference_kind, source_ref, visual_summary, availability, revision,
		tags_json, created_ms, updated_ms)
		VALUES ('v-ref','o1','c1','pref',?,?,'image','reference','face',
		'import:face-ref','面部参考','current', 1, '[]', ?, ?)`, shaRef, refRef, now-500, now-500)

	// Pre-v3 deliveries: unknown + best_effort + handed_off_ms migrates to
	// handed_off; confirmed channel, released and live reserved stay as-is.
	mustExec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		kind, session_ref, status, evidence_level, handed_off_ms, confirmed_ms, lease_expires_ms, created_ms, updated_ms)
		VALUES ('d-conf','o1','c1','a1','b1','v-new','daily','sess-1','confirmed','channel',?,?,NULL,?,?)`,
		now-800, now-700, now-900, now-600)
	mustExec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		kind, session_ref, status, evidence_level, handed_off_ms, lease_expires_ms, created_ms, updated_ms)
		VALUES ('d-hand','o1','c1','a1','b1','v-old','daily','sess-2','unknown','best_effort',?,NULL,?,?)`,
		now-500, now-550, now-400)
	mustExec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		kind, session_ref, status, lease_expires_ms, created_ms, updated_ms)
		VALUES ('d-res','o1','c1','a1','b1','v-new','daily','sess-3','reserved',?,?,?)`,
		future, now-200, now-100)
	mustExec(`INSERT INTO deliveries (delivery_id, owner_id, character_id, album_id, binding_id, version_id,
		kind, session_ref, status, created_ms, updated_ms)
		VALUES ('d-rel','o1','c1','a1','b1','v-old','daily','sess-4','released',?,?)`, now-300, now-250)

	// Generation history: one completed paid task and one refunded failure.
	mustExec(`INSERT INTO generations (task_id, owner_id, character_id, album_id, gap_digest, trigger_kind, state,
		consent_snapshot_json, provider_ref, model, dispatch_key, remote_job_id, output_version_id, estimate_units,
		quota_day, quota_timezone, dispatched_ms, reason, created_ms, updated_ms)
		VALUES ('g-done','o1','c1','a1','gap-old','agent','completed','{"notice":"v1"}','stub','stub-image-v1',
		'gdk_old_1','job-old-1','v-new',700,'2026-12-14','Asia/Shanghai',?,?,?,?)`,
		now-2000, "", now-2500, now-1500)
	mustExec(`INSERT INTO generations (task_id, owner_id, character_id, album_id, gap_digest, trigger_kind, state,
		dispatch_key, estimate_units, quota_day, quota_timezone, dispatched_ms, quota_released_ms, reason,
		created_ms, updated_ms)
		VALUES ('g-refund','o1','c1','a1','gap-old-2','missing','failed_refundable','gdk_old_2',300,
		'2026-12-14','Asia/Shanghai',?,?,?,?,?)`, now-1400, now-1300, "provider rejected", now-1600, now-1250)

	mustExec(`INSERT INTO operations (principal_key, idempotency_key, fingerprint, action, decision,
		target_type, target_id, source, evidence_json, result_code, created_ms, updated_ms)
		VALUES ('host:host-dsh:subject-digest-1','op-old-1','fp-old','delivery.create','applied',
		'delivery','d-conf','host','{"channel":"confirmed"}','ok',?,?)`, now-800, now-700)

	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	// Read-only baseline of the isolated old data dir (DB + three original files).
	baseline := hashTree(t, oldDir)
	if len(baseline) != 4 {
		t.Fatalf("baseline should contain one DB plus three original files, got %v", baseline)
	}
	for _, rel := range []string{refOld, refNew, refRef} {
		if baseline[filepath.ToSlash(rel)] == "" {
			t.Fatalf("baseline missing original file %s: %v", rel, baseline)
		}
	}
	// Backup, then upgrade an isolated copy. The backup must equal the baseline
	// before anything opens the upgrade copy.
	backupDir := filepath.Join(dir, "backup")
	upgradeDir := filepath.Join(dir, "upgrade")
	copyTree(t, oldDir, backupDir)
	copyTree(t, oldDir, upgradeDir)
	assertSameTree(t, "backup copy vs baseline", baseline, hashTree(t, backupDir))

	upgradeDB := filepath.Join(upgradeDir, "v2", "tokilife_v2.db")
	store, err := Open(upgradeDB)
	if err != nil {
		t.Fatalf("Open v2→v5: %v", err)
	}
	ver, err := store.SchemaVersion()
	if err != nil || ver != 5 {
		t.Fatalf("schema version = %d err=%v, want 5", ver, err)
	}
	tables, err := store.TableNames()
	if err != nil {
		t.Fatal(err)
	}
	wantTables := []string{"assets", "bindings", "characters", "deliveries", "generations", "grants", "operations"}
	if strings.Join(tables, ",") != strings.Join(wantTables, ",") {
		t.Fatalf("tables = %v, want %v", tables, wantTables)
	}

	// Source refs, digests, version history and notes survive verbatim.
	type assetRow struct {
		versionID, sha, storageRef, sourceRef, summary, note, availability string
		revision                                                           int
	}
	rows, err := store.DB().Query(`SELECT version_id, sha256, storage_ref, source_ref, visual_summary, COALESCE(character_note,''), availability, revision
		FROM assets WHERE owner_id='o1' AND photo_id='p1' ORDER BY version_id`)
	if err != nil {
		t.Fatal(err)
	}
	var gotAssets []assetRow
	for rows.Next() {
		var a assetRow
		if err := rows.Scan(&a.versionID, &a.sha, &a.storageRef, &a.sourceRef, &a.summary, &a.note, &a.availability, &a.revision); err != nil {
			t.Fatal(err)
		}
		gotAssets = append(gotAssets, a)
	}
	rows.Close()
	if len(gotAssets) != 2 ||
		gotAssets[0].versionID != "v-new" || gotAssets[0].sha != shaNew || gotAssets[0].storageRef != refNew ||
		gotAssets[0].sourceRef != "import:legacy-new" || gotAssets[0].revision != 2 || gotAssets[0].availability != "current" ||
		gotAssets[1].versionID != "v-old" || gotAssets[1].sha != shaOld || gotAssets[1].storageRef != refOld ||
		gotAssets[1].sourceRef != "import:legacy-old" || gotAssets[1].availability != "archived" || gotAssets[1].revision != 1 {
		t.Fatalf("assets after upgrade = %+v", gotAssets)
	}
	var refSHA, refStorage, refScope string
	var refRevision int
	if err := store.DB().QueryRow(`SELECT sha256, storage_ref, source_ref, revision FROM assets WHERE version_id='v-ref'`).
		Scan(&refSHA, &refStorage, &refScope, &refRevision); err != nil {
		t.Fatal(err)
	}
	if refSHA != shaRef || refStorage != refRef || refScope != "import:face-ref" || refRevision != 1 {
		t.Fatalf("reference asset changed: sha=%s storage=%s source=%s rev=%d", refSHA, refStorage, refScope, refRevision)
	}

	// Read the original bytes back from the upgraded copy and recompute SHA-256
	// from the files themselves; this ties bytes ↔ storage_ref ↔ sha256 for the
	// historical, current and reference assets.
	wantBytes := map[string][]byte{"v-old": oldBytes, "v-new": newBytes, "v-ref": refBytes}
	wantRef := map[string]string{"v-old": refOld, "v-new": refNew, "v-ref": refRef}
	for _, vid := range []string{"v-old", "v-new", "v-ref"} {
		var sha, storageRef string
		if err := store.DB().QueryRow(`SELECT sha256, storage_ref FROM assets WHERE version_id=?`, vid).Scan(&sha, &storageRef); err != nil {
			t.Fatal(err)
		}
		if storageRef != wantRef[vid] {
			t.Fatalf("%s storage_ref = %s, want %s", vid, storageRef, wantRef[vid])
		}
		filePath := filepath.Join(upgradeDir, filepath.FromSlash(storageRef))
		gotBytes, err := os.ReadFile(filePath)
		if err != nil {
			t.Fatalf("%s original file unreadable after upgrade: %v", vid, err)
		}
		gotSum := sha256.Sum256(gotBytes)
		if hex.EncodeToString(gotSum[:]) != sha {
			t.Fatalf("%s disk SHA-256 %s != assets.sha256 %s", vid, hex.EncodeToString(gotSum[:]), sha)
		}
		if string(gotBytes) != string(wantBytes[vid]) || sha != sumOf(wantBytes[vid]) {
			t.Fatalf("%s original bytes changed by upgrade", vid)
		}
	}

	// Deliveries: evidence and timestamps preserved; legacy unknown+best_effort
	// handed-off row migrates to handed_off, and only the live lease occupies.
	type deliveryRow struct {
		status, level, photoID, reason string
		evidenceJSON                   sql.NullString
		handedOff, confirmed           sql.NullInt64
		occupied                       int
	}
	loadDelivery := func(id string) deliveryRow {
		var d deliveryRow
		if err := store.DB().QueryRow(`SELECT status, COALESCE(evidence_level,''), COALESCE(photo_id,''), COALESCE(reason,''),
			evidence_json, handed_off_ms, confirmed_ms, occupied FROM deliveries WHERE delivery_id=?`, id).
			Scan(&d.status, &d.level, &d.photoID, &d.reason, &d.evidenceJSON, &d.handedOff, &d.confirmed, &d.occupied); err != nil {
			t.Fatalf("load delivery %s: %v", id, err)
		}
		return d
	}
	dConf := loadDelivery("d-conf")
	if dConf.status != "confirmed" || dConf.level != "channel" || dConf.photoID != "p1" || dConf.occupied != 0 ||
		!dConf.handedOff.Valid || dConf.handedOff.Int64 != now-800 || !dConf.confirmed.Valid || dConf.confirmed.Int64 != now-700 {
		t.Fatalf("d-conf after upgrade = %+v", dConf)
	}
	dHand := loadDelivery("d-hand")
	if dHand.status != "handed_off" || dHand.level != "best_effort" || dHand.photoID != "p1" || dHand.occupied != 0 ||
		!dHand.handedOff.Valid || dHand.handedOff.Int64 != now-500 || dHand.confirmed.Valid {
		t.Fatalf("d-hand after upgrade = %+v", dHand)
	}
	dRes := loadDelivery("d-res")
	if dRes.status != "reserved" || dRes.occupied != 1 || dRes.photoID != "p1" || dRes.confirmed.Valid || dRes.handedOff.Valid {
		t.Fatalf("d-res after upgrade = %+v", dRes)
	}
	dRel := loadDelivery("d-rel")
	if dRel.status != "released" || dRel.occupied != 0 || dRel.photoID != "p1" {
		t.Fatalf("d-rel after upgrade = %+v", dRel)
	}

	// Generation history survives with v4 defaults for new execution columns.
	var gState, gDispatch, gJobID, gOutput, gQuotaDay, gConsent string
	var gEstimate, gRevision, gPollAttempts int64
	var gDispatched, gReleased sql.NullInt64
	var gLease, gOutputRef, gRequestJSON sql.NullString
	if err := store.DB().QueryRow(`SELECT state, dispatch_key, remote_job_id, output_version_id, quota_day,
		consent_snapshot_json, estimate_units, dispatched_ms, quota_released_ms, revision, poll_attempts,
		lease_id, output_ref, request_json FROM generations WHERE task_id='g-done'`).
		Scan(&gState, &gDispatch, &gJobID, &gOutput, &gQuotaDay, &gConsent, &gEstimate, &gDispatched, &gReleased,
			&gRevision, &gPollAttempts, &gLease, &gOutputRef, &gRequestJSON); err != nil {
		t.Fatal(err)
	}
	if gState != "completed" || gDispatch != "gdk_old_1" || gJobID != "job-old-1" || gOutput != "v-new" ||
		gQuotaDay != "2026-12-14" || gConsent != `{"notice":"v1"}` || gEstimate != 700 ||
		!gDispatched.Valid || gDispatched.Int64 != now-2000 || gReleased.Valid ||
		gRevision != 1 || gPollAttempts != 0 || gLease.Valid || gOutputRef.Valid || gRequestJSON.Valid {
		t.Fatalf("g-done after upgrade: state=%s dispatch=%s job=%s output=%s quota=%s consent=%s est=%d disp=%v rel=%v rev=%d polls=%d lease=%v out=%v req=%v",
			gState, gDispatch, gJobID, gOutput, gQuotaDay, gConsent, gEstimate, gDispatched, gReleased,
			gRevision, gPollAttempts, gLease, gOutputRef, gRequestJSON)
	}
	if err := store.DB().QueryRow(`SELECT state, quota_released_ms, dispatch_key, estimate_units FROM generations WHERE task_id='g-refund'`).
		Scan(&gState, &gReleased, &gDispatch, &gEstimate); err != nil {
		t.Fatal(err)
	}
	if gState != "failed_refundable" || !gReleased.Valid || gReleased.Int64 != now-1300 || gDispatch != "gdk_old_2" || gEstimate != 300 {
		t.Fatalf("g-refund after upgrade: state=%s released=%v dispatch=%s est=%d", gState, gReleased, gDispatch, gEstimate)
	}

	// Receipt ledger survives and keeps the same principal/key identity.
	var opFingerprint, opEvidence string
	if err := store.DB().QueryRow(`SELECT fingerprint, evidence_json FROM operations WHERE principal_key='host:host-dsh:subject-digest-1' AND idempotency_key='op-old-1'`).
		Scan(&opFingerprint, &opEvidence); err != nil {
		t.Fatal(err)
	}
	if opFingerprint != "fp-old" || opEvidence != `{"channel":"confirmed"}` {
		t.Fatalf("operation row changed: fp=%s evidence=%s", opFingerprint, opEvidence)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// The untouched original dir and the backup must still hash exactly like the
	// pre-upgrade baseline; in the upgraded copy only the DB file may differ.
	assertSameTree(t, "isolated original after upgrade", baseline, hashTree(t, oldDir))
	assertSameTree(t, "backup after upgrade", baseline, hashTree(t, backupDir))
	upgraded := hashTree(t, upgradeDir)
	dbRel := filepath.ToSlash(filepath.Join("v2", "tokilife_v2.db"))
	for rel, sum := range baseline {
		if rel == dbRel {
			continue
		}
		if upgraded[rel] != sum {
			t.Fatalf("upgraded copy changed original file %s: %s → %s", rel, sum, upgraded[rel])
		}
	}

	// Rollback guard: simulate a database already at a newer schema version
	// (e.g. a newer build wrote it) and confirm Open refuses without writing.
	futurePath := filepath.Join(dir, "newer", "tokilife_v2.db")
	futureStore, err := Open(futurePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := futureStore.DB().Exec(`INSERT INTO characters (character_id, owner_id, display_name, created_ms, updated_ms)
		VALUES ('c9','o1','回滚哨兵',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err := futureStore.Close(); err != nil {
		t.Fatal(err)
	}
	rawFuture, err := sql.Open("sqlite", "file:"+futurePath+"?_pragma=busy_timeout%3d5000")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawFuture.Exec(`PRAGMA user_version = 6`); err != nil {
		t.Fatal(err)
	}
	if err := rawFuture.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(futurePath)
	if err != nil {
		t.Fatal(err)
	}
	beforeSum := sha256.Sum256(before)
	if _, err := Open(futurePath); err == nil || !strings.Contains(err.Error(), "unexpected schema version 6") {
		t.Fatalf("Open newer schema err = %v, want unexpected schema version 6", err)
	}
	after, err := os.ReadFile(futurePath)
	if err != nil {
		t.Fatal(err)
	}
	afterSum := sha256.Sum256(after)
	if hex.EncodeToString(beforeSum[:]) != hex.EncodeToString(afterSum[:]) {
		t.Fatalf("failed rollback-open modified database file")
	}
}

// hashTree returns rel-path (slash form) → SHA-256 of every file under root,
// computed read-only from the file bytes.
func hashTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatalf("hash tree %s: %v", root, err)
	}
	return out
}

// copyTree makes a byte-for-byte file copy of src into dst.
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		out, err := os.Create(target)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	})
	if err != nil {
		t.Fatalf("copy tree %s → %s: %v", src, dst, err)
	}
}

func assertSameTree(t *testing.T, label string, want, got map[string]string) {
	t.Helper()
	if len(want) != len(got) {
		t.Fatalf("%s: file count changed %d → %d", label, len(want), len(got))
	}
	for rel, sum := range want {
		if got[rel] != sum {
			t.Fatalf("%s: file %s changed: %s → %s", label, rel, sum, got[rel])
		}
	}
}
