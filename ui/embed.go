package ui

import _ "embed"

// IndexHTML is the single-file Svelte 5 bundle built by `npm run build` in ui/.
//
//go:embed dist/index.html
var IndexHTML string
