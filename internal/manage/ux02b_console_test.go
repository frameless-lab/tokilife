package manage

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/frameless-lab/tokilife/internal/manage/webui"
)

// UX-02B: sessions_snapshot items carry a short last-message preview through
// the strict handoff decoder so the management console can show readable rows.
func TestUX02BHandoffPreviewPassThrough(t *testing.T) {
	raw := `{
		"task_id":"ho_ux02b",
		"kind":"sessions_snapshot",
		"ok":true,
		"current_session_known":false,
		"limit":5,
		"total":2,
		"sessions":[
			{"id":"session-80c19382","short_id":"c19382","title":"问候","workspace":"tokilife-go","updated_at":1797702593965,"preview":"那我就当你同意陪我聊着啦～ 说起来你…","online":true},
			{"id":"session-1effe9c6","short_id":"e9c6","title":"国内AI工具签到积分查询","workspace":"DSHProject","updated_at":1797600000000}
		],
		"bindings":[
			{"binding_id":"2551af6d","session_id":"session-80c19382","album_id":"alb_a","session_title":"问候","workspace_label":"tokilife-go","revision":1,"status":"mounted","online":true}
		]
	}`
	var result handoffResult
	w := httptest.NewRecorder()
	if !decodeStrictHandoffJSON(w, []byte(raw), &result) {
		t.Fatalf("handoff result with preview must decode strictly: status=%d body=%s", w.Code, w.Body.String())
	}
	if len(result.Sessions) != 2 {
		t.Fatalf("sessions = %d, want 2", len(result.Sessions))
	}
	if result.Sessions[0].Preview != "那我就当你同意陪我聊着啦～ 说起来你…" {
		t.Fatalf("preview = %q", result.Sessions[0].Preview)
	}
	if result.Sessions[0].Title != "问候" || result.Sessions[0].Workspace != "tokilife-go" || result.Sessions[0].UpdatedAt != 1797702593965 {
		t.Fatalf("unexpected session row: %+v", result.Sessions[0])
	}
	if result.Sessions[1].Preview != "" {
		t.Fatalf("missing preview must stay empty, got %q", result.Sessions[1].Preview)
	}
	if len(result.Bindings) != 1 || result.Bindings[0].WorkspaceLabel != "tokilife-go" || result.Bindings[0].SessionTitle != "问候" {
		t.Fatalf("unexpected bindings: %+v", result.Bindings)
	}

	// Strict decoding must stay strict for genuinely unknown fields.
	bad := `{"task_id":"x","kind":"sessions_snapshot","ok":true,"sessions":[{"id":"s","bogus":1}]}`
	w2 := httptest.NewRecorder()
	var rejected handoffResult
	if decodeStrictHandoffJSON(w2, []byte(bad), &rejected) {
		t.Fatalf("unknown session field must still be rejected by the strict handoff decoder")
	}
}

// UX-02B: management console renders relative activity times, human-readable
// bound-session rows (workspace · title, Chinese status + album, muted binding
// id/revision) and hides the redundant rebind button on already-bound rows.
func TestUX02BConsoleSessionReadabilityMarkup(t *testing.T) {
	appJS := string(webui.ReadStatic("static/app.js"))
	for _, token := range []string{
		"function formatRelativeTime(",
		`return "刚刚"`,
		"分钟前",
		"小时前",
		"天前",
		"mounted: \"已连接\"",
		"saved_pending: \"待下次对话生效\"",
		"offline_waiting: \"离线\"",
		"function bindingStatusLabel(",
		"function boundSessionHeading(",
		"${escapeHtml(boundSessionHeading(b))}",
		"${previewText ? `<div class=\"session-sub\">「${escapeHtml(previewText)}」</div>` : \"\"}",
		"${escapeHtml(bindingStatusLabel(b))}",
	} {
		if !strings.Contains(appJS, token) {
			t.Fatalf("app.js missing UX-02B readability token %q", token)
		}
	}

	// Same-album rows keep only the green badge and must not render the
	// redundant "改绑到当前相册" button; other-album rows still offer rebind.
	start := strings.Index(appJS, "if (existing && sameAlbum) {")
	if start < 0 {
		t.Fatalf("app.js missing same-album branch")
	}
	rest := appJS[start:]
	elseIf := strings.Index(rest, "} else if (existing) {")
	if elseIf < 0 {
		t.Fatalf("app.js missing bound-to-other-album branch")
	}
	sameAlbumBlock := rest[:elseIf]
	if !strings.Contains(sameAlbumBlock, "已绑定当前相册") {
		t.Fatalf("same-album branch must keep the bound badge: %s", sameAlbumBlock)
	}
	for _, forbidden := range []string{"改绑到当前相册", "data-rebind-session"} {
		if strings.Contains(sameAlbumBlock, forbidden) {
			t.Fatalf("same-album branch must not render %q: %s", forbidden, sameAlbumBlock)
		}
	}
	otherAlbumBlock := rest[elseIf:]
	end := strings.Index(otherAlbumBlock, "} else {")
	if end < 0 {
		t.Fatalf("app.js missing unbound branch")
	}
	otherAlbumBlock = otherAlbumBlock[:end]
	if !strings.Contains(otherAlbumBlock, "改绑到当前相册") || !strings.Contains(otherAlbumBlock, "data-rebind-session") {
		t.Fatalf("bound-to-other-album branch must still offer rebind: %s", otherAlbumBlock)
	}
}

func TestUX03BMountErrorHandoff(t *testing.T) {
	raw := `{"kind":"sessions_snapshot","bindings":[{"status":"mount_failed","mount_error":"注册失败"},{"status":"mounted"}]}`
	var result handoffResult
	w := httptest.NewRecorder()
	if !decodeStrictHandoffJSON(w, []byte(raw), &result) {
		t.Fatalf("snapshot rejected: %d %s", w.Code, w.Body.String())
	}
	sendJSON(w, 200, result.Bindings)
	if strings.Count(w.Body.String(), `"mount_error":"注册失败"`) != 1 {
		t.Fatalf("missing mount error: %s", w.Body.String())
	}
}
