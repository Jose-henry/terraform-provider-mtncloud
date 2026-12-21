package client

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Every request carries the access token, or the password at login, so the provider only talks to
// MTN Cloud over https. Security review 2026-12-16 (tests T3 and T4a): an http:// console URL, or an
// https answer that redirects to http on the same host, sent the token unencrypted.

// RequireHTTPS refuses a console URL that is not https.
func RequireHTTPS(u *url.URL) error {
	if strings.EqualFold(u.Scheme, "https") {
		return nil
	}
	return fmt.Errorf("the MTN Cloud URL must start with https://, not %s://: the provider sends your access token "+
		"or password with every request, and would send them unencrypted. Use https://%s", u.Scheme, u.Host)
}

// maxRedirects is Go's own default limit.
const maxRedirects = 10

// SafeRedirect is an http.Client CheckRedirect policy: it follows a redirect only to https on the
// host of the first request, so credentials are never sent unencrypted or to another server.
func SafeRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	first := via[0].URL
	if !strings.EqualFold(req.URL.Scheme, "https") || !strings.EqualFold(req.URL.Host, first.Host) {
		return fmt.Errorf("%w: %s://%s redirected the request to %s://%s; the provider only follows "+
			"redirects to https on the same host, so your credentials were not sent. Check the url "+
			"setting and any proxy between you and MTN Cloud",
			ErrUnsafeRedirect, first.Scheme, first.Host, req.URL.Scheme, req.URL.Host)
	}
	return nil
}

// ErrUnsafeRedirect marks a redirect SafeRedirect refused.
var ErrUnsafeRedirect = errors.New("unsafe redirect refused")
