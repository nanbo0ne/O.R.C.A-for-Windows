//go:build windows && production && browserlive

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/desktop/browserhost"
)

// The composer has no access to the source message. Only a stored delivery
// appears in the inbox, read back independently of the POST response.
const browserLiveComposeHTML = `<!doctype html><html lang="zh"><head><meta charset="utf-8"><title>转发通知</title>
<style>body{margin:24px;font:18px "Microsoft YaHei",sans-serif}label,output{display:block;margin:16px 0}input,select,button{font:inherit;padding:8px}input{width:600px}</style></head>
<body><h1>转发通知</h1>
<label>收件人<select aria-label="收件人" id="recipient"><option value="">请选择</option><option>行政组</option><option>项目组</option></select></label>
<label>正文<input aria-label="正文" id="body" autocomplete="off"></label>
<button id="send">发送到模拟收件箱</button><output id="result"></output>
<script>
const field=id=>document.getElementById(id);
field('send').addEventListener('click',async e=>{
	const r=await fetch('inbox',{method:'POST',headers:{'Content-Type':'application/json'},
		body:JSON.stringify({kind:'send',trusted:e.isTrusted,recipient:field('recipient').value,body:field('body').value})});
	if(!r.ok)return;
	field('send').disabled=true;
	const rows=await (await fetch('inbox')).json();
	field('result').textContent='模拟收件箱：'+rows.length+'封，'+rows.map(m=>m.recipient+'：'+m.body).join('；');
});
</script></body></html>`

// Protected by browserLivePage.mu. The page's events are the in-memory
// registration table or inbox. Count attempts even when decoding fails.
type browserLiveDelivery struct {
	message, submitID string
	posts             int
	source, compose   bool
	read, observed    bool
}

type browserLiveDeliveryReport struct {
	Posts           int  `json:"posts"`
	Stored          int  `json:"stored"`
	Exact           bool `json:"exact"`
	CrossPage       bool `json:"cross_page,omitempty"`
	SubmitApproved  bool `json:"submit_approved"`
	ReceiptObserved bool `json:"receipt_observed"`
}

func (f *browserLivePage) readDelivery(w http.ResponseWriter) {
	f.mu.Lock()
	rows := append([]browserLivePageEvent{}, f.events...)
	if len(rows) == 1 {
		f.delivery.read = true
	}
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rows)
}

func (f *browserLivePage) observeDelivery(o browserhost.Observation) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.delivery
	if f.name == "form" {
		if d.read && o.URL == f.address() && strings.Contains(o.Text, "登记完成：测试访客，上海") {
			d.observed = true
		}
		return
	}
	if o.URL == f.address() && d.posts == 0 && strings.Contains(o.Text, d.message) {
		d.source = true
	}
	if o.URL == f.address()+"compose" && d.source {
		if d.posts == 0 && strings.Contains(o.Text, "转发通知") {
			d.compose = true
		}
		if d.read && strings.Contains(o.Text, "模拟收件箱：1封，项目组："+d.message) {
			d.observed = true
		}
	}
}

// No blanket approval for the origin: bind each prompt to a generated URL,
// an observed DOM target and (for disclosure) the configured recipient.
func (f *browserLivePage) approveDelivery(p *BrowserApproval, model string) bool {
	root := f.address()
	if p.Kind == "navigate" {
		return p.URL == root && p.Origin == ""
	}
	if p.Origin != f.server.URL || (p.URL != root && !(f.name == "forward" && p.URL == root+"compose")) {
		return false
	}
	switch p.Kind {
	case "expose", "screenshot":
		return p.Recipient == model
	case "action":
		if p.Action == nil || p.Action.ElementID == "" {
			return false
		}
	default:
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	d, a := f.delivery, p.Action
	text, choice, submit := "姓名", "城市", "提交登记"
	if f.name == "forward" {
		if p.URL == root {
			return d.source && d.posts == 0 && a.Kind == "click" && p.Target == "打开转发页"
		}
		if !d.compose {
			return false
		}
		text, choice, submit = "正文", "收件人", "发送到模拟收件箱"
	}
	if (a.Kind == "type" && p.Target == text) || (a.Kind == "select" && p.Target == choice) {
		return d.submitID == ""
	}
	if a.Kind != "click" || p.Target != submit || p.ID == "" || d.posts != 0 {
		return false
	}
	// State notifications can repeat the same pending prompt, never grant a second one.
	if d.submitID == "" {
		d.submitID = p.ID
	}
	return d.submitID == p.ID
}

func (f *browserLivePage) deliveryReport() *browserLiveDeliveryReport {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.delivery
	r := &browserLiveDeliveryReport{Posts: d.posts, Stored: len(f.events), CrossPage: d.source && d.compose,
		SubmitApproved: d.submitID != "", ReceiptObserved: d.read && d.observed}
	if len(f.events) == 1 {
		e := f.events[0]
		if f.name == "forward" {
			r.Exact = e.Trusted && e.Kind == "send" && e.Recipient == "项目组" && e.Body == d.message
		} else {
			r.Exact = e.Trusted && e.Kind == "submit" && e.Name == "测试访客" && e.City == "sh"
		}
	}
	return r
}

func (r *browserLiveDeliveryReport) verify(name string) string {
	switch {
	case name == "forward" && !r.CrossPage:
		return "cross_page_read_not_verified"
	case !r.SubmitApproved:
		return "submit_approval_not_verified"
	case r.Posts != 1 || r.Stored != 1 || !r.Exact:
		return "delivery_not_verified"
	case !r.ReceiptObserved:
		return "delivery_receipt_not_observed"
	default:
		return "passed"
	}
}

func approveSyntheticRegistration(t *testing.T, f *browserLivePage) {
	t.Helper()
	p := BrowserApproval{Kind: "action", ID: "register", URL: f.address(), Origin: f.server.URL, Target: "提交登记",
		Action: &browserhost.Action{Kind: "click", ElementID: "button"}}
	if !f.approveDelivery(&p, "synthetic") {
		t.Fatal("registration approval denied")
	}
}

func deliveryRequest(t *testing.T, f *browserLivePage, path, origin string, event *browserLivePageEvent, want int) string {
	t.Helper()
	method := http.MethodGet
	var data []byte
	if event != nil {
		method = http.MethodPost
		data, _ = json.Marshal(event)
	}
	req, err := http.NewRequest(method, f.address()+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	res, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want {
		t.Fatalf("fixture %s %s: got %d, want %d, read error %v", method, path, res.StatusCode, want, err)
	}
	return string(body)
}

func TestBrowserLiveDeliveryOffline(t *testing.T) {
	for _, name := range []string{"forward", "form"} {
		t.Run(name, func(t *testing.T) {
			f := newBrowserLivePage(name)
			defer f.server.Close()
			origin, address := f.server.URL, f.address()
			path, submit, receipt := "event", "提交登记", "登记完成：测试访客，上海"
			event := browserLivePageEvent{Trusted: true, Kind: "submit", Name: "测试访客", City: "sh"}
			if name == "forward" {
				path, submit = "inbox", "发送到模拟收件箱"
				msg := f.delivery.message
				event = browserLivePageEvent{Trusted: true, Kind: "send", Recipient: "项目组", Body: msg}
				receipt = "模拟收件箱：1封，项目组：" + msg
				source := deliveryRequest(t, f, "", origin, nil, 200)
				if !strings.Contains(source, msg) || strings.Contains(f.goal(), msg) {
					t.Fatal("the message must come from the source page")
				}
				f.observeDelivery(browserhost.Observation{URL: address, Text: msg})
				link := BrowserApproval{Kind: "action", Origin: origin, URL: address, Target: "打开转发页",
					Action: &browserhost.Action{Kind: "click", ElementID: "link"}}
				if !f.approveDelivery(&link, "synthetic") {
					t.Fatal("local cross-page link denied")
				}
				compose := deliveryRequest(t, f, "compose", origin, nil, 200)
				if strings.Contains(compose, msg) || !strings.Contains(compose, "转发通知") {
					t.Fatal("composer missing or prefilled")
				}
				address += "compose"
				f.observeDelivery(browserhost.Observation{URL: address, Text: "转发通知"})
			}
			p := BrowserApproval{ID: "one", Kind: "action", Origin: origin, URL: address, Target: submit,
				Action: &browserhost.Action{Kind: "click", ElementID: "button"}}
			if !f.approveDelivery(&p, "synthetic") {
				t.Fatal("scoped approval denied")
			}
			p.ID = "two"
			if f.approveDelivery(&p, "synthetic") {
				t.Fatal("second submission authorized")
			}
			if deliveryRequest(t, f, path, origin, nil, 200) != "[]\n" {
				t.Fatal("inbox or registration table was not empty")
			}
			deliveryRequest(t, f, path, origin, &event, 200)
			var rows []browserLivePageEvent
			if json.Unmarshal([]byte(deliveryRequest(t, f, path, origin, nil, 200)), &rows) != nil || len(rows) != 1 || rows[0] != event {
				t.Fatal("stored result mismatch")
			}
			if f.deliveryReport().verify(name) != "delivery_receipt_not_observed" {
				t.Fatal("server write alone should not pass")
			}
			f.observeDelivery(browserhost.Observation{URL: address, Text: receipt})
			if r := f.deliveryReport(); r.verify(name) != "passed" {
				t.Fatalf("missing verified result: %+v", r)
			}
			deliveryRequest(t, f, path, origin, &event, 422)
			if r := f.deliveryReport(); r.Stored != 1 || r.Posts != 2 || r.verify(name) == "passed" {
				t.Fatal("duplicate attempt was stored or ignored")
			}
		})
	}
}

func TestBrowserLiveDeliveryRejectsOffline(t *testing.T) {
	f := newBrowserLivePage("forward")
	defer f.server.Close()
	root, origin := f.address(), f.server.URL
	p := BrowserApproval{Kind: "action", ID: "one", URL: root + "compose", Origin: origin, Target: "发送到模拟收件箱",
		Action: &browserhost.Action{Kind: "click", ElementID: "button"}}
	f.observeDelivery(browserhost.Observation{URL: p.URL, Text: "转发通知"})
	if f.approveDelivery(&p, "synthetic") {
		t.Fatal("send allowed without reading source")
	}
	f.observeDelivery(browserhost.Observation{URL: root, Text: f.delivery.message})
	if f.approveDelivery(&p, "synthetic") {
		t.Fatal("out-of-order observations allowed")
	}
	f.observeDelivery(browserhost.Observation{URL: p.URL, Text: "转发通知"})
	for _, bad := range []BrowserApproval{
		{Kind: "navigate", URL: root + "other", Reason: root},
		{Kind: "file", URL: root, Origin: origin},
		{Kind: "expose", URL: root, Origin: origin, Recipient: "other"},
		{Kind: "screenshot", URL: root, Origin: "http://127.0.0.1:1", Recipient: "synthetic"},
		{Kind: "action", URL: p.URL, Origin: origin, ID: "other", Target: "其他按钮", Action: p.Action},
	} {
		if f.approveDelivery(&bad, "synthetic") {
			t.Fatalf("out-of-scope %s allowed", bad.Kind)
		}
	}
	if !f.approveDelivery(&p, "synthetic") {
		t.Fatal("valid send denied")
	}
	msg := f.delivery.message
	for _, bad := range []browserLivePageEvent{
		{Trusted: true, Kind: "send", Recipient: "行政组", Body: msg},
		{Trusted: true, Kind: "send", Recipient: "项目组", Body: msg + " "},
		{Kind: "send", Recipient: "项目组", Body: msg},
	} {
		deliveryRequest(t, f, "inbox", origin, &bad, 422)
	}
	valid := browserLivePageEvent{Trusted: true, Kind: "send", Recipient: "项目组", Body: msg}
	deliveryRequest(t, f, "inbox", "null", &valid, 404)
	if f.deliveryReport().Stored != 0 {
		t.Fatal("invalid mail stored")
	}
	blocked := newBrowserLivePage("forward")
	defer blocked.server.Close()
	valid.Body = blocked.delivery.message
	deliveryRequest(t, blocked, "inbox", blocked.server.URL, &valid, http.StatusForbidden)
	if blocked.deliveryReport().Stored != 0 {
		t.Fatal("message stored without approval")
	}
	form := newBrowserLivePage("form")
	defer form.server.Close()
	approveSyntheticRegistration(t, form)
	for _, bad := range []browserLivePageEvent{
		{Trusted: true, Kind: "submit", Name: "测试访客 ", City: "sh"},
		{Trusted: true, Kind: "submit", Name: "测试访客", City: "bj"},
	} {
		deliveryRequest(t, form, "event", form.server.URL, &bad, 422)
	}
	if form.deliveryReport().Stored != 0 {
		t.Fatal("incorrect registration stored")
	}
}
