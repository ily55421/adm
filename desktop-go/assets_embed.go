//go:build !bindings

package main

import (
	"embed"
	"io/fs"
)

//go:embed all:frontend/dist/*
var webBundle embed.FS

var webAssets fs.FS = webBundle
