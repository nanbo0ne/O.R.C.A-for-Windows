package hosttools

import (
	"io"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

type searchEngine int

const (
	searchBing searchEngine = iota
	searchBaidu
)

const (
	searchTitleRunes   = 512
	searchSnippetRunes = 2048
	searchURLBytes     = 8192
)

func parseSearchHTML(page string, limit int, engine searchEngine) []searchResult {
	if limit <= 0 {
		return nil
	}
	doc, err := html.Parse(io.LimitReader(strings.NewReader(page), searchResponseLimit))
	if err != nil {
		return nil
	}
	heading := "h2"
	if engine == searchBaidu {
		heading = "h3"
	}

	type candidate struct {
		searchResult
		key string
	}
	var results []searchResult
	seen := make(map[string]bool)
	var walk func(*html.Node, *candidate, bool)
	walk = func(n *html.Node, row *candidate, inHeading bool) {
		if n.Type != html.ElementNode || searchHidden(n) {
			return
		}
		card := engine.isCard(n)
		if card {
			// A result owns only its own heading and snippet, never a nested card's.
			if row != nil {
				return
			}
			row = &candidate{}
		} else if row != nil {
			inHeading = inHeading || n.Data == heading
			if inHeading && n.Data == "a" && row.URL == "" {
				href := strings.TrimSpace(searchAttr(n, "href"))
				key := searchURLKey(href)
				if key == "" {
					return
				}
				if title := engine.text(n, searchTitleRunes); title != "" {
					row.URL, row.Title, row.key = href, title, key
				}
				return
			}
			if !inHeading && row.URL != "" && row.Snippet == "" && engine.isSnippet(n) {
				row.Snippet = engine.text(n, searchSnippetRunes)
				return
			}
		}
		for child := n.FirstChild; child != nil && len(results) < limit; child = child.NextSibling {
			walk(child, row, inHeading)
		}
		if card && row.key != "" && !seen[row.key] {
			seen[row.key] = true
			results = append(results, row.searchResult)
		}
	}
	for n := doc.FirstChild; n != nil; n = n.NextSibling {
		walk(n, nil, false)
	}
	return results
}

func (engine searchEngine) isCard(n *html.Node) bool {
	if (engine == searchBing && n.Data != "li") || (engine == searchBaidu && n.Data != "div") {
		return false
	}
	for class := range strings.FieldsSeq(searchAttr(n, "class")) {
		if (engine == searchBing && class == "b_algo") ||
			(engine == searchBaidu && (class == "result" || class == "result-op")) {
			return true
		}
	}
	return false
}

func (engine searchEngine) isSnippet(n *html.Node) bool {
	if engine == searchBing {
		return n.Data == "p"
	}
	for class := range strings.FieldsSeq(searchAttr(n, "class")) {
		if class == "c-abstract" || class == "content-right" || strings.HasPrefix(class, "content-right_") {
			return true
		}
	}
	return false
}

func searchAttr(n *html.Node, key string) string {
	for _, attr := range n.Attr {
		if attr.Key == key && attr.Namespace == "" {
			return attr.Val
		}
	}
	return ""
}

func searchHidden(n *html.Node) bool {
	switch n.Data {
	case "script", "style", "template", "noscript", "svg", "iframe":
		return true
	}
	for _, attr := range n.Attr {
		if attr.Key == "hidden" || (attr.Key == "aria-hidden" && strings.EqualFold(attr.Val, "true")) {
			return true
		}
	}
	return false
}

// HTML text and attribute values have already been entity-decoded by net/html.
// Preserve inline word boundaries; only block breaks introduce new spaces.
func (engine searchEngine) text(root *html.Node, limit int) string {
	var text []rune
	var space bool
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			for _, r := range n.Data {
				if unicode.IsSpace(r) {
					space = true
					continue
				}
				if unicode.IsControl(r) {
					continue
				}
				if space && len(text) > 0 {
					text = append(text, ' ')
					if len(text) == limit {
						return
					}
				}
				space = false
				text = append(text, r)
				if len(text) == limit {
					return
				}
			}
			return
		}
		if n.Type != html.ElementNode || searchHidden(n) || engine.isCard(n) {
			return
		}
		block := n.Data == "br" || n.Data == "div" || n.Data == "p" || n.Data == "li"
		if block {
			space = true
		}
		for c := n.FirstChild; c != nil && len(text) < limit; c = c.NextSibling {
			walk(c)
		}
		if block {
			space = true
		}
	}
	walk(root)
	return strings.TrimSpace(string(text))
}

// Use a normalized key only for deduplication. Return the original link to
// callers, including its query order, escaping and fragment.
func searchURLKey(href string) string {
	if len(href) > searchURLBytes || !utf8.ValidString(href) || strings.ContainsRune(href, '\\') ||
		strings.IndexFunc(href, unicode.IsSpace) >= 0 {
		return ""
	}
	u, err := url.Parse(href)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil ||
		strings.HasSuffix(u.Host, ":") || strings.Trim(u.Hostname(), ".") == "" {
		return ""
	}
	if port := u.Port(); port != "" {
		if p, err := strconv.ParseUint(port, 10, 16); err != nil || p == 0 {
			return ""
		}
	}
	u.Host = strings.ToLower(u.Host)
	u.Fragment, u.RawFragment = "", ""
	return u.String()
}
