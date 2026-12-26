// Package webui embeds the admin console static assets that the management
// service serves at /manage (single top bar, four tabs, headless studio canvas).
package webui

import "embed"

// StaticFS holds the embedded admin console assets under static/.
//
//go:embed all:static
var StaticFS embed.FS

// ReadStatic returns an embedded static asset by its path inside the package
// (for example "static/index.html"). It panics when the asset is missing so a
// broken build fails at startup instead of serving a partial console.
func ReadStatic(name string) []byte {
	b, err := StaticFS.ReadFile(name)
	if err != nil {
		panic("manage webui: missing embedded asset " + name + ": " + err.Error())
	}
	return b
}
