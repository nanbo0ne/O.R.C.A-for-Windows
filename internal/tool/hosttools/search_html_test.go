package hosttools

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSearchHTMLTitleAndSnippet(t *testing.T) {
	bing := `<ol><LI id=one CLASS='first b_algo extra'>
		<a href="https://wrong.test">site</a>
		<h2 data-id="123"><span><a title=">" HREF='https://news.test/a?x=1&amp;y=2'>
			Go&nbsp;<b>&#x26;</b> &#77;ore<span hidden>ad</span></a></span> badge</h2>
		<div class="b_caption"><p class="line">A<em>B</em><br>C &amp;lt; D
			<script>noise()</script><style>bad</style></p></div>
	</li><li class=b_algo><h2><a href=https://news.test/b>Second</a></h2></li>
	<li><p>unrelated</p></li></ol>`
	want := []searchResult{
		{Title: "Go & More", URL: "https://news.test/a?x=1&y=2", Snippet: "AB C &lt; D"},
		{Title: "Second", URL: "https://news.test/b"},
	}
	if got := parseBingHTML(bing, 5); !slices.Equal(got, want) {
		t.Errorf("Bing: got %#v, want %#v", got, want)
	}

	baidu := `<div id="1" class='c-container result other'>
		<a href="https://wrong.test">site</a>
		<h3 class=t><a rel=nofollow href="https://news.test/c">新<em>闻</em> &quot;A&quot;</a></h3>
		<span id=desc class="other content-right_Xy12">摘<span>要</span>&nbsp;一</span>
	</div><div class="result-op c-container">
		<h3><a href="http://news.test/d">第二条</a></h3>
		<div id=desc2 class="other c-abstract extra">前缀<div>中间</div>结尾</div>
	</div>`
	want = []searchResult{
		{Title: "新闻 \"A\"", URL: "https://news.test/c", Snippet: "摘要 一"},
		{Title: "第二条", URL: "http://news.test/d", Snippet: "前缀 中间 结尾"},
	}
	if got := parseBaiduHTML(baidu, 5); !slices.Equal(got, want) {
		t.Errorf("Baidu: got %#v, want %#v", got, want)
	}
}

func TestSearchHTMLRejectsNoise(t *testing.T) {
	bing := `<li class=b_algo_extra><h2><a href="https://wrong.test">similar class</a></h2></li>
		<li class=b_algo><a href="https://wrong.test">site</a><h2>heading only</h2></li>
		<!-- <li class="b_algo"><h2><a href="https://wrong.test">comment</a></h2></li> -->
		<h2><a href="https://wrong.test">unrelated</a></h2>`
	if got := parseBingHTML(bing, 5); len(got) != 0 {
		t.Errorf("unexpected Bing results: %#v", got)
	}
	const fake = `<h3><a href="https://wrong.test">Not a news result</a></h3>`
	for _, page := range []string{
		`<title>百度安全验证</title><form>` + fake + `</form>`,
		`<div class="results">` + fake + `</div><div class="result-tools">` + fake + `</div>`,
		`<script>let ad = '<div class="result">` + fake + `</div>';</script>`,
		`<template><div class="result">` + fake + `</div></template>`,
		`<div aria-hidden="true"><div class="result">` + fake + `</div></div>`,
		`<div class="result"><a href="https://wrong.test">site</a></div>` + fake,
		`<div class="result"><a href="https://wrong.test">site</a><h3>no link</h3></div>`,
	} {
		if got := parseBaiduHTML(page, 5); len(got) != 0 {
			t.Errorf("unexpected results for %q: %#v", page, got)
		}
	}
}

func TestSearchHTMLLinksAndLimit(t *testing.T) {
	card := func(link, title string) string {
		return `<li class="b_algo"><h2><a href="` + link + `">` + title + `</a></h2></li>`
	}
	var page strings.Builder
	for _, bad := range []string{
		"", "#top", "/relative", "//wrong.test", "javascript:alert(1)", "data:text/html,bad",
		"httpx://wrong.test", "http:opaque", "https://", "https:///path", "https://:80",
		"https://user@wrong.test", "https://wrong.test:99999", "https://wrong.test/%zz",
		"https://wrong.test:", "https://[invalid]/", "https://..", "https://wrong.test:0",
		"https://wrong.test/a b", "https://wrong.test/&#10;bad", `https://wrong.test\path`,
	} {
		page.WriteString(card(bad, "invalid"))
	}
	page.WriteString(card("https://blank.test", "&nbsp;"))
	page.WriteString(card("https://news.test/a", "first"))
	page.WriteString(card("https://news.test/a", "duplicate"))
	page.WriteString(`<li class="b_algo"><h2><a href="https://news.test/a">duplicate</a>
		<a href="https://wrong.test/more">more</a></h2></li>`)
	page.WriteString(card("https://NEWS.test/a#top", "same page"))
	page.WriteString(card("http://news.test/b", "second"))
	page.WriteString(card("https://news.test/c", "third"))
	want := []searchResult{{Title: "first", URL: "https://news.test/a"}, {Title: "second", URL: "http://news.test/b"}}
	for _, limit := range []int{-1, 0, 1, 2} {
		if got := parseBingHTML(page.String(), limit); !slices.Equal(got, want[:max(0, limit)]) {
			t.Errorf("limit %d: got %#v", limit, got)
		}
	}
}

func TestSearchHTMLBounds(t *testing.T) {
	const start = `<li class=b_algo><h2><a href="https://news.test">`
	const end = `</a></h2></li>`
	if got := parseBingHTML(strings.Repeat(" ", searchResponseLimit)+start+"late"+end, 1); len(got) != 0 {
		t.Fatalf("accepted a result beyond the response boundary: %#v", got)
	}
	long := strings.Repeat("文", 10000)
	page := `<li class=b_algo><h2><a href="https://news.test/` + long + `">too long</a></h2></li>` +
		start + long + `</a></h2><p>` + long + `</p></li>`
	got := parseBingHTML(page, 1)
	if len(got) != 1 || got[0].URL != "https://news.test" {
		t.Fatal("oversized URL was returned or consumed the limit")
	}
	if row := got[0]; !utf8.ValidString(row.Title+row.Snippet) ||
		utf8.RuneCountInString(row.Title) != 512 || utf8.RuneCountInString(row.Snippet) != 2048 {
		t.Fatalf("unexpected title/snippet bounds: %d/%d bytes", len(row.Title), len(row.Snippet))
	}
}

func TestSearchHTMLCardBoundaries(t *testing.T) {
	bing := `<li class="b_algo"><p>site label</p><h2><a href="javascript:bad()">ad</a>
		<a href="https://news.test/1">Actual</a></h2><p>Summary</p></li>
		<li class="b_algo"><h2><a href="https://news.test/2">Next</a></h2></li>`
	want := []searchResult{{Title: "Actual", URL: "https://news.test/1", Snippet: "Summary"},
		{Title: "Next", URL: "https://news.test/2"}}
	if got := parseBingHTML(bing, 5); !slices.Equal(got, want) {
		t.Fatalf("wrong title link or summary: %#v", got)
	}
	baidu := `<div class=result><h3><a href="https://news.test/1">Actual</a></h3>
		<div class=c-abstract>Summary<div class=result><h3><a href="https://wrong.test">nested</a></h3>
		<div class=c-abstract>unrelated</div></div></div></div>`
	if got := parseBaiduHTML(baidu, 5); !slices.Equal(got, want[:1]) {
		t.Fatalf("nested card leaked: %#v", got)
	}
}

type searchTestTransport func(*http.Request) (*http.Response, error)

func (f searchTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestSearchOfflineFallback(t *testing.T) {
	// runWebSearch uses a default client. Intercept every request in this
	// non-parallel test; never delegate to a network transport.
	const challenge = `<title>Verify you are human</title><form>Captcha</form>`
	const good = `<div class="result"><h3><a href="https://news.test/item">Item</a></h3></div>`
	const empty = `<div class="results"><h3><a href="https://wrong.test">No news</a></h3></div>`
	for _, tc := range []struct {
		name  string
		baidu string
	}{
		{"truncated second source", good + strings.Repeat(" ", searchResponseLimit)},
		{"neither source has results", empty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			var hosts []string
			http.DefaultTransport = searchTestTransport(func(req *http.Request) (*http.Response, error) {
				hosts = append(hosts, req.URL.Host)
				body := challenge
				if req.URL.Host == "www.baidu.com" {
					body = tc.baidu
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			out, err := (webSearch{}).Execute(t.Context(), json.RawMessage(`{"query":"synthetic news"}`))
			if !slices.Equal(hosts, []string{"cn.bing.com", "www.baidu.com"}) {
				t.Fatalf("unexpected request sequence: %v", hosts)
			}
			if tc.baidu == empty {
				if err == nil || out != "" || strings.Count(err.Error(), "no results parsed") != 2 {
					t.Fatalf("expected two failures without content, got %q, %v", out, err)
				}
				return
			}
			var rows []searchResult
			if err != nil || json.Unmarshal([]byte(out), &rows) != nil || len(rows) != 1 ||
				rows[0].URL != "https://news.test/item" || !strings.Contains(rows[0].Warning, "truncated at 1 MiB") {
				t.Fatalf("unexpected fallback: %q, %v", out, err)
			}
		})
	}
}
