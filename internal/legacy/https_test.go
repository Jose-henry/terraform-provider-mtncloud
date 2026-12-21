package legacy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"

	sdk "github.com/gomorpheus/morpheus-go-sdk"
)

// Security review 2026-12-16, test T3, for the SDKv2 half: an http:// URL is refused at configure.
func TestProviderConfigure_RefusesHTTPURL(t *testing.T) {
	d := schema.TestResourceDataRaw(t, Provider().Schema, map[string]any{
		"url": "http://console.cloud.mtn.ng", "access_token": "t",
	})
	_, diags := providerConfigure(t.Context(), d)
	if !diags.HasError() || !strings.Contains(diags[0].Summary, "must start with https://") {
		t.Fatalf("diags = %v, want the https error", diags)
	}
	d = schema.TestResourceDataRaw(t, Provider().Schema, map[string]any{
		"url": "console.cloud.mtn.ng", "access_token": "t",
	})
	if _, diags = providerConfigure(t.Context(), d); !diags.HasError() || !strings.Contains(diags[0].Summary, "invalid MTN Cloud URL") {
		t.Fatalf("no scheme: diags = %v, want the invalid URL error", diags)
	}
	d = schema.TestResourceDataRaw(t, Provider().Schema, map[string]any{
		"url": "https://console.cloud.mtn.ng", "access_token": "t",
	})
	if _, diags = providerConfigure(t.Context(), d); diags.HasError() {
		t.Fatalf("https refused: %v", diags)
	}
}

// Test T4a, for the SDKv2 half: the SDK (patched in third_party/sdk) refuses an https answer that
// redirects to http, so the token is never sent there. Unpatched, Go follows it with the token.
func TestSDK_DowngradeRedirectRefused(t *testing.T) {
	var plainHits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		plainHits.Add(1)
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer plain.Close()
	console := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusFound)
	}))
	defer console.Close()

	c := sdk.NewClient(console.URL, sdk.Insecure()) // the test server's certificate is self-signed
	c.SetAccessToken("test-token", "", 3600, "write")
	_, err := c.Execute(&sdk.Request{Method: "GET", Path: "/api/whoami"})
	if err == nil || !strings.Contains(err.Error(), "unsafe redirect refused") {
		t.Fatalf("err = %v, want the redirect refused", err)
	}
	if plainHits.Load() != 0 {
		t.Fatalf("the http address was called %d times", plainHits.Load())
	}
}

// T4a exactly, for the SDK: only the scheme changes and the Host is identical, so only the scheme
// check catches it. Unguarded, the request goes out as plain http to the TLS port, token included.
func TestSDK_SameHostDowngradeRefused(t *testing.T) {
	var console *httptest.Server
	console = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(console.URL, "https://", "http://", 1)+"/api/moved", http.StatusFound)
	}))
	defer console.Close()

	c := sdk.NewClient(console.URL, sdk.Insecure())
	c.SetAccessToken("test-token", "", 3600, "write")
	_, err := c.Execute(&sdk.Request{Method: "GET", Path: "/api/whoami"})
	if err == nil || !strings.Contains(err.Error(), "unsafe redirect refused") {
		t.Fatalf("err = %v, want the redirect refused", err)
	}
}

// Test T4b, made stricter, for the SDK: a redirect to another server is refused, not followed.
func TestSDK_OtherHostRedirectRefused(t *testing.T) {
	var otherHits atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		otherHits.Add(1)
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer other.Close()
	console := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(other.URL, "127.0.0.1", "localhost", 1)+r.URL.Path, http.StatusFound)
	}))
	defer console.Close()

	c := sdk.NewClient(console.URL, sdk.Insecure())
	c.SetAccessToken("test-token", "", 3600, "write")
	_, err := c.Execute(&sdk.Request{Method: "GET", Path: "/api/whoami"})
	if err == nil || !strings.Contains(err.Error(), "unsafe redirect refused") || otherHits.Load() != 0 {
		t.Fatalf("err = %v, other server called %d times; want refused and not called", err, otherHits.Load())
	}
}

// A redirect to https on the same host is still followed by the SDK.
func TestSDK_SameHostHTTPSRedirectFollowed(t *testing.T) {
	var auth atomic.Value
	console := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/whoami" {
			http.Redirect(w, r, "/api/moved", http.StatusFound)
			return
		}
		auth.Store(r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer console.Close()

	c := sdk.NewClient(console.URL, sdk.Insecure())
	c.SetAccessToken("test-token", "", 3600, "write")
	if _, err := c.Execute(&sdk.Request{Method: "GET", Path: "/api/whoami"}); err != nil {
		t.Fatal(err)
	}
	if auth.Load() != "Bearer test-token" {
		t.Errorf("token after the redirect = %v", auth.Load())
	}
}

// A refused redirect at login doesn't put the login URL, whose query string carries the username,
// into the error.
func TestSDK_RefusedLoginRedirectHidesTheURL(t *testing.T) {
	var console *httptest.Server
	console = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, strings.Replace(console.URL, "https://", "http://", 1)+r.URL.RequestURI(), http.StatusTemporaryRedirect) // keeps the query, as a proxy would
	}))
	defer console.Close()

	c := sdk.NewClient(console.URL, sdk.Insecure())
	c.SetUsernameAndPassword(`acme\\someuser`, "not-a-real-password")
	_, err := c.Execute(&sdk.Request{Method: "GET", Path: "/api/whoami"})
	if err == nil || !strings.Contains(err.Error(), "unsafe redirect refused") {
		t.Fatalf("err = %v, want the redirect refused", err)
	}
	if strings.Contains(err.Error(), "someuser") || strings.Contains(err.Error(), "oauth") {
		t.Errorf("the login URL is in the error: %v", err)
	}
}
