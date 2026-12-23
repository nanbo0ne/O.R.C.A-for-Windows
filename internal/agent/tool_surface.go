package agent

import (
	"sort"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/tool"
)

const (
	smallLocalSet = 28
	localWindow   = 8
)

// Only these known local tools may be deferred. Unknown additions and
// core permission, job and recovery controls stay visible by default.
// Values supplement toolKeywords only in focused mode.
var deferredLocalKeywords = map[string]string{
	"explore":              "项目 探索",
	"review":               "代码 审查",
	"security_review":      "安全 审查",
	"research":             "调研 研究",
	"thread_list":          "会话 主题 列表",
	"list_agents":          "子代理 引用",
	"list_subagent_models": "子代理 模型",
	"bash":                 "shell 脚本 命令",
	"bash_output":          "后台 任务 输出",
	"kill_shell":           "后台 停止 终止 任务",
	"host_command":         "native shell 原生 系统 命令",
	"host_system_info":     "系统 信息 硬件",
	"host_list_processes":  "进程 列表 列出 查看",
	"host_kill_process":    "结束 终止 杀死 进程",
	"host_open_app":        "打开 启动 应用 程序 软件",
	"host_clipboard":       "剪贴板 剪切板 复制 粘贴 读取 写入",
	"notify_user":          "notification 通知 提醒 用户",
	"node_repl_exec":       "javascript js nodejs 运行 执行",
	"python_repl_exec":     "运行 执行",
	"computer_task":        "控制 操作 电脑 桌面 鼠标 键盘",
	"automation_create":    "schedule reminder 创建 新建 自动化 计划 定时提醒",
	"automation_list":      "schedule reminders 查看 列出 自动化 计划 提醒",
	"automation_view":      "schedule reminder 自动化 计划 提醒",
	"automation_edit":      "schedule reminder 自动化 计划 提醒",
	"automation_cancel":    "schedule reminder 停止 自动化 计划 提醒",
	"artifact_create":      "创建 生成 制作 产物 文件 文档",
	"artifact_edit":        "修改 编辑 产物 文件 文档",
	"artifact_preview":     "查看 预览 产物 文件 文档",
	"artifact_validate":    "校验 检查 验证 产物 文件 文档",
	"delete_range":         "删除 行 范围",
	"delete_symbol":        "删除 符号 函数",
	"multi_edit":           "批量 编辑 修改 替换 多处 文件",
	"notebook_edit":        "ipynb jupyter 笔记本 单元格 编辑",
	"lsp_definition":       "符号 定义 跳转",
	"lsp_references":       "符号 引用 查找",
	"lsp_hover":            "符号 类型 签名",
	"lsp_diagnostics":      "代码 诊断 错误",
	"list_skills":          "列表 查看",
	"read_skill":           "读取 查看",
	"run_skill":            "执行",
	"install_skill":        "添加",
	"install_source":       "安装 添加",
	"slash_command":        "斜杠 命令",
	"remember":             "memory 保存 记住 记忆",
	"forget":               "memory 删除 忘记 记忆",
	"clock":                "日期 时钟",
	"create_goal":          "checkpoint 新建",
	"get_goal":             "checkpoint 查看",
	"update_goal":          "checkpoint 修改",
}

// EnableFocusedSurface opts this catalog into local discovery. It never
// unregisters tools or changes the gate used when a tool is actually called.
func (t *ToolSearch) EnableFocusedSurface() { t.focused.Store(true) }

type localSurface struct {
	count        int
	search, exec bool
}

func (s *localSurface) observe(name string) {
	if _, _, plugin := tool.SplitMCPName(name); plugin {
		return
	}
	s.count++
	switch name {
	case "tool_search":
		s.search = true
	case "exec_command":
		s.exec = true
	}
}

func (s localSurface) deferred(name string) bool {
	if !s.search || s.count <= smallLocalSet {
		return false
	}
	switch name {
	case "bash", "bash_output", "kill_shell", "host_command":
		return s.exec
	}
	_, ok := deferredLocalKeywords[name]
	return ok
}

func (t *ToolSearch) surface(all []provider.ToolSchema) (s localSurface) {
	if t.focused.Load() {
		for _, schema := range all {
			s.observe(schema.Name)
		}
	}
	return s
}

// DeferredLocalNames is the stable prompt index, including selections already
// in the window. Use a single registry snapshot, without invoking descriptions.
func (t *ToolSearch) DeferredLocalNames() []string {
	if !t.focused.Load() {
		return nil
	}
	names := t.reg.Names()
	var s localSurface
	for _, name := range names {
		s.observe(name)
	}
	out := names[:0]
	for _, name := range names {
		if s.deferred(name) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}
