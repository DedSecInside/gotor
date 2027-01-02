// Package sitemap reads XML sitemaps and sitemap indexes, as described at
// https://www.sitemaps.org/protocol.html.
package sitemap

import (
	"bufio"
	"compress/gzip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/net/html/charset"
)

// maxDepth is well above the three levels that a sitemap uses. It stops a
// hostile file from filling memory with nested elements.
const maxDepth = 32

var (
	// ErrNotSitemap means that the document is not an XML sitemap.
	ErrNotSitemap = errors.New("not an XML sitemap")
	// ErrTooLarge means that only the start of the sitemap was read.
	ErrTooLarge = errors.New("sitemap exceeds the size limit")
)

// Read calls visit for each location in a sitemap, in order, until visit
// returns false. index is true when the location is another sitemap rather than
// a page. The file may be compressed with gzip. At most limit bytes are read,
// before and after decompression.
//
// Locations read before an error have already been visited.
func Read(body io.Reader, limit int64, visit func(location string, index bool) bool) error {
	plain, err := decompress(body, limit)
	if err != nil {
		return err
	}
	decoder := xml.NewDecoder(plain)
	decoder.Strict = false // tolerate unescaped "&" in URLs
	decoder.CharsetReader = charset.NewReaderLabel

	var path []string // the open elements
	var location strings.Builder
	for {
		token, err := decoder.Token()
		if err != nil {
			return tokenError(err, len(path) > 0)
		}

		switch token := token.(type) {
		case xml.StartElement:
			path = append(path, token.Name.Local)
			if err := checkPath(path); err != nil {
				return err
			}
			location.Reset()
		case xml.CharData:
			if isLocation(path) {
				location.Write(token)
			}
		case xml.EndElement:
			value := strings.TrimSpace(location.String())
			if isLocation(path) && value != "" && !visit(value, path[0] == "sitemapindex") {
				return nil
			}
			path = path[:len(path)-1]
			if len(path) == 0 {
				return nil
			}
		}
	}
}

// decompress limits body, and unzips it if it starts like a gzip file.
func decompress(body io.Reader, limit int64) (io.Reader, error) {
	buffered := bufio.NewReader(&limitedReader{reader: body, left: limit})
	if magic, _ := buffered.Peek(2); string(magic) != "\x1f\x8b" {
		return buffered, nil
	}
	unzipped, err := gzip.NewReader(buffered)
	if err != nil {
		return nil, fmt.Errorf("decompress sitemap: %w", err)
	}
	return &limitedReader{reader: unzipped, left: limit}, nil
}

func tokenError(err error, started bool) error {
	switch {
	case err == io.EOF && !started:
		return ErrNotSitemap // no root element
	case errors.Is(err, ErrTooLarge):
		return ErrTooLarge
	}
	return fmt.Errorf("parse sitemap: %w", err)
}

// checkPath rejects other documents and hostile nesting.
func checkPath(path []string) error {
	if path[0] != "urlset" && path[0] != "sitemapindex" {
		return ErrNotSitemap
	}
	if len(path) > maxDepth {
		return errors.New("parse sitemap: too many nested elements")
	}
	return nil
}

// isLocation excludes extensions such as <image:loc> inside <image:image>.
func isLocation(path []string) bool {
	return len(path) == 3 && path[2] == "loc" &&
		(path[0] == "urlset" && path[1] == "url" || path[0] == "sitemapindex" && path[1] == "sitemap")
}

// limitedReader fails with ErrTooLarge, unlike io.LimitedReader, which makes a
// long file look complete.
type limitedReader struct {
	reader io.Reader
	left   int64
}

func (l *limitedReader) Read(buffer []byte) (int, error) {
	if l.left <= 0 {
		// A file of exactly the limit is not too large.
		var extra [1]byte
		if count, err := l.reader.Read(extra[:]); count == 0 && err != nil {
			return 0, err
		}
		return 0, ErrTooLarge
	}
	if int64(len(buffer)) > l.left {
		buffer = buffer[:l.left]
	}
	count, err := l.reader.Read(buffer)
	l.left -= int64(count)
	return count, err
}
