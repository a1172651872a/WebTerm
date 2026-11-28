package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStaticFilesAndSPAFallback(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{
		"index.html":    "<!doctype html><title>WebTerm</title>",
		"LICENSE":       "Apache License\nVersion 2.0",
		"NOTICE":        "WebTerm notices",
		"assets/app.js": "console.log('app')",
	} {
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(data), 0644); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{webDir: dir}
	for _, test := range []struct {
		path string
		code int
		text string
	}{
		{"/", 200, "<!doctype html>"},
		{"/settings", 200, "<!doctype html>"},
		{"/LICENSE", 200, "Apache License"},
		{"/NOTICE", 200, "WebTerm notices"},
		{"/assets/app.js", 200, "console.log"},
		{"/assets/missing.js", 404, ""},
		{"/missing.png", 404, ""},
		{"/api/unknown", 404, ""},
		{"/ws/unknown", 404, ""},
		{"/../LICENSE", 404, ""},
		{"/%2e%2e/LICENSE", 404, ""},
		{"/assets/%2e%2e/LICENSE", 404, ""},
		{"/C:/Windows/win.ini", 404, ""},
		{"/assets%5c..%5cLICENSE", 404, ""},
	} {
		t.Run(test.path, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, test.path, nil)
			w := httptest.NewRecorder()
			a.static(w, r)
			if w.Code != test.code || !strings.Contains(w.Body.String(), test.text) {
				t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
			}
			if test.path == "/LICENSE" || test.path == "/NOTICE" {
				if w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
					t.Fatalf("wrong notice content type: %s", w.Header().Get("Content-Type"))
				}
			}
		})
	}
	if err := os.Remove(filepath.Join(dir, "LICENSE")); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.static(w, httptest.NewRequest(http.MethodGet, "/LICENSE", nil))
	if w.Code != http.StatusNotFound {
		t.Fatal("missing license must not return the SPA")
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("private data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "escape.txt")); err != nil {
		t.Logf("symlink creation unavailable: %v", err)
		return
	}
	w = httptest.NewRecorder()
	a.static(w, httptest.NewRequest(http.MethodGet, "/escape.txt", nil))
	if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "private data") {
		t.Fatal("static route exposed a file outside the frontend root")
	}
}
