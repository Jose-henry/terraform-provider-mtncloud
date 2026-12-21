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
