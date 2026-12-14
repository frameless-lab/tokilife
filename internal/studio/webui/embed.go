// Package webui embeds the Studio WebUI frontend assets and built-in scene references.
package webui

import "embed"

// StaticFS embeds the Studio HTML/CSS/JS/SVG/PNG static frontend files.
//
//go:embed static/*
var StaticFS embed.FS

// BuiltinScenesFS embeds the built-in 2D scene plate PNGs.
//
//go:embed builtin_scenes/*
var BuiltinScenesFS embed.FS
