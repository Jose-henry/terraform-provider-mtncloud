package morpheus

// MTN Cloud patches to v0.6.0. Every change from the upstream release:
//   - this file, and three lines in client.go: one installs safeRedirect, one keeps its error (the
//     SDK otherwise reports a refused redirect as "API returned HTTP 302"), and one drops the URL
//     from transport errors (withoutURL): at login it carries the username in the query string;
//   - apps.go (CreateApp) and blueprints.go (CreateBlueprint): removed fmt.Println(req.Body), which
//     printed the whole request, passwords included, to the plugin's output and so to Terraform's log.
//
// Every request carries the access token, and login carries the password. Go keeps the
// Authorization header on a redirect to the same host, even from https to http, so an https
// answer that redirected to http sent the token unencrypted (security review 2026-12-16, test
// T4a). This policy follows a redirect only to https on the host of the first request.

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-resty/resty/v2"
)

var safeRedirect = resty.RedirectPolicyFunc(func(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("stopped after %d redirects", len(via))
	}
	first := via[0].URL
	if !strings.EqualFold(req.URL.Scheme, "https") || !strings.EqualFold(req.URL.Host, first.Host) {
		return fmt.Errorf("%w: %s://%s redirected the request to %s://%s; the provider only "+
			"follows redirects to https on the same host, so your credentials were not sent", errUnsafeRedirect, first.Scheme, first.Host, req.URL.Scheme, req.URL.Host)
	}
	return nil
})

// errUnsafeRedirect marks a redirect safeRedirect refused.
var errUnsafeRedirect = errors.New("unsafe redirect refused")

// withoutURL reports a transport error without the request URL, whose query string carries the
// username at login: Go's *url.Error prints the whole URL.
func withoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
