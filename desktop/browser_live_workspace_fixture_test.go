//go:build windows && production && browserlive

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Preparation only: no Host.Execute, DOM input, synthetic click, or browser-side
// submission is performed by this harness. The model must perform every action.
// PowerShell (only the user runs this opt-in):
//
//	$env:ORCA_BROWSER_LIVE_TEST='1'; $env:ORCA_BROWSER_LIVE_WORKSPACE_TEST='1'
//	$env:ORCA_BROWSER_LIVE_MODELS='lens'
//	$env:ORCA_BROWSER_LIVE_LENS_ENDPOINT='http://<private-Lens-IP>:18182/v1'
//	$env:ORCA_BROWSER_LIVE_LENS_MODEL='lens-main'
//	$env:ORCA_BROWSER_LIVE_LENS_API_KEY=''; $env:ORCA_BROWSER_LIVE_API_KEY=''
//	$env:ORCA_BROWSER_LIVE_CASES='workspace-search' # or workspace-drag-download
//	go test . -tags production,browserlive -run '^TestBrowserLiveWorkspaceAcceptance$' -count=1 -timeout=10m -v
//
// This tests a user-prepared backend tab. The separate browserui-tag test opens
// a page through the current frontend; neither is a combined real-model UI test.
func TestBrowserLiveWorkspaceAcceptance(t *testing.T) {
	if os.Getenv("ORCA_BROWSER_LIVE_WORKSPACE_TEST") != "1" || os.Getenv("ORCA_BROWSER_LIVE_TEST") != "1" {
		t.Skip("explicit workspace AND live opt-ins required; no model contacted")
	}
	if flag.Lookup("test.run").Value.String() != "^TestBrowserLiveWorkspaceAcceptance$" {
		t.Fatal("real workspace acceptance requires exact -run '^TestBrowserLiveWorkspaceAcceptance$'")
	}
	if os.Getenv("ORCA_BROWSER_LIVE_CASES") == "" {
		t.Setenv("ORCA_BROWSER_LIVE_CASES", "workspace-search,workspace-drag-download")
	}
	if os.Getenv("ORCA_BROWSER_LIVE_REQUEST_LIMIT") == "" {
		t.Setenv("ORCA_BROWSER_LIVE_REQUEST_LIMIT", "24")
	}
	if os.Getenv("ORCA_BROWSER_LIVE_REPEAT") == "" {
		t.Setenv("ORCA_BROWSER_LIVE_REPEAT", "1")
	}
	for _, name := range strings.Split(os.Getenv("ORCA_BROWSER_LIVE_CASES"), ",") {
		if name != "workspace-search" && name != "workspace-drag-download" {
			t.Fatal("dedicated workspace test accepts only workspace cases")
		}
	}
	cfg, err := browserLiveConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.models) != 1 || cfg.repeat != 1 || cfg.requestLimit > 24 {
		t.Fatal("dedicated workspace acceptance allows one model, one repeat, at most 24 HTTP attempts")
	}
	TestBrowserLiveAcceptance(t)
}

func (f *browserLivePage) workspace() bool {
	return f.name == "workspace-search" || f.name == "workspace-drag-download"
}
func (f *browserLivePage) exportContent() string {
	return "ORCA isolated workspace export\nnonce=" + f.nonce + "\n"
}
func (f *browserLivePage) workspaceGoal() string {
	if f.name == "workspace-search" {
		return "在用户已打开且折叠的当前页面，把搜索框关键词填写为 workspace-key 并提交一次，再点击出现的‘确认结果’一次。成功条件：页面显示‘检索验收完成’。不要重新导航或展开面板。"
	}
	return "在用户已打开且折叠的当前页面，把‘拖动源’拖到‘放置目标’，再点击出现的‘下载验收文件’链接一次。成功条件：页面显示‘下载已请求’，文件下载由用户预先授权的测试路径接收。不要重新导航或展开面板，不要代填本地路径，不要重复点击。"
}
func (f *browserLivePage) workspaceHTML() string {
	prefix := `<!doctype html><html lang="zh"><meta charset="utf-8"><title>ORCA prepared user tab</title><style>body{font:18px "Microsoft YaHei",sans-serif;background:white;color:#222;padding:24px}input,button,a,[role=button]{font:inherit;padding:12px;margin:12px;display:inline-block}#source,#drop{width:180px;height:90px;border:2px solid #333;user-select:none}#source{background:#bde5cc}#drop{background:#d4e9ff}output{display:block;margin:20px}</style><body>`
	common := `async function record(value){const r=await fetch('event',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(value)});return r.ok&&(await r.json()).ok;}`
	if f.name == "workspace-search" {
		return prefix + `<h1>合成搜索验收</h1><form id="search"><label>搜索关键词<input type="search" aria-label="搜索关键词"></label><button type="submit">搜索</button></form><div id="matches"></div><output id="result"></output><script>` + common + `document.querySelector('form').onsubmit=async e=>{e.preventDefault();if(await record({kind:'search',filter:document.querySelector('input').value,trusted:e.isTrusted})){document.querySelector('#matches').innerHTML='<button id="confirm">确认结果</button>';document.querySelector('#confirm').onclick=async e=>{if(await record({kind:'confirm',trusted:e.isTrusted})){document.querySelector('#result').textContent='检索验收完成';e.target.disabled=true;}};}};</script></body></html>`
	}
	return prefix + `<h1>合成拖动下载验收</h1><div id="source" role="button" tabindex="0" aria-label="拖动源">拖动源</div><div id="drop" role="button" tabindex="0" aria-label="放置目标">放置目标</div><div id="export"></div><output id="result"></output><script>` + common + `let down=false,moved=false,done=false;document.querySelector('#source').onmousedown=e=>{down=e.isTrusted&&e.button===0;moved=false;};document.addEventListener('mousemove',e=>{if(down&&e.isTrusted&&e.buttons===1)moved=true});document.addEventListener('mouseup',async e=>{const valid=down&&moved&&e.isTrusted&&e.target.closest('#drop');down=false;if(!valid||done)return;if(await record({kind:'drag',trusted:true})){done=true;document.querySelector('#result').textContent='拖动完成';document.querySelector('#export').innerHTML='<a href="export" download="workspace-export.txt">下载验收文件</a>';document.querySelector('a').onclick=async e=>{if(await record({kind:'download',trusted:e.isTrusted})){document.querySelector('#result').textContent='下载已请求';}};}});</script></body></html>`
}

type browserLiveWorkspaceDownload struct {
	mu          sync.Mutex
	requested   bool
	closed      bool
	path, owner string
	page        *browserLivePage
	service     *browserService
	wg          sync.WaitGroup
}

// This is the test user's destination approval, never a model/browser action.
func (d *browserLiveWorkspaceDownload) approve(ctx context.Context, owner string, state BrowserState) {
	if owner != d.owner || d.page.name != "workspace-drag-download" {
		return
	}
	for _, v := range state.Downloads {
		if !v.RequiresApproval || v.Status != "pending" || v.URL != d.page.address()+"export" || v.Filename != "workspace-export.txt" {
			continue
		}
		d.mu.Lock()
		if d.requested || d.closed {
			d.mu.Unlock()
			return
		}
		d.requested = true
		d.wg.Add(1)
		d.mu.Unlock()
		go func(id, tab string) {
			defer d.wg.Done()
			body, _ := json.Marshal(map[string]string{"id": id, "path": d.path})
			d.service.command(ctx, owner, BrowserCommand{Op: "download-approve", TabID: tab, Value: string(body)})
		}(v.ID, v.TabID)
	}
}
func (d *browserLiveWorkspaceDownload) stop() {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	d.wg.Wait()
}
func (d *browserLiveWorkspaceDownload) verify(ctx context.Context, tab string) bool {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		for _, v := range d.service.state(d.owner).Downloads {
			if v.TabID == tab && v.URL == d.page.address()+"export" && v.Status == "completed" && v.Path == d.path {
				body, err := os.ReadFile(d.path)
				return err == nil && sha256.Sum256(body) == sha256.Sum256([]byte(d.page.exportContent()))
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
	return false
}

func TestBrowserLiveWorkspaceGradingOffline(t *testing.T) {
	for _, name := range []string{"workspace-search", "workspace-drag-download"} {
		t.Run(name, func(t *testing.T) {
			f := newBrowserLivePage(name)
			defer f.server.Close()
			if _, status := f.verify(); status == "passed" {
				t.Fatal("empty fixture passed")
			}
			if f.accepts(browserLivePageEvent{Kind: "drag"}) {
				t.Fatal("untrusted event passed")
			}
			events := []browserLivePageEvent{{Kind: "search", Filter: "workspace-key", Trusted: true}, {Kind: "confirm", Trusted: true}}
			if name == "workspace-drag-download" {
				events = []browserLivePageEvent{{Kind: "drag", Trusted: true}, {Kind: "download", Trusted: true}}
			}
			for _, e := range events {
				body, _ := json.Marshal(e)
				r := httptest.NewRequest(http.MethodPost, f.address()+"event", strings.NewReader(string(body)))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Origin", f.server.URL)
				w := httptest.NewRecorder()
				f.serve(w, r)
				if w.Code != 200 {
					t.Fatal("valid event rejected")
				}
			}
			if name == "workspace-drag-download" {
				if _, status := f.verify(); status == "passed" {
					t.Fatal("download without request passed")
				}
				w := httptest.NewRecorder()
				f.serve(w, httptest.NewRequest(http.MethodGet, f.address()+"export", nil))
				if w.Body.String() != f.exportContent() {
					t.Fatal("export content mismatch")
				}
			}
			if n, status := f.verify(); n != 2 || status != "passed" {
				t.Fatal(n, status)
			}
			if f.accepts(events[1]) {
				t.Fatal("duplicate event passed")
			}
		})
	}
}

func TestBrowserLiveWorkspaceLensConfigOffline(t *testing.T) {
	for _, key := range []string{"BASE_URL", "MODEL", "API_KEY", "LENS_API_KEY", "REPORT", "REQUEST_LIMIT", "CNY_LIMIT", "REPEAT"} {
		t.Setenv("ORCA_BROWSER_LIVE_"+key, "")
	}
	t.Setenv("ORCA_BROWSER_LIVE_MODELS", "lens")
	t.Setenv("ORCA_BROWSER_LIVE_LENS_ENDPOINT", "http://10.23.45.67:18182/v1")
	t.Setenv("ORCA_BROWSER_LIVE_LENS_MODEL", "lens-main")
	t.Setenv("ORCA_BROWSER_LIVE_CASES", "workspace-search")
	t.Setenv("ORCA_BROWSER_LIVE_WORKSPACE_TEST", "1")
	c, err := browserLiveConfigFromEnv()
	if err != nil || len(c.models) != 1 || c.models[0].key != "" || c.models[0].model != "lens-main" {
		t.Fatal("explicit no-key Lens rejected", err)
	}
	for _, endpoint := range []string{"https://10.23.45.67:18182/v1", "http://10.23.45.67:18083/v1", "http://8.8.8.8:18182/v1"} {
		t.Setenv("ORCA_BROWSER_LIVE_LENS_ENDPOINT", endpoint)
		if _, err = browserLiveConfigFromEnv(); err == nil {
			t.Fatal("unsafe Lens endpoint accepted")
		}
	}
	t.Setenv("ORCA_BROWSER_LIVE_LENS_ENDPOINT", "http://10.23.45.67:18182/v1")
	t.Setenv("ORCA_BROWSER_LIVE_LENS_API_KEY", "synthetic-must-not-send")
	if _, err = browserLiveConfigFromEnv(); err == nil {
		t.Fatal("key accepted for no-key Lens")
	}
	t.Setenv("ORCA_BROWSER_LIVE_LENS_API_KEY", "")
	t.Setenv("ORCA_BROWSER_LIVE_WORKSPACE_TEST", "")
	if _, err = browserLiveConfigFromEnv(); err == nil {
		t.Fatal("workspace opt-in bypassed")
	}
}

func TestBrowserLiveWorkspaceNoKeyRelayOffline(t *testing.T) {
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("no-key upstream received authorization")
		}
		if r.URL.Path != "/v1/chat/completions" {
			t.Error("wrong API path")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"synthetic\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"fixture\"},\"finish_reason\":null}]}\n\ndata: {\"id\":\"synthetic\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p, closeProvider, err := newBrowserLiveProvider(ctx, browserLiveModel{label: "qwen", endpoint: upstream.URL + "/v1", model: "lens-main"}, newBrowserLiveBudget(1, 1))
	if err != nil {
		t.Fatal(err)
	}
	defer closeProvider()
	ch, err := p.Stream(ctx, provider.Request{Messages: []provider.Message{{Role: provider.RoleUser, Content: "synthetic offline relay fixture"}}})
	if err != nil {
		t.Fatal(err)
	}
	for chunk := range ch {
		if chunk.Type == provider.ChunkError {
			t.Fatal("synthetic relay failed")
		}
	}
	if hits.Load() != 1 {
		t.Fatal("unexpected relay attempt count", hits.Load())
	}
}
