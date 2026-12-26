export const DEFAULT_ONBOARDING_ROUTE = "workspace";
export interface GatewayModel {
  id: string;
  context: number;
  tools?: boolean;
  vision?: boolean;
}
export interface GatewayCatalog {
  baseUrl: string;
  models: GatewayModel[];
  code: string;
}
export interface GatewayRequest {
  requestId: string;
  address: string;
  model: string;
  key: string;
  tabId: string;
  makeDefault: boolean;
  manual: boolean;
  enabled?: string[];
}
export interface GatewayConnection {
  code: string;
  baseUrl: string;
  reference: string;
  applied: boolean;
  elapsedMs: number;
}

const diagnostics: Record<string, [string, string]> = {
  address: ["请填写中转站的 HTTPS 接口地址，不要带密钥或查询参数。", "Enter an HTTPS API base URL without keys or query parameters."],
  offline: ["无法连接中转站，请核对地址和网络。", "Could not reach the API. Check the base URL and network."],
  config: ["无法读取模型设置，未发送请求。", "Could not read model settings. No request was sent."],
  proxy: ["无法使用当前代理设置，请检查网络设置。", "Check the proxy configuration in network settings."],
  path: ["未找到接口。检查兼容服务的地址，或直接填写模型 ID。", "Check the compatible endpoint path or enter a model ID manually."],
  key: ["密钥格式不正确，请单独粘贴密钥。", "Paste only the API key into the key field."],
  model: ["请填写对话模型 ID，嵌入与重排模型不能执行对话。", "Use a chat model ID, not an embedding or ranking model."],
  auth: ["服务要求认证。请检查这个地址对应的密钥。", "Authentication required. Check this server’s API key."],
  busy: ["服务正忙，请稍后重试。", "Server busy. Try again shortly."],
  tls: ["证书无法验证，请核对协议和证书。", "Check the server protocol and certificate."],
  redirect: ["接口要求跳转，请直接填写中转站的最终地址。", "Redirect blocked. Enter the final API endpoint."],
  timeout: ["连接超时，请检查网关状态或稍后再试。", "Connection timed out. Check the gateway or try again later."],
  request: ["服务拒绝了测试。检查模型 ID，以及是否启用了工具调用。", "Request rejected. Check the model ID and tool calling settings."],
  server: ["中转站服务异常，请稍后重试。", "The gateway returned a server error. Try again later."],
  format: ["返回格式不兼容，请核对接口地址和协议。", "Unexpected response. Check the API base URL and protocol."],
  empty: ["未找到对话模型。可以手动填写中转站提供的模型 ID。", "No chat models found. Enter a model ID manually."],
  tools: ["未收到有效的工具调用。请换用支持工具的模型，或到高级设置手动配置。", "No valid tool call. Choose a model with tool support or use advanced settings."],
  receipt: ["模型未能读回工具结果，请确认网关支持多轮工具调用。", "The model did not read the tool result. Check multi-turn tool support."],
  save: ["验证通过，但无法保存。请检查本地配置目录的写入权限。", "Test passed, but settings could not be saved. Check folder permissions."],
  disabled: ["此版本不支持快速连接。", "Quick setup is unavailable in this build."],
  unknown: ["未能连接，原有设置未更改。", "Connection failed. Your settings are unchanged."],
};

export function connectionMessage(code: string, locale: "zh" | "en") {
  return (diagnostics[code] ?? diagnostics.unknown)[locale === "zh" ? 0 : 1];
}
