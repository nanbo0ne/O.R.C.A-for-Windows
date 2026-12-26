import assert from "node:assert/strict";
import test from "node:test";
import { predictInlineSuffix, rememberInstruction, sessionInstructions, type CompletionContext } from "../lib/inlineCompletion";

test("returns only the remainder of an instruction, never a next turn", () => {
  const suffix = (draft: string) => predictInlineSuffix(draft, []);
  assert.equal(suffix("请帮我检"), "查这段代码");
  assert.equal(suffix("先讨论\n  请用中文"), "回答");
  assert.equal(suffix("pLeAsE reV"), "iew the changes");
  for (const text of ["", " ", "请", "Pl", "请用中文回答", "请用中文回答。", "请用中文\n",
    "/review", "/cmd\n请帮我检", "!cmd\n请帮我检", "@file", "请帮我 @", "密钥\n请帮我检",
    "api_key\nPlease rev", "a".repeat(4096) + "\n请检查"]) {
    assert.equal(suffix(text), "");
  }
});

test("latest safe instruction in this session wins over templates and is deduplicated", () => {
  const a: string[] = [], b: string[] = [];
  rememberInstruction(a, "请检查当前项目的测试覆盖。");
  rememberInstruction(a, "请检查当前改动");
  rememberInstruction(a, "请检查当前项目的测试覆盖");
  rememberInstruction(a, "Review the current changes and add tests.");
  assert.equal(a.length, 3);
  assert.equal(predictInlineSuffix("请检查当前", a), "项目的测试覆盖");
  assert.equal(predictInlineSuffix("review the", a), " current changes and add tests");
  assert.equal(predictInlineSuffix("review the", b), "");
  for (let i = 1; i <= 40; i++) rememberInstruction(b, "请" + "再".repeat(i) + "测试");
  assert.equal(b.length, 32);
  assert.equal(b[b.length - 1], "请" + "再".repeat(9) + "测试");
});

test("rejects the entire message on unrecognized data, not just the sensitive substring", () => {
  const history: string[] = [];
  for (const data of ["密码", "密钥", "令牌", "手机号", "用户张三", "示例路名", "0000", "fake@example.invalid",
    "https://example.invalid", "C:\\synthetic", "api_key", "token", "password", "private key", "Bearer abc",
    "UnlistedName", "abcDefghi", "/new", "@past:chats", "\n请检查", "\u202e", "\u200b", "请".repeat(97)]) {
    rememberInstruction(history, "请检查 " + data);
  }
  assert.deepEqual(history, []);
});

test("only user turns from the supplied transcript; no replies, failed, optimistic or pending input", () => {
  const items: CompletionContext["items"] = [
    { id: "1", kind: "user", text: "检查代码" },
    { id: "2", kind: "user", text: "分析性能", sentLocally: true },
    { id: "3", kind: "assistant", text: "检查文件", reasoning: "检查项目", streaming: false },
    { id: "4", kind: "user", text: "检查风险", failed: true },
    { id: "5", kind: "steer", text: "检查任务", optimistic: true },
    { id: "6", kind: "user", text: "检查结果", sentLocally: true },
  ];
  assert.deepEqual(sessionInstructions(items), ["分析性能", "检查代码"]);
  assert.deepEqual(sessionInstructions([]), []);
});
