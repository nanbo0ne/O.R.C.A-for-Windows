package main

// whalestack_app.go —— 用鲸栈账号登录桌面端，自动获得中转站的模型访问权限。
//
// 登录由统一登录服务完成（它负责账号校验与凭证签发），这里只做两件事：把
// 返回的凭证写进全局凭据文件，并把「鲸栈」注册成一个模型供应商。凭证按账号
// 派生、可重复登录复用，不需要用户手动复制 Key。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/config"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider/openai"
)

const (
	whaleStackOrigin   = "https://login.aichat.diy"
	whaleStackKeyEnv   = config.WhaleStackKeyEnv
	whaleStackProvider = config.WhaleStackProvider
)

type whaleStackLogin struct {
	Email   string `json:"email"`
	Name    string `json:"name"`
	BaseURL string `json:"baseUrl"`
	APIKey  string `json:"apiKey"`
	KeyName string `json:"keyName"`
}

type whaleStackError struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// WhaleStackSignIn verifies the account, stores the relay credential and adds
// the provider, so the models are usable immediately.
func (a *App) WhaleStackSignIn(email, password string) (ProviderView, error) {
	if qaEnabled() {
		return ProviderView{}, errQARestricted
	}
	email = strings.TrimSpace(email)
	if email == "" || password == "" {
		return ProviderView{}, errors.New("请输入用户名和密码")
	}
	body, err := json.Marshal(map[string]string{"email": email, "password": password})
	if err != nil {
		return ProviderView{}, err
	}
	attempt := a.beginWhaleSignIn("")
	defer a.endWhaleSignIn(attempt)
	client := a.whaleSignInClient()
	request, err := http.NewRequestWithContext(attempt.ctx, http.MethodPost, whaleStackOrigin+"/api/app/login", bytes.NewReader(body))
	if err != nil {
		return ProviderView{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return ProviderView{}, whaleRequestError(attempt.ctx, err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		var failure whaleStackError
		_ = json.NewDecoder(response.Body).Decode(&failure)
		if failure.Error.Message != "" {
			return ProviderView{}, errors.New(failure.Error.Message)
		}
		return ProviderView{}, fmt.Errorf("登录失败（%d），请稍后再试", response.StatusCode)
	}

	var session whaleStackLogin
	if err := json.NewDecoder(response.Body).Decode(&session); err != nil {
		return ProviderView{}, errors.New("登录响应不完整，请稍后再试")
	}
	return a.completeWhaleStackSignIn(attempt, client, session)
}

// completeWhaleStackSignIn turns a verified account into the relay provider.
// Both sign-in routes end here so they cannot drift apart.
func (a *App) completeWhaleStackSignIn(attempt *whaleSignInAttempt, client *http.Client, session whaleStackLogin) (ProviderView, error) {
	if !config.TrustedWhaleRelay(session.BaseURL) || session.APIKey == "" {
		return ProviderView{}, errors.New("登录响应不完整，请稍后再试")
	}

	catalog, err := fetchWhaleCatalogContext(attempt.ctx, client, session.BaseURL, session.APIKey)
	if err != nil {
		if attempt.ctx.Err() != nil {
			return ProviderView{}, whaleRequestError(attempt.ctx, attempt.ctx.Err())
		}
		return ProviderView{}, err
	}
	models := chatProviderModels(catalog.ids())
	if len(models) == 0 {
		return ProviderView{}, errors.New("账号下暂无可用模型，请联系管理员")
	}

	view := ProviderView{
		Name:      whaleStackProvider,
		Added:     true,
		Kind:      "openai",
		BaseURL:   session.BaseURL,
		Models:    models,
		Default:   models[0],
		APIKeyEnv: whaleStackKeyEnv,
		KeySet:    true,
	}
	view.ModelContextWindows = map[string]int{}
	for _, model := range catalog {
		if model.Context > 0 {
			view.ModelContextWindows[model.ID] = model.Context
		}
	}
	var tab *WorkspaceTab
	if attempt.target != nil {
		tab = attempt.target.tab
	}
	var chooseForEmptyTab bool
	if tab != nil {
		a.mu.RLock()
		tabRef, ctrl := tab.model, tab.Ctrl
		fresh := ctrl == nil && tab.draft && tab.SessionPath == ""
		a.mu.RUnlock()
		// A login must not transfer an existing transcript or interrupt a turn.
		if fresh || unusedAccountTab(ctrl) {
			if prior, loadErr := config.LoadForRoot(tab.WorkspaceRoot); loadErr == nil {
				entry, available := prior.ResolveModel(tabRef)
				chooseForEmptyTab = !available || !whaleSelectableProvider(entry)
			}
		}
	}
	if err := a.persistWhaleSignIn(attempt, session, view, catalog); err != nil {
		return ProviderView{}, err
	}
	if chooseForEmptyTab && tab != nil {
		if err := a.applyTabModel(tab.ID, whaleStackProvider+"/"+models[0], true, attempt.target); err != nil {
			a.noticeForTab(tab.ID, "鲸栈已登录，请在模型菜单选择账号下的模型")
		}
	}
	return view, nil
}

func whaleSelectableProvider(entry *config.ProviderEntry) bool {
	return entry != nil && (entry.Configured() || (entry.APIKeyEnv == "" && entry.BaseURL != ""))
}

func (a *App) persistWhaleSignIn(attempt *whaleSignInAttempt, session whaleStackLogin, view ProviderView, catalog whaleCatalog) error {
	// Commit the credential and selection together. SaveProvider used to rebuild
	// a fresh tab on its old placeholder before the account key even existed.
	a.whaleSignIn.mu.Lock()
	defer a.whaleSignIn.mu.Unlock()
	if a.whaleSignIn.current != attempt || attempt.ctx.Err() != nil {
		return whaleRequestError(attempt.ctx, context.Canceled)
	}
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	cfg, path, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return err
	}
	previous, ok := cfg.ResolveExactModel(cfg.DefaultModel)
	preserveDefault := ok && whaleSelectableProvider(previous)
	var previousKey string
	for i := range cfg.Providers {
		entry := &cfg.Providers[i]
		if entry.Name == whaleStackProvider {
			if !entry.IsWhaleStackAccount() && !whaleSignedOutSlot(entry) {
				return errors.New("鲸栈名称已被自定义供应商占用，请先更名")
			}
			previousKey = entry.APIKey()
		} else if strings.EqualFold(entry.APIKeyEnv, whaleStackKeyEnv) {
			return errors.New("鲸栈凭据名已被自定义供应商使用，请先更换其凭据名")
		}
	}
	// An unrestricted provider list must not become whale-only on sign-in.
	if len(cfg.Desktop.ProviderAccess) == 0 {
		for i := range cfg.Providers {
			if whaleSelectableProvider(&cfg.Providers[i]) {
				addProviderAccess(cfg, cfg.Providers[i].Name)
			}
		}
	}
	// The verified account owns this reserved slot. The manual editor's
	// applyProviderView deliberately rejects it, even on first sign-in.
	if err := upsertProviderView(cfg, view); err != nil {
		return err
	}
	if preserveDefault {
		cfg.DefaultModel = previous.Name + "/" + previous.Model
	} else {
		cfg.DefaultModel = whaleStackProvider + "/" + view.Default
	}
	if err := upsertDotEnv(whaleStackKeyEnv, session.APIKey); err != nil {
		return errors.New("无法保存桌面账号凭据，请检查本机资料目录")
	}
	if err := cfg.SaveTo(path); err != nil {
		if previousKey != "" {
			if restoreErr := upsertDotEnv(whaleStackKeyEnv, previousKey); restoreErr != nil {
				return errors.New("账号配置及凭据恢复失败，请退出本机账号后重试")
			}
		} else if restoreErr := removeDotEnv(whaleStackKeyEnv); restoreErr != nil {
			return errors.New("账号配置及凭据清理失败，请退出本机账号后重试")
		}
		return err
	}
	rememberWhaleStackAccount(session)
	a.whaleSignIn.catalogRevision++
	publishWhaleCatalog(session.BaseURL, session.APIKey, catalog)
	return nil
}

type whaleModel struct {
	Capabilities openai.CatalogCapabilities `json:"capabilities"`
	Reasoning    openai.CatalogReasoning    `json:"reasoning"`
	ID           string                     `json:"id"`
	Identity     string                     `json:"model_identity"`
	OriginalName string                     `json:"originalName"`
	Display      string                     `json:"display_name"`
	Context      int                        `json:"context_length"`
	Vision       *bool                      `json:"vision"`
	Generation   int64                      `json:"generation"`
}
type whaleCatalog []whaleModel

func (c whaleCatalog) ids() []string {
	ids := make([]string, 0, len(c))
	for _, m := range c {
		ids = append(ids, m.ID)
	}
	return ids
}

var whaleLive struct {
	sync.RWMutex
	owner [32]byte
	rows  whaleCatalog
}

func whaleOwner(url, key string) [32]byte { return sha256.Sum256([]byte(url + "\x00" + key)) }
func publishWhaleCatalog(url, key string, c whaleCatalog) {
	whaleLive.Lock()
	defer whaleLive.Unlock()
	whaleLive.owner = whaleOwner(url, key)
	whaleLive.rows = c
	reasoning := make(map[string]openai.CatalogReasoning, len(c))
	for _, m := range c {
		weight := m.OriginalName
		if weight == "" {
			weight = m.Display
		}
		if m.Vision != nil {
			m.Capabilities.Vision = m.Vision
		}
		reasoning[m.ID] = m.Capabilities.Resolve(m.Reasoning, m.ID, weight, m.Generation, m.Context)
	}
	openai.PublishReasoning(whaleStackProvider, url, key, reasoning)
}
func loadedWhaleCatalog(url, key string) whaleCatalog {
	whaleLive.RLock()
	defer whaleLive.RUnlock()
	if whaleLive.owner == whaleOwner(url, key) {
		return whaleLive.rows
	}
	return nil
}

// whaleStackModels reads the model list the account may use. An account with no
// model access is reported before anything is written, so the provider never
// appears half-configured.
func whaleStackModels(client *http.Client, baseURL, apiKey string) ([]string, error) {
	c, err := fetchWhaleCatalog(client, baseURL, apiKey)
	if err != nil {
		return nil, err
	}
	if len(c) == 0 {
		return nil, errors.New("账号下暂无可用模型，请联系管理员")
	}
	return c.ids(), nil
}
func fetchWhaleCatalog(client *http.Client, baseURL, apiKey string) (whaleCatalog, error) {
	return fetchWhaleCatalogContext(context.Background(), client, baseURL, apiKey)
}

func fetchWhaleCatalogContext(ctx context.Context, client *http.Client, baseURL, apiKey string) (whaleCatalog, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/models", nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+apiKey)
	response, err := client.Do(request)
	if err != nil {
		return nil, errors.New("无法读取可用模型，请检查网络后重试")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New("账号暂未开通模型访问权限，请联系管理员")
	}
	var payload struct {
		Data whaleCatalog `json:"data"`
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 2<<20+1))
	if err != nil || len(raw) > 2<<20 || json.Unmarshal(raw, &payload) != nil || payload.Data == nil {
		return nil, errors.New("模型列表格式异常，请稍后再试")
	}
	seen := make(map[string]bool, len(payload.Data))
	for _, item := range payload.Data {
		if item.ID == "" || item.ID != strings.TrimSpace(item.ID) || seen[item.ID] {
			return nil, errors.New("模型标识异常，请稍后再试")
		}
		seen[item.ID] = true
	}
	return payload.Data, nil
}

// WhaleStackRefreshModels re-reads the relay's model list for the signed-in
// account. The list is scoped to the key's group, so a swapped local deployment
// (or a group change on the account) reaches every picker without signing in
// again. Nothing is written when the answer matches what the config already
// holds, so an idle launch does not churn the config file.
func (a *App) WhaleStackRefreshModels() (ProviderView, error) {
	if qaEnabled() {
		return ProviderView{}, errQARestricted
	}
	a.whaleSignIn.mu.Lock()
	cfg := config.LoadForEdit(config.UserConfigPath())
	entry, ok := cfg.Provider(whaleStackProvider)
	if !ok || !entry.IsWhaleStackAccount() || entry.APIKey() == "" {
		a.whaleSignIn.mu.Unlock()
		return ProviderView{}, errors.New("尚未登录鲸栈账号")
	}
	a.whaleSignIn.catalogRevision++
	revision := a.whaleSignIn.catalogRevision
	url, key := entry.BaseURL, entry.APIKey()
	hadLens := entry.HasModel("lens-main")
	a.whaleSignIn.mu.Unlock()
	// During a slot change the relay can publish an empty model list for a
	// moment. Confirm a removal before persisting it, never retry inference.
	var catalog whaleCatalog
	for _, delay := range []time.Duration{0, 500 * time.Millisecond, 1500 * time.Millisecond} {
		if delay > 0 {
			if err := a.waitWhaleRefresh(revision, delay); err != nil {
				return ProviderView{}, err
			}
		}
		var err error
		catalog, err = fetchWhaleCatalog(a.whaleSignInClient(), url, key)
		if err != nil {
			return ProviderView{}, err
		}
		if !hadLens || len(catalog) > 0 {
			break
		}
	}
	return a.commitWhaleCatalogRefresh(revision, url, key, catalog)
}

func (a *App) waitWhaleRefresh(revision uint64, delay time.Duration) error {
	select {
	case <-time.After(delay):
	case <-a.bootContext().Done():
		return context.Canceled
	}
	a.whaleSignIn.mu.Lock()
	defer a.whaleSignIn.mu.Unlock()
	if revision != a.whaleSignIn.catalogRevision {
		return errors.New("登录账户或模型目录已变化，请重新刷新")
	}
	return nil
}

// Recheck ownership under the same locks as sign-in/out, including when a
// returning account has the same relay key. Never rebuild an unrelated turn.
func (a *App) commitWhaleCatalogRefresh(revision uint64, url, key string, catalog whaleCatalog) (ProviderView, error) {
	a.whaleSignIn.mu.Lock()
	defer a.whaleSignIn.mu.Unlock()
	if a.whaleSignIn.catalogRevision != revision {
		return ProviderView{}, errors.New("登录账户或模型目录已变化，请重新刷新")
	}
	a.configWriteMu.Lock()
	defer a.configWriteMu.Unlock()
	current, path, err := a.loadDesktopUserConfigForEdit()
	if err != nil {
		return ProviderView{}, err
	}
	owner, ok := current.Provider(whaleStackProvider)
	if !ok || !owner.IsWhaleStackAccount() || owner.BaseURL != url || owner.APIKey() != key {
		return ProviderView{}, errors.New("登录账户已变化，请重新刷新")
	}
	if applyWhaleCatalog(owner, catalog) {
		if err := current.SaveTo(path); err != nil {
			return ProviderView{}, err
		}
	}
	publishWhaleCatalog(url, key, catalog)
	a.emitWhaleStackModels(owner.ChatModelList())
	v := providerViewFromEntry(*owner, false, true)
	v.KeySet = true
	return v, nil
}

func applyWhaleCatalog(owner *config.ProviderEntry, catalog whaleCatalog) bool {
	models := chatProviderModels(catalog.ids())
	contexts := make(map[string]int)
	for _, model := range catalog {
		if model.Context > 0 && config.IsLikelyChatModel(model.ID) {
			contexts[model.ID] = model.Context
		}
	}
	changed := !sameModelSet(owner.ModelList(), models)
	if changed {
		prevDefault := owner.DefaultModel()
		owner.Model, owner.Default, owner.Models = "", "", nil
		if len(models) > 0 {
			owner.Model = models[0]
		}
		if len(models) > 1 {
			owner.Models = models
			owner.Default = providerDefaultForModels(prevDefault, models)
		}
	}
	changed = changed || !maps.Equal(owner.ModelContextWindows, contexts)
	owner.ModelContextWindows = contexts
	return changed
}

// sameModelSet compares two model lists as sets: the relay is free to reorder
// its answer, and a reorder is not a change worth rewriting the config for.
func sameModelSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, m := range a {
		seen[m]++
	}
	for _, m := range b {
		seen[m]--
		if seen[m] < 0 {
			return false
		}
	}
	return true
}

func (a *App) emitWhaleStackModels(models []string) {
	if a.ctx == nil {
		return
	}
	wruntime.EventsEmit(a.ctx, "orca:whalestack-models", models)
}

// Register the pending catalog before restoring tabs. Only a missing account
// selection needs to wait for the fetch; other tabs can start immediately.
func (a *App) whaleStackRefreshOnStartup() <-chan struct{} {
	if qaEnabled() {
		return nil
	}
	done := make(chan struct{})
	a.whaleSignIn.mu.Lock()
	a.whaleSignIn.startupCatalog = done
	a.whaleSignIn.mu.Unlock()
	go func() {
		defer close(done)
		_, _ = a.WhaleStackRefreshModels()
	}()
	return done
}

// WhaleStackDeviceView is the browser hand-off: the app shows the code while
// the default browser asks the account to approve it.
type WhaleStackDeviceView struct {
	Device    string `json:"device"`
	Code      string `json:"code"`
	VerifyURL string `json:"verifyUrl"`
	ExpiresIn int    `json:"expiresIn"`
}

// WhaleStackStatus is what the header capsule shows. The account name is kept
// beside the config (never the credential itself) so the capsule can name the
// signed-in account after a restart.
type WhaleStackStatus struct {
	Disabled bool     `json:"disabled,omitempty"`
	SignedIn bool     `json:"signedIn"`
	Email    string   `json:"email,omitempty"`
	Name     string   `json:"name,omitempty"`
	Models   []string `json:"models,omitempty"`
}

type whaleStackAccountRecord struct {
	Email   string `json:"email"`
	Name    string `json:"name"`
	SavedAt int64  `json:"savedAt"`
}

func whaleStackAccountPath() string {
	return filepath.Join(filepath.Dir(config.UserConfigPath()), "whalestack-account.json")
}

func (a *App) WhaleStackStatus() WhaleStackStatus {
	if qaEnabled() {
		return WhaleStackStatus{Disabled: true}
	}
	a.whaleSignIn.mu.Lock()
	defer a.whaleSignIn.mu.Unlock()
	cfg := config.LoadForEdit(config.UserConfigPath())
	entry, ok := cfg.Provider(whaleStackProvider)
	if !ok || !entry.IsWhaleStackAccount() || !entry.Configured() {
		return WhaleStackStatus{}
	}
	status := WhaleStackStatus{SignedIn: true, Models: entry.ChatModelList()}
	if c := loadedWhaleCatalog(entry.BaseURL, entry.APIKey()); c != nil {
		status.Models = make([]string, 0, len(c))
		for _, m := range c {
			label := m.Display
			if label == "" {
				label = m.ID
			}
			status.Models = append(status.Models, label)
		}
	}
	if raw, err := os.ReadFile(whaleStackAccountPath()); err == nil {
		var record whaleStackAccountRecord
		if json.Unmarshal(raw, &record) == nil {
			status.Email = record.Email
			status.Name = record.Name
		}
	}
	return status
}

func rememberWhaleStackAccount(session whaleStackLogin) {
	record := whaleStackAccountRecord{Email: session.Email, Name: session.Name, SavedAt: time.Now().UnixMilli()}
	raw, err := json.Marshal(record)
	if err != nil {
		return
	}
	path := whaleStackAccountPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	_ = os.WriteFile(path, raw, 0o600)
}
