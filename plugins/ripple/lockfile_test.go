package main

import (
	"strings"
	"testing"
)

func TestLockSources(t *testing.T) {
	for _, line := range []string{
		`"resolved": "https://registry.example/pkg/-/pkg-1.tgz"`,
		`  resolved "https://registry.example/pkg/-/pkg-1.tgz#hash"`,
		`resolution: {tarball: 'https://registry.example:8443/pkg-1.tgz'}`,
		`"pkg": ["pkg@1", "https://registry.example/pkg-1.tgz", {}, "sha512-abc"],`,
	} {
		next := strings.ReplaceAll(line, "1", "2")
		if err := checkLockSources([]byte(line), []byte(next)); err != nil {
			t.Errorf("same host %q: %v", next, err)
		}
		other := strings.Replace(next, "registry.example", "registry.example.other", 1)
		if err := checkLockSources([]byte(line), []byte(other)); err == nil {
			t.Errorf("accepted new host %q", other)
		}
	}

	const old = `"resolved": "https://registry.example/pkg-1.tgz"
"url": "https://funding.example/"
version: link:../existing`
	if err := checkLockSources([]byte(old), []byte(old+"\nform-data: 4.0.1\nresolution: {integrity: sha512-abc//def}")); err != nil {
		t.Fatalf("unchanged link and new integrity: %v", err)
	}
	for _, added := range []string{
		`version: link:../existing`,
		`"dep": "file:../local"`,
		`resolution: "pkg@exec:./gen.js"`,
		`"pkg@exec:./gen.js":`,
		`resolution: {directory: ../pkg, type: directory}`,
		`resolution: {"type": "directory", "directory": "./pkg"}`,
		`dep@github:owner/name:`,
		`"pkg": ["pkg@github:owner/name", "https://registry.example/pkg-2.tgz", {}, "sha512-abc"]`,
		`version: git+ssh://git@host/pkg.git`,
		`version: git+https://registry.example/pkg`,
		`version: HTTPS://different.example/pkg.tgz`,
		`"resolved": "http://registry.example/pkg-2.tgz"`,
		`"resolved": "//other.example/pkg.tgz"`,
		`"resolved": "https://registry.example@other.example/pkg.tgz"`,
		`"resolved": "https://registry.example:8443/pkg-2.tgz"`,
		`"resolved": "https://funding.example/pkg-2.tgz"`,
		`"resolved": "https:\/\/other.example\/pkg.tgz"`,
		`"dep": "\u0067ithub:owner/name"`,
		`{"resolved":"https://registry.example/pkg-2.tgz","other":"file:/tmp/foo"}`,
		"binary\x00data",
	} {
		if err := checkLockSources([]byte(old), []byte(old+"\n"+added)); err == nil {
			t.Errorf("accepted %q", added)
		}
	}
	if checkLockSources(nil, []byte(old)) == nil || checkLockSources([]byte(old), nil) == nil {
		t.Error("accepted an unreadable lockfile")
	}
}

func TestLockDirectoryChanges(t *testing.T) {
	const old = "resolution:\n  type: directory\n  directory: ../pkg"
	if err := checkLockSources([]byte(old), []byte(strings.Replace(old, "../pkg", "../other", 1))); err == nil {
		t.Error("accepted a changed local directory with an unchanged type")
	}

	const packages = "dependencies:\n  exec: 1.0.0\n  directory: 2.0.0\n  cross-exec: 3.0.0"
	if err := checkLockSources([]byte("dependencies:"), []byte(packages)); err != nil {
		t.Errorf("ordinary registry dependencies: %v", err)
	}
}
