import type { initialState } from "./useController";

// Complete an instruction the user has started. Never propose a following turn.
const instructions = [
  "请帮我分析这个问题的原因", "请帮我检查这段代码", "请帮我优化这段代码",
  "请检查一下有没有遗漏", "请检查当前改动并指出潜在风险", "请分析一下原因并给出解决方案",
  "请解释一下这段代码的作用", "请详细说明具体的实现步骤", "请用中文回答",
  "请总结一下主要内容", "请把这段话翻译成英文", "请将以下内容翻译成中文",
  "请用表格对比这两种方案", "请列出具体的修改建议", "请先给出计划，暂时不要修改代码",
  "请继续完成剩下的任务", "请补充单元测试", "请修复这个问题并验证结果",
  "帮我检查一下这段代码", "帮我分析一下这个问题", "帮我总结一下这段内容",
  "帮我整理成表格", "帮我优化一下这段文字", "帮我翻译成中文",
  "继续完成剩下的任务", "先分析原因，再给出解决方案", "不要修改其他文件",
  "只修改相关代码", "运行相关测试并汇报结果", "解释一下这段代码", "总结一下当前进度",
  "Please review the changes", "Please explain how this works", "Please help me debug this issue",
  "Please summarize the main points", "Please respond in Chinese", "Please write a test for this",
  "Explain this code", "Explain the difference between ", "Review this code for potential bugs",
  "Summarize the changes", "Summarize the following text", "Translate this into English",
  "Translate the following into Chinese", "Write unit tests for ", "Add tests for ",
  "Fix the failing tests", "Run the tests and report the results", "Check for regressions",
  "Show me how to ", "How do I ", "What is the difference between ", "Can you explain ",
  "Do not change any other files", "Compare the two approaches", "Continue with the next step",
];

// A denylist alone cannot recognize arbitrary credentials or names. Only reuse
// short requests made entirely of known instruction words, never a free-form
// argument, a path, a pasted transcript or part of a rejected message.
const chineseWords = new RegExp((
  "请 麻烦 帮 我 你 我们 能否 可以 需要 想 要 一下 一遍 一个 一份 一些 这个 这段 这些 这次 当前 现在 刚才 上面 下面 以上 以下 上述 " +
  "对 的 了 并 并且 然后 先 再 继续 和 与 及 又 或 而且 只 仅 不 不要 暂时 直接 按照 用 以 把 将 为 给 有 无 没有 是否 哪里 为什么 如何 怎么 " +
  "详细 简要 简单 具体 清楚 仔细 逐步 逐条 分别 一起 重新 完整 全部 所有 其他 相关 潜在 最新 主要 现有 剩下 最后 最小 必要 更多 " +
  "分析 解释 检查 检查一下 审查 审核 评审 对比 比较 列出 指出 总结 整理 梳理 说明 汇报 给出 提供 输出 返回 回复 回答 生成 补全 补充 " +
  "修改 修复 改进 优化 完善 添加 新增 更新 实现 编写 写 运行 执行 验证 测试 确认 处理 完成 解决 排查 定位 翻译 成 润色 简化 保留 保持 避免 " +
  "代码 改动 变更 差异 函数 方法 接口 参数 逻辑 模块 组件 程序 文件 目录 结构 项目 工作树 依赖 功能 输入框 灰字 离线 本地 自动 " +
  "性能 安全 隐私 并发 边界 条件 情况 风险 影响 范围 问题 原因 根因 错误 报错 失败 遗漏 缺陷 建议 方案 计划 思路 过程 步骤 操作 " +
  "单元 回归 用例 覆盖 结果 行为 兼容性 进度 任务 内容 文本 文字 文档 重点 要点 关键 中文 英文 表格 格式 示例 例子 作用 已经 存在 满足 需求"
).split(" ").sort((a, b) => b.length - a.length).join("|"), "g");
const englishWords = new Set((instructions.join(" ") +
  " please can you help me find analyze inspect improve fix check verify update refactor describe list provide compare implement create test cover add explain " +
  "the this that these those my a an in for to of on from with as by and or then is are it any all only current existing new recent remaining previous related " +
  "function component input interface api code file project changes implementation plan steps examples risks issues errors performance security edge cases " +
  "unit integration regression tests results summary details behavior logic output document documentation text using without changing other files again"
).toLowerCase().match(/[a-z]+/g));

const sensitive = /密[码钥]|口令|令牌|验证码|账号|身份证|银行卡|地址|电话|邮箱|姓名|隐私数据|凭据|secret|passw|token|api[ _-]?key|bearer|auth|credential|private|cookie|login/i;
const allowedText = /^[a-zA-Z\u4e00-\u9fff ,，、。！？?!.]+$/;

export function rememberInstruction(history: string[], text: string): void {
  if (!text || text.length > 96 || sensitive.test(text) || !allowedText.test(text)) return;
  const phrase = text.trim().replace(/[。！？?!.]+$/, "");
  if (!phrase || /[。！？?!.]/.test(phrase)) return;
  for (const word of phrase.toLowerCase().match(/[a-z]+|[\u4e00-\u9fff]+/g) ?? []) {
    if (!englishWords.has(word) && word.replace(chineseWords, "")) return;
  }
  const existing = history.indexOf(phrase);
  if (existing !== -1) history.splice(existing, 1);
  history.unshift(phrase);
  if (history.length > 32) history.pop();
}

export type CompletionContext = Pick<typeof initialState, "items" | "sessionEpoch" | "predictionTurn">;

export function sessionInstructions(items: CompletionContext["items"]): string[] {
  const history: string[] = [];
  let local: string | undefined;
  // The transcript includes optimistic local sends. A reply confirms that turn;
  // don't use its contents, or drafts, failed sends, queued prompts or steers.
  for (const item of items.slice(-160)) {
    if (item.kind === "user") {
      local = undefined;
      if (item.failed) continue;
      if (item.sentLocally) local = item.text;
      else rememberInstruction(history, item.text);
    } else if (local && item.kind === "assistant") {
      rememberInstruction(history, local);
      local = undefined;
    }
  }
  return history;
}

export function predictInlineSuffix(draft: string, history: readonly string[]): string {
  if (!draft || draft.length > 4096 || sensitive.test(draft) || /^\s*[!/@#]/.test(draft)) return "";
  const line = draft.slice(draft.lastIndexOf("\n") + 1).trimStart();
  if (!line || line.length > 96 || !allowedText.test(line)) return "";
  const prefix = line.toLowerCase();
  if (!/^(?:[\u4e00-\u9fff]{2}|[a-z]{3})/.test(prefix)) return "";
  for (const matches of [history, instructions]) {
    for (const phrase of matches) {
      if (!phrase.toLowerCase().startsWith(prefix)) continue;
      const suffix = phrase.slice(line.length);
      if (suffix.trim()) return suffix;
    }
  }
  return "";
}
