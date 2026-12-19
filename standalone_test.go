package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStandaloneSourceRelease(t *testing.T) {
	s := deskServer(t)
	if hit(s, "original", `{}`).Code != 404 || hit(s, "original", "").Code != 404 {
		t.Error("companion launch API must not exist in this source build")
	}
	for _, path := range []string{"/", "/app.js", "/app.css"} {
		w := httptest.NewRecorder()
		s.routes().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8899"+path, nil))
		if w.Code != 200 {
			t.Fatalf("%s: %d", path, w.Code)
		}
		for _, name := range []string{"openOriginal", "wallpaper.", "wallBtn", "#wall", "separate-fLGNS"} {
			if strings.Contains(w.Body.String(), name) {
				t.Errorf("%s references unavailable %s", path, name)
			}
		}
		if path == "/" && !strings.Contains(w.Body.String(), "7702 同局 24 席") {
			t.Error("missing core UI")
		}
	}
}
