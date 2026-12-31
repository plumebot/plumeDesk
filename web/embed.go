package web

import "embed"

// FS holds the embedded Web/PWA client assets.
//
//go:embed index.html manifest.json icon.svg sw.js css js
var FS embed.FS
