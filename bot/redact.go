package bot

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const redacted = "REDACTED"

var secretHeaders = []string{
	"Authorization",
	"Proxy-Authorization",
	"Cookie",
	"Set-Cookie",
	"X-Viber-Auth-Token",
	"X-Webitel-Sign",
	"X-Access-Token",
	"X-Api-Key",
}

var secretParams = []string{
	"access_token",
	"appsecret_proof",
	"client_secret",
	"fb_exchange_token",
	"input_token",
	"api_key",
	"token",
	"secret",
	"password",
}

// https://core.telegram.org/bots/api#making-requests
var botTokenSegment = regexp.MustCompile(`/bot[0-9]+:[^/]+`)

func redactHeader(h http.Header) http.Header {
	out := h.Clone()
	for _, name := range secretHeaders {
		values := out.Values(name)
		if len(values) == 0 {
			continue
		}

		masked := make([]string, len(values))
		for i, v := range values {
			if scheme, _, ok := strings.Cut(v, " "); ok && name == "Authorization" {
				masked[i] = scheme + " " + redacted

				continue
			}

			masked[i] = redacted
		}

		out[http.CanonicalHeaderKey(name)] = masked
	}

	return out
}

func RedactURL(u *url.URL) *url.URL {
	if u == nil {
		return nil
	}

	out := *u
	if out.User != nil {
		out.User = url.User(redacted)
	}

	if botTokenSegment.MatchString(out.Path) {
		out.Path = botTokenSegment.ReplaceAllString(out.Path, "/bot"+redacted)
		out.RawPath = ""
	}

	if out.RawQuery != "" {
		query := out.Query()
		masked := false

		for _, name := range secretParams {
			if query.Has(name) {
				query.Set(name, redacted)

				masked = true
			}
		}

		if masked {
			out.RawQuery = query.Encode()
		}
	}

	return &out
}

func RedactURLError(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}

	link := redacted
	if u, parseErr := url.Parse(urlErr.URL); parseErr == nil {
		link = RedactURL(u).String()
	}

	if link == urlErr.URL {
		return err
	}

	return &url.Error{Op: urlErr.Op, URL: link, Err: urlErr.Err}
}

type RedactedClient struct {
	*http.Client
}

func (c RedactedClient) Do(req *http.Request) (*http.Response, error) {
	res, err := c.Client.Do(req) // #nosec G704 -- the URL comes from the bot settings, not from the incoming request

	return res, RedactURLError(err)
}
