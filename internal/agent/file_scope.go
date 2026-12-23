package agent

import (
	"context"
	"regexp"
	"strings"

	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/provider"
)

// A closed list is a turn-local reduction of the existing tool surface, never
// an authorization. Only support atomic file operations: delegation, search
// loaders, long-running shells and their lifecycle controls are not aliases.
type fileToolSet map[string]bool

var fileToolAliases = map[string]string{
	"read_file": "read_file", "read": "read_file", "读": "read_file", "读取": "read_file",
	"write_file": "write_file", "write": "write_file", "写": "write_file", "写入": "write_file",
	"edit_file": "edit_file", "edit": "edit_file", "编辑": "edit_file", "替换": "edit_file", "精确替换": "edit_file",
	"apply_patch": "apply_patch", "view_image": "view_image", "glob": "glob", "grep": "grep", "ls": "ls",
}

var (
	fileLimit     = regexp.MustCompile(`(?i)^(?:请)?(?:(?:本次|这次|本轮)(?:任务)?)?(?:(?:只|仅)(?:允许|能|可)?(?:使用|用|调用)|(?:please\s+)?(?:use\s+only|only\s+use)\s+(?:the\s+)?|(?:tools?|工具)(?:\s+allowed|\s*白名单)\s*[:：])\s*(.+)$`)
	fileSeparator = regexp.MustCompile(`(?i)\s*(?:[,，、/]|以及|和|与|或|及|\b(?:and|or)\b)\s*`)
	fileSuffix    = regexp.MustCompile(`(?i)(?:工具|文件工具|\s+tools?)?(?:[,，]\s*(?:不开|不运行|不调用|不用|不要使用|禁止使用|不使用|禁用|no\s+)(?:命令行?|终端|shell|bash|powershell|terminal|commands?))?$`)
	fileOperation = regexp.MustCompile(`^(?:file\s+)?(read|write|edit)s?$`)
)

// Parse only an explicit last sentence of raw user text. No scanning through
// examples, documents, old messages, planner handoffs, or model-written text.
// An incomplete or ambiguous list stays a natural-language instruction.
func explicitFileTools(intent string) fileToolSet {
	line := strings.TrimSpace(intent)
	if len(line) > 8192 || strings.ContainsAny(line, "\n\r") || strings.Contains(line, "~~~") || strings.Contains(line, "```") {
		return nil
	}
	line = strings.TrimRight(line, ".!。！")
	if pos := strings.LastIndexAny(line, "。！？!?；;"); pos >= 0 {
		line = strings.TrimSpace(strings.TrimLeft(line[pos:], "。！？!?；;"))
	}
	if pos := strings.LastIndex(line, ". "); pos >= 0 {
		line = strings.TrimSpace(line[pos+2:])
	}
	m := fileLimit.FindStringSubmatch(line)
	if m == nil {
		return nil
	}
	body := strings.ToLower(m[1])
	list := strings.TrimSpace(fileSuffix.ReplaceAllString(body, ""))
	named := list != body || strings.HasPrefix(list, "文本") || strings.HasPrefix(list, "文件") || strings.HasPrefix(list, "file ")
	allowed := fileToolSet{}
	for _, raw := range fileSeparator.Split(list, -1) {
		word := strings.TrimSpace(raw)
		if len(word) >= 2 && strings.HasPrefix(word, "`") && strings.HasSuffix(word, "`") {
			word = strings.TrimSpace(word[1 : len(word)-1])
		}
		// Chinese noun phrases may qualify a whole series (e.g. 文件的读取和编辑).
		if strings.HasPrefix(word, "文本") || strings.HasPrefix(word, "文件") {
			word = strings.TrimPrefix(strings.TrimPrefix(word, "文本"), "文件")
			word = strings.TrimSpace(strings.TrimPrefix(word, "的"))
		}
		// Only normalize operation nouns in an explicit file/tool list. Bare
		// plurals or phrases such as "file reads to confirm X" stay ambiguous.
		if named {
			if m := fileOperation.FindStringSubmatch(word); m != nil {
				word = m[1]
			}
		}
		if named && word == "读写" {
			allowed["read_file"], allowed["write_file"] = true, true
			continue
		}
		name := fileToolAliases[word]
		if name == "" || (!named && name != word) {
			return nil
		}
		allowed[name] = true
	}
	if len(allowed) == 0 {
		return nil
	}
	return allowed
}

func (s fileToolSet) selectSchemas(all []provider.ToolSchema) []provider.ToolSchema {
	if s == nil {
		return all
	}
	out := make([]provider.ToolSchema, 0, len(s))
	for _, schema := range all {
		if s[schema.Name] {
			if schema.Name == "read_file" || schema.Name == "write_file" {
				schema.Description += " Use the literal path, never guesses or variants. 中文文件名：先断句，识别操作、字段、文件名。引号内原样保留；未加引号时，用后文重提的名称核对边界。例如“按工号核对考勤表.xlsx，按考勤表的顺序”中，文件名是“考勤表.xlsx”。如仍有歧义，询问用户。"
			}
			out = append(out, schema)
		}
	}
	return out
}

func (a *Agent) turnFileTools(ctx context.Context) fileToolSet {
	turn, _ := controllerTurnFor(ctx, a)
	return turn.files
}
