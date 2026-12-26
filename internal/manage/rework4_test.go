package manage

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

func TestStage2Rework4PhotoReceiptMustBeCompleteAndValid(t *testing.T) {
	now := time.Date(2026, 12, 18, 18, 0, 0, 0, time.UTC)
	scope := pendingScopeKey("inst-rework4", "http://127.0.0.1:12345", "space-rework4")
	photoSpec := pendingSpec{
		Stage: pendingStagePhoto, Key: "rework4-photo-key", AlbumID: "a-1",
		Purpose: "daily", SourceRef: "src-1", SHA256: "digest-1", VisualSummary: "窗边绿植",
	}
	newPhoto := func(t *testing.T) (*pendingStore, pendingOperation) {
		t.Helper()
		store := newPendingStore(filepath.Join(t.TempDir(), pendingStoreFile))
		op, code, err := store.begin(scope, photoSpec, now)
		if err != nil || code != "" || op.ID == "" || op.Key != photoSpec.Key {
			t.Fatalf("begin photo: op=%+v code=%q err=%v", op, code, err)
		}
		return store, op
	}
	assertPending := func(t *testing.T, store *pendingStore, op pendingOperation) pendingOperation {
		t.Helper()
		cur, exists, err := store.current(scope)
		if err != nil || !exists {
			t.Fatalf("pending missing: exists=%v err=%v", exists, err)
		}
		if cur.ID != op.ID || cur.Key != op.Key || cur.Stage != photoSpec.Stage ||
			cur.AlbumID != photoSpec.AlbumID || cur.Purpose != photoSpec.Purpose ||
			cur.SourceRef != photoSpec.SourceRef || cur.SHA256 != photoSpec.SHA256 ||
			cur.VisualSummary != photoSpec.VisualSummary {
			t.Fatalf("pending identity or request changed: %+v", cur)
		}
		return cur
	}

	t.Run("separate partial replies cannot combine into a trusted result", func(t *testing.T) {
		store, op := newPhoto(t)
		for _, reply := range []string{`{"data":{"photo_id":"p-a"}}`, `{"data":{"version_id":"v-b"}}`} {
			if err := store.recordCoreResponse(scope, op, http.StatusCreated, []byte(reply)); err != nil {
				t.Fatal(err)
			}
			cur := assertPending(t, store, op)
			if cur.ResultKnown || cur.ResultPhotoID != "" || cur.ResultVersionID != "" {
				t.Fatalf("partial reply updated trusted result: %+v", cur)
			}
		}
		if cleared, err := store.ack(scope, op.ID, op.Key); err != nil || cleared {
			t.Fatalf("ack accepted split receipts: cleared=%v err=%v", cleared, err)
		}
		assertPending(t, store, op)

		// One complete receipt from a single Core response can clear the record.
		if err := store.recordCoreResponse(scope, op, http.StatusCreated, []byte(`{"data":{"photo_id":"p-a","version_id":"v-b"}}`)); err != nil {
			t.Fatal(err)
		}
		cur := assertPending(t, store, op)
		if !cur.ResultKnown || cur.ResultPhotoID != "p-a" || cur.ResultVersionID != "v-b" {
			t.Fatalf("complete receipt not recorded: %+v", cur)
		}
		if cleared, err := store.ack(scope, op.ID, op.Key); err != nil || !cleared {
			t.Fatalf("ack after complete receipt: cleared=%v err=%v", cleared, err)
		}
	})

	t.Run("decode failure preserves pending until a complete receipt arrives", func(t *testing.T) {
		store, op := newPhoto(t)
		for _, reply := range []string{
			`{"data":{"photo_id":"p-a"}}`,
			`{"data":{"photo_id":3,"version_id":"v-b"}}`,
			`not-json`,
		} {
			if err := store.recordCoreResponse(scope, op, http.StatusCreated, []byte(reply)); err != nil {
				t.Fatal(err)
			}
			cur := assertPending(t, store, op)
			if cur.ResultKnown || cur.ResultPhotoID != "" || cur.ResultVersionID != "" {
				t.Fatalf("invalid reply changed trusted result: %+v", cur)
			}
			if cleared, err := store.ack(scope, op.ID, op.Key); err != nil || cleared {
				t.Fatalf("ack accepted invalid reply: cleared=%v err=%v", cleared, err)
			}
			assertPending(t, store, op)
		}
		if err := store.recordCoreResponse(scope, op, http.StatusCreated, []byte(`{"data":{"photo_id":"p-ok","version_id":"v-ok"}}`)); err != nil {
			t.Fatal(err)
		}
		cur := assertPending(t, store, op)
		if !cur.ResultKnown || cur.ResultPhotoID != "p-ok" || cur.ResultVersionID != "v-ok" {
			t.Fatalf("complete receipt after failures not recorded: %+v", cur)
		}
		if cleared, err := store.ack(scope, op.ID, op.Key); err != nil || !cleared {
			t.Fatalf("ack after recovered complete receipt: cleared=%v err=%v", cleared, err)
		}
	})

	t.Run("invalid later reply does not overwrite a complete trusted result", func(t *testing.T) {
		store, op := newPhoto(t)
		if err := store.recordCoreResponse(scope, op, http.StatusCreated, []byte(`{"data":{"photo_id":"p-good","version_id":"v-good"}}`)); err != nil {
			t.Fatal(err)
		}
		for _, reply := range []string{
			`{"data":{"photo_id":"p-partial"}}`,
			`{"data":{"version_id":"v-partial"}}`,
			`{"data":{"photo_id":"p-bad","version_id":7}}`,
			`not-json`,
		} {
			if err := store.recordCoreResponse(scope, op, http.StatusCreated, []byte(reply)); err != nil {
				t.Fatal(err)
			}
			cur := assertPending(t, store, op)
			if !cur.ResultKnown || cur.ResultPhotoID != "p-good" || cur.ResultVersionID != "v-good" {
				t.Fatalf("invalid later reply overwrote trusted result: %+v", cur)
			}
		}
		if cleared, err := store.ack(scope, op.ID, op.Key); err != nil || !cleared {
			t.Fatalf("ack after preserving trusted result: cleared=%v err=%v", cleared, err)
		}
	})
}

func TestStage2Rework4CharacterAndAlbumReceiptAndReadback(t *testing.T) {
	now := time.Date(2026, 12, 18, 18, 0, 0, 0, time.UTC)
	scope := pendingScopeKey("inst-rework4-stage", "http://127.0.0.1:12345", "space-rework4-stage")
	store := newPendingStore(filepath.Join(t.TempDir(), pendingStoreFile))

	charSpec := pendingSpec{Stage: pendingStageCharacter, Key: "rework4-char-key", Body: `{"display_name":"A"}`}
	charOp, code, err := store.begin(scope, charSpec, now)
	if err != nil || code != "" {
		t.Fatalf("begin character: code=%q err=%v", code, err)
	}
	// An ID for another stage does not satisfy the character stage.
	if err := store.recordCoreResponse(scope, charOp, http.StatusCreated, []byte(`{"data":{"album_id":"a-other"}}`)); err != nil {
		t.Fatal(err)
	}
	if cleared, err := store.ack(scope, charOp.ID, charOp.Key); err != nil || cleared {
		t.Fatalf("ack accepted character without character_id: cleared=%v err=%v", cleared, err)
	}
	if err := store.recordCoreResponse(scope, charOp, http.StatusCreated, []byte(`{"data":{"character_id":"c-1"}}`)); err != nil {
		t.Fatal(err)
	}
	if cur, exists, err := store.current(scope); err != nil || !exists || !cur.ResultKnown || cur.ResultCharacterID != "c-1" {
		t.Fatalf("complete character receipt not recorded: %+v exists=%v err=%v", cur, exists, err)
	}
	if cleared, err := store.ack(scope, charOp.ID, charOp.Key); err != nil || !cleared {
		t.Fatalf("ack after complete character receipt: cleared=%v err=%v", cleared, err)
	}

	// R03's exact-character album readback still resolves an album whose Core
	// receipt was incomplete or malformed.
	albumSpec := pendingSpec{Stage: pendingStageAlbum, Key: "rework4-album-key", CharacterID: "c-1", Body: `{"mode":"standalone","timezone":"Asia/Shanghai"}`}
	albumOp, code, err := store.begin(scope, albumSpec, now)
	if err != nil || code != "" {
		t.Fatalf("begin album: code=%q err=%v", code, err)
	}
	for _, reply := range []string{
		`{"data":{"character_id":"c-1"}}`,
		`{"data":{"album_id":5}}`,
		`not-json`,
	} {
		if err := store.recordCoreResponse(scope, albumOp, http.StatusCreated, []byte(reply)); err != nil {
			t.Fatal(err)
		}
		cur, exists, err := store.current(scope)
		if err != nil || !exists || cur.ID != albumOp.ID || cur.Key != albumOp.Key ||
			cur.CharacterID != "c-1" || cur.Body != albumSpec.Body || cur.ResultKnown || cur.ResultAlbumID != "" {
			t.Fatalf("invalid album reply changed pending: %+v exists=%v err=%v", cur, exists, err)
		}
		if cleared, err := store.ack(scope, albumOp.ID, albumOp.Key); err != nil || cleared {
			t.Fatalf("ack accepted invalid album reply: cleared=%v err=%v", cleared, err)
		}
	}
	if resolved, err := store.resolveAlbumReadback(scope, "c-wrong", "a-readback"); err != nil || resolved {
		t.Fatalf("wrong character readback resolved album: resolved=%v err=%v", resolved, err)
	}
	if resolved, err := store.resolveAlbumReadback(scope, "c-1", "a-readback"); err != nil || !resolved {
		t.Fatalf("exact character readback did not resolve album: resolved=%v err=%v", resolved, err)
	}
	if _, exists, err := store.current(scope); err != nil || exists {
		t.Fatalf("album pending remained after exact readback: exists=%v err=%v", exists, err)
	}
}
