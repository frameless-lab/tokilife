package manage

import (
	"crypto/sha256"
	"encoding/hex"
	"html/template"
	"strings"

	"github.com/frameless-lab/tokilife/internal/manage/webui"
)

// manageConsoleHTML is the embedded single-page admin console shell migrated
// from prototypes/admin-console into internal/manage/webui/static. It renders
// one top bar with four primary tabs (角色相册 / 会话接入与授权 / 生图工坊 /
// 配置管理), without any iframe nesting or second shell.
var manageConsoleHTML = string(webui.ReadStatic("static/index.html"))

// manageConsoleAssetVersion is a short content digest of the embedded console
// assets, used only for cache busting on /manage/static URLs.
var manageConsoleAssetVersion = computeConsoleAssetVersion()

func computeConsoleAssetVersion() string {
	h := sha256.New()
	for _, name := range []string{"static/styles.css", "static/theme.js", "static/guide.js", "static/app.js"} {
		b := webui.ReadStatic(name)
		h.Write([]byte(name))
		h.Write([]byte{0})
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// renderManageConsolePage substitutes the per-request CSRF token, space id and
// CSP nonce into the embedded console shell. All values are server generated
// tokens, escaped anyway before substitution.
func renderManageConsolePage(csrf, spaceID, nonce string) ([]byte, error) {
	page := strings.NewReplacer(
		"{{CSRF}}", template.HTMLEscapeString(csrf),
		"{{SPACE_ID}}", template.HTMLEscapeString(spaceID),
		"{{NONCE}}", template.HTMLEscapeString(nonce),
		"{{ASSET_VERSION}}", manageConsoleAssetVersion,
	).Replace(manageConsoleHTML)
	return []byte(page), nil
}
