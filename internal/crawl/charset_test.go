package crawl

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExecuteDecodesPageCharset(t *testing.T) {
	t.Parallel()
	const windows1251Title = "<title>\xcf\xf0\xe8\xe2\xe5\xf2</title>"
	padding := "<!--" + strings.Repeat("x", 2048) + "-->"

	tests := []struct {
		name        string
		contentType string
		body        string
		title       string
	}{
		{"header", "text/html; charset=windows-1251", windows1251Title, "Привет"},
		{"meta charset", "text/html", `<meta charset="windows-1251">` + windows1251Title, "Привет"},
		{"meta http-equiv", "text/html", `<meta http-equiv="Content-Type" content="text/html; charset=windows-1251">` + windows1251Title, "Привет"},
		{"header wins over meta", "text/html; charset=windows-1251", `<meta charset="utf-8">` + windows1251Title, "Привет"},
		{"multibyte", "text/html; charset=shift_jis", "<title>\x93\xfa\x96\x7b</title>", "日本"},
		{"stateful encoding in ASCII bytes", "text/html", "<meta charset=\"iso-2022-jp\"><title>\x1b$BF|K\\\x1b(B</title>", "日本"},
		{"UTF-16 byte order mark", "text/html", "\xff\xfe<\x00t\x00i\x00t\x00l\x00e\x00>\x00\x1f\x04<\x00/\x00t\x00i\x00t\x00l\x00e\x00>\x00", "П"},
		{"declared UTF-8", "text/html; charset=utf-8", "<title>Привет</title>", "Привет"},
		{"undeclared UTF-8", "text/html", "<title>Привет</title>", "Привет"},
		{"undeclared UTF-8 after the sniffed prefix", "text/html", padding + "<title>Привет</title>", "Привет"},
		{"undeclared legacy bytes", "text/html", "<title>caf\xe9</title>", "café"},
		{"unknown charset", "text/html; charset=bogus", "<title>Привет</title>", "Привет"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Type", test.contentType)
				_, _ = writer.Write([]byte(test.body))
			}))
			defer server.Close()

			report, err := Execute(context.Background(), directRequest(server.URL, 0))
			if err != nil {
				t.Fatal(err)
			}
			if len(report.Pages) != 1 || len(report.Errors) != 0 {
				t.Fatalf("unexpected report: %#v", report)
			}
			metadata := report.Pages[0].Metadata
			if metadata.Title != test.title {
				t.Errorf("title = %q, want %q", metadata.Title, test.title)
			}
			if metadata.ContentLength != int64(len(test.body)) {
				t.Errorf("content length = %d, want the %d bytes received", metadata.ContentLength, len(test.body))
			}
		})
	}
}
