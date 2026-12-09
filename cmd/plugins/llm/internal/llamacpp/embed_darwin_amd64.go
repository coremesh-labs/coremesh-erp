package llamacpp

import "embed"

//go:embed all:bin/darwin-amd64
var files embed.FS

const platform = "darwin-amd64"
