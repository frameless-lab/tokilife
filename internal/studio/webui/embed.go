// Package webui embeds the Studio WebUI frontend assets and built-in references.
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

// BuiltinOutfitsFS embeds the Studio's starter outfit references.
//
//go:embed builtin_outfits/*.webp
var BuiltinOutfitsFS embed.FS

// RefThumbsFS embeds the 1:1 aligned lightweight WebP thumbnails for all reference outfits and scenes.
//
//go:embed ref_thumbs/index.json ref_thumbs/outfits/*.webp ref_thumbs/scenes/*.webp
var RefThumbsFS embed.FS
