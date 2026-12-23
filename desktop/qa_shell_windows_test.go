//go:build windows && production

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	winopt "github.com/wailsapp/wails/v2/pkg/options/windows"
	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// Use the actual embedded bundle and Wails bindings, never an installed user's
// profile. Verify restoration and the main controller on separate launches.
func TestPortableQAShell(t *testing.T) {
	if os.Getenv("ORCA_PORTABLE_SHELL_TEST") != "1" {
		t.Skip("requires an opt-in QA build and compiled frontend")
	}
	if !qaEnabled() {
		t.Fatalf("cannot run portable shell test with channel %q", channel)
	}
	if os.Getenv("ORCA_SHELL_STAGE") != "" {
		qaShellChild(t)
		return
	}
	root := t.TempDir()
	var calls atomic.Int32
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"portable-demo"}]}`)
			return
		}
		var input struct {
			Model    string
			Messages []json.RawMessage
			Tools    []json.RawMessage
			Stream   bool
		}
		if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&input) != nil || input.Model != "portable-demo" || len(input.Messages) == 0 {
			http.Error(w, "unexpected synthetic request", 400)
			return
		}
		answer := "fixture"
		if len(input.Tools) > 0 {
			calls.Add(1)
			last := string(input.Messages[len(input.Messages)-1])
			isMain := strings.Contains(last, "check-main")
			dispatched, waited := false, false
			for _, raw := range input.Tools {
				var schema struct{ Function struct{ Name string } }
				if err := json.Unmarshal(raw, &schema); err != nil {
					t.Error(err)
				}
				switch schema.Function.Name {
				case "conversation_dispatch":
					dispatched = true
				case "conversation_wait":
					waited = true
				}
			}
			if dispatched != isMain || waited != isMain {
				t.Errorf("controller tool exposure: main=%v dispatch=%v wait=%v", isMain, dispatched, waited)
			}
			switch {
			case isMain:
				answer = "PROBE-PASSED-MAIN"
			case strings.Contains(last, "check-two"):
				answer = "PROBE-PASSED-TWO"
			case strings.Contains(last, "check-one"):
				answer = "PROBE-PASSED-ONE"
			}
		}
		if input.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"id\":\"probe\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q},\"finish_reason\":null}]}\n\n", answer)
			fmt.Fprint(w, "data: {\"id\":\"probe\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":50,\"completion_tokens\":7,\"total_tokens\":57}}\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprintf(w, `{"id":"probe","choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, answer)
	}))
	defer svc.Close()
	for i, stage := range []string{"one", "two", "main"} {
		ctx, cancel := context.WithTimeout(t.Context(), 65*time.Second)
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.v", "-test.run=^TestPortableQAShell$", "-test.timeout=60s")
		cmd.Env = append(os.Environ(), "ORCA_SHELL_STAGE="+stage, "ORCA_SHELL_FOLDER="+root, "ORCA_SHELL_URL="+svc.URL+"/v1")
		b, err := cmd.CombinedOutput()
		cancel()
		t.Logf("launch %d: %s", i+1, b)
		if err != nil || calls.Load() != int32(i+1) || !strings.Contains(string(b), "rendered") {
			t.Fatalf("launch %d: %v, foreground requests=%d", i+1, err, calls.Load())
		}
	}
}

func qaShellChild(t *testing.T) {
	t.Helper()
	folder := os.Getenv("ORCA_SHELL_FOLDER")
	stage := os.Getenv("ORCA_SHELL_STAGE")
	url := os.Getenv("ORCA_SHELL_URL")
	if !filepath.IsAbs(folder) || (stage != "one" && stage != "two" && stage != "main") || !strings.HasPrefix(url, "http://127.0.0.1:") {
		t.Fatal("missing test fixture")
	}
	if err := initializeQAAt(folder); err != nil {
		t.Fatal(err)
	}
	a := NewApp()
	result := make(chan string, 1)
	exited := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		exited <- wails.Run(&options.App{
			Title: "Portable QA - isolated acceptance",
			Width: 1240, Height: 730, StartHidden: true,
			AssetServer: &assetserver.Options{Assets: assets, Middleware: a.workspaceMediaMiddleware()},
			Windows:     &winopt.Options{WebviewGpuIsDisabled: true, WebviewUserDataPath: browserPreviewWebviewDataPath()},
			OnStartup: func(ctx context.Context) {
				a.startup(ctx)
				if stage == "main" {
					tab, err := a.OpenAutomationTab("")
					if err != nil || tab.PromptMode != promptModeOrca || tab.ReadOnly {
						t.Errorf("open fixed main tab: %v, prompt=%s, readOnly=%v", err, tab.PromptMode, tab.ReadOnly)
					}
				}
			},
			OnShutdown: a.shutdown, Bind: []any{a},
			OnDomReady: func(ctx context.Context) {
				wruntime.EventsOnce(ctx, "qa:receipt", func(data ...any) {
					result <- fmt.Sprint(data...)
					go wruntime.Quit(ctx)
				})
				wruntime.WindowExecJS(ctx, fmt.Sprintf(`(async()=>{
                    const stage=%q, url=%q, limit=Date.now()+35000;
                    const emit=x=>window.runtime.EventsEmit("qa:receipt", x);
                    let step="mount";
                    const until=async test=>{
                        while (Date.now()<limit) {
                            if(await test())return;
                            await new Promise(resolve=>setTimeout(resolve,125));
                        }
                        throw Error("timeout");
                    };
                    try {
                        const app=window.go.main.App;
                        await until(()=>document.querySelectorAll("button").length>=4 && document.querySelector("textarea,[contenteditable=true]"));
                        step="settings";
                        let s=await app.Settings();
                        if (!s.portableQA || s.checkUpdates || (s.officialProviders||[]).length)throw Error("profile");
                        if(stage==="one"){
                            if ((s.providers||[]).length)throw Error("unexpected providers");
                            step="open model service";
                            const find=q=>document.querySelector(q);
                            const buttons=q=>Array.from(document.querySelectorAll(q));
                            const add=()=>find(".settings-center .settings-section__actions button");
                            window.dispatchEvent(new CustomEvent("orca:open-settings",{detail:"providers"}));
                            await until(()=>buttons(".settings-center button.settings-subtab").length===2);
                            buttons(".settings-center button.settings-subtab")[1].click();
                            step="custom provider";
                            await until(()=>add() && !add().disabled);
                            add().click();
                            const editor=()=>find(".provider-editor--wizard");
                            await until(()=>editor());
                            step="fill form";
                            const fields=editor().querySelectorAll(':scope > input.mem-input:not([type="password"])');
                            if(fields.length!==3)throw Error("unexpected provider fields: "+fields.length);
                            const setValue=Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value").set;
                            for(const [i,val] of ["demo",url,"portable-demo"].entries()){
                                setValue.call(fields[i],val);
                                fields[i].dispatchEvent(new Event("input",{bubbles:true}));
                            }
                            editor().querySelector(':scope > label.set-check input').click();
                            const save=()=>editor().querySelector('.prov-card__actions .btn--primary');
                            step="save";
                            await until(()=>save() && !save().disabled);
                            save().click();
                            await until(async()=>!editor() && (await app.Settings()).providers?.[0]?.keyless);
                            step="close settings";
                            const panel=find(".settings-center").parentElement;
                            panel.querySelector("header button").click();
                            await until(()=>!find(".settings-center"));
                        }
                        step="verify";
                        s=await app.Settings();
                        if ((s.providers||[]).length!==1 || s.providers[0].baseUrl!==url)throw Error("provider");
                        step="ready";
                        await until(async()=> (await app.ListTabs()).some(t=>t.ready && t.active));
                        step="submit";
                        await app.Submit("check-"+stage);
                        step="render";
                        const marker="PROBE-PASSED-"+stage.toUpperCase();
                        await until(()=>document.body.textContent.includes(marker));
                        emit("rendered: "+stage+", buttons="+document.querySelectorAll("button").length);
                    }catch(e){emit("failure at "+step+": "+String(e).slice(0,230))}
                })()`, stage, url))
			},
		})
	}()
	timeout := time.After(50 * time.Second)
	select {
	case s := <-result:
		if !strings.HasPrefix(s, "rendered:") {
			t.Error(s)
		} else {
			t.Log(s)
		}
	case err := <-exited:
		t.Fatalf("shell closed early: %v", err)
	case <-timeout:
		t.Fatal("portable shell did not respond")
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatal(err)
		}
	case <-timeout:
		t.Fatal("shell shutdown stalled")
	}
}
