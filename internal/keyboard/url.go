package keyboard

import (
	"net/url"
	"strings"

	v1 "github.com/webitel/chat_manager/api/proto/chat"
)

// webURL reports whether raw is an absolute http(s) URL with a host,
// the only kind of button link a client may open.
// It returns raw without surrounding white space and the scheme found.
// The link itself is not re-encoded: that would turn an IDN host
// into a percent-encoded one, which providers do not accept;
// so a client that puts it into HTML must escape it.
func webURL(raw string) (link, scheme string, ok bool) {
	link = strings.TrimSpace(raw)

	nav, err := url.Parse(link)
	if err != nil {
		return link, "", false
	}

	return link, nav.Scheme, isWebURL(nav)
}

func isWebURL(nav *url.URL) bool {
	// url.Parse lowercases the scheme
	return (nav.Scheme == "https" || nav.Scheme == "http") && nav.Hostname() != ""
}

func isURLButton(btn *v1.Button) bool {
	return strings.EqualFold(btn.GetType(), "url")
}

// DropNonWebURLs removes the links that are not absolute http(s) URLs:
// a button of the "url" type with such (or no) link is removed, together
// with the row left empty by that; a button of any other type loses its link.
// Kept links are trimmed of white space in place.
// It returns the schemes of the links removed ("" when none or invalid).
func DropNonWebURLs(rows []*v1.Buttons) ([]*v1.Buttons, []string) {
	var (
		dropped []string
		kept    = rows[:0:0]
	)

	for _, row := range rows {
		var buttons []*v1.Button

		for _, btn := range row.GetButton() {
			if btn.GetUrl() != "" || isURLButton(btn) {
				link, scheme, ok := webURL(btn.GetUrl())
				if !ok {
					dropped = append(dropped, scheme)

					if isURLButton(btn) {
						continue
					}

					link = ""
				}

				btn.Url = link
			}

			buttons = append(buttons, btn)
		}

		if len(buttons) == 0 && len(row.GetButton()) != 0 {
			continue // all buttons dropped
		}

		if row != nil {
			row.Button = buttons
		}

		kept = append(kept, row)
	}

	if len(dropped) == 0 {
		return rows, nil
	}

	if len(kept) == 0 {
		return nil, dropped
	}

	return kept, dropped
}
