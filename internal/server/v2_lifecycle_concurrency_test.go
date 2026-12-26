package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/frameless-lab/tokilife/internal/v2store"
)

type lifeCase struct {
	*v2TestEnv
	cid, album, vid string
}

func newLifeCase(t *testing.T) lifeCase {
	e := setupV2Env(t)
	e.srv.v2.stopGenerationEngine()
	cid, album := e.createAlbumCID(tokOwnerA, "create", "test")
	vid, _, _ := e.uploadDailyAsset(album, "first", "first", "first", 1, 2, 3)
	return lifeCase{e, cid, album, vid}
}

func (x lifeCase) profile() string { return "/v2/characters/" + x.cid }

func (x lifeCase) photos() string { return "/v2/albums/" + x.album + "/photos/" }

func (x lifeCase) batchPath() string { return binPath + "/characters/" + x.cid + "/restore" }

func (x lifeCase) singlePath() string { return binPath + "/photos/" + x.vid + "/restore" }

func (x lifeCase) bin() map[string]any { return x.life("GET", binPath, "", 0, nil, 200, "") }

func (x lifeCase) remove(rev int) lifeResult {
	x.t.Helper()
	d := x.life("DELETE", x.profile(), fmt.Sprintf("del-%d", rev), rev, lifeResult{"confirm_disconnect_bindings": true}, 200, "")
	if d["mode"] != "moved_to_recycle_bin" || d["delete_batch_id"] == nil {
		x.t.Fatal(d)
	}
	return lifeResult{"delete_batch_id": d["delete_batch_id"]}
}

func (x lifeCase) asset(vid, state string) *v2store.AssetRow {
	x.t.Helper()
	a, err := x.srv.v2.store.GetAssetByVersion(vid)
	if err != nil || a.Availability != state || a.PurgedMs.Valid || a.RemovedMs.Valid != (state == "removed") {
		x.t.Fatalf("%s want %s: %+v %v", vid, state, a, err)
	}
	return a
}

func (x lifeCase) count(want int, query string, args ...any) {
	x.t.Helper()
	var got int
	if err := x.srv.v2.store.DB().QueryRow(query, args...).Scan(&got); err != nil || got != want {
		x.t.Fatalf("%s got %d want %d: %v", query, got, want, err)
	}
}

// Reading the body follows authentication. The next connection R19 takes
// is for BEGIN IMMEDIATE while it owns the store's writer mutex.
type lifeBody struct {
	io.ReadCloser
	started chan struct{}
}

func (b *lifeBody) Read(p []byte) (int, error) {
	if b.started != nil {
		close(b.started)
		b.started = nil
	}
	return b.ReadCloser.Read(p)
}

func (x lifeCase) raceDelete(second *http.Request, ready func() bool, status int, code string) {
	x.t.Helper()
	db := x.srv.v2.store.DB()
	// Keep a WAL snapshot readable for the contender while SQLite holds
	// R19 at BEGIN. No production hooks or changes to the schema.
	db.SetMaxOpenConns(3)
	defer db.SetMaxOpenConns(1)
	lock, err := db.Begin()
	if err != nil {
		x.t.Fatal(err)
	}
	defer lock.Rollback()
	handler := x.srv.Handler()
	start := func(r *http.Request) <-chan *httptest.ResponseRecorder {
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { w := httptest.NewRecorder(); handler.ServeHTTP(w, r); done <- w }()
		return done
	}
	wait := func(label string, done <-chan *httptest.ResponseRecorder, ok func() bool) {
		x.t.Helper()
		timeout := time.After(3 * time.Second)
		for !ok() {
			select {
			case w := <-done:
				x.t.Fatalf("%s returned early: %d %s", label, w.Code, w.Body)
			case <-timeout:
				x.t.Fatalf("timeout waiting for %s", label)
			case <-time.After(time.Millisecond):
			}
		}
	}
	r := x.albumRequest("DELETE", x.profile(), tokOwnerA, "concurrent-delete", lifeResult{"confirm_disconnect_bindings": true})
	r.Header.Set("If-Match", `"1"`)
	body := make(chan struct{})
	r.Body = &lifeBody{r.Body, body}
	first := start(r)
	wait("R19 transaction", first, func() bool {
		select {
		case <-body:
			return db.Stats().InUse == 2
		default:
			return false
		}
	})
	next := start(second)
	wait(second.URL.Path, next, ready)
	if err := lock.Rollback(); err != nil {
		x.t.Fatal(err)
	}
	w := <-first
	if w.Code != 200 || !strings.Contains(w.Body.String(), "moved_to_recycle_bin") {
		x.t.Fatalf("R19 %d %s", w.Code, w.Body)
	}
	w = <-next
	var out map[string]any
	if json.Unmarshal(w.Body.Bytes(), &out) != nil || w.Code != status || errCode(out) != code {
		x.t.Fatalf("contender %d %s", w.Code, w.Body)
	}
}

func TestLifeStagedImportVsDelete(t *testing.T) {
	x := newLifeCase(t)
	img := makePNGFor(t, 16, 16, 7, 8, 9)
	data, ct := encodeMultipartUpload(t, dailyUploadFields(img, "late", "late"), "file", "photo.png", img)
	r := x.albumRequest("POST", "/v2/albums/"+x.album+"/photo-versions", tokOwnerA, "late", nil)
	r.Body = io.NopCloser(bytes.NewReader(data))
	r.ContentLength = int64(len(data))
	r.Header.Set("Content-Type", ct)
	dir, err := x.srv.v2.ensureAssetDir(spaceA, x.cid, "daily")
	if err != nil {
		t.Fatal(err)
	}
	x.raceDelete(r, func() bool {
		paths, _ := filepath.Glob(filepath.Join(dir, ".import-*.tmp"))
		if len(paths) != 1 {
			return false
		}
		staged, err := os.ReadFile(paths[0])
		return err == nil && bytes.Equal(staged, img)
	}, 404, "not_found")
	x.count(0, "SELECT count(*) FROM assets WHERE character_id=? AND (availability='current' OR source_ref='late')", x.cid)
	if paths, err := filepath.Glob(filepath.Join(dir, ".import-*.tmp")); err != nil || len(paths) != 0 {
		t.Fatal(paths, err)
	}
}

func TestLifeGrantVsDelete(t *testing.T) {
	x := newLifeCase(t)
	id, proof := x.requestProofFor(tokHost, "proof", "link", spaceA)
	r := x.albumRequest("PUT", "/v2/me/bindings/"+id, tokOwnerA, "link", lifeResult{"proof": proof, "mode": "link", "grants": []lifeResult{{"album_id": x.album, "scopes": `["read"]`, "is_default": true}}})
	r.Header.Set("If-None-Match", "*")
	v := x.srv.v2
	x.raceDelete(r, func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.proofs[proofDigestOf(proof)].consumed
	}, 422, "invalid_argument")
	x.count(0, "SELECT count(*) FROM grants WHERE album_id=? AND revoked_ms IS NULL", x.album)
	x.count(0, "SELECT count(*) FROM bindings WHERE binding_id=?", id)
}

func lifeTask(t *testing.T) (*genTestCtx, string) {
	g := setupGenCtx(t, genTestStartMs)
	g.addDefaultRefs()
	resp, out := g.request("task", tokHost, genReqBody("kitchen", "dress01", "", "test"))
	return g, gen202(t, resp, out)["task_id"].(string)
}

func TestLifeClaimBeforeDelete(t *testing.T) {
	g, id := lifeTask(t)
	v := g.e.srv.v2
	lease, err := v.genClaimNext()
	if err != nil || lease == nil || lease.TaskID != id {
		t.Fatal(lease, err)
	}
	prep, reason, err := v.genPrepareSubmission(lease)
	if err != nil || reason != "" || prep == nil {
		t.Fatal(reason, err)
	}
	x := lifeCase{g.e, g.cid, g.albumID, ""}
	x.remove(1)
	permit, reason, err := v.genAuthorizeDispatch(lease, prep)
	if err != nil || permit != nil || reason != "lease_conflict" {
		t.Fatal(permit, reason, err)
	}
	g.tick()
	row := g.genRow(id)
	n, u, err := v.store.DayOccupancy(spaceA, g.albumID, row.QuotaDay, "")
	if err != nil || n != 0 || u != 0 || row.State != "cancelled" || row.DispatchedMs.Valid || row.LeaseID.Valid || g.mock.submits() != 0 {
		t.Fatalf("%+v quota %d %d %v", row, n, u, err)
	}
}

func lifeLateCompletion(t *testing.T, restore bool) {
	t.Helper()
	g, id := lifeTask(t)
	x := lifeCase{g.e, g.cid, g.albumID, ""}
	img := makePNGFor(t, 32, 32, 4, 5, 6)
	var dispatched *v2store.GenerationRow
	g.mock.setSubmit(func(req generationSubmitRequest) generationSubmitResult {
		dispatched = g.genRow(id)
		if dispatched.State != "dispatched" || !dispatched.DispatchedMs.Valid {
			t.Fatal(dispatched)
		}
		batch := x.remove(1)
		if restore {
			x.life("POST", x.batchPath(), "restore", 0, batch, 200, "")
		}
		return genSubmitSyncPNG(img)(req)
	})
	g.tick()
	row := g.genRow(id)
	c, err := x.srv.v2.store.GetCharacterDB(spaceA, x.cid)
	if err != nil || c.DeletedMs.Valid == restore || c.LifecycleEpoch != row.CharacterLifecycleEpoch+1 {
		t.Fatal(c, row, err)
	}
	n, u, err := x.srv.v2.store.DayOccupancy(spaceA, x.album, row.QuotaDay, "")
	if err != nil || n != 1 || u != dispatched.EstimateUnits || row.DispatchedMs != dispatched.DispatchedMs || row.QuotaReleasedMs.Valid || row.State != "failed_consumed" || row.Reason.String != "character_lifecycle_changed" || row.OutputVersionID.Valid {
		t.Fatalf("%+v quota %d %d %v", row, n, u, err)
	}
	g.tick()
	if g.mock.submits() != 1 || g.genRow(id).Revision != row.Revision || g.genAssetCountBySource(t, "generation:"+id) != 0 {
		t.Fatal("late output retried or published")
	}
	x.count(0, "SELECT count(*) FROM assets WHERE character_id=? AND purpose!='reference' AND availability='current'", x.cid)
}

func TestLifeDispatchedAfterDelete(t *testing.T) { lifeLateCompletion(t, false) }

func TestLifeDispatchedAfterRestore(t *testing.T) { lifeLateCompletion(t, true) }

func TestLifeSecondBatchExcludesDetachedPhoto(t *testing.T) {
	x := newLifeCase(t)
	b, _, _ := x.uploadDailyAsset(x.album, "b", "b", "b", 7, 8, 9)
	first := x.remove(1)
	x.life("POST", x.singlePath(), "one", 0, lifeResult{"restore_character": true}, 200, "")
	x.asset(x.vid, "current")
	detached := x.asset(b, "removed")
	if detached.DeleteBatchID.Valid {
		t.Fatal(detached)
	}
	second := x.remove(3)
	if reflect.DeepEqual(first, second) || x.asset(x.vid, "removed").DeleteBatchID.String != second["delete_batch_id"] {
		t.Fatal(first, second)
	}
	x.life("POST", x.batchPath(), "two", 0, second, 200, "")
	x.asset(x.vid, "current")
	if !reflect.DeepEqual(detached, x.asset(b, "removed")) {
		t.Fatal("detached photo changed")
	}
}

func (x lifeCase) missing(vid string) {
	x.t.Helper()
	path, err := x.srv.v2.resolveStoredAsset(x.asset(vid, "removed"))
	if err != nil {
		x.t.Fatal(err)
	}
	if err := os.Rename(path, path+".missing"); err != nil {
		x.t.Fatal(err)
	}
}

func (x lifeCase) conflict(vid string) {
	x.t.Helper()
	// An inconsistent historical current cannot be created via today's R07
	// while deleted. Insert a different version without bypassing the index.
	_, err := x.srv.v2.store.DB().Exec(`INSERT INTO assets(version_id,owner_id,character_id,album_id,photo_id,sha256,storage_ref,media_type,purpose,reference_kind,source_ref,visual_summary,created_ms,updated_ms)
 SELECT 'new-current',owner_id,character_id,album_id,photo_id,sha256,storage_ref,media_type,purpose,reference_kind,'replacement',visual_summary,created_ms,updated_ms FROM assets WHERE version_id=?`, vid)
	if err != nil {
		x.t.Fatal(err)
	}
	x.asset("new-current", "current")
}

func (x lifeCase) rejectRestores(batch lifeResult, code string, vids ...string) {
	x.t.Helper()
	before := x.bin()
	for _, r := range []struct {
		path string
		body lifeResult
	}{{x.batchPath(), batch}, {x.singlePath(), lifeResult{"restore_character": true}}} {
		x.life("POST", r.path, "reject-"+r.path, 0, r.body, 409, code)
		if after := x.bin(); !reflect.DeepEqual(before, after) {
			x.t.Fatal(before, after)
		}
		x.count(1, "SELECT count(*) FROM characters WHERE character_id=? AND deleted_ms IS NOT NULL AND delete_batch_id=? AND profile_revision=2", x.cid, batch["delete_batch_id"])
		for _, vid := range vids {
			a := x.asset(vid, "removed")
			if a.DeleteBatchID.String != batch["delete_batch_id"] || a.Revision != 2 {
				x.t.Fatal(a)
			}
		}
	}
}

func TestLifeMissingOnDisk(t *testing.T) {
	x := newLifeCase(t)
	batch := x.remove(1)
	x.missing(x.vid)
	photo := x.bin()["photos"].([]any)[0].(map[string]any)
	if photo["version_id"] != x.vid || photo["original_available"] != false {
		t.Fatal(photo)
	}
	x.rejectRestores(batch, "original_unavailable", x.vid)
	x.life("GET", x.photos()+x.vid+"/media?include_removed=1", "", 0, nil, 410, "media_missing")
}

func TestLifeCorruptedOriginalRejectedOnRestore(t *testing.T) {
	x := newLifeCase(t)
	batch := x.remove(1)
	path, err := x.srv.v2.resolveStoredAsset(x.asset(x.vid, "removed"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("corrupted-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	// List view uses lightweight presence check; full hash+decode check runs on restore.
	photo := x.bin()["photos"].([]any)[0].(map[string]any)
	if photo["version_id"] != x.vid || photo["original_available"] != true {
		t.Fatal(photo)
	}
	x.rejectRestores(batch, "original_unavailable", x.vid)
}

func TestLifeCurrentCollisionRollsBack(t *testing.T) {
	x := newLifeCase(t)
	b, _, _ := x.uploadDailyAsset(x.album, "b", "b", "b", 7, 8, 9)
	batch := x.remove(1)
	x.conflict(x.vid)
	x.rejectRestores(batch, "photo_version_conflict", x.vid, b)
	x.asset("new-current", "current")
}

func TestLifeRevokeReplayAfterRestore(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			x := newLifeCase(t)
			revoke := func() map[string]any { return x.life("DELETE", x.photos()+x.vid, "revoke", 1, nil, 200, "") }
			original := revoke()
			if legacy {
				if _, err := x.srv.v2.store.DB().Exec(`UPDATE operations SET evidence_json='{"removed":true}' WHERE idempotency_key='revoke'`); err != nil {
					t.Fatal(err)
				}
			}
			x.life("POST", x.singlePath(), "restore", 0, lifeResult{"restore_character": false}, 200, "")
			before := x.asset(x.vid, "current")
			got := revoke()
			if legacy {
				at, ok := got["removed_at"]
				if !ok || at != nil || got["replayed"] != true || got["removed"] != true || got["version_id"] != x.vid {
					t.Fatal(got)
				}
			} else if !reflect.DeepEqual(original, got) || got["removed_at"] == nil || got["retention"] == nil {
				t.Fatal(original, got)
			}
			if !reflect.DeepEqual(before, x.asset(x.vid, "current")) {
				t.Fatal("replay mutated restored version")
			}
		})
	}
}

func TestLifePurgeSnapshotVsDelete(t *testing.T) {
	x := newLifeCase(t)
	purge := binPath + "/purge"
	x.life("POST", purge, "active-c", 0, lifeResult{"scope": "character", "character_id": x.cid}, 409, "not_in_recycle_bin")
	x.life("POST", purge, "active-p", 0, lifeResult{"scope": "photo", "version_id": x.vid}, 409, "not_in_recycle_bin")
	snapshot := func() lifeResult {
		return lifeResult{"scope": "all", "recycle_bin_revision": x.bin()["recycle_bin_revision"]}
	}
	_, album := x.createAlbumCID(tokOwnerA, "other", "other")
	b, _, _ := x.uploadDailyAsset(album, "b", "b", "b", 7, 8, 9)
	x.life("DELETE", "/v2/albums/"+album+"/photos/"+b, "other-photo", 1, nil, 200, "")
	r := x.albumRequest("POST", purge, tokOwnerA, "stale", snapshot())
	started := make(chan struct{})
	r.Body = &lifeBody{r.Body, started}
	x.raceDelete(r, func() bool {
		select {
		case <-started:
			return true
		default:
			return false
		}
	}, 409, "recycle_bin_changed")
	x.asset(b, "removed")
	x.asset(x.vid, "removed")
	all := snapshot()
	clear := func() map[string]any { return x.life("POST", purge, "all", 0, all, 200, "") }
	result := clear()
	if result["purged"] != true || x.bin()["counts"].(map[string]any)["total"] != float64(0) {
		t.Fatal(result)
	}
	x.count(2, "SELECT count(*) FROM assets WHERE purged_ms IS NOT NULL")
	x.count(1, "SELECT count(*) FROM characters WHERE character_id=? AND purged_ms IS NOT NULL", x.cid)
	later, _, _ := x.uploadDailyAsset(album, "later", "later", "later", 10, 11, 12)
	x.life("DELETE", "/v2/albums/"+album+"/photos/"+later, "later-delete", 1, nil, 200, "")
	if !reflect.DeepEqual(result, clear()) {
		t.Fatal("receipt changed")
	}
	x.asset(later, "removed")
}

func TestLifeSpaceIsolation(t *testing.T) {
	x := newLifeCase(t)
	// Give B management of A as well. Its current space is still B.
	tx, err := x.srv.v2.store.BeginWrite()
	if err != nil {
		t.Fatal(err)
	}
	if err := v2store.RecordSpaceCreated(tx, v2store.ManagerPrincipal("mgr-b"), "secondary", "fp", spaceA, 1); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	check := func(method, path string, body any) {
		t.Helper()
		for _, token := range []string{tokOwnerB, tokHost} {
			r := x.albumRequest(method, path, token, "cross-"+method+path, body)
			r.Header.Set("If-Match", `"1"`)
			if method == "POST" {
				r.Header.Del("If-Match")
			}
			w := httptest.NewRecorder()
			x.srv.Handler().ServeHTTP(w, r)
			want := 404
			if token == tokHost {
				want = 403
			}
			if w.Code != want {
				t.Errorf("%s %s got %d want %d", method, path, w.Code, want)
			}
		}
	}
	check("PATCH", x.profile(), lifeResult{"display_name": "wrong"})
	check("DELETE", x.profile(), lifeResult{"confirm_disconnect_bindings": true})
	batch := x.remove(1)
	check("POST", x.batchPath(), batch)
	check("POST", x.singlePath(), lifeResult{"restore_character": true})
	check("POST", binPath+"/purge", lifeResult{"scope": "character", "character_id": x.cid})
	check("POST", binPath+"/purge", lifeResult{"scope": "photo", "version_id": x.vid})
	check("GET", x.photos()+x.vid+"/media?include_removed=1", nil)
	// R20 has no object parameter. A space-wide read must return only B.
	resp, out := x.do("GET", binPath, tokOwnerB, "", nil)
	if resp.StatusCode != 200 || x.data(resp, out)["counts"].(map[string]any)["total"] != float64(0) || strings.Contains(canonicalJSON(out), x.cid) {
		t.Fatal(out)
	}
	if resp, _ := x.do("GET", binPath, tokHost, "", nil); resp.StatusCode != 403 {
		t.Fatal(resp.StatusCode)
	}
	x.asset(x.vid, "removed")
}

func TestLifeSearchAndSourceAfterPurge(t *testing.T) {
	x := newLifeCase(t)
	searches := []lifeResult{{}, {"recall": lifeResult{"version_id": x.vid}}, {"projection": "character_pack", "purpose": "daily"}}
	search := func(q lifeResult, status int, code string) string {
		return canonicalJSON(x.life("POST", x.photos()+"search", "", 0, q, status, code))
	}
	for _, q := range searches {
		if got := search(q, 200, ""); !strings.Contains(got, x.vid) {
			t.Fatalf("positive control %v %s", q, got)
		}
	}
	batch := x.remove(1)
	for _, q := range searches {
		search(q, 404, "not_found")
	}
	x.life("POST", x.batchPath(), "restore", 0, batch, 200, "")
	x.life("DELETE", x.photos()+x.vid, "remove", 3, nil, 200, "")
	x.life("POST", binPath+"/purge", "purge", 0, lifeResult{"scope": "photo", "version_id": x.vid}, 200, "")
	for _, q := range searches {
		if got := search(q, 200, ""); strings.Contains(got, x.vid) {
			t.Fatal(q, got)
		}
	}
	upload := func(key string) string {
		resp, out := x.importDaily(x.album, tokOwnerA, key, "first", "first", makePNGFor(t, 16, 16, 1, 2, 3))
		return x.data(resp, out)["version_id"].(string)
	}
	if upload("first") != x.vid {
		t.Fatal("wrong historical receipt")
	}
	x.count(1, "SELECT count(*) FROM assets")
	next := upload("again")
	if next == x.vid || upload("first") != x.vid || upload("reuse") != next {
		t.Fatal("source mapping or receipt changed")
	}
	x.asset(next, "current")
	x.count(2, "SELECT count(*) FROM assets")
	x.count(1, "SELECT count(*) FROM operations WHERE action='asset.source' AND idempotency_key='first' AND target_id=?", next)
	x.count(1, "SELECT count(*) FROM operations WHERE action='photo.import' AND idempotency_key='first' AND target_id=?", x.vid)
}

func TestLifeRestoreBatchReplay(t *testing.T) {
	x := newLifeCase(t)
	batch := x.remove(1)
	wrong := lifeResult{"delete_batch_id": "wrong"}
	x.life("POST", x.batchPath(), "wrong", 0, wrong, 409, "batch_mismatch")
	restore := func() map[string]any { return x.life("POST", x.batchPath(), "restore", 0, batch, 200, "") }
	original := restore()
	x.count(1, "SELECT count(*) FROM characters WHERE character_id=? AND delete_batch_id IS NULL AND deleted_ms IS NULL", x.cid)
	if !reflect.DeepEqual(original, restore()) {
		t.Fatal("restore replay changed")
	}
	x.life("POST", x.batchPath(), "restore", 0, wrong, 409, "key_conflict")
	x.count(1, "SELECT count(*) FROM characters WHERE character_id=? AND profile_revision=3", x.cid)
	if x.asset(x.vid, "current").Revision != 3 {
		t.Fatal("duplicate restore")
	}
}

func TestLifeLinkedReferencePreflight(t *testing.T) {
	for _, scenario := range []string{"missing", "conflict", "batch", "single"} {
		t.Run(scenario, func(t *testing.T) {
			x := newLifeCase(t)
			g := genTestCtx{e: x.v2TestEnv, albumID: x.album}
			ref := g.uploadRef("face", 20, map[string]any{"reference_kind": "face"})
			batch := x.remove(1)
			switch scenario {
			case "missing":
				x.missing(ref)
				x.rejectRestores(batch, "original_unavailable", ref, x.vid)
				return
			case "conflict":
				x.conflict(ref)
				x.rejectRestores(batch, "photo_version_conflict", ref, x.vid)
				return
			case "batch":
				x.life("POST", x.batchPath(), "batch", 0, batch, 200, "")
			case "single":
				x.life("POST", x.singlePath(), "single", 0, lifeResult{"restore_character": true}, 200, "")
			}
			for _, vid := range []string{ref, x.vid} {
				if a := x.asset(vid, "current"); a.DeleteBatchID.Valid || a.Revision != 3 {
					t.Fatal(a)
				}
			}
		})
	}
}
