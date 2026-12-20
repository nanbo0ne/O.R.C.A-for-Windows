//go:build windows && production && browserui

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent/testutil"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// Only the isolated child installs a fixture provider after onboarding.
func prepareBrowserChat(t *testing.T, ctx context.Context, address string) error {
	root := os.Getenv(browserWailsUIRootEnv)
	path := config.UserConfigPath()
	rel, err := filepath.Rel(filepath.Join(root, "browser-preview-home"), path)
	if !filepath.IsAbs(root) || err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("refusing to configure a non-fixture profile")
	}
	const profile = `default_model = "fixture/browser-ui"
[agent]
auto_plan = "off"
[desktop]
check_updates = false
[codegraph]
enabled = false
[lsp]
enabled = false
[[providers]]
name = "fixture"
kind = "browser-ui-script"
model = "browser-ui"
context_window = 65536
`
	var sends, clicks atomic.Int32
	p := &controlTestProvider{stream: func(ctx context.Context, r provider.Request) (<-chan provider.Chunk, error) {
		if ch, ok := browserProbeReply(r); ok {
			return ch, nil
		}
		for _, tool := range r.Tools {
			if tool.Name != "browser_task" {
				continue
			}
			for _, m := range r.Messages {
				if m.Role == provider.RoleTool && m.ToolCallID == "from-composer" {
					if !strings.Contains(m.Content, "fixture-click-verified") {
						return nil, fmt.Errorf("browser tool did not return verification: %.250s", m.Content)
					}
					return controlChunks(provider.Chunk{Type: provider.ChunkText, Text: "已核对网页按钮计数为 1。"}), nil
				}
			}
			last := r.Messages[len(r.Messages)-1]
			if last.Role != provider.RoleUser || !strings.Contains(last.Content, address) || sends.Add(1) != 1 {
				return nil, fmt.Errorf("unexpected or repeated composer request")
			}
			args, _ := json.Marshal(browserTaskInput{Goal: "Click Test click once", Criteria: "Click count: 1", URL: address})
			return browserCall("from-composer", "browser_task", string(args)), nil
		}
		page := syntheticBrowserPage(r)
		if page.TabID == "" || page.URL != address {
			return nil, fmt.Errorf("unexpected browser chat request: tools=%d", len(r.Tools))
		}
		if strings.Contains(page.Text, "Click count: 1") && clicks.Load() == 1 {
			if len(r.Tools) == 0 {
				return controlChunks(provider.Chunk{Type: provider.ChunkText, Text: `{"satisfied":true,"reason":"one verified click"}`}), nil
			}
			return browserCall("chat-done", "browser_complete", `{"summary":"fixture-click-verified"}`), nil
		}
		for _, e := range page.Elements {
			if e.Role == "button" && e.Name == "Test click" && clicks.Add(1) == 1 {
				args, _ := json.Marshal(map[string]string{"kind": "click", "elementId": e.ID})
				return browserCall("chat-click", "browser_action", string(args)), nil
			}
		}
		return nil, fmt.Errorf("no click target or attempted a duplicate")
	}}
	var driver provider.Provider = p
	if liveComposerEnabled() {
		live, closeModel, err := testutil.LocalBrowserModel(ctx)
		if err != nil {
			return err
		}
		t.Cleanup(closeModel)
		driver = guardedComposerModel(t, live, address)
	}
	provider.Register("browser-ui-script", func(provider.Config) (provider.Provider, error) { return driver, nil })
	return os.WriteFile(path, []byte(profile), 0600)
}

const browserChatUIFlow = `
 phase="chat-send";
 const composer=await wait(()=>document.querySelector("textarea.composer__input:not([disabled])"),"composer ready");
 const prompt="使用侧边浏览器打开 "+target+" 并点击一次 Test click，告诉我计数。";
 Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype,"value").set.call(composer,prompt);
 composer.dispatchEvent(new InputEvent("input",{bubbles:true,inputType:"insertText",data:prompt}));
 (await wait(()=>document.querySelector(".composer__btn--send:not([disabled])"),"send enabled")).click();
 phase="chat-approval";
 let granted=false;
 const prompts=new Set();
 await wait(()=>{
   const tool=document.querySelector(".prompt-shelf:has(#tool-approval-title)");
   if(tool&&!granted&&tool.querySelector(".tool__name")?.innerText==="browser_task"){
     const once=[...tool.querySelectorAll("button.prompt-action")].find(x=>/允许一次|Allow once/i.test(x.innerText));
     if (once&&!once.disabled){granted=true;once.click();}
   }
   const ask=document.querySelector(".browser-panel__approval");
   if(ask&&ask.getClientRects().length&&ask.innerText.includes(target)&&!prompts.has(ask.dataset.kind)){
     const yes=ask.querySelector("button:has(svg.lucide-check):not([disabled])");
     if(yes){
       const kind=ask.dataset.kind;
       if(kind!==["expose","navigate","action"][prompts.size])throw new Error("incorrect consent sequence: "+kind);
       if(kind==="action")return true;
       prompts.add(kind);yes.click();
     }
   }
   return false;
 },"first automatic reveal and action prompt");
 phase="fold-during-task";
 const folded=()=>document.querySelector('.app-chrome [data-browser-state="attention"]') &&
   document.querySelector('.app-chrome .browser-task-status button:not([disabled])') &&
   !document.querySelector(".browser-panel[data-native-visible=true]") &&
   ![...document.querySelectorAll(".workbench-dock--browser")].some(el=>el.getBoundingClientRect().width>0);
 const confirmFolded=async(stage)=>{
   await wait(folded,"collapsed with attention and stop");
   await new Promise(r=>setTimeout(r,320));
   if(!folded())throw new Error("same task took back focus");
   await report(stage);await window.go.main.BrowserWailsUIFixture.WaitForConversationCheck();
 };
 await visibleClick([...document.querySelectorAll(".dock-header .dock-icon")].filter(b=>b.getClientRects().length).at(-1));
 await confirmFolded("folded");
 phase="other-during-approval";
 const secondTitle=document.querySelector(".project-tree__topic--active .project-tree__topic-label")?.textContent;
 if(!secondTitle||secondTitle==="Browser UI acceptance")throw new Error("missing new chat row");
 const topicLink=title=>[...document.querySelectorAll(".project-tree__topic-main")].find(el=>el.querySelector(".project-tree__topic-label")?.textContent===title);
 await visibleClick(await wait(()=>topicLink("Browser UI acceptance"),"original conversation"));
 await wait(()=>document.querySelector(".browser-panel[data-native-visible=true]")&&document.querySelector(".browser-panel__address input")?.value===savedAddress,"original page during background approval");
 await new Promise(r=>setTimeout(r,300));
 await report("other-during-approval");await window.go.main.BrowserWailsUIFixture.WaitForConversationCheck();
 phase="back-during-approval";
 await visibleClick(await wait(()=>topicLink(secondTitle),"second conversation"));
 await confirmFolded("back-folded");
 phase="manual-reveal";
 await visibleClick(document.querySelector('.app-chrome [data-browser-state="attention"]'));
 const action=await wait(()=>document.querySelector('.browser-panel__approval[data-kind="action"]'),"original action prompt");
 if(!action.innerText.includes(target)||!action.querySelector("dl")?.innerText.includes("Test click"))throw new Error("changed action target");
 const proceed=await wait(()=>action.querySelector("button:has(svg.lucide-check):not([disabled])"),"manual click approval");
 prompts.add("action");await visibleClick(proceed);
 await wait(()=>__LIVE_COMPOSER__
   ? [...document.querySelectorAll(".msg--assistant .msg__body")].some(el=>/1|一次/.test(el.innerText))
   : document.body.innerText.includes("已核对网页按钮计数为 1。"),"real composer and browser task result");
 if(prompts.size!==3)throw new Error("expected distinct model, navigation and interaction approvals");
 await wait(()=>document.querySelector(".browser-panel[data-native-visible=true]")&&tabs().length===1,"one visible page after reply");
 await new Promise(r=>setTimeout(r,300));
 await report("chat-click");await window.go.main.BrowserWailsUIFixture.WaitForConversationCheck();
`
