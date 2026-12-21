package client

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// Security review 2026-12-16, test T3: an http:// console URL is refused before any request.
func TestNew_RefusesHTTPURL(t *testing.T) {
	for _, u := range []string{"http://console.cloud.mtn.ng", "HTTP://console.cloud.mtn.ng", "ftp://console.cloud.mtn.ng"} {
		_, err := New(Config{URL: u, Token: "t"})
		if err == nil || !strings.Contains(err.Error(), "must start with https://") || !strings.Contains(err.Error(), "https://console.cloud.mtn.ng") {
			t.Errorf("%s: err = %v, want the https error naming the https address", u, err)
		}
	}
	if _, err := New(Config{URL: "HTTPS://console.cloud.mtn.ng", Token: "t"}); err != nil {
		t.Errorf("https in capitals refused: %v", err)
	}
}

// listener counts requests and records any Authorization header it is sent.
func listener(t *testing.T, tls bool) (*httptest.Server, *atomic.Int32, *atomic.Value) {
	var hits atomic.Int32
	var auth atomic.Value
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if a := r.Header.Get("Authorization"); a != "" {
			auth.Store(a)
		}
		_, _ = w.Write([]byte(`{"success":true}`))
	})
	srv := httptest.NewServer(h)
	if tls {
		srv.Close()
		srv = httptest.NewTLSServer(h)
	}
	t.Cleanup(srv.Close)
	return srv, &hits, &auth
}

// Test T4a: an https answer that redirects to http on the same host. Go itself would follow it and
// re-send the token in clear text; the client refuses, sends nothing to the http address, and does
// not retry.
func TestRedirect_DowngradeRefused(t *testing.T) {
	plain, plainHits, plainAuth := listener(t, false)
	f := newFakeAPI(t)
	var redirects atomic.Int32
	f.route("GET", "/api/options/groups", func(w http.ResponseWriter, r *http.Request) {
		redirects.Add(1)
		http.Redirect(w, r, plain.URL+"/api/options/groups", http.StatusFound) // same host 127.0.0.1, http
	})
	_, err := f.client(t).Groups(t.Context())
	if !errors.Is(err, ErrUnsafeRedirect) || !strings.Contains(err.Error(), "to http://") {
		t.Fatalf("err = %v, want an unsafe redirect error", err)
	}
	if plainHits.Load() != 0 || plainAuth.Load() != nil {
		t.Fatalf("the http address was called %d times (auth %v)", plainHits.Load(), plainAuth.Load())
	}
	if redirects.Load() != 1 {
		t.Errorf("console called %d times, want 1: a refused redirect is not retried", redirects.Load())
	}
}

// T4a exactly: only the scheme changes, the Host is identical (https://h -> http://h), so only the
// scheme check can catch it.
func TestRedirect_SameHostDowngradeRefused(t *testing.T) {
	f := newFakeAPI(t)
	f.route("GET", "/api/options/groups", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(f.srv.URL, "https://", "http://", 1)+"/api/moved", http.StatusFound)
	})
	_, err := f.client(t).Groups(t.Context())
	if !errors.Is(err, ErrUnsafeRedirect) {
		t.Fatalf("err = %v, want an unsafe redirect error", err)
	}
}

func TestSafeRedirect(t *testing.T) {
	req := func(u string) *http.Request {
		r, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := []*http.Request{req("https://console.cloud.mtn.ng/api/groups")}
	for target, ok := range map[string]bool{
		"https://console.cloud.mtn.ng/api/other":     true,
		"HTTPS://CONSOLE.cloud.mtn.ng/api/other":     true,
		"http://console.cloud.mtn.ng/api/groups":     false, // T4a: same Host, scheme only
		"https://console.cloud.mtn.ng:8443/api/x":    false, // another port is another server
		"https://evil.example/api/groups":            false,
		"https://console.cloud.mtn.ng.evil.example/": false,
	} {
		err := SafeRedirect(req(target), first)
		if (err == nil) != ok {
			t.Errorf("%s: err = %v, want allowed=%t", target, err, ok)
		}
	}
	many := make([]*http.Request, maxRedirects)
	for i := range many {
		many[i] = first[0]
	}
	if err := SafeRedirect(req("https://console.cloud.mtn.ng/api/x"), many); err == nil {
		t.Error("an 11th redirect was followed")
	}
}

// Test T4b, made stricter: a redirect to another server is refused, not just stripped of the token.
func TestRedirect_OtherHostRefused(t *testing.T) {
	other, otherHits, _ := listener(t, true)
	f := newFakeAPI(t)
	f.route("GET", "/api/options/groups", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1)+"/api/options/groups", http.StatusFound)
	})
	_, err := f.client(t).Groups(t.Context())
	if !errors.Is(err, ErrUnsafeRedirect) || otherHits.Load() != 0 {
		t.Fatalf("err = %v, other host called %d times; want refused and not called", err, otherHits.Load())
	}
}

// A redirect to https on the same host is still followed, with the token.
func TestRedirect_SameHostHTTPSFollowed(t *testing.T) {
	f := newFakeAPI(t)
	f.route("GET", "/api/options/groups", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/api/moved", http.StatusMovedPermanently)
	})
	var auth string
	f.route("GET", "/api/moved", func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"success":true,"data":[]}`))
	})
	if _, err := f.client(t).Groups(t.Context()); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer test-token" {
		t.Errorf("token after the redirect = %q", auth)
	}
}

// The redirect guard is set on a copy: a client the caller passed in is never changed.
func TestNew_DoesNotChangeCallersClient(t *testing.T) {
	hc := &http.Client{}
	if _, err := New(Config{URL: "https://console.cloud.mtn.ng", Token: "t", HTTPClient: hc}); err != nil {
		t.Fatal(err)
	}
	if hc.CheckRedirect != nil {
		t.Error("the caller's http.Client was changed")
	}
}
