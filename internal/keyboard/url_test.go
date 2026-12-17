package keyboard

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	v1 "github.com/webitel/chat_manager/api/proto/chat"
)

func TestWebURL(t *testing.T) {
	tests := []struct {
		raw    string
		want   string
		scheme string
		ok     bool
	}{
		{raw: "https://example.com/path?q=1#top", want: "https://example.com/path?q=1#top", scheme: "https", ok: true},
		{raw: "http://example.com", want: "http://example.com", scheme: "http", ok: true},
		{raw: "HTTPS://EXAMPLE.COM", want: "HTTPS://EXAMPLE.COM", scheme: "https", ok: true},
		{raw: "  https://example.com \n", want: "https://example.com", scheme: "https", ok: true},
		{raw: "https://приклад.укр/шлях?п=1", want: "https://приклад.укр/шлях?п=1", scheme: "https", ok: true},
		{raw: "https://example.com:8443/{{id}}", want: "https://example.com:8443/{{id}}", scheme: "https", ok: true},
		{raw: "javascript:document.title='MARKER'", scheme: "javascript"},
		{raw: "JavaScript:alert(1)", scheme: "javascript"},
		{raw: "\u00a0javascript:alert(1)", scheme: "javascript"},
		{raw: "java\tscript:alert(1)"},
		{raw: "data:text/html,<b>x</b>", scheme: "data"},
		{raw: "vbscript:msgbox(1)", scheme: "vbscript"},
		{raw: "file:///etc/hosts", scheme: "file"},
		{raw: "ftp://example.com/file", scheme: "ftp"},
		{raw: "tel:+380000000000", scheme: "tel"},
		{raw: "mailto:user@example.com", scheme: "mailto"},
		{raw: "https:example.com", scheme: "https"},
		{raw: "https:///path", scheme: "https"},
		{raw: "https://:443/path", scheme: "https"},
		{raw: `https:\\example.com`, scheme: "https"},
		{raw: "//example.com/path"},
		{raw: "/relative/path"},
		{raw: "example.com"},
		{raw: ""},
	}
	for _, tc := range tests {
		t.Run(tc.raw, func(t *testing.T) {
			got, scheme, ok := webURL(tc.raw)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.scheme, scheme)

			if tc.ok {
				assert.Equal(t, tc.want, got)
			}
		})
	}
}

func urlButton(link string) *v1.Button {
	return &v1.Button{Text: "open", Type: "url", Url: link}
}

func replyButton(code string) *v1.Button {
	return &v1.Button{Text: code, Type: "reply", Code: code}
}

func TestDropNonWebURLs(t *testing.T) {
	t.Run("keeps web links and buttons without url", func(t *testing.T) {
		rows := []*v1.Buttons{
			{Button: []*v1.Button{urlButton("https://example.com"), replyButton("yes")}},
			{Button: []*v1.Button{urlButton(" http://example.com/a ")}},
		}
		got, dropped := DropNonWebURLs(rows)
		assert.Empty(t, dropped)
		require.Len(t, got, 2)
		require.Len(t, got[0].GetButton(), 2)
		assert.Equal(t, "https://example.com", got[0].GetButton()[0].GetUrl())
		assert.Equal(t, "yes", got[0].GetButton()[1].GetCode())
		require.Len(t, got[1].GetButton(), 1)
		assert.Equal(t, "http://example.com/a", got[1].GetButton()[0].GetUrl(), "url trimmed")
	})

	t.Run("drops a non-web link and keeps the rest of its row", func(t *testing.T) {
		rows := []*v1.Buttons{
			{Button: []*v1.Button{urlButton("javascript:document.title='MARKER'"), replyButton("yes")}},
		}
		got, dropped := DropNonWebURLs(rows)
		assert.Len(t, dropped, 1)
		require.Len(t, got, 1)
		require.Len(t, got[0].GetButton(), 1)
		assert.Equal(t, "yes", got[0].GetButton()[0].GetCode())
	})

	t.Run("drops a row left empty", func(t *testing.T) {
		rows := []*v1.Buttons{
			{Button: []*v1.Button{urlButton("javascript:alert(1)")}},
			{Button: []*v1.Button{replyButton("yes")}},
		}
		got, dropped := DropNonWebURLs(rows)
		assert.Len(t, dropped, 1)
		require.Len(t, got, 1)
		assert.Equal(t, "yes", got[0].GetButton()[0].GetCode())
	})

	t.Run("drops a non-web link whatever the url type case", func(t *testing.T) {
		rows := []*v1.Buttons{
			{Button: []*v1.Button{{Text: "open", Type: "URL", Url: "javascript:alert(1)"}, replyButton("yes")}},
		}
		got, dropped := DropNonWebURLs(rows)
		assert.Len(t, dropped, 1)
		require.Len(t, got, 1)
		require.Len(t, got[0].GetButton(), 1)
		assert.Equal(t, "yes", got[0].GetButton()[0].GetCode())
	})

	t.Run("keeps a non-url button without its non-web link", func(t *testing.T) {
		rows := []*v1.Buttons{
			{Button: []*v1.Button{{Text: "pic", Type: "reply", Code: "pic", Url: "data:image/png;base64,AA=="}}},
		}
		got, dropped := DropNonWebURLs(rows)
		assert.Len(t, dropped, 1)
		require.Len(t, got, 1)
		require.Len(t, got[0].GetButton(), 1)
		assert.Equal(t, "pic", got[0].GetButton()[0].GetCode())
		assert.Empty(t, got[0].GetButton()[0].GetUrl())
	})

	t.Run("nothing left returns nil", func(t *testing.T) {
		rows := []*v1.Buttons{
			{Button: []*v1.Button{urlButton("javascript:alert(1)"), urlButton("vbscript:x")}},
		}
		got, dropped := DropNonWebURLs(rows)
		assert.Equal(t, []string{"javascript", "vbscript"}, dropped)
		assert.Nil(t, got)
	})

	t.Run("drops a url button without a link", func(t *testing.T) {
		rows := []*v1.Buttons{
			{Button: []*v1.Button{urlButton(""), urlButton("   "), replyButton("yes")}},
		}
		got, dropped := DropNonWebURLs(rows)
		assert.Equal(t, []string{"", ""}, dropped)
		require.Len(t, got, 1)
		require.Len(t, got[0].GetButton(), 1)
		assert.Equal(t, "yes", got[0].GetButton()[0].GetCode())
	})

	t.Run("keeps an empty row that had no buttons", func(t *testing.T) {
		rows := []*v1.Buttons{
			{},
			{Button: []*v1.Button{urlButton("javascript:alert(1)")}},
		}
		got, dropped := DropNonWebURLs(rows)
		assert.Len(t, dropped, 1)
		require.Len(t, got, 1)
		assert.Empty(t, got[0].GetButton())
	})

	t.Run("nil and empty input", func(t *testing.T) {
		got, dropped := DropNonWebURLs(nil)
		assert.Empty(t, dropped)
		assert.Nil(t, got)

		empty := []*v1.Buttons{nil, {}}
		got, dropped = DropNonWebURLs(empty)
		assert.Empty(t, dropped)
		assert.Equal(t, empty, got)
	})

	t.Run("applied twice is a no-op", func(t *testing.T) {
		rows := []*v1.Buttons{
			{Button: []*v1.Button{urlButton("javascript:alert(1)"), urlButton("https://example.com")}},
		}
		once, dropped := DropNonWebURLs(rows)
		assert.Len(t, dropped, 1)
		twice, dropped := DropNonWebURLs(once)
		assert.Empty(t, dropped)
		assert.Equal(t, once, twice)
	})
}

func TestMarkupV2_URLButton(t *testing.T) {
	tests := []struct {
		name string
		link string
		ok   bool
	}{
		{name: "https", link: "https://example.com", ok: true},
		{name: "http", link: "http://example.com", ok: true},
		{name: "fragment", link: "https://example.com#top", ok: true},
		{name: "javascript", link: "javascript:alert(1)", ok: false},
		{name: "ftp", link: "ftp://example.com", ok: false},
		{name: "relative", link: "/path", ok: false},
		{name: "no host name", link: "https://:443", ok: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := MarkupV2([]*v1.Buttons{{Button: []*v1.Button{urlButton(tc.link)}}})
			if !tc.ok {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "messages.keyboard.button.url.invalid")

				return
			}

			require.NoError(t, err)
			require.Len(t, got.GetButtons(), 1)
			require.Len(t, got.GetButtons()[0].GetRow(), 1)
			assert.Equal(t, tc.link, got.GetButtons()[0].GetRow()[0].GetUrl())
		})
	}
}
