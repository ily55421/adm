//go:build bindings

package main

import (
	"io/fs"
	"testing/fstest"
)

var webAssets fs.FS = fstest.MapFS{
	"frontend/dist/index.html":    &fstest.MapFile{Data: []byte("<!doctype html><title>bindings</title>")},
	"frontend/dist/admxAgent.bin": &fstest.MapFile{Data: []byte("bindings")},
}
