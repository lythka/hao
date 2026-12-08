package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		tag, have string
		want      bool
	}{{"v0.0.2", "v0.0.1", true}, {"v0.0.1", "v0.0.1", false}, {"v0.0.1", "v0.0.1-beta.107", true}, {"v0.0.1", "v0.0.2-beta.1", false},
		{"v0.0.2-beta.1", "v0.0.1", false}, {"v0.10.0", "v0.9.9", true}, {"nonsense", "v0.0.1", false}, {"v0.0.2", "dev", false}} {
		if got := newer(c.tag, c.have); got != c.want {
			t.Errorf("%s after %s: %v", c.tag, c.have, got)
		}
	}
}

func TestNewest(t *testing.T) {
	to := "/lythka/hao-patcher/releases/tag/v0.0.2"
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if to == "" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, to, http.StatusFound)
	}))
	defer s.Close()
	if tag, err := newest(t.Context(), s.URL); err != nil || tag != "v0.0.2" {
		t.Errorf("%q, %v", tag, err)
	}
	for _, to = range []string{"", "/lythka/hao-patcher/releases"} { // GitHub leads there when there is no release
		if tag, err := newest(t.Context(), s.URL); err == nil {
			t.Errorf("%q leads to %q", to, tag)
		}
	}
}
